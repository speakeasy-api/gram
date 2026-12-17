package orgencryptionapi_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/org_encryption"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/productfeatures/productfeaturestest"
)

func TestListCoverage_ReportsEveryUseCaseToAReader(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	result, err := ti.service.ListCoverage(asReader(t, ctx), &gen.ListCoveragePayload{SessionToken: nil})
	require.NoError(t, err)
	require.NotEmpty(t, result.UseCases)

	byUseCase := make(map[string]*gen.OrgEncryptionUseCaseCoverage, len(result.UseCases))
	for _, entry := range result.UseCases {
		byUseCase[entry.UseCase] = entry
	}

	require.Nil(t, result.KeyMode, "no key before the organization is configured")

	slack := byUseCase[string(orgencryption.UseCaseSlackWorkspaceTokens)]
	require.NotNil(t, slack)
	require.Equal(t, "not_moved", slack.CoverageStatus, "Slack workspace tokens can be moved but have not been")

	secrets := byUseCase[string(orgencryption.UseCaseOAuthClientSecrets)]
	require.NotNil(t, secrets)
	require.Equal(t, "new_values_only", secrets.CoverageStatus, "platform-key copies of client secrets may remain")

	tokens := byUseCase[string(orgencryption.UseCaseMarketplaceTokens)]
	require.NotNil(t, tokens)
	require.Equal(t, "not_available", tokens.CoverageStatus, "nothing can move marketplace tokens")

	gateway := byUseCase[string(orgencryption.UseCaseTailscaleGatewayState)]
	require.NotNil(t, gateway)
	require.Equal(t, "new_values_only", gateway.CoverageStatus, "nothing is protected without an organization key")
}

func TestListCoverage_ReportsTheCustomerKeyMode(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	key := ti.createKey(t, ctx, "customer-kek")
	_, err := ti.service.StartWithKey(asAdmin(t, ctx), &gen.StartWithKeyPayload{ExternalKeyID: key.ID, SessionToken: nil})
	require.NoError(t, err)

	result, err := ti.service.ListCoverage(asReader(t, ctx), &gen.ListCoveragePayload{SessionToken: nil})
	require.NoError(t, err)
	require.NotNil(t, result.KeyMode)
	require.Equal(t, "customer_managed", *result.KeyMode)

	for _, entry := range result.UseCases {
		if entry.UseCase == string(orgencryption.UseCaseTailscaleGatewayState) {
			require.Equal(t, "protected", entry.CoverageStatus)
		}
	}
}

func TestListCoverage_RequiresTheEntitlement(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	productfeaturestest.Disable(t, ctx, ti.conn, ti.features, ti.orgID, productfeatures.FeatureCustomerManagedEncryptionKeys)

	_, err := ti.service.ListCoverage(asReader(t, ctx), &gen.ListCoveragePayload{SessionToken: nil})
	requireOopsCode(t, err, oops.CodeForbidden)
}
