package email

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRecipientIdempotencyKey(t *testing.T) {
	t.Parallel()

	key := RecipientIdempotencyKey("Alice@Example.com", "enterprise-admin-onboarding", "org_example")
	require.Len(t, key, 64)
	require.Equal(t, key, RecipientIdempotencyKey("  alice@example.com  ", "enterprise-admin-onboarding", "org_example"))
	require.NotEqual(t, key, RecipientIdempotencyKey("bob@example.com", "enterprise-admin-onboarding", "org_example"))
	require.NotEqual(t, key, RecipientIdempotencyKey("alice@example.com", "enterprise-admin-onboarding", "org_other"))
	require.NotEqual(t,
		RecipientIdempotencyKey("alice@example.com", "a:b", "c"),
		RecipientIdempotencyKey("alice@example.com", "a", "b:c"),
	)
}
