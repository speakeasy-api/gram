package mcpapproval_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_approval"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// asLegacyAPIKey returns ctx as a legacy producer key bound to the test
// project arrives: no session, transport scopes, no grants.
func asLegacyAPIKey(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	keyed := *authCtx
	keyed.APIKeyID = uuid.NewString()
	keyed.APIKeyScopes = []string{"producer", "consumer"}
	keyed.SessionID = nil

	return contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed)
}

func requireForbidden(t *testing.T, err error) {
	t.Helper()

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

// A producer key cannot decide what the organization may use. The request
// stays undecided until a signed-in admin decides it.
func TestRecordDecision_LegacyAPIKeyRefusedAndSessionAdminAllowed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	requestID := seedRequest(t, ctx, ti, ti.projectID, seededRequest{targetKey: "", status: "requested", evidence: "", version: 0})
	payload := decisionPayload(requestID.String(), "approved")

	_, err := ti.service.RecordDecision(asLegacyAPIKey(t, ctx), payload)
	requireForbidden(t, err)
	require.Equal(t, "requested", requestStatus(t, ctx, ti, ti.projectID, requestID))

	decision, err := ti.service.RecordDecision(ctx, payload)
	require.NoError(t, err)
	require.Equal(t, "approved", decision.Decision)
}

// A producer key cannot spend the organization's research budget.
func TestStartResearch_LegacyAPIKeyRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	requestID := seedRequest(t, ctx, ti, ti.projectID, seededRequest{targetKey: "", status: "requested", evidence: "", version: 0})

	_, err := ti.service.StartResearch(asLegacyAPIKey(t, ctx), &gen.StartResearchPayload{ID: requestID.String()})
	requireForbidden(t, err)
	require.Empty(t, ti.research.started())
}

// Reads stay open to the key.
func TestListRequests_LegacyAPIKeyAllowed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	seedRequest(t, ctx, ti, ti.projectID, seededRequest{targetKey: "", status: "requested", evidence: "", version: 0})

	result, err := ti.service.ListRequests(asLegacyAPIKey(t, ctx), &gen.ListRequestsPayload{})
	require.NoError(t, err)
	require.Len(t, result.Requests, 1)
}
