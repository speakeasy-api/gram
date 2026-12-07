package keys

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/billing"
)

// Used keys are listed only on billing's word that the plan is free, so a
// plan that billing never checked (an operator-managed plan) or that turns
// free after reconciling never lets them through.
func TestUsedKeysEligible(t *testing.T) {
	t.Parallel()

	free := string(billing.TierBase)
	for _, tc := range []struct {
		name            string
		internal        bool
		billingAnswered bool
		plan            string
		want            bool
	}{
		{name: "free, confirmed by billing", internal: false, billingAnswered: true, plan: free, want: true},
		{name: "free, billing failed", internal: false, billingAnswered: false, plan: free, want: false},
		{name: "operator-managed plan, billing not asked", internal: false, billingAnswered: false, plan: string(billing.TierPayg), want: false},
		{name: "enterprise, billing not asked", internal: false, billingAnswered: false, plan: string(billing.TierEnterprise), want: false},
		{name: "paid, confirmed by billing", internal: false, billingAnswered: true, plan: string(billing.TierPro), want: false},
		{name: "internal organization, billing failed", internal: true, billingAnswered: false, plan: free, want: true},
		{name: "internal organization, any plan", internal: true, billingAnswered: false, plan: string(billing.TierEnterprise), want: true},
	} {
		require.Equal(t, tc.want, usedKeysEligible(tc.internal, tc.billingAnswered, tc.plan), tc.name)
	}
}
