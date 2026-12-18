package background

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"

	"github.com/speakeasy-api/gram/server/internal/billingnotifications"
)

func TestPaygActivatedEmailWorkflowStopsAfterBoundedRetries(t *testing.T) {
	t.Parallel()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	var attempts atomic.Int32
	env.RegisterActivityWithOptions(
		func(context.Context, billingnotifications.SendPaygActivatedInput) error {
			attempts.Add(1)
			return errors.New("email service unavailable")
		},
		activity.RegisterOptions{Name: "SendPaygActivatedEmail"},
	)

	env.ExecuteWorkflow(PaygActivatedEmailWorkflow, billingnotifications.SendPaygActivatedInput{
		EventID:        "<EVENT_ID>",
		OrganizationID: "<ORGANIZATION_ID>",
	})

	require.ErrorContains(t, env.GetWorkflowError(), "send PAYG activated email")
	require.Equal(t, billingEmailRetryMaximumAttempts, attempts.Load())
}

func TestPaygActivatedEmailWorkflowPreservesQueuedAtAcrossRetries(t *testing.T) {
	t.Parallel()
	for _, supplied := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy-input", true: "event-time"}[supplied], func(t *testing.T) {
			t.Parallel()
			var suite testsuite.WorkflowTestSuite
			env := suite.NewTestWorkflowEnvironment()
			started := time.Date(2026, time.January, 10, 12, 0, 0, 0, time.UTC)
			env.SetStartTime(started)
			queuedAt := time.Time{}
			expected := started
			if supplied {
				queuedAt = started.Add(-time.Hour)
				expected = queuedAt
			}
			var attempts atomic.Int32
			env.RegisterActivityWithOptions(func(_ context.Context, input billingnotifications.SendPaygActivatedInput) error {
				require.Equal(t, expected, input.QueuedAt)
				if attempts.Add(1) == 1 {
					return errors.New("temporary lookup failure")
				}
				return nil
			}, activity.RegisterOptions{Name: "SendPaygActivatedEmail"})
			env.ExecuteWorkflow(PaygActivatedEmailWorkflow, billingnotifications.SendPaygActivatedInput{
				OrganizationID: "<ORGANIZATION_ID>", EventID: "<EVENT_ID>", QueuedAt: queuedAt,
			})
			require.NoError(t, env.GetWorkflowError())
			require.EqualValues(t, 2, attempts.Load())
		})
	}
}
