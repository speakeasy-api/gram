package access

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	envrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// requireAuditSnapshotsName asserts every snapshot of one audit row names the
// target by its selector id and never by its display name.
func requireAuditSnapshotsName(t *testing.T, record audittest.LogRecord, wantID, hiddenName string) {
	t.Helper()
	for _, snapshot := range [][]byte{record.BeforeSnapshot, record.AfterSnapshot} {
		if len(snapshot) == 0 || string(snapshot) == "null" {
			continue
		}
		require.NotContains(t, string(snapshot), hiddenName)
		view, err := audittest.DecodeAuditData(snapshot)
		require.NoError(t, err)
		require.Equal(t, wantID, view["ResourceName"])
	}
}

func TestAccessRequest_AuditSnapshotsNameTheSelectorNotTheResource(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Audit Hidden Project",
		Slug:           "audit-hidden-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	env, err := envrepo.New(ti.conn).CreateEnvironment(ctx, envrepo.CreateEnvironmentParams{
		OrganizationID: orgID,
		ProjectID:      project.ID,
		Name:           "Audit Hidden Env",
		Slug:           "audit-hidden-env-" + uuid.NewString()[:8],
		Description:    conv.PtrToPGText(nil),
	})
	require.NoError(t, err)
	// The requester may read the project, so their own views carry its name.
	seedInternalGrant(t, ctx, ti.conn, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID), string(authz.ScopeProjectRead), project.ID.String())

	file := func() *gen.AccessRequest {
		t.Helper()
		result, err := ti.service.RequestAccess(ctx, &gen.RequestAccessPayload{
			Scope: string(authz.ScopeEnvironmentWrite), ResourceID: new(env.ID.String()), ResourceName: nil,
			Message: nil, SessionToken: nil, ApikeyToken: nil,
		})
		require.NoError(t, err)
		require.Equal(t, "Audit Hidden Env", *result.Request.ResourceName, "the requester's own view names the environment")
		return result.Request
	}

	denied := file()
	created, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionAccessRequestCreate, denied.ID)
	require.NoError(t, err)
	requireAuditSnapshotsName(t, created, env.ID.String(), "Audit Hidden Env")

	_, err = decideAs(ctx, ti, orgID, denied.ID, accessRequestAdminID, false)
	require.NoError(t, err)
	deniedRecord, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionAccessRequestDeny, denied.ID)
	require.NoError(t, err)
	requireAuditSnapshotsName(t, deniedRecord, env.ID.String(), "Audit Hidden Env")

	withdrawn := file()
	_, err = ti.service.WithdrawAccessRequest(ctx, &gen.WithdrawAccessRequestPayload{ID: withdrawn.ID, SessionToken: nil})
	require.NoError(t, err)
	withdrawnRecord, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionAccessRequestWithdraw, withdrawn.ID)
	require.NoError(t, err)
	requireAuditSnapshotsName(t, withdrawnRecord, env.ID.String(), "Audit Hidden Env")

	wildcard := requestChatRead(t, ctx, ti)
	wildcardRecord, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionAccessRequestCreate, wildcard.Request.ID)
	require.NoError(t, err)
	requireAuditSnapshotsName(t, wildcardRecord, AccessRequestWildcardLabel, "Audit Hidden Env")
}

func TestAccessRequest_DeviceMCPConnectFilingUsesTheServersOwnName(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Device Connect Project",
		Slug:           "device-connect-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	fixtures := testrepo.New(ti.conn)
	toolsetID := uuid.New()
	_, err = fixtures.CreateToolsetFixture(ctx, testrepo.CreateToolsetFixtureParams{
		ID:             toolsetID,
		OrganizationID: orgID,
		ProjectID:      project.ID,
		Name:           "Backing Toolset Name",
		Slug:           "backing-" + toolsetID.String()[:8],
	})
	require.NoError(t, err)
	// The server has no name or slug of its own.
	serverID := uuid.New()
	_, err = fixtures.CreateRemoteMCPServerFixture(ctx, testrepo.CreateRemoteMCPServerFixtureParams{
		ID:         serverID,
		ProjectID:  project.ID,
		ToolsetID:  uuid.NullUUID{UUID: toolsetID, Valid: true},
		Visibility: "private",
	})
	require.NoError(t, err)

	filed, created, err := ti.service.RequestAccessFromDevice(ctx, authCtx, &gen.RequestAccessPayload{
		Scope: string(authz.ScopeMCPConnect), ResourceID: new(serverID.String()), ResourceName: nil,
		Message: nil, SessionToken: nil, ApikeyToken: nil,
	})
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, serverID.String(), *filed.Request.ResourceName, "the label is the server's own name, slug or id")

	stored, err := repo.New(ti.conn).GetAccessRequest(ctx, repo.GetAccessRequestParams{OrganizationID: orgID, ID: uuid.MustParse(filed.Request.ID)})
	require.NoError(t, err)
	require.NotEqual(t, "Backing Toolset Name", stored.AccessRequest.ResourceName.String)
}

func TestAccessRequest_DesktopQueueHonoursMCPReadBlocks(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Desktop Queue Project",
		Slug:           "desktop-queue-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	seedToolset := func(name string) uuid.UUID {
		t.Helper()
		id := uuid.New()
		_, err := testrepo.New(ti.conn).CreateToolsetFixture(ctx, testrepo.CreateToolsetFixtureParams{
			ID:             id,
			OrganizationID: orgID,
			ProjectID:      project.ID,
			Name:           name,
			Slug:           "queue-" + id.String()[:8],
		})
		require.NoError(t, err)
		return id
	}
	blocked := seedToolset("Blocked Queue Server")
	visible := seedToolset("Visible Queue Server")

	admin := urn.NewPrincipal(urn.PrincipalTypeUser, accessRequestAdminID)
	seedInternalGrant(t, ctx, ti.conn, orgID, admin, string(authz.ScopeMCPRead), authz.WildcardResource)
	seedInternalGrant(t, ctx, ti.conn, orgID, admin, string(authz.ScopeMCPBlockedRead), blocked.String())

	file := func(serverID uuid.UUID) string {
		t.Helper()
		selector, err := json.Marshal(authz.NewSelector(authz.ScopeMCPConnect, serverID.String()))
		require.NoError(t, err)
		row, err := repo.New(ti.conn).InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
			OrganizationID:  orgID,
			RequesterUserID: accessRequestNonAdminID,
			Scope:           string(authz.ScopeMCPConnect),
			Selector:        selector,
			ResourceName:    pgtype.Text{String: "", Valid: false},
			Message:         pgtype.Text{String: "", Valid: false},
			ChallengeIds:    []string{},
			ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		})
		require.NoError(t, err)
		return row.ID.String()
	}
	blockedRequest := file(blocked)
	visibleRequest := file(visible)

	pending, err := ti.service.ListPendingForAdmin(ctx, orgID, accessRequestAdminID)
	require.NoError(t, err)
	labels := make(map[string]string, len(pending))
	for _, item := range pending {
		labels[item.Request.ID] = *item.Request.ResourceName
	}
	require.Equal(t, blocked.String(), labels[blockedRequest], "a read block hides the server's name")
	require.Equal(t, "Visible Queue Server", labels[visibleRequest])
}

func TestAccessRequest_CompletedMCPConnectUsesTheEndpointsOwnName(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Completed Connect Project",
		Slug:           "completed-connect-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	fixtures := testrepo.New(ti.conn)
	toolsetID := uuid.New()
	_, err = fixtures.CreateToolsetFixture(ctx, testrepo.CreateToolsetFixtureParams{
		ID:             toolsetID,
		OrganizationID: orgID,
		ProjectID:      project.ID,
		Name:           "Stored Backing Name",
		Slug:           "stored-backing-" + toolsetID.String()[:8],
	})
	require.NoError(t, err)
	serverID := uuid.New()
	_, err = fixtures.CreateRemoteMCPServerFixture(ctx, testrepo.CreateRemoteMCPServerFixtureParams{
		ID:         serverID,
		ProjectID:  project.ID,
		ToolsetID:  uuid.NullUUID{UUID: toolsetID, Valid: true},
		Visibility: "private",
	})
	require.NoError(t, err)

	// A request completed with the backing toolset's name as its label.
	selector, err := json.Marshal(authz.NewSelector(authz.ScopeMCPConnect, serverID.String()))
	require.NoError(t, err)
	row, err := repo.New(ti.conn).InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
		OrganizationID:  orgID,
		RequesterUserID: accessRequestNonAdminID,
		Scope:           string(authz.ScopeMCPConnect),
		Selector:        selector,
		ResourceName:    pgtype.Text{String: "Stored Backing Name", Valid: true},
		Message:         pgtype.Text{String: "", Valid: false},
		ChallengeIds:    []string{},
		ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)
	_, err = repo.New(ti.conn).DecideAccessRequest(ctx, repo.DecideAccessRequestParams{
		Status:           AccessRequestStatusDenied,
		ResourceName:     pgtype.Text{String: "Stored Backing Name", Valid: true},
		DecidedByUserID:  pgtype.Text{String: accessRequestAdminID, Valid: true},
		DecidedVia:       pgtype.Text{String: string(AccessRequestDecidedViaDashboard), Valid: true},
		TemporaryGrantID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ChallengeIds:     []string{},
		OrganizationID:   orgID,
		ID:               row.ID,
	})
	require.NoError(t, err)

	list, err := ti.service.ListAccessRequests(ctx, &gen.ListAccessRequestsPayload{SessionToken: nil, Status: new(AccessRequestStatusDenied), Mine: false})
	require.NoError(t, err)
	var label string
	for _, request := range list.Requests {
		if request.ID == row.ID.String() {
			label = *request.ResourceName
		}
	}
	require.Equal(t, serverID.String(), label, "an endpoint with no name or slug is named by its id")

	adminLabel, err := AccessRequestResourceLabel(ctx, ti.conn, orgID, authz.ScopeMCPConnect, authz.NewSelector(authz.ScopeMCPConnect, serverID.String()), AccessRequestStatusDenied, pgtype.Text{String: "Stored Backing Name", Valid: true}, accessRequestAdminID)
	require.NoError(t, err)
	require.NotEqual(t, "Stored Backing Name", adminLabel)
}

func TestAccessRequest_CompletedMCPConnectWithABlankLabelUsesTheEndpointsName(t *testing.T) {
	t.Parallel()
	ctx, ti, orgID := newAccessRequestService(t)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Blank Label Project",
		Slug:           "blank-label-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	fixtures := testrepo.New(ti.conn)
	toolsetID := uuid.New()
	_, err = fixtures.CreateToolsetFixture(ctx, testrepo.CreateToolsetFixtureParams{
		ID:             toolsetID,
		OrganizationID: orgID,
		ProjectID:      project.ID,
		Name:           "Blank Label Backing",
		Slug:           "blank-label-" + toolsetID.String()[:8],
	})
	require.NoError(t, err)
	serverID := uuid.New()
	_, err = fixtures.CreateRemoteMCPServerFixture(ctx, testrepo.CreateRemoteMCPServerFixtureParams{
		ID:         serverID,
		ProjectID:  project.ID,
		ToolsetID:  uuid.NullUUID{UUID: toolsetID, Valid: true},
		Visibility: "private",
	})
	require.NoError(t, err)
	require.NoError(t, fixtures.SetMCPServerNameFixture(ctx, testrepo.SetMCPServerNameFixtureParams{Name: pgtype.Text{String: "Requested Endpoint", Valid: true}, ID: serverID, ProjectID: project.ID}))
	seedInternalGrant(t, ctx, ti.conn, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, accessRequestAdminID), string(authz.ScopeMCPRead), authz.WildcardResource)

	selector, err := json.Marshal(authz.NewSelector(authz.ScopeMCPConnect, serverID.String()))
	require.NoError(t, err)
	for _, stored := range []pgtype.Text{{String: "", Valid: false}, {String: "   ", Valid: true}} {
		row, err := repo.New(ti.conn).InsertAccessRequest(ctx, repo.InsertAccessRequestParams{
			OrganizationID:  orgID,
			RequesterUserID: accessRequestNonAdminID,
			Scope:           string(authz.ScopeMCPConnect),
			Selector:        selector,
			ResourceName:    stored,
			Message:         pgtype.Text{String: "", Valid: false},
			ChallengeIds:    []string{},
			ExpiresAt:       pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		})
		require.NoError(t, err)
		_, err = repo.New(ti.conn).DecideAccessRequest(ctx, repo.DecideAccessRequestParams{
			Status:           AccessRequestStatusDenied,
			ResourceName:     stored,
			DecidedByUserID:  pgtype.Text{String: accessRequestAdminID, Valid: true},
			DecidedVia:       pgtype.Text{String: string(AccessRequestDecidedViaDashboard), Valid: true},
			TemporaryGrantID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			ChallengeIds:     []string{},
			OrganizationID:   orgID,
			ID:               row.ID,
		})
		require.NoError(t, err)

		list, err := ti.service.ListAccessRequests(ctx, &gen.ListAccessRequestsPayload{SessionToken: nil, Status: new(AccessRequestStatusDenied), Mine: false})
		require.NoError(t, err)
		var label string
		for _, request := range list.Requests {
			if request.ID == row.ID.String() {
				label = *request.ResourceName
			}
		}
		require.Equal(t, "Requested Endpoint", label)

		reader, err := AccessRequestResourceLabel(ctx, ti.conn, orgID, authz.ScopeMCPConnect, authz.NewSelector(authz.ScopeMCPConnect, serverID.String()), AccessRequestStatusDenied, stored, accessRequestAdminID)
		require.NoError(t, err)
		require.Equal(t, "Requested Endpoint", reader)
		nonReader, err := AccessRequestResourceLabel(ctx, ti.conn, orgID, authz.ScopeMCPConnect, authz.NewSelector(authz.ScopeMCPConnect, serverID.String()), AccessRequestStatusDenied, stored, accessRequestNonAdminID)
		require.NoError(t, err)
		require.Equal(t, serverID.String(), nonReader)
	}
}
