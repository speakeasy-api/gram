package slackdirectoryconnections_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/slack_directory_connections"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections/slackscopes"
)

func TestAuthorizeInDualWriteStoresBothCopies(t *testing.T) {
	t.Parallel()
	ctx, f := newService(t)
	useOrganizationEncryption(t, ctx, f)

	c := authorize(t, ctx, f, begin(t, ctx, f, nil), "TEXAMPLE01")
	row := connection(t, ctx, f, syncRequest(f, c))
	require.True(t, row.CredentialsEncrypted.Valid)
	require.True(t, row.CredentialsOrgEncrypted.Valid)
	require.NotContains(t, row.CredentialsOrgEncrypted.String, "synthetic-access-token")
	require.Equal(t, "connected", c.Status)
}

func TestCallbackWithAnUnavailableOrganizationKeyKeepsTheCode(t *testing.T) {
	t.Parallel()
	ctx, f := newService(t)
	keys := useOrganizationEncryption(t, ctx, f)
	state := begin(t, ctx, f, nil)
	require.NoError(t, keys.Provisioner.Suspend(ctx, f.auth.ActiveOrganizationID, "customer disabled the key", orgencryption.SystemActor()))

	// The mock provider has no Exchange expectation, so exchanging the code
	// would fail the test.
	result, err := f.service.Callback(ctx, &slackdirectoryconnections.CallbackPayload{SessionToken: nil, State: state, Code: conv.PtrEmpty("synthetic-code"), Error: nil})
	require.NoError(t, err)
	require.Contains(t, result.Location, "slack_result="+slackdirectoryconnections.CallbackResultEncryptionKeyUnavailable)
}

func TestUnavailableOrganizationKeyLeavesTheWorkspaceConnected(t *testing.T) {
	t.Parallel()
	ctx, f := newService(t)
	keys := useOrganizationEncryption(t, ctx, f)
	c := authorize(t, ctx, f, begin(t, ctx, f, nil), "TEXAMPLE01")
	require.NoError(t, keys.Provisioner.Suspend(ctx, f.auth.ActiveOrganizationID, "customer disabled the key", orgencryption.SystemActor()))

	list, err := f.service.List(ctx, &gen.ListPayload{SessionToken: nil})
	require.NoError(t, err)
	require.Len(t, list.Connections, 1)
	require.Equal(t, "connected", list.Connections[0].Status, "a key outage is not a reason to reconnect")
	require.Equal(t, slackdirectoryconnections.ErrorCodeEncryptionKeyUnavailable, *list.Connections[0].LastErrorCode)

	err = slackdirectoryconnections.NewDirectorySync(f.db, f.creds, unusedDirectory(t), audit.NewLogger(), nil).Run(ctx, syncRequest(f, c), nil)
	syncErr, ok := errors.AsType[*slackdirectoryconnections.SyncError](err)
	require.True(t, ok, "want a sync error, got %v", err)
	require.Equal(t, slackdirectoryconnections.ErrorCodeEncryptionKeyUnavailable, syncErr.Code)
	require.True(t, syncErr.Retryable)
	require.False(t, syncErr.Reconnect)
	require.Equal(t, "connected", connection(t, ctx, f, syncRequest(f, c)).Health)
}

func TestSyncDoesNotRefreshWhenTheOrganizationKeyCannotStoreTheNewToken(t *testing.T) {
	t.Parallel()
	ctx, f := newService(t)
	keys := useOrganizationEncryption(t, ctx, f)
	c := authorize(t, ctx, f, begin(t, ctx, f, nil), "TEXAMPLE01")
	storeTokens(t, ctx, f, c, time.Now().Add(5*time.Minute))
	require.NoError(t, keys.Provisioner.Suspend(ctx, f.auth.ActiveOrganizationID, "customer disabled the key", orgencryption.SystemActor()))
	refresher := refresherFunc(func(context.Context, string) (*slackdirectoryconnections.TokenBundle, error) {
		t.Error("refreshing would rotate a token the key cannot store")
		return nil, errors.New("unexpected refresh")
	})

	err := slackdirectoryconnections.NewDirectorySync(f.db, f.creds, unusedDirectory(t), audit.NewLogger(), refresher).Run(ctx, syncRequest(f, c), nil)
	syncErr, ok := errors.AsType[*slackdirectoryconnections.SyncError](err)
	require.True(t, ok, "want a sync error, got %v", err)
	require.Equal(t, slackdirectoryconnections.ErrorCodeEncryptionKeyUnavailable, syncErr.Code)
}

func TestRoutingAsksSlackToRetryWhenTheOrganizationKeyIsUnavailable(t *testing.T) {
	t.Parallel()
	ctx, f := newService(t)
	keys := useOrganizationEncryption(t, ctx, f)
	team := "TROUTE" + strings.ToUpper(uuid.NewString()[:8])
	f.provider.On("Exchange", mock.Anything, "synthetic-code").Return(&slackdirectoryconnections.Authorization{WorkspaceID: team, WorkspaceName: "Example workspace", Scopes: []string{"users:read", "users:read.email", slackscopes.ChatWrite}, Tokens: slackdirectoryconnections.TokenBundle{Version: 1, AccessToken: "synthetic-access-token", RefreshToken: "", ExpiresAt: nil, TokenType: "bot"}}, nil).Once()
	result, err := f.service.Callback(ctx, &slackdirectoryconnections.CallbackPayload{SessionToken: nil, State: begin(t, ctx, f, nil), Code: conv.PtrEmpty("synthetic-code"), Error: nil})
	require.NoError(t, err)
	require.Contains(t, result.Location, "slack_result=connected")
	list, err := f.service.List(ctx, &gen.ListPayload{SessionToken: nil})
	require.NoError(t, err)
	require.Len(t, list.Connections, 1)
	projectID := createProject(t, f, f.auth.ActiveOrganizationID)
	_, err = f.service.SetDefaultProject(ctx, &gen.SetDefaultProjectPayload{SessionToken: nil, ID: list.Connections[0].ID, ProjectID: &projectID})
	require.NoError(t, err)

	router := slackdirectoryconnections.NewDirectorySync(f.db, f.creds, unusedDirectory(t), audit.NewLogger(), nil)
	workspaces, err := router.RoutingWorkspacesForTeam(ctx, team)
	require.NoError(t, err)
	require.Len(t, workspaces, 1)

	require.NoError(t, keys.Provisioner.Suspend(ctx, f.auth.ActiveOrganizationID, "customer disabled the key", orgencryption.SystemActor()))
	_, err = router.RoutingWorkspacesForTeam(ctx, team)
	require.Error(t, err)
	require.NotErrorIs(t, err, slackdirectoryconnections.ErrNoRoutingWorkspace, "an event the workspace could route after a retry must not be acknowledged as unroutable")
	syncErr, ok := errors.AsType[*slackdirectoryconnections.SyncError](err)
	require.True(t, ok, "want a sync error, got %v", err)
	require.Equal(t, slackdirectoryconnections.ErrorCodeEncryptionKeyUnavailable, syncErr.Code)

	// A project's assistant treats a workspace that cannot post right now as absent.
	_, err = router.ProjectBotToken(ctx, f.auth.ActiveOrganizationID, uuid.MustParse(projectID))
	require.ErrorIs(t, err, slackdirectoryconnections.ErrNoRoutingWorkspace)
}
