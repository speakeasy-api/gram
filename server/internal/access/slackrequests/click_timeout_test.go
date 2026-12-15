package slackrequests_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/access"
	"github.com/speakeasy-api/gram/server/internal/access/slackrequests"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// clickTestTimeout is long enough for the lookups before the decider under a
// loaded test database; the deciders below wait for it to pass.
const clickTestTimeout = time.Second

// lateDecider waits for the click's deadline, then decides the request when
// commit is set and returns result.
type lateDecider struct {
	f      *fixture
	t      *testing.T
	commit bool
	result error
}

func (d *lateDecider) DecideAccessRequestAs(ctx context.Context, input access.DecideAccessRequestInput) (*gen.AccessRequest, error) {
	<-ctx.Done()
	if d.commit {
		d.f.decide(d.t, slackrequests.Target{OrganizationID: input.OrganizationID, RequestID: input.RequestID}, access.AccessRequestStatusDenied)
	}
	if d.result != nil {
		return nil, d.result
	}
	return &gen.AccessRequest{ID: input.RequestID.String(), Status: access.AccessRequestStatusDenied}, nil
}

func TestTimedOutClickRepliesWithTheRequestAsItStands(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		decider      func(t *testing.T, f *fixture) *lateDecider
		replaces     bool
		textContains string
	}{
		"decision commits and its reload times out": {
			decider: func(t *testing.T, f *fixture) *lateDecider {
				t.Helper()
				return &lateDecider{f: f, t: t, commit: true, result: nil}
			},
			replaces:     true,
			textContains: "Denied",
		},
		"decision commits but reports a deadline error": {
			decider: func(t *testing.T, f *fixture) *lateDecider {
				t.Helper()
				return &lateDecider{f: f, t: t, commit: true, result: context.DeadlineExceeded}
			},
			replaces:     true,
			textContains: "Denied",
		},
		"decision does not commit": {
			decider: func(t *testing.T, f *fixture) *lateDecider {
				t.Helper()
				return &lateDecider{f: f, t: t, commit: false, result: context.DeadlineExceeded}
			},
			replaces:     false,
			textContains: "Try again",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newClickFixture(t)
			handler := slackrequests.NewInteractions(testenv.NewLogger(t), c.cards, tc.decider(t, c.fixture), c.responder, testSigningSecret)
			slackrequests.SetClickTimeout(handler, clickTestTimeout)
			c.handler = handler

			c.click(t, "UADMIN", "access_request.deny", c.target.RequestID.String())

			reply := c.responder.only(t)
			require.Equal(t, tc.replaces, reply.ReplaceOriginal)
			require.Contains(t, reply.Text, tc.textContains)
			require.NoError(t, c.responder.ctxErrs[0], "the reply is sent on a live context")
		})
	}
}
