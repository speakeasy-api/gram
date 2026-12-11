package platformmcp

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
	"github.com/speakeasy-api/gram/server/internal/usersessions/serverissuer"
)

const organizationDefaultIssuerTestKey = "organization-default-issuer-test-key"

// addOrganizationIssuer gives the organization a second organization MCP
// sign-in next to the one every test organization has.
func addOrganizationIssuer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string) {
	t.Helper()

	_, err := usersessionsrepo.New(conn).CreateOrganizationUserSessionIssuer(ctx, usersessionsrepo.CreateOrganizationUserSessionIssuerParams{
		OrganizationID:               conv.ToPGText(organizationID),
		Slug:                         "org-extra-" + uuid.NewString()[:8],
		AuthnChallengeMode:           "interactive",
		SessionDuration:              pgtype.Interval{Microseconds: (14 * 24 * time.Hour).Microseconds(), Valid: true},
		TrustedRemoteSessionIssuerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
	})
	require.NoError(t, err)
}

func registerRemoteForDefaultIssuer(t *testing.T, ctx context.Context, conn *pgxpool.Pool, principal Principal, project ResolvedProject, name string) platformrepo.PlatformMcpCatalogRegistration {
	t.Helper()

	store, err := NewRegistrationStore(conn)
	require.NoError(t, err)
	request := registrationRequest(project, name, name+"-key")
	receipt, err := store.BeginReceipt(ctx, principal, project, request, time.Now().UTC())
	require.NoError(t, err)
	receipt, err = store.ConvergeRegistration(ctx, principal, project, request, receipt)
	require.NoError(t, err)
	receipt, err = store.CompleteRegistrationWithRemoteURL(ctx, principal, project, request, receipt, "https://reviewed.example.test/"+name)
	require.NoError(t, err)
	require.True(t, receipt.RegistrationID.Valid)

	registration, err := lifecycleRegistration(ctx, platformrepo.New(conn), principal, project.ID, receipt.RegistrationID.UUID)
	require.NoError(t, err)
	return registration
}

func TestRegistrationUsesSoleOrganizationIssuerWithoutOwningIt(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_default_issuer")
	require.NoError(t, err)
	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	organizationIssuer := testenv.OrganizationIssuerID(t, ctx, conn, principal.OrganizationID)

	registration := registerRemoteForDefaultIssuer(t, ctx, conn, principal, project, "default-issuer")

	require.Equal(t, uuid.NullUUID{UUID: organizationIssuer, Valid: true}, registration.UserSessionIssuerID)
	require.False(t, registration.UserSessionIssuerOwned, "the organization issuer serves other MCPs")
	server, err := mcpserversrepo.New(conn).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: registration.McpServerID.UUID, ProjectID: project.ID})
	require.NoError(t, err)
	require.Equal(t, registration.UserSessionIssuerID, server.UserSessionIssuerID)
}

func TestRegistrationRefusedWhenOrganizationLacksOneIssuer(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, ctx context.Context, conn *pgxpool.Pool, organizationID string)
		want  error
	}{
		{name: "none", setup: testenv.RemoveOrganizationIssuer, want: serverissuer.ErrNoOrganizationIssuer},
		{name: "several", setup: addOrganizationIssuer, want: serverissuer.ErrSeveralOrganizationIssuers},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_default_issuer")
			require.NoError(t, err)
			principal, project := seedRegistrationLifecycle(t, ctx, conn)
			tc.setup(t, ctx, conn, principal.OrganizationID)

			countIssuers := func() int {
				issuers, err := usersessionsrepo.New(conn).ListUserSessionIssuersByProjectID(ctx, usersessionsrepo.ListUserSessionIssuersByProjectIDParams{
					ProjectID:      project.ID,
					OrganizationID: principal.OrganizationID,
					Cursor:         uuid.NullUUID{},
					LimitValue:     100,
				})
				require.NoError(t, err)
				return len(issuers)
			}
			before := countIssuers()

			store, err := NewRegistrationStore(conn)
			require.NoError(t, err)
			request := registrationRequest(project, "refused-"+tc.name, "refused-"+tc.name+"-key")
			receipt, err := store.BeginReceipt(ctx, principal, project, request, time.Now().UTC())
			require.NoError(t, err)
			receipt, err = store.ConvergeRegistration(ctx, principal, project, request, receipt)
			require.NoError(t, err)
			_, err = store.CompleteRegistrationWithRemoteURL(ctx, principal, project, request, receipt, "https://reviewed.example.test/refused-"+tc.name)
			require.ErrorIs(t, err, tc.want)

			result, ok := operationBudgetToolResult(err)
			require.True(t, ok)
			require.True(t, result.IsError)
			text, ok := result.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			require.Contains(t, text.Text, `"code":"organization_sign_in_required"`)

			require.Equal(t, before, countIssuers(), "a refused registration mints no MCP sign-in")
		})
	}
}

func TestOrganizationIssuerRegistrationClientAdmissionReportsSharing(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_default_issuer")
	require.NoError(t, err)
	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	first := registerRemoteForDefaultIssuer(t, ctx, conn, principal, project, "shared-admission-a")
	second := registerRemoteForDefaultIssuer(t, ctx, conn, principal, project, "shared-admission-b")
	require.Equal(t, first.UserSessionIssuerID, second.UserSessionIssuerID)
	service := NewClientAdmissionService(conn, audit.NewLogger())

	current, err := service.Get(ctx, principal, project, first.ID, nil, allowIssuer)
	require.NoError(t, err)
	require.NotNil(t, current.Sharing)
	require.Equal(t, 1, current.Sharing.OtherMCPServers, "the second MCP signs in through the same organization issuer")

	updated, err := service.Set(ctx, principal, project, first.ID, ClientAdmissionChange{Mode: "presets"}, allowIssuer)
	require.NoError(t, err)
	require.Equal(t, "presets", updated.Mode)
	issuer, err := usersessionsrepo.New(conn).GetUserSessionIssuerByID(ctx, usersessionsrepo.GetUserSessionIssuerByIDParams{ID: first.UserSessionIssuerID.UUID, ProjectID: project.ID, OrganizationID: principal.OrganizationID})
	require.NoError(t, err)
	require.Equal(t, "presets", issuer.ClientIDMetadataAdmissionMode.String, "the change applies to the shared organization issuer")
}

func TestOrganizationIssuerRegistrationMetadataUpdateRenamesServer(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_default_issuer")
	require.NoError(t, err)
	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	registration := registerRemoteForDefaultIssuer(t, ctx, conn, principal, project, "shared-rename")

	metadata, err := NewLifecycleMetadataService(conn, func(ctx context.Context, tx pgx.Tx, existing mcpserversrepo.McpServer, input LifecycleMetadataUpdate) (mcpserversrepo.McpServer, error) {
		existing.Name = conv.ToPGText(input.Name)
		return existing, nil
	}, organizationDefaultIssuerTestKey)
	require.NoError(t, err)
	server, err := mcpserversrepo.New(conn).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: registration.McpServerID.UUID, ProjectID: project.ID})
	require.NoError(t, err)

	result, err := metadata.Update(ctx, principal, UpdateMCPMetadataInput{
		ProjectSlug:     project.Slug,
		RegistrationID:  registration.ID.String(),
		MCPID:           server.ID.String(),
		Name:            "Renamed shared sign-in MCP",
		ExpectedVersion: metadata.version(server),
		IdempotencyKey:  "rename-" + uuid.NewString(),
	})
	require.NoError(t, err)
	require.Equal(t, "Renamed shared sign-in MCP", result.Name)
}
