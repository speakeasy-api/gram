package background

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
)

func TestScheduledCustomDomainHealthCheckWorkflowID(t *testing.T) {
	t.Parallel()

	domainID := uuid.MustParse("019c1a55-c04e-7b95-a840-b5054b457e27")
	require.Equal(
		t,
		"v1:custom-domain-health:2026-07-21:019c1a55-c04e-7b95-a840-b5054b457e27",
		scheduledCustomDomainHealthCheckWorkflowID("2026-07-21", domainID),
	)
}

func TestManualCustomDomainHealthCheckWorkflowIDIsUnique(t *testing.T) {
	t.Parallel()

	domainID := uuid.MustParse("019c1a55-c04e-7b95-a840-b5054b457e27")
	first := manualCustomDomainHealthCheckWorkflowID(domainID)
	second := manualCustomDomainHealthCheckWorkflowID(domainID)

	require.NotEqual(t, first, second)
	require.Contains(t, first, "v1:custom-domain-health:manual:"+domainID.String()+":")
}

func TestCustomDomainNotifyWorkflowID(t *testing.T) {
	t.Parallel()

	domainID := uuid.MustParse("019c1a55-c04e-7b95-a840-b5054b457e27")
	checkedAt := time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC)
	require.Equal(
		t,
		"v1:custom-domain-unhealthy-notify:019c1a55-c04e-7b95-a840-b5054b457e27:1784635200000000",
		customDomainNotifyWorkflowID(domainID, checkedAt),
	)
}

func TestCustomDomainHealthCheckWorkflowDispatchesDetachedNotification(t *testing.T) {
	t.Parallel()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	domainID := uuid.MustParse("019c1a55-c04e-7b95-a840-b5054b457e27")

	healthCheckCalls := 0
	env.RegisterActivityWithOptions(
		func(_ context.Context, input activities.CheckCustomDomainHealthArgs) (activities.NotifyCustomDomainUnhealthyArgs, error) {
			healthCheckCalls++
			return activities.NotifyCustomDomainUnhealthyArgs{
				CustomDomainID: input.CustomDomainID,
				OrganizationID: input.OrganizationID,
				Domain:         "unhealthy.example.com",
				Issue:          customdomains.HealthIssueDNSNotFound,
				CheckedAt:      input.CheckedAt,
			}, nil
		},
		activity.RegisterOptions{Name: "CheckCustomDomainHealth"},
	)

	env.RegisterWorkflow(CustomDomainUnhealthyNotifyWorkflow)
	env.OnWorkflow(CustomDomainUnhealthyNotifyWorkflow, mock.Anything, mock.MatchedBy(func(args activities.NotifyCustomDomainUnhealthyArgs) bool {
		return args.CustomDomainID == domainID &&
			args.OrganizationID == "test-organization" &&
			args.Domain == "unhealthy.example.com" &&
			args.Issue == customdomains.HealthIssueDNSNotFound &&
			!args.CheckedAt.IsZero()
	})).Return(nil).Once()

	env.ExecuteWorkflow(CustomDomainHealthCheckWorkflow, CustomDomainHealthCheckParams{
		CustomDomainID: domainID,
		OrganizationID: "test-organization",
	})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	require.Equal(t, 1, healthCheckCalls)
	env.AssertExpectations(t)
}

func TestCustomDomainUnhealthyNotifyWorkflowRetriesDelivery(t *testing.T) {
	t.Parallel()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	domainID := uuid.MustParse("019c1a55-c04e-7b95-a840-b5054b457e27")
	checkedAt := time.Date(2026, 7, 21, 12, 0, 0, 0, time.UTC)

	notificationCalls := 0
	env.RegisterActivityWithOptions(
		func(_ context.Context, input activities.NotifyCustomDomainUnhealthyArgs) error {
			notificationCalls++
			require.Equal(t, domainID, input.CustomDomainID)
			require.Equal(t, "test-organization", input.OrganizationID)
			require.Equal(t, "unhealthy.example.com", input.Domain)
			require.Equal(t, customdomains.HealthIssueDNSNotFound, input.Issue)
			if notificationCalls == 1 {
				return errors.New("temporary email transport failure")
			}
			return nil
		},
		activity.RegisterOptions{Name: "NotifyCustomDomainUnhealthy"},
	)

	env.ExecuteWorkflow(CustomDomainUnhealthyNotifyWorkflow, activities.NotifyCustomDomainUnhealthyArgs{
		CustomDomainID: domainID,
		OrganizationID: "test-organization",
		Domain:         "unhealthy.example.com",
		Issue:          customdomains.HealthIssueDNSNotFound,
		CheckedAt:      checkedAt,
	})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	require.Equal(t, 2, notificationCalls)
}

func TestCustomDomainHealthSweepWorkflowSweepsLegacyResourcesBeforeOrphanScan(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		legacyErr error
	}{
		{name: "legacy_sweep_succeeds", legacyErr: nil},
		{name: "legacy_sweep_fails_orphan_scan_still_runs", legacyErr: errors.New("list managed ingresses failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var suite testsuite.WorkflowTestSuite
			env := suite.NewTestWorkflowEnvironment()
			var order []string
			env.RegisterActivityWithOptions(
				func(context.Context, activities.ListCustomDomainsForHealthCheckArgs) ([]activities.CustomDomainHealthCheckTarget, error) {
					return nil, nil
				},
				activity.RegisterOptions{Name: "ListCustomDomainsForHealthCheck"},
			)
			env.RegisterActivityWithOptions(
				func(context.Context) (activities.SweepLegacyCustomDomainResourcesResult, error) {
					order = append(order, "legacy")
					return activities.SweepLegacyCustomDomainResourcesResult{Dispatched: 1}, tc.legacyErr
				},
				activity.RegisterOptions{Name: "SweepLegacyCustomDomainResources"},
			)
			env.RegisterActivityWithOptions(
				func(context.Context) error {
					order = append(order, "orphans")
					return nil
				},
				activity.RegisterOptions{Name: "FindOrphanCustomDomainResources"},
			)

			env.ExecuteWorkflow(CustomDomainHealthSweepWorkflow, CustomDomainHealthSweepParams{AfterID: uuid.Nil, CheckDate: "2026-07-21"})

			require.True(t, env.IsWorkflowCompleted())
			if tc.legacyErr != nil {
				require.Error(t, env.GetWorkflowError())
				require.Contains(t, env.GetWorkflowError().Error(), "sweep legacy custom domain resources")
				require.Equal(t, "legacy", order[0])
				require.Equal(t, "orphans", order[len(order)-1])
				return
			}
			require.NoError(t, env.GetWorkflowError())
			require.Equal(t, []string{"legacy", "orphans"}, order)
		})
	}
}
