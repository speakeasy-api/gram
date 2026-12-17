package remotesessions

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/conv"
)

// DefaultBackgroundRefreshIdleWindow is how long background refresh keeps a
// person's upstream grant alive after its last use when the remote session
// client sets no inactivity timeout. It only bounds background refresh: a
// request after this window is still served, as the grant's stored deadlines
// decide that.
const DefaultBackgroundRefreshIdleWindow = 90 * 24 * time.Hour

// BackgroundRefreshPolicy decides whether background refresh may keep a
// person's upstream grant alive without a live MCP sign-in.
//
// The zero value turns that off: a grant then needs a live sign-in or a live
// agent attachment, as before. With RolloutAt set, a grant whose subject is a
// current member of the organization also qualifies while it is inside its
// client's inactivity timeout, or inside DefaultBackgroundRefreshIdleWindow of
// its last use when the client sets none. A grant not used since it was
// authorized counts as used at the later of its authorization and RolloutAt,
// so enabling the policy does not drop grants that predate use tracking, and
// a re-authorization counts as use.
type BackgroundRefreshPolicy struct {
	RolloutAt time.Time
}

// BackgroundRefreshPolicySource gives the background refresh policy in force
// now. Background passes ask for it as they run, so a change reaches them
// without a restart.
type BackgroundRefreshPolicySource interface {
	Current(ctx context.Context) BackgroundRefreshPolicy
}

// Current returns p, so a fixed policy is its own source.
func (p BackgroundRefreshPolicy) Current(context.Context) BackgroundRefreshPolicy {
	return p
}

// ParseBackgroundRefreshRolloutAt parses the optional RFC 3339 rollout time.
// An empty value returns the zero policy.
func ParseBackgroundRefreshRolloutAt(value string) (BackgroundRefreshPolicy, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return BackgroundRefreshPolicy{RolloutAt: time.Time{}}, nil
	}
	rolloutAt, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return BackgroundRefreshPolicy{RolloutAt: time.Time{}}, fmt.Errorf("parse remote session refresh rollout time %q as RFC 3339: %w", value, err)
	}
	if rolloutAt.IsZero() {
		// The zero instant is how the policy records "off", so a configured
		// value must not be it.
		return BackgroundRefreshPolicy{RolloutAt: time.Time{}}, fmt.Errorf("remote session refresh rollout time %q is the zero instant; leave it empty to turn the rule off", value)
	}
	return BackgroundRefreshPolicy{RolloutAt: rolloutAt}, nil
}

// Enabled reports whether members' grants refresh without a live sign-in.
func (p BackgroundRefreshPolicy) Enabled() bool {
	return !p.RolloutAt.IsZero()
}

// RolloutAtParam is the rollout time query parameter; NULL turns the member
// rule off.
func (p BackgroundRefreshPolicy) RolloutAtParam() pgtype.Timestamptz {
	if !p.Enabled() {
		return pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	}
	return conv.ToPGTimestamptz(p.RolloutAt)
}

// LeaseReleaseIdleCutoffParam is the last-use cutoff for releasing a re-check
// lease: negative infinity, so a lease is released even when the grant's
// inactivity window closed after it was claimed.
func (p BackgroundRefreshPolicy) LeaseReleaseIdleCutoffParam() pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.NegativeInfinity, Valid: true}
}

// IdleCutoffParam is the last-use cutoff for grants whose client sets no
// inactivity timeout.
func (p BackgroundRefreshPolicy) IdleCutoffParam(now time.Time) pgtype.Timestamptz {
	return conv.ToPGTimestamptz(now.Add(-DefaultBackgroundRefreshIdleWindow))
}
