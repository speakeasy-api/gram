package remotesessions_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// switchablePolicy is a policy source a test can flip, counting its reads.
type switchablePolicy struct {
	policy atomic.Pointer[remotesessions.BackgroundRefreshPolicy]
	reads  atomic.Int32
}

func (s *switchablePolicy) Current(context.Context) remotesessions.BackgroundRefreshPolicy {
	s.reads.Add(1)
	return *s.policy.Load()
}

// A claim records the policy it was made under, and the refresh applies that
// policy rather than the flag's current value, so a flag change between the
// two cannot consume a claim without attempting the refresh.
func TestMemberRefresh_ActivityRefreshAppliesTheClaimsPolicy(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	sessionID, org, _ := seedMemberGrant(t, ctx, ti, "member-claim-policy")
	setGrantLastUsed(t, ctx, ti, sessionID, conv.ToPGTimestamptz(time.Now().Add(-10*24*time.Hour)))

	rolloutAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	source := &switchablePolicy{}
	on := enabledPolicy(rolloutAt)
	source.policy.Store(&on)
	activity := activities.NewRemoteSessionRefresh(testenv.NewLogger(t), ti.conn, nil, source)

	candidates, err := activity.ClaimDueCandidates(ctx, activities.ClaimDueRemoteSessionRefreshCandidatesInput{Limit: 1000})
	require.NoError(t, err)
	var claimed *activities.RemoteSessionRefreshCandidate
	for i := range candidates {
		if candidates[i].SessionID == sessionID {
			claimed = &candidates[i]
		}
	}
	require.NotNil(t, claimed, "the member-only grant is claimed while the rule is on")
	require.NotNil(t, claimed.MemberRefreshRolloutAt)
	require.True(t, rolloutAt.Equal(*claimed.MemberRefreshRolloutAt), "the claim records the policy it was made under")

	off := remotesessions.BackgroundRefreshPolicy{RolloutAt: time.Time{}}
	source.policy.Store(&off)
	readsAfterClaim := source.reads.Load()

	// A claim made while the rule was off carries no rollout, so the refresh
	// finds the member-only grant not due without asking the flag.
	res, err := activity.Do(ctx, activities.RefreshRemoteSessionInput{SessionID: sessionID, OrganizationID: org, MemberRefreshRolloutAt: nil})
	require.NoError(t, err)
	require.False(t, res.RateLimited)
	require.Equal(t, readsAfterClaim, source.reads.Load(), "the refresh never reads the live flag")
}
