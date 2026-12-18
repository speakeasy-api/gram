package platformmcp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	platformmcpgen "github.com/speakeasy-api/gram/server/gen/platform_mcp"
	"github.com/speakeasy-api/gram/server/internal/authz"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
)

// Getting-started stages, in order. Each is the first step not done yet.
const (
	onboardingProgressConnect     = "connect"
	onboardingProgressAddServer   = "add_server"
	onboardingProgressCheckServer = "check_server"
	onboardingProgressShare       = "share"
	onboardingProgressComplete    = "complete"
)

// The caller's own Platform MCP connection, as getting-started progress reports it.
const (
	ConnectionAuthStateNotConnected            = "not_connected"
	ConnectionAuthStateActive                  = "active"
	ConnectionAuthStateReauthorizationRequired = "reauthorization_required"
)

// onboardingFacts is what exists now for one user in one organization. Nothing
// here is stored for onboarding: each field is read from the connection,
// server, readiness and plugin tables.
type onboardingFacts struct {
	ConnectionAuthState   string
	ReauthorizationReason string
	Server                *platformrepo.ListPlatformMCPOnboardingServerCandidatesRow
	Readiness             *Readiness
	Plugin                *platformrepo.GetPlatformMCPOnboardingPluginRow
	AwaitingManualSync    bool
	OrganizationShared    bool
}

// onboardingServerPageSize bounds each page of servers checked for read access.
const onboardingServerPageSize = 200

// readOnboardingFacts reads the caller's getting-started facts. A member's
// checklist is only their own connection, so nothing about the organization's
// servers or plugins is read for them. For an administrator, the server is the
// newest live, enabled remote MCP server they may read.
func (s *ManagementService) readOnboardingFacts(ctx context.Context, organizationID, userID string, admin bool, now time.Time) (onboardingFacts, error) {
	q := platformrepo.New(s.db)
	facts := onboardingFacts{ConnectionAuthState: ConnectionAuthStateNotConnected, ReauthorizationReason: "", Server: nil, Readiness: nil, Plugin: nil, AwaitingManualSync: false, OrganizationShared: false}

	connections, err := q.ListPlatformMCPSubjectConnections(ctx, platformrepo.ListPlatformMCPSubjectConnectionsParams{OrganizationID: organizationID, SubjectUrn: userSubjectURN(userID), Now: timestamp(now)})
	if err != nil {
		return onboardingFacts{}, fmt.Errorf("list platform mcp connections: %w", err)
	}
	if len(connections) > 0 {
		facts.ConnectionAuthState = ConnectionAuthStateActive
	} else {
		authState, err := q.GetPlatformMCPSubjectConnectionAuthState(ctx, platformrepo.GetPlatformMCPSubjectConnectionAuthStateParams{OrganizationID: organizationID, SubjectUrn: userSubjectURN(userID)})
		switch {
		case err == nil:
			facts.ConnectionAuthState, facts.ReauthorizationReason = connectionAuthState(authState, now)
		case !errors.Is(err, pgx.ErrNoRows):
			return onboardingFacts{}, fmt.Errorf("get platform mcp connection auth state: %w", err)
		}
	}
	if !admin {
		return facts, nil
	}

	facts.OrganizationShared, err = q.HasPlatformMCPOnboardingSharedServer(ctx, organizationID)
	if err != nil {
		return onboardingFacts{}, fmt.Errorf("check platform mcp shared server: %w", err)
	}

	server, err := s.newestReadableOnboardingServer(ctx, q, organizationID)
	if err != nil || server == nil {
		return facts, err
	}
	facts.Server = server
	serverID := uuid.NullUUID{UUID: server.ID, Valid: true}

	readiness, err := q.GetPlatformMCPOnboardingReadiness(ctx, platformrepo.GetPlatformMCPOnboardingReadinessParams{OrganizationID: organizationID, McpServerID: server.ID, UserID: pgtype.Text{String: userID, Valid: true}, SubjectUrn: userSubjectURN(userID)})
	switch {
	case err == nil:
		value := readinessFromRow(readiness, now)
		facts.Readiness = &value
	case !errors.Is(err, pgx.ErrNoRows):
		return onboardingFacts{}, fmt.Errorf("get platform mcp onboarding readiness: %w", err)
	}

	plugin, err := q.GetPlatformMCPOnboardingPlugin(ctx, platformrepo.GetPlatformMCPOnboardingPluginParams{OrganizationID: organizationID, ProjectID: server.ProjectID, McpServerID: serverID})
	switch {
	case err == nil:
		facts.Plugin = &plugin
		if s.publication != nil {
			awaiting, known := s.publication.AwaitingManualSync(ctx, Principal{UserID: userID, OrganizationID: organizationID, ConnectionID: "", Generation: "", ClientID: "", Surface: ""}, server.ProjectID, plugin.Slug)
			facts.AwaitingManualSync = known && awaiting
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return onboardingFacts{}, fmt.Errorf("get platform mcp onboarding plugin: %w", err)
	}
	return facts, nil
}

// newestReadableOnboardingServer pages through the organization's servers,
// newest first, and returns the first one the caller may read under live RBAC.
// Read access is checked on each server, not on its project.
func (s *ManagementService) newestReadableOnboardingServer(ctx context.Context, q *platformrepo.Queries, organizationID string) (*platformrepo.ListPlatformMCPOnboardingServerCandidatesRow, error) {
	if s.authz == nil {
		return nil, nil
	}
	params := platformrepo.ListPlatformMCPOnboardingServerCandidatesParams{OrganizationID: organizationID, BeforeCreatedAt: pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}, BeforeID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, LimitValue: onboardingServerPageSize}
	for {
		page, err := q.ListPlatformMCPOnboardingServerCandidates(ctx, params)
		if err != nil {
			return nil, fmt.Errorf("list platform mcp onboarding servers: %w", err)
		}
		if len(page) == 0 {
			return nil, nil
		}
		checks := make([]authz.Check, 0, len(page))
		for _, server := range page {
			checks = append(checks, authz.MCPServer(authz.MCPServerIDOf(server.ID), authz.ProjectIDOf(server.ProjectID)).Read())
		}
		decisions, err := s.authz.Decide(ctx, checks...)
		if err != nil {
			return nil, fmt.Errorf("filter platform mcp onboarding servers: %w", err)
		}
		for i := range page {
			if decisions.Each[i].Allowed {
				return &page[i], nil
			}
		}
		if len(page) < onboardingServerPageSize {
			return nil, nil
		}
		last := page[len(page)-1]
		params.BeforeCreatedAt = last.CreatedAt
		params.BeforeID = uuid.NullUUID{UUID: last.ID, Valid: true}
	}
}

// onboardingServerSetUp reports whether the server needs no more setup. Adding
// a server to a plugin needs no readiness check, so only a failed latest check
// by the caller sends the server back to setup, however old that check is.
func onboardingServerSetUp(facts onboardingFacts) bool {
	if facts.Server == nil {
		return false
	}
	return facts.Readiness == nil || facts.Readiness.State == ReadinessReady
}

// onboardingProgress renders the facts as the dashboard's checklist. A
// member's checklist is only their own connection. An administrator's goes on
// to add a server, finish its setup and share it through a plugin; once it is
// shared, only a failed latest check reopens the checklist.
func onboardingProgress(enabled bool, mcpURL string, facts onboardingFacts, admin bool) *platformmcpgen.PlatformMCPOnboarding {
	result := &platformmcpgen.PlatformMCPOnboarding{
		Enabled:                   enabled,
		McpURL:                    mcpURL,
		Stage:                     onboardingProgressConnect,
		ConnectionAuthState:       facts.ConnectionAuthState,
		ReauthorizationReason:     facts.ReauthorizationReason,
		Server:                    nil,
		ServerSetUp:               onboardingServerSetUp(facts),
		ReadinessState:            "",
		ReadinessFreshness:        "",
		Plugin:                    nil,
		OrganizationSetupComplete: facts.OrganizationShared,
	}
	if facts.Server != nil {
		result.Server = &platformmcpgen.PlatformMCPOnboardingServer{ID: facts.Server.ID.String(), ProjectSlug: facts.Server.ProjectSlug, ProjectName: facts.Server.ProjectName, Slug: facts.Server.Slug, Name: facts.Server.Name}
	}
	if facts.Readiness != nil {
		result.ReadinessState = string(facts.Readiness.State)
		result.ReadinessFreshness = readinessFreshness(*facts.Readiness, true)
	}
	if facts.Plugin != nil {
		result.Plugin = &platformmcpgen.PlatformMCPOnboardingPlugin{Slug: facts.Plugin.Slug, Name: facts.Plugin.Name, AwaitingManualSync: facts.AwaitingManualSync}
	}
	switch {
	case facts.ConnectionAuthState != ConnectionAuthStateActive:
		result.Stage = onboardingProgressConnect
	case !admin:
		result.Stage = onboardingProgressComplete
	case facts.Server == nil:
		result.Stage = onboardingProgressAddServer
	case !result.ServerSetUp:
		result.Stage = onboardingProgressCheckServer
	case facts.Plugin == nil:
		result.Stage = onboardingProgressShare
	default:
		result.Stage = onboardingProgressComplete
	}
	return result
}

// connectionAuthState says why a lapsed connection needs the user to sign in
// again, from its latest session row.
func connectionAuthState(row platformrepo.GetPlatformMCPSubjectConnectionAuthStateRow, now time.Time) (string, string) {
	switch row.ReauthorizationReason.String {
	case "refresh_idle_expired":
		return ConnectionAuthStateReauthorizationRequired, "idle_expired"
	case "authorization_expired":
		return ConnectionAuthStateReauthorizationRequired, "authorization_expired"
	case "refresh_reuse":
		return ConnectionAuthStateReauthorizationRequired, "refresh_invalidated"
	case "authorization_lost":
		return ConnectionAuthStateReauthorizationRequired, "authorization_changed"
	case "connection_revoked", "client_revoked":
		return ConnectionAuthStateReauthorizationRequired, "revoked"
	case "security_reset":
		return ConnectionAuthStateReauthorizationRequired, "security_reset"
	}
	if row.RevokedAt.Valid || row.ClientRevokedAt.Valid || row.LatestSessionRevokedAt.Valid {
		return ConnectionAuthStateReauthorizationRequired, "revoked"
	}
	if !row.EffectiveAuthorizationExpiresAt.Valid || !now.Before(row.EffectiveAuthorizationExpiresAt.Time) {
		return ConnectionAuthStateReauthorizationRequired, "authorization_expired"
	}
	if row.LatestRefreshExpiresAt.Valid && !now.Before(row.LatestRefreshExpiresAt.Time) {
		return ConnectionAuthStateReauthorizationRequired, "idle_expired"
	}
	return ConnectionAuthStateNotConnected, ""
}
