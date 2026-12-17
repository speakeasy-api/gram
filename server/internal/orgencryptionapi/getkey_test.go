package orgencryptionapi_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/org_encryption"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/productfeatures/productfeaturestest"
)

func TestGetKey_ReturnsAnEncryptionKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	key := ti.createKey(t, ctx, "customer-kek")

	got, err := ti.service.GetKey(asReader(t, ctx), &gen.GetKeyPayload{ID: key.ID, SessionToken: nil})
	require.NoError(t, err)
	require.Equal(t, key, got)
}

func TestGetKey_NotFoundForAnUnknownKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	_, err := ti.service.GetKey(asReader(t, ctx), &gen.GetKeyPayload{ID: "0190e5a4-0000-7000-8000-000000000000", SessionToken: nil})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestGetKey_NotFoundForAnotherOrganizationsKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	other, otherTI := newTestService(t)
	foreign := otherTI.createKey(t, other, "foreign-kek")

	_, err := ti.service.GetKey(asReader(t, ctx), &gen.GetKeyPayload{ID: foreign.ID, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestGetKey_RequiresTheEntitlement(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	key := ti.createKey(t, ctx, "customer-kek")
	productfeaturestest.Disable(t, ctx, ti.conn, ti.features, ti.orgID, productfeatures.FeatureCustomerManagedEncryptionKeys)

	_, err := ti.service.GetKey(asReader(t, ctx), &gen.GetKeyPayload{ID: key.ID, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeForbidden)
}
