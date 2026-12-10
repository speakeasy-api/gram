package mcp_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	productfeaturesrepo "github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// Enforced auth clients offer an anonymous subject no personal connection, so
// it must not be told to drop a token that reauthorizing could not replace.
func TestServePublic_IssuerGate_AnonymousKeepsBareChallengeUnderEnforcement(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx := requireProjectAuthContext(t, ctx)
	fixture := createRemoteSessionResolverFixture(t, ctx, ti, authCtx, "gate-anon-enforced")
	_, err := productfeaturesrepo.New(ti.conn).EnableFeature(ctx, productfeaturesrepo.EnableFeatureParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		FeatureName:    string(productfeatures.FeatureUpstreamAuthEnforced),
	})
	require.NoError(t, err)

	sessionToken := mintUserSessionBearerForSubject(t, ti, fixture.Toolset, urn.NewAnonymousSubject(uuid.NewString()))

	w, err := servePublicHTTP(t, t.Context(), ti, fixture.Toolset.McpSlug.String, makeInitializeBody(), sessionToken, nil)
	requireOopsCode(t, err, oops.CodeUnauthorized)
	require.NotContains(t, w.Header().Get("WWW-Authenticate"), "error=")
}
