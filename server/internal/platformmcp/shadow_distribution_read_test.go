package platformmcp

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
)

func TestAggregateAdmissionStateUsesMostRestrictiveResult(t *testing.T) {
	t.Parallel()

	require.Equal(t, admission.StateCovered, aggregateAdmissionState(admission.StateEmptyAudience, admission.StateCovered))
	require.Equal(t, admission.StateCovered, aggregateAdmissionState(admission.StateNotRequired, admission.StateCovered))
	require.Equal(t, admission.StateApprovalRequired, aggregateAdmissionState(admission.StateCovered, admission.StateApprovalRequired))
}

func TestUnavailableDistributionAdmissionIsIncompleteAndBounded(t *testing.T) {
	t.Parallel()

	checkedAt := time.Date(2026, time.September, 10, 1, 2, 3, 0, time.UTC)
	result := unavailableDistributionAdmission(func() time.Time { return checkedAt })

	require.Equal(t, DistributionAdmissionUnavailable, result.State)
	require.Equal(t, admission.MissingAudienceCounts{Everyone: 0, Roles: 0, Groups: 0, Attributes: 0, Users: 0}, result.MissingAudienceCounts)
	require.Equal(t, checkedAt.Format(time.RFC3339Nano), result.CheckedAt)
	require.False(t, result.Complete)
}

type stubDistributionAdmissionReader struct {
	plugin             DistributionAdmission
	target             DistributionAdmission
	pluginCalls        *int
	targetCalls        *int
	notApplicableCalls *int
}

func (s stubDistributionAdmissionReader) ForPlugin(_ context.Context, _ string, _, _ uuid.UUID) DistributionAdmission {
	if s.pluginCalls != nil {
		*s.pluginCalls++
	}
	return s.plugin
}

func (s stubDistributionAdmissionReader) ForTarget(_ context.Context, _ string, _ uuid.UUID, _ string) DistributionAdmission {
	if s.targetCalls != nil {
		*s.targetCalls++
	}
	return s.target
}

// ForPluginTarget is counted as a target read: the stub has one target state.
func (s stubDistributionAdmissionReader) ForPluginTarget(ctx context.Context, organizationID string, projectID, _ uuid.UUID, targetURL string) DistributionAdmission {
	return s.ForTarget(ctx, organizationID, projectID, targetURL)
}

func (s stubDistributionAdmissionReader) NotApplicable(_ context.Context, _ string, _ uuid.UUID) DistributionAdmission {
	if s.notApplicableCalls != nil {
		*s.notApplicableCalls++
	}
	return DistributionAdmission{State: DistributionAdmissionNotApplicable, MissingAudienceCounts: admission.MissingAudienceCounts{Everyone: 0, Roles: 0, Groups: 0, Attributes: 0, Users: 0}, CheckedAt: "2026-09-10T00:00:00Z", Complete: true}
}
