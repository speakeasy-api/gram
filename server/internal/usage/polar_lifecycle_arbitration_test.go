package usage

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/speakeasy-api/gram/server/internal/billing"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orglifecycle"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestHandlePolarWebhook_StaleRevocationPreservesOperatorTier(t *testing.T) {
	t.Parallel()
	for _, tier := range []string{"payg", "enterprise"} {
		t.Run(tier, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			org := "org_polar_arbitration_placeholder"
			payload := &billing.PolarWebhookPayload{Type: "subscription.revoked"}
			payload.Data.Customer = &billing.WebhookCustomer{ExternalID: org}
			billingMock := &mockBillingRepo{}
			billingMock.On("ValidateAndParseWebhookEvent", mock.Anything, mock.Anything, mock.Anything).Return(payload, nil)
			billingMock.On("GetPeriodUsage", mock.Anything, org).Return(sampleUsage(0, 0, 0), nil)
			svc := newTestService(t, billingMock, org, 0)
			seedWebhookOrg(t, svc, org)
			require.NoError(t, svc.orgRepo.SetAccountType(ctx, orgrepo.SetAccountTypeParams{ID: org, GramAccountType: "pro"}))
			svc.openRouter = &recordingOpenRouterProvisioner{refreshCalls: nil}
			var acceptedGeneration int64
			billingMock.On("InvalidateBillingCustomerCaches", mock.Anything, org).Run(func(mock.Arguments) {
				// The handler already captured "pro". Commit the newer authoritative
				// tier before billing refresh and the conditional downgrade.
				require.NoError(t, svc.orgRepo.SetAccountType(ctx, orgrepo.SetAccountTypeParams{ID: org, GramAccountType: tier}))
				tx := testenv.BeginTx(t, ctx, svc.db)
				state, err := orglifecycle.GetTx(ctx, tx, org)
				require.NoError(t, err)
				acceptedGeneration = state.Generation
				require.NoError(t, tx.Rollback(ctx))
			}).Return(nil)
			req := httptest.NewRequest(http.MethodPost, "/rpc/polar.webhook", strings.NewReader("{}"))
			require.NoError(t, svc.HandlePolarWebhook(httptest.NewRecorder(), req))
			current, err := svc.orgRepo.GetOrganizationMetadata(ctx, org)
			require.NoError(t, err)
			require.Equal(t, tier, current.GramAccountType)
			tx := testenv.BeginTx(t, ctx, svc.db)
			state, err := orglifecycle.GetTx(ctx, tx, org)
			require.NoError(t, err)
			require.Equal(t, acceptedGeneration, state.Generation)
		})
	}
}
