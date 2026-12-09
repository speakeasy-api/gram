package admin

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	audittestrepo "github.com/speakeasy-api/gram/server/internal/audit/audittest/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestUpdateOrganization_SetsAndClearsInternal(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	seedOrg(t, ctx, conn, orgFixture{id: "org_internal_a", name: "Dogfood Sandbox", slug: "dogfood-sandbox"})

	before, err := svc.GetOrganization(ctx, &gen.GetOrganizationPayload{IDOrSlug: "org_internal_a"})
	require.NoError(t, err)
	require.False(t, before.Internal, "organizations start out not internal")

	res, err := svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_internal_a", Internal: new(true)})
	require.NoError(t, err)
	require.True(t, res.Internal)

	got, err := svc.GetOrganization(ctx, &gen.GetOrganizationPayload{IDOrSlug: "org_internal_a"})
	require.NoError(t, err)
	require.True(t, got.Internal)

	list, err := svc.ListOrganizations(ctx, &gen.ListOrganizationsPayload{Q: new("org_internal_a")})
	require.NoError(t, err)
	require.Len(t, list.Organizations, 1)
	require.True(t, list.Organizations[0].Internal)

	res, err = svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_internal_a", Internal: new(false)})
	require.NoError(t, err)
	require.False(t, res.Internal)
}

func TestUpdateOrganization_InternalLeavesOtherFieldsAlone(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	seedOrg(t, ctx, conn, orgFixture{id: "org_internal_keep", name: "QA Playground", slug: "qa-playground", accountType: "enterprise", whitelisted: true})

	res, err := svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_internal_keep", Internal: new(true)})
	require.NoError(t, err)
	require.Equal(t, "enterprise", res.AccountType)
	require.True(t, res.Whitelisted)
}

func TestUpdateOrganization_InternalUnknownOrganization(t *testing.T) {
	t.Parallel()

	ctx, svc, _ := newTestAdminService(t)

	_, err := svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_missing", Internal: new(true)})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestUpdateOrganization_InternalCannotBeCombined(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	seedOrg(t, ctx, conn, orgFixture{id: "org_internal_combo", name: "Combo Co", slug: "combo-co", accountType: "free", whitelisted: false})

	for _, tc := range []struct {
		name    string
		payload *gen.UpdateOrganizationPayload
	}{
		{"account_type", &gen.UpdateOrganizationPayload{ID: "org_internal_combo", Internal: new(true), AccountType: new("enterprise")}},
		{"whitelisted", &gen.UpdateOrganizationPayload{ID: "org_internal_combo", Internal: new(true), Whitelisted: new(true)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := svc.UpdateOrganization(ctx, tc.payload)
			requireOopsCode(t, err, oops.CodeBadRequest)
			require.ErrorContains(t, err, "internal cannot be combined with account_type or whitelisted")

			// Checked inside the subtest: parallel subtests run after the
			// parent body returns, so a check out there would run first.
			got, err := svc.GetOrganization(ctx, &gen.GetOrganizationPayload{IDOrSlug: "org_internal_combo"})
			require.NoError(t, err)
			require.False(t, got.Internal)
			require.Equal(t, "free", got.AccountType)
			require.False(t, got.Whitelisted)
		})
	}
}

func TestUpdateOrganization_RequiresAField(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	seedOrg(t, ctx, conn, orgFixture{id: "org_internal_empty", name: "Empty Co", slug: "empty-co"})

	_, err := svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_internal_empty"})
	requireOopsCode(t, err, oops.CodeBadRequest)
	require.ErrorContains(t, err, "at least one of account_type, whitelisted or internal must be supplied")
}

func TestUpdateOrganization_InternalRecordsStaffOnlyAuditEvent(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	ctx = contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{OIDCSubject: "staff-subject", Name: "Staff Member", Email: "operator@example.com"})
	seedOrg(t, ctx, conn, orgFixture{id: "org_internal_audited", name: "Audited Co", slug: "audited-co"})

	before, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionOrganizationInternalUpdated)
	require.NoError(t, err)

	_, err = svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_internal_audited", Internal: new(true)})
	require.NoError(t, err)

	after, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionOrganizationInternalUpdated)
	require.NoError(t, err)
	require.Equal(t, before+1, after)

	record, err := audittest.LatestAuditLogByActionAndSubject(ctx, conn, audit.ActionOrganizationInternalUpdated, "org_internal_audited")
	require.NoError(t, err)
	require.Equal(t, "staff-subject", record.ActorID)
	require.Equal(t, "Staff Member", record.ActorDisplay)
	require.Equal(t, "organization", record.SubjectType)
	require.Equal(t, "Audited Co", record.SubjectDisplay)
	require.Equal(t, "audited-co", record.SubjectSlug)
	snapshotBefore, err := audittest.DecodeAuditData(record.BeforeSnapshot)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"internal": false}, snapshotBefore)
	snapshotAfter, err := audittest.DecodeAuditData(record.AfterSnapshot)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"internal": true}, snapshotAfter)

	// The label is staff metadata: the organization's own admins never see the
	// entry, and no webhook or other outbox consumer hears about it.
	internal, err := audittestrepo.New(conn).GetAuditLogInternalBySubject(ctx, "org_internal_audited")
	require.NoError(t, err)
	require.True(t, internal, "the entry must be classified internal so customers cannot read it")
	published, err := audittestrepo.New(conn).CountPublishOutboxByOrg(ctx, "org_internal_audited")
	require.NoError(t, err)
	require.Zero(t, published)
}

func TestUpdateOrganization_InternalUnchangedRecordsNothing(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	seedOrg(t, ctx, conn, orgFixture{id: "org_internal_repeat", name: "Repeat Co", slug: "repeat-co"})

	_, err := svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_internal_repeat", Internal: new(true)})
	require.NoError(t, err)
	before, err := audittest.AuditLogCount(ctx, conn)
	require.NoError(t, err)

	res, err := svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_internal_repeat", Internal: new(true)})
	require.NoError(t, err)
	require.True(t, res.Internal)

	after, err := audittest.AuditLogCount(ctx, conn)
	require.NoError(t, err)
	require.Equal(t, before, after, "saving the label it already has changes nothing, so there is nothing to record")
}

func TestUpdateOrganization_InternalUnknownOrganizationRecordsNothing(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)

	before, err := audittest.AuditLogCount(ctx, conn)
	require.NoError(t, err)

	_, err = svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_internal_absent", Internal: new(true)})
	requireOopsCode(t, err, oops.CodeNotFound)

	after, err := audittest.AuditLogCount(ctx, conn)
	require.NoError(t, err)
	require.Equal(t, before, after)
}
