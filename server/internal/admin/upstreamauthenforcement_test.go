package admin

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	featuresrepo "github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
)

func TestUpstreamAuthEnforcement_RefusedUntilCovered(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{OIDCSubject: "staff-test"})
	org := newMigrationOrg(t, ctx, db, "enforce-uncovered")
	issuer := org.issuer()
	client := org.client()
	server := org.server(issuer)
	org.session(issuer)
	_, err := authclientbackfill.New(db).SeedAssociationFixture(ctx, authclientbackfill.SeedAssociationFixtureParams{
		ProjectID: org.projectID, OrganizationID: org.id, McpServerID: server, RemoteSessionClientID: client,
	})
	require.NoError(t, err)

	status, err := svc.GetUpstreamOAuthMigrationStatus(ctx, &gen.GetUpstreamOAuthMigrationStatusPayload{OrganizationID: org.id})
	require.NoError(t, err)
	require.False(t, status.Enforcement.Ready)
	require.Contains(t, status.Enforcement.Blockers, "Typed auth clients are not all recorded.")

	_, err = svc.EnableUpstreamAuthEnforcement(ctx, &gen.EnableUpstreamAuthEnforcementPayload{OrganizationID: org.id, ShadowParityConfirmed: true, CrossOrganizationDenialCommunicated: true})
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeInvalid, shareable.Code)

	enforced, err := featuresrepo.New(db).IsFeatureEnabled(ctx, featuresrepo.IsFeatureEnabledParams{OrganizationID: org.id, FeatureName: string(productfeatures.FeatureUpstreamAuthEnforced)})
	require.NoError(t, err)
	require.False(t, enforced)
}

func TestUpstreamAuthEnforcement_EnablesOnceCoveredAndRejectsRollback(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{OIDCSubject: "staff-test"})
	org := newMigrationOrg(t, ctx, db, "enforce-covered")
	issuer := org.issuer()
	registration := org.client()
	server := org.server(issuer)
	credential := org.session(issuer)
	seedCoveredMigrationFixture(t, ctx, db, org, server, registration, credential)
	status, err := svc.GetUpstreamOAuthMigrationStatus(ctx, &gen.GetUpstreamOAuthMigrationStatusPayload{OrganizationID: org.id})
	require.NoError(t, err)
	require.True(t, status.Enforcement.Ready, status.Enforcement.Blockers)

	_, err = svc.EnableUpstreamAuthEnforcement(ctx, &gen.EnableUpstreamAuthEnforcementPayload{OrganizationID: org.id, ShadowParityConfirmed: false, CrossOrganizationDenialCommunicated: true})
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable, "shadow parity is confirmed explicitly")
	require.Equal(t, oops.CodeInvalid, shareable.Code)

	enabled, err := svc.EnableUpstreamAuthEnforcement(ctx, &gen.EnableUpstreamAuthEnforcementPayload{OrganizationID: org.id, ShadowParityConfirmed: true, CrossOrganizationDenialCommunicated: true})
	require.NoError(t, err)
	require.True(t, enabled.Enforcement.Enabled)
	enforced, err := featuresrepo.New(db).IsFeatureEnabled(ctx, featuresrepo.IsFeatureEnabledParams{OrganizationID: org.id, FeatureName: string(productfeatures.FeatureUpstreamAuthEnforced)})
	require.NoError(t, err)
	require.True(t, enforced)
	enabledLog, err := audittest.LatestAuditLogByActionAndSubject(ctx, db, audit.ActionOrganizationProductFeatureEnabled, org.id)
	require.NoError(t, err, "enabling is audited")
	require.Equal(t, "staff-test", enabledLog.ActorID)
	require.Equal(t, org.id, enabledLog.OrganizationID)

	_, err = svc.DisableUpstreamAuthEnforcement(ctx, &gen.DisableUpstreamAuthEnforcementPayload{OrganizationID: org.id})
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeInvalid, shareable.Code)
	require.ErrorContains(t, err, "upstream auth enforcement cannot be disabled")
	enforced, err = featuresrepo.New(db).IsFeatureEnabled(ctx, featuresrepo.IsFeatureEnabledParams{OrganizationID: org.id, FeatureName: string(productfeatures.FeatureUpstreamAuthEnforced)})
	require.NoError(t, err)
	require.True(t, enforced, "a retired rollback request must leave enforcement enabled")
	status, err = svc.GetUpstreamOAuthMigrationStatus(ctx, &gen.GetUpstreamOAuthMigrationStatusPayload{OrganizationID: org.id})
	require.NoError(t, err)
	require.True(t, status.Enforcement.Enabled)
}

func TestUpstreamAuthEnforcement_RequiresStaff(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	org := newMigrationOrg(t, ctx, db, "enforce-unauthorized")

	_, err := svc.EnableUpstreamAuthEnforcement(ctx, &gen.EnableUpstreamAuthEnforcementPayload{OrganizationID: org.id, ShadowParityConfirmed: true, CrossOrganizationDenialCommunicated: true})
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeUnauthorized, shareable.Code)
	_, err = svc.DisableUpstreamAuthEnforcement(ctx, &gen.DisableUpstreamAuthEnforcementPayload{OrganizationID: org.id})
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeUnauthorized, shareable.Code)
}

func TestUpstreamAuthEnforcement_EachCoverageGapBlocks(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newTestAdminService(t)
	covered := func() *gen.AdminUpstreamOAuthMigrationStatus {
		return &gen.AdminUpstreamOAuthMigrationStatus{
			OrganizationID: "org_enforce_blockers",
			Migrated:       true,
			AuthClients: &gen.AdminUpstreamOAuthMigrationAuthClients{
				Complete: true, UnresolvedAssociations: nil, Warnings: nil, Kinds: nil, FailedPhases: nil, SelectionClasses: nil, SelectionGaps: nil,
				PendingSelectionMappings: new(int64(0)), PendingGrants: new(int64(0)),
			},
			ExecutionProfiles: &gen.AdminUpstreamOAuthMigrationExecutionProfiles{Complete: true, Gaps: nil},
		}
	}
	enforcement := svc.upstreamAuthEnforcement(ctx, covered())
	require.True(t, enforcement.Ready, enforcement.Blockers)

	for name, tc := range map[string]struct {
		change  func(*gen.AdminUpstreamOAuthMigrationStatus)
		blocker string
	}{
		"incomplete typed clients":   {func(s *gen.AdminUpstreamOAuthMigrationStatus) { s.Migrated, s.AuthClients.Complete = false, false }, "Typed auth clients are not all recorded."},
		"pending selection mappings": {func(s *gen.AdminUpstreamOAuthMigrationStatus) { s.AuthClients.PendingSelectionMappings = new(int64(1)) }, "Credential choices still need their auth client named."},
		"pending default grants":     {func(s *gen.AdminUpstreamOAuthMigrationStatus) { s.AuthClients.PendingGrants = new(int64(1)) }, "Default auth permissions are not all granted."},
		"pending profile versions": {func(s *gen.AdminUpstreamOAuthMigrationStatus) {
			s.ExecutionProfiles.Complete, s.ExecutionProfiles.PendingVersions = false, 1
		}, "Assistant profiles are not all recorded."},
		"unchecked selection mappings": {func(s *gen.AdminUpstreamOAuthMigrationStatus) { s.AuthClients.PendingSelectionMappings = nil }, "Credential choices couldn't be checked."},
		"unchecked default grants":     {func(s *gen.AdminUpstreamOAuthMigrationStatus) { s.AuthClients.PendingGrants = nil }, "Default auth permissions couldn't be checked."},
		"unchecked profiles":           {func(s *gen.AdminUpstreamOAuthMigrationStatus) { s.ExecutionProfiles = nil }, "Assistant profiles couldn't be checked."},
	} {
		status := covered()
		tc.change(status)
		enforcement := svc.upstreamAuthEnforcement(ctx, status)
		require.False(t, enforcement.Ready, name)
		require.Equal(t, []string{tc.blocker}, enforcement.Blockers, name)
	}
}

func TestUpstreamAuthEnforcement_RequiresCrossOrganizationNotice(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{OIDCSubject: "staff-test"})
	org := newMigrationOrg(t, ctx, db, "enforce-notice")
	issuer := org.issuer()
	registration := org.client()
	server := org.server(issuer)
	credential := org.session(issuer)
	seedCoveredMigrationFixture(t, ctx, db, org, server, registration, credential)

	_, err := svc.EnableUpstreamAuthEnforcement(ctx, &gen.EnableUpstreamAuthEnforcementPayload{OrganizationID: org.id, ShadowParityConfirmed: true, CrossOrganizationDenialCommunicated: false})
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeInvalid, shareable.Code)
	enforced, err := featuresrepo.New(db).IsFeatureEnabled(ctx, featuresrepo.IsFeatureEnabledParams{OrganizationID: org.id, FeatureName: string(productfeatures.FeatureUpstreamAuthEnforced)})
	require.NoError(t, err)
	require.False(t, enforced)
}
