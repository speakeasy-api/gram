package mcpendpoints_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_endpoints"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpendpoints"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
)

type seededSlugTenant struct {
	authCtx    *contextvalues.AuthContext
	orgID      string
	orgSlug    string
	projectID  uuid.UUID
	serverID   uuid.UUID
	hostedID   uuid.UUID
	hostedSlug string
}

func seedSlugTenant(t *testing.T, baseCtx context.Context, conn *pgxpool.Pool, orgSlug string) (context.Context, seededSlugTenant) {
	t.Helper()

	baseAuth, ok := contextvalues.GetAuthContext(baseCtx)
	require.True(t, ok)

	orgID := "org_" + orgSlug + "_" + uuid.NewString()[:8]
	_, err := orgrepo.New(conn).UpsertOrganizationMetadata(baseCtx, orgrepo.UpsertOrganizationMetadataParams{
		ID:             orgID,
		Name:           orgSlug,
		Slug:           orgSlug,
		WorkosID:       pgtype.Text{String: orgID, Valid: true},
		Whitelisted:    pgtype.Bool{Bool: true, Valid: true},
		CreationSource: pgtype.Text{String: "", Valid: false},
		DefaultHost:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	projectSlug := "proj-" + orgSlug + "-" + uuid.NewString()[:8]
	project, err := projectsrepo.New(conn).CreateProject(baseCtx, projectsrepo.CreateProjectParams{
		Name:           projectSlug,
		Slug:           projectSlug,
		OrganizationID: orgID,
	})
	require.NoError(t, err)

	authCtx := &contextvalues.AuthContext{
		ActiveOrganizationID: orgID,
		OrganizationSlug:     orgSlug,
		ProjectID:            &project.ID,
		ProjectSlug:          &project.Slug,
		UserID:               baseAuth.UserID,
		Email:                baseAuth.Email,
		AccountType:          "enterprise",
	}

	serverID := seedMcpServer(t, baseCtx, conn, project.ID)
	hostedSlug := orgSlug + "-hosted"
	toolset := seedToolset(t, baseCtx, conn, orgID, project.ID, hostedSlug)
	hostedID := seedCanonicalToolsetWrapper(t, baseCtx, conn, project.ID, toolset.ID)

	ctx := contextvalues.SetAuthContext(baseCtx, authCtx)
	ctx = withExactAuthzGrants(
		t,
		ctx,
		conn,
		authz.NewGrantWithSelector(authz.ScopeMCPRead, authz.ProjectServersSelector(project.ID.String())),
		authz.NewGrantWithSelector(authz.ScopeMCPWrite, authz.ProjectServersSelector(project.ID.String())),
		authz.NewGrant(authz.ScopeMCPWrite, hostedID.String()),
	)

	return ctx, seededSlugTenant{
		authCtx:    authCtx,
		orgID:      orgID,
		orgSlug:    orgSlug,
		projectID:  project.ID,
		serverID:   serverID,
		hostedID:   hostedID,
		hostedSlug: hostedSlug,
	}
}

func TestValidateSlugOwnership(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	_, acme := seedSlugTenant(t, ctx, ti.conn, "acme")
	_, acmeCorp := seedSlugTenant(t, ctx, ti.conn, "acme-corp")
	_, acmeCorpSub := seedSlugTenant(t, ctx, ti.conn, "acme-corp-sub")
	_, acmeDisabled := seedSlugTenant(t, ctx, ti.conn, "acme-disabled")

	rows, err := orgrepo.New(ti.conn).DisableOrganizationByWorkosID(ctx, orgrepo.DisableOrganizationByWorkosIDParams{
		WorkosID:          pgtype.Text{String: acmeDisabled.orgID, Valid: true},
		WorkosLastEventID: pgtype.Text{String: "evt_disable", Valid: true},
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), rows)

	customDomain := uuid.NullUUID{UUID: uuid.New(), Valid: true}

	cases := []struct {
		name           string
		caller         seededSlugTenant
		slug           string
		customDomainID uuid.NullUUID
		wantErr        error
	}{
		{
			name:   "caller owns simple slug",
			caller: acme,
			slug:   "acme-x",
		},
		{
			name:   "caller owns multi-segment slug without competing org",
			caller: acme,
			slug:   "acme-tools-api",
		},
		{
			name:    "shorter org refused when longer org prefixes slug",
			caller:  acme,
			slug:    "acme-corp-x",
			wantErr: mcpendpoints.ErrSlugOwnedByAnotherOrganization,
		},
		{
			name:    "shorter org refused on exact match to longer org slug",
			caller:  acme,
			slug:    "acme-corp",
			wantErr: mcpendpoints.ErrSlugOwnedByAnotherOrganization,
		},
		{
			name:   "longer org owns its own prefix",
			caller: acmeCorp,
			slug:   "acme-corp-x",
		},
		{
			name:    "middle org refused when even longer org prefixes slug",
			caller:  acmeCorp,
			slug:    "acme-corp-sub-x",
			wantErr: mcpendpoints.ErrSlugOwnedByAnotherOrganization,
		},
		{
			name:   "longest org owns its prefix",
			caller: acmeCorpSub,
			slug:   "acme-corp-sub-x",
		},
		{
			name:    "disabled org still reserves its prefix",
			caller:  acme,
			slug:    "acme-disabled-x",
			wantErr: mcpendpoints.ErrSlugOwnedByAnotherOrganization,
		},
		{
			name:    "empty suffix after hyphen refused",
			caller:  acme,
			slug:    "acme-",
			wantErr: mcpendpoints.ErrInvalidSlugPrefix,
		},
		{
			name:    "unrelated prefix refused",
			caller:  acme,
			slug:    "other-x",
			wantErr: mcpendpoints.ErrInvalidSlugPrefix,
		},
		{
			name:           "custom domain skips platform prefix ownership check",
			caller:         acme,
			slug:           "acme-corp-x",
			customDomainID: customDomain,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := mcpendpoints.ValidateSlugOwnership(t.Context(), ti.conn, tc.slug, tc.customDomainID, tc.caller.orgID, tc.caller.orgSlug)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				require.True(t, mcpendpoints.IsSlugOwnershipError(err))
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestCreateMcpEndpoint_ResolvesOwnerByLongestOrgSlugPrefix(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	acmeCtx, acme := seedSlugTenant(t, ctx, ti.conn, "acme")
	acmeCorpCtx, acmeCorp := seedSlugTenant(t, ctx, ti.conn, "acme-corp")

	_, err := ti.service.CreateMcpEndpoint(acmeCtx, &gen.CreateMcpEndpointPayload{
		McpServerID: conv.PtrEmpty(acme.serverID.String()),
		Slug:        types.McpEndpointSlug("acme-corp-x"),
	})
	requireOopsCode(t, err, oops.CodeInvalid)

	_, err = ti.service.CreateMcpEndpoint(acmeCtx, &gen.CreateMcpEndpointPayload{
		McpServerID: conv.PtrEmpty(acme.serverID.String()),
		Slug:        types.McpEndpointSlug("acme-corp"),
	})
	requireOopsCode(t, err, oops.CodeInvalid)

	corpEndpoint, err := ti.service.CreateMcpEndpoint(acmeCorpCtx, &gen.CreateMcpEndpointPayload{
		McpServerID: conv.PtrEmpty(acmeCorp.serverID.String()),
		Slug:        types.McpEndpointSlug("acme-corp-x"),
	})
	require.NoError(t, err)
	require.Equal(t, "acme-corp-x", string(corpEndpoint.Slug))

	acmeEndpoint, err := ti.service.CreateMcpEndpoint(acmeCtx, &gen.CreateMcpEndpointPayload{
		McpServerID: conv.PtrEmpty(acme.serverID.String()),
		Slug:        types.McpEndpointSlug("acme-x"),
	})
	require.NoError(t, err)
	require.Equal(t, "acme-x", string(acmeEndpoint.Slug))
}

func TestCreateMcpEndpoint_ExistingEndpointSurvivesLaterLongerOrgCreation(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	acmeCtx, acme := seedSlugTenant(t, ctx, ti.conn, "acme")
	secondServerID := seedMcpServer(t, ctx, ti.conn, acme.projectID)

	// acme creates acme-later-x before acme-later exists.
	existing, err := ti.service.CreateMcpEndpoint(acmeCtx, &gen.CreateMcpEndpointPayload{
		McpServerID: conv.PtrEmpty(acme.serverID.String()),
		Slug:        types.McpEndpointSlug("acme-later-x"),
	})
	require.NoError(t, err)

	// Organization acme-later is created afterwards.
	acmeLaterCtx, acmeLater := seedSlugTenant(t, ctx, ti.conn, "acme-later")

	// Existing endpoint can still be updated when its address does not change.
	updated, err := ti.service.UpdateMcpEndpoint(acmeCtx, &gen.UpdateMcpEndpointPayload{
		ID:          existing.ID,
		McpServerID: conv.PtrEmpty(secondServerID.String()),
		Slug:        types.McpEndpointSlug("acme-later-x"),
	})
	require.NoError(t, err)
	require.Equal(t, "acme-later-x", string(updated.Slug))

	// New claims by acme under acme-later-* are now refused.
	_, err = ti.service.CreateMcpEndpoint(acmeCtx, &gen.CreateMcpEndpointPayload{
		McpServerID: conv.PtrEmpty(acme.serverID.String()),
		Slug:        types.McpEndpointSlug("acme-later-y"),
	})
	requireOopsCode(t, err, oops.CodeInvalid)

	// acme-later cannot displace the live slug, but can claim other names under its prefix.
	_, err = ti.service.CreateMcpEndpoint(acmeLaterCtx, &gen.CreateMcpEndpointPayload{
		McpServerID: conv.PtrEmpty(acmeLater.serverID.String()),
		Slug:        types.McpEndpointSlug("acme-later-x"),
	})
	requireOopsCode(t, err, oops.CodeConflict)

	laterEndpoint, err := ti.service.CreateMcpEndpoint(acmeLaterCtx, &gen.CreateMcpEndpointPayload{
		McpServerID: conv.PtrEmpty(acmeLater.serverID.String()),
		Slug:        types.McpEndpointSlug("acme-later-y"),
	})
	require.NoError(t, err)
	require.Equal(t, "acme-later-y", string(laterEndpoint.Slug))
}

func TestUpdateMcpEndpoint_ResolvesOwnerByLongestOrgSlugPrefix(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	acmeCtx, acme := seedSlugTenant(t, ctx, ti.conn, "acme")
	_, _ = seedSlugTenant(t, ctx, ti.conn, "acme-corp")

	created, err := ti.service.CreateMcpEndpoint(acmeCtx, &gen.CreateMcpEndpointPayload{
		McpServerID: conv.PtrEmpty(acme.serverID.String()),
		Slug:        types.McpEndpointSlug("acme-original"),
	})
	require.NoError(t, err)

	_, err = ti.service.UpdateMcpEndpoint(acmeCtx, &gen.UpdateMcpEndpointPayload{
		ID:          created.ID,
		McpServerID: conv.PtrEmpty(acme.serverID.String()),
		Slug:        types.McpEndpointSlug("acme-corp-renamed"),
	})
	requireOopsCode(t, err, oops.CodeInvalid)

	// Hosted server update path enforces the same ownership rule.
	hostedEndpoint, err := ti.service.CreateMcpEndpoint(acmeCtx, &gen.CreateMcpEndpointPayload{
		McpServerID: conv.PtrEmpty(acme.hostedID.String()),
		Slug:        types.McpEndpointSlug("acme-hosted-base"),
	})
	require.NoError(t, err)

	_, err = ti.service.UpdateMcpEndpoint(acmeCtx, &gen.UpdateMcpEndpointPayload{
		ID:          hostedEndpoint.ID,
		McpServerID: conv.PtrEmpty(acme.hostedID.String()),
		Slug:        types.McpEndpointSlug("acme-corp-hosted"),
	})
	requireOopsCode(t, err, oops.CodeInvalid)
}

func TestCheckMcpEndpointSlugAvailability_ResolvesOwnerByLongestOrgSlugPrefix(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	acmeCtx, _ := seedSlugTenant(t, ctx, ti.conn, "acme")
	acmeCorpCtx, _ := seedSlugTenant(t, ctx, ti.conn, "acme-corp")

	available, err := ti.service.CheckMcpEndpointSlugAvailability(acmeCtx, &gen.CheckMcpEndpointSlugAvailabilityPayload{
		Slug: types.McpEndpointSlug("acme-corp-x"),
	})
	require.NoError(t, err)
	require.False(t, available)

	available, err = ti.service.CheckMcpEndpointSlugAvailability(acmeCtx, &gen.CheckMcpEndpointSlugAvailabilityPayload{
		Slug: types.McpEndpointSlug("acme-corp"),
	})
	require.NoError(t, err)
	require.False(t, available)

	available, err = ti.service.CheckMcpEndpointSlugAvailability(acmeCtx, &gen.CheckMcpEndpointSlugAvailabilityPayload{
		Slug: types.McpEndpointSlug("unprefixed"),
	})
	require.NoError(t, err)
	require.False(t, available)

	available, err = ti.service.CheckMcpEndpointSlugAvailability(acmeCorpCtx, &gen.CheckMcpEndpointSlugAvailabilityPayload{
		Slug: types.McpEndpointSlug("acme-corp-x"),
	})
	require.NoError(t, err)
	require.True(t, available)

	available, err = ti.service.CheckMcpEndpointSlugAvailability(acmeCtx, &gen.CheckMcpEndpointSlugAvailabilityPayload{
		Slug: types.McpEndpointSlug("acme-x"),
	})
	require.NoError(t, err)
	require.True(t, available)
}

func TestTransactionalEndpointCommands_ResolveOwnerByLongestOrgSlugPrefix(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	acmeCtx, acme := seedSlugTenant(t, ctx, ti.conn, "acme")
	acmeCorpCtx, acmeCorp := seedSlugTenant(t, ctx, ti.conn, "acme-corp")

	tx, err := ti.conn.Begin(acmeCtx) //nolint:glint // notestingrawsql: caller-owned transaction exercises the write seam
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(acmeCtx) }()

	_, err = ti.service.CreateMcpEndpointInTransaction(acmeCtx, tx, mcpendpoints.CreateMcpEndpointInTransactionInput{
		AuthContext: acme.authCtx,
		McpServerID: uuid.NullUUID{UUID: acme.serverID, Valid: true},
		Slug:        "acme-corp-tx",
	})
	requireOopsCode(t, err, oops.CodeInvalid)
	require.NoError(t, tx.Rollback(acmeCtx))

	tx, err = ti.conn.Begin(acmeCorpCtx) //nolint:glint // notestingrawsql: caller-owned transaction exercises the write seam
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(acmeCorpCtx) }()

	created, err := ti.service.CreateMcpEndpointInTransaction(acmeCorpCtx, tx, mcpendpoints.CreateMcpEndpointInTransactionInput{
		AuthContext: acmeCorp.authCtx,
		McpServerID: uuid.NullUUID{UUID: acmeCorp.serverID, Valid: true},
		Slug:        "acme-corp-tx",
	})
	require.NoError(t, err)
	require.Equal(t, "acme-corp-tx", string(created.Slug))
	require.NoError(t, tx.Commit(acmeCorpCtx))

	acmeEndpoint, err := ti.service.CreateMcpEndpoint(acmeCtx, &gen.CreateMcpEndpointPayload{
		McpServerID: conv.PtrEmpty(acme.serverID.String()),
		Slug:        types.McpEndpointSlug("acme-tx-base"),
	})
	require.NoError(t, err)

	tx, err = ti.conn.Begin(acmeCtx) //nolint:glint // notestingrawsql: caller-owned transaction exercises the write seam
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(acmeCtx) }()

	_, _, err = ti.service.UpdateMcpEndpointAddressInTransaction(acmeCtx, tx, mcpendpoints.UpdateMcpEndpointAddressInput{
		AuthContext: acme.authCtx,
		EndpointID:  uuid.MustParse(acmeEndpoint.ID),
		Slug:        "acme-corp-tx-update",
	})
	requireOopsCode(t, err, oops.CodeInvalid)
	require.NoError(t, tx.Rollback(acmeCtx))
}

func TestDeletedPlatformSlugReservedForProject(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	owner, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	slug := types.McpEndpointSlug(owner.OrganizationSlug + "-reserved")
	serverID := seedMcpServer(t, ctx, ti.conn, *owner.ProjectID)
	create := func(c context.Context, id uuid.UUID) (*types.McpEndpoint, error) {
		return ti.service.CreateMcpEndpoint(c, &gen.CreateMcpEndpointPayload{
			Slug: slug, McpServerID: conv.PtrEmpty(id.String()),
		})
	}
	check := func(c context.Context, want bool) {
		t.Helper()
		available, err := ti.service.CheckMcpEndpointSlugAvailability(c, &gen.CheckMcpEndpointSlugAvailabilityPayload{Slug: slug})
		require.NoError(t, err)
		require.Equal(t, want, available)
	}

	created, err := create(ctx, serverID)
	require.NoError(t, err)
	check(ctx, false)
	require.NoError(t, ti.service.DeleteMcpEndpoint(ctx, &gen.DeleteMcpEndpointPayload{ID: created.ID}))

	sibling, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		OrganizationID: owner.ActiveOrganizationID, Name: "Sibling", Slug: "sibling",
	})
	require.NoError(t, err)
	siblingAuth := *owner
	siblingAuth.ProjectID = &sibling.ID
	siblingAuth.ProjectSlug = &sibling.Slug
	siblingCtx := contextvalues.SetAuthContext(ctx, &siblingAuth)
	check(siblingCtx, false)
	_, err = create(siblingCtx, seedMcpServer(t, ctx, ti.conn, sibling.ID))
	requireOopsCode(t, err, oops.CodeConflict)

	foreignCtx, foreign := seedSlugTenant(t, ctx, ti.conn, "foreign")
	check(foreignCtx, false)
	_, err = create(foreignCtx, foreign.serverID)
	requireOopsCode(t, err, oops.CodeInvalid)

	check(ctx, true)
	_, err = create(ctx, serverID)
	require.NoError(t, err)
}
