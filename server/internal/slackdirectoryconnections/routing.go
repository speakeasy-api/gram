package slackdirectoryconnections

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections/repo"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections/slackscopes"
)

// ErrNoRoutingWorkspace means no connected workspace routes the Speakeasy app
// to the project, or the workspace's bot token cannot be used right now.
var ErrNoRoutingWorkspace = errors.New("no Slack workspace answers for this project")

// ErrSomeRoutingWorkspacesUnavailable accompanies the workspaces
// RoutingWorkspacesForTeam returns when others for the team could post once a
// retry succeeds. A caller that finds no match among the returned workspaces
// can ask Slack to retry instead of acting as if the others did not exist.
var ErrSomeRoutingWorkspacesUnavailable = errors.New("some Slack workspaces cannot post right now")

// RoutingWorkspace is a connected workspace whose Speakeasy app mentions and
// direct messages go to a project's managed assistant. The token never leaves
// the process: callers use it for Slack Web API calls only.
type RoutingWorkspace struct {
	// ConnectionID is the organization's connection to the workspace.
	ConnectionID uuid.UUID

	// OrganizationID owns the connection.
	OrganizationID string

	// TeamID is the Slack workspace ID.
	TeamID string

	// ProjectID is the project whose managed assistant answers.
	ProjectID uuid.UUID

	// Token is the workspace's bot token.
	Token string
}

// RoutingWorkspacesForTeam returns every connected workspace for teamID that
// routes the Speakeasy app to a project and can post right now. The same
// workspace can be connected by several organizations, so callers decide what
// to do when more than one answers. When others could post after a retry, it
// returns the usable workspaces together with an error wrapping
// ErrSomeRoutingWorkspacesUnavailable.
func (s *DirectorySync) RoutingWorkspacesForTeam(ctx context.Context, teamID string) ([]RoutingWorkspace, error) {
	rows, err := repo.New(s.db).ListSlackRoutingConnectionsByTeam(ctx, teamID)
	if err != nil {
		return nil, fmt.Errorf("list Slack workspaces for team: %w", err)
	}
	workspaces := make([]RoutingWorkspace, 0, len(rows))
	// absent collects workspaces that cannot post; failed collects those that
	// may post once a retry succeeds, so the caller can ask Slack to retry.
	var absent, failed error
	for _, row := range rows {
		token, err := s.routingToken(ctx, row)
		switch {
		case errors.Is(err, ErrNoRoutingWorkspace):
			absent = errors.Join(absent, err)
		case err != nil:
			failed = errors.Join(failed, err)
		default:
			workspaces = append(workspaces, RoutingWorkspace{ConnectionID: row.ID, OrganizationID: row.OrganizationID, TeamID: row.SlackTeamID, ProjectID: row.DefaultProjectID.UUID, Token: token})
		}
	}
	if len(workspaces) > 0 && failed != nil {
		return workspaces, fmt.Errorf("%w: %w", ErrSomeRoutingWorkspacesUnavailable, failed)
	}
	if len(workspaces) > 0 {
		return workspaces, nil
	}
	if failed != nil {
		return nil, failed
	}
	return nil, absent
}

// ProjectBotToken returns the bot token of the workspace that routes the
// Speakeasy app to projectID. It returns ErrNoRoutingWorkspace when there is
// none or its token cannot be used right now.
func (s *DirectorySync) ProjectBotToken(ctx context.Context, organizationID string, projectID uuid.UUID) (string, error) {
	row, err := repo.New(s.db).GetSlackRoutingConnectionByProject(ctx, repo.GetSlackRoutingConnectionByProjectParams{OrganizationID: organizationID, DefaultProjectID: uuid.NullUUID{UUID: projectID, Valid: true}})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNoRoutingWorkspace
	}
	if err != nil {
		return "", fmt.Errorf("read Slack workspace for project: %w", err)
	}
	token, err := s.routingToken(ctx, row)
	if err != nil && !errors.Is(err, ErrNoRoutingWorkspace) {
		return "", fmt.Errorf("%w: %w", ErrNoRoutingWorkspace, err)
	}
	return token, err
}

// routingToken returns a connection's bot token when it can post, renewing a
// rotating token that is close to expiry. It returns ErrNoRoutingWorkspace
// when the workspace cannot post, and a retryable SyncError when it could
// post once a retry succeeds.
func (s *DirectorySync) routingToken(ctx context.Context, row repo.SlackDirectoryConnection) (string, error) {
	if !slices.Contains(row.GrantedScopes, slackscopes.ChatWrite) {
		return "", fmt.Errorf("%w: chat:write was not granted", ErrNoRoutingWorkspace)
	}
	tokens, err := usableTokens(ctx, s.creds, nil, row)
	if syncErr, ok := errors.AsType[*SyncError](err); ok && syncErr.Retryable {
		return "", fmt.Errorf("read Slack workspace tokens: %w", err)
	}
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNoRoutingWorkspace, err)
	}
	if tokens.ExpiresAt == nil || time.Until(*tokens.ExpiresAt) > tokenRefreshMargin {
		return tokens.AccessToken, nil
	}
	refreshed, err := s.refreshForMessaging(ctx, row.OrganizationID, row.ID)
	switch {
	case err == nil && refreshed == nil:
		return "", ErrNoRoutingWorkspace
	case err == nil:
		return refreshed.AccessToken, nil
	case time.Until(*tokens.ExpiresAt) <= minTokenLifetime:
		// refreshForMessaging reports permanent failures as no bundle, so
		// this is one a retry may get past.
		return "", fmt.Errorf("refresh Slack workspace token: %w", err)
	default:
		// The current token still works; a later call renews it.
		return tokens.AccessToken, nil
	}
}
