package workloadpolicy_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/workload_identities"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/workloadidentity"
)

// impersonatedContexts returns ctx as a support session and as a legacy
// impersonated session on the same organization.
func impersonatedContexts(t *testing.T, ctx context.Context) map[string]context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	support := *authCtx
	support.IsAdmin = true
	support.SupportOrganizationID = authCtx.ActiveOrganizationID
	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &support)
	require.True(t, contextvalues.IsSupportSession(supportCtx))
	legacyCtx := contextvalues.WithValidatedGramSession(ctx, authCtx, true)
	require.True(t, contextvalues.IsLegacyImpersonatedSession(legacyCtx))
	return map[string]context.Context{"support session": supportCtx, "legacy impersonated session": legacyCtx}
}

func TestWorkloadTrustRoutes_RefuseImpersonatedSessions(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	issuer := registerDescribedAnthropic(t, ctx, ti)
	agentID := newAgent(t, ctx, ti, "impersonation-agent")

	for name, sessionCtx := range impersonatedContexts(t, ctx) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := ti.service.CreateDeviceJoinToken(sessionCtx, &gen.CreateDeviceJoinTokenPayload{
				AgentID:          agentID.String(),
				ExpiresInSeconds: 3600,
				SessionToken:     nil,
				ApikeyToken:      nil,
				ProjectSlugInput: nil,
			})
			requireOopsCode(t, err, oops.CodeForbidden)

			_, err = ti.service.RegisterIssuer(sessionCtx, &gen.RegisterIssuerPayload{
				SessionToken:           nil,
				ApikeyToken:            nil,
				ProjectSlugInput:       nil,
				Name:                   "Impersonated",
				Issuer:                 githubIssuer,
				JwksURI:                githubJWKS,
				Description:            nil,
				AllowWildcardAdmission: nil,
				AllowAssertionReuse:    nil,
				Tags:                   nil,
				ProjectScoped:          false,
			})
			requireOopsCode(t, err, oops.CodeForbidden)

			update := updatePayload(issuer.ID)
			update.Name = new("Renamed while impersonating")
			_, err = ti.service.UpdateIssuer(sessionCtx, update)
			requireOopsCode(t, err, oops.CodeForbidden)

			_, err = ti.service.AdmitSubject(sessionCtx, &gen.AdmitSubjectPayload{
				SessionToken:     nil,
				ApikeyToken:      nil,
				ProjectSlugInput: nil,
				Issuer:           anthropicIssuer,
				IssuerID:         nil,
				Subject:          channelOne,
				MatchKind:        string(workloadidentity.MatchKindExact),
				Name:             nil,
				Tags:             nil,
				AgentID:          agentID.String(),
				ProjectScoped:    false,
			})
			requireOopsCode(t, err, oops.CodeForbidden)
		})
	}
}
