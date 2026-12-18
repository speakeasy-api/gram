package activities_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/metering"
	"github.com/speakeasy-api/gram/server/internal/metering/chrepo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

func TestActivityEmailSuppressionBeforeAudienceResolution_WeeklyUsageSummary_EmptyAudience(t *testing.T) {
	t.Parallel()
	assertActivityEmailSuppressionBeforeAudienceResolution(t, "weekly_usage_summary", false)
}

func TestActivityEmailSuppressionBeforeAudienceResolution_WeeklyUsageSummary_FailedAudience(t *testing.T) {
	t.Parallel()
	assertActivityEmailSuppressionBeforeAudienceResolution(t, "weekly_usage_summary", true)
}

func TestActivityEmailSuppressionBeforeAudienceResolution_CustomDomain_EmptyAudience(t *testing.T) {
	t.Parallel()
	assertActivityEmailSuppressionBeforeAudienceResolution(t, "custom_domain_unhealthy", false)
}

func TestActivityEmailSuppressionBeforeAudienceResolution_CustomDomain_FailedAudience(t *testing.T) {
	t.Parallel()
	assertActivityEmailSuppressionBeforeAudienceResolution(t, "custom_domain_unhealthy", true)
}

func assertActivityEmailSuppressionBeforeAudienceResolution(t *testing.T, template string, brokenAudience bool) {
	t.Helper()
	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "activity_email_suppression")
	require.NoError(t, err)
	orgID := "org-activity-email-suppression"
	seedCustomDomainAdminRecipient(t, db, orgID)
	err = adminrepo.New(db).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: orgID, Suppressed: true})
	require.NoError(t, err)
	require.NoError(t, testrepo.New(db).ForceSoftDeleteOrganizationUserRelationshipsFixture(ctx, orgID))
	if brokenAudience {
		seedInvalidActivityNotificationPrincipal(t, db, orgID)
	}
	recipients, err := authz.ResolveOrganizationAdminEmails(ctx, db, orgID)
	if brokenAudience {
		require.Error(t, err)
	} else {
		require.NoError(t, err)
		require.Empty(t, recipients)
	}

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	captured := &captureLoopsClient{}
	service := email.NewService(logger, captured, email.NewTemplateIDs(map[string]string{template: "suppression-test-template"}), true, email.WithEligibility(email.NewDatabaseEligibility(db)))
	runTime := time.Date(2026, time.September, 21, 12, 0, 0, 0, time.UTC)
	if template == "weekly_usage_summary" {
		chConn, err := infra.NewClickhouseClient(t)
		require.NoError(t, err)
		require.NoError(t, chrepo.New(chConn).InsertReadings(ctx, []chrepo.ReadingRow{
			weeklyMeterReading(orgID, metering.MeterAgentSessionStorage, 1_000_000, runTime.AddDate(0, 0, -1)),
		}))
		activity := activities.NewWeeklyUsageSummary(logger, db, chConn, service, customDomainTestOrgHosts(t))
		err = activity.Send(ctx, activities.SendWeeklyUsageSummaryArgs{
			Target:  activities.WeeklyUsageSummaryTarget{OrganizationID: orgID, AccountType: string(billing.TierPayg), AnchorDay: 1},
			RunTime: runTime,
		})
		require.NoError(t, err)
	} else {
		activity := activities.NewCustomDomainHealth(logger, db, nil, "custom-domain.example.com", nil, "", service, customDomainTestOrgHosts(t))
		require.NoError(t, activity.NotifyOrgAdmins(ctx, activities.NotifyCustomDomainUnhealthyArgs{
			CustomDomainID: uuid.New(), OrganizationID: orgID, Domain: "test.example.com", Issue: customdomains.HealthIssueDNSNotFound, CheckedAt: runTime,
		}))
	}
	require.Empty(t, captured.Sent())
	require.Contains(t, logs.String(), `"msg":"email suppressed"`)
	require.Contains(t, logs.String(), `"`+string(attr.OrganizationIDKey)+`":"`+orgID+`"`)
	require.Contains(t, logs.String(), `"`+string(attr.EmailTemplateKey)+`":"`+template+`"`)
	require.Contains(t, logs.String(), `"`+string(attr.EmailSuppressionReasonKey)+`":"manual"`)
}

type activityEmailEligibilityFunc func(context.Context, string, email.Template, time.Time) error

func (f activityEmailEligibilityFunc) Check(ctx context.Context, orgID string, template email.Template, queuedAt time.Time) error {
	return f(ctx, orgID, template, queuedAt)
}

func TestActivityEmailEligibilityFailureRemainsRetryable_WeeklyUsageSummary(t *testing.T) {
	t.Parallel()
	assertActivityEmailEligibilityFailureRemainsRetryable(t, "weekly_usage_summary")
}

func TestActivityEmailEligibilityFailureRemainsRetryable_CustomDomain(t *testing.T) {
	t.Parallel()
	assertActivityEmailEligibilityFailureRemainsRetryable(t, "custom_domain_unhealthy")
}

func assertActivityEmailEligibilityFailureRemainsRetryable(t *testing.T, template string) {
	t.Helper()
	failure := errors.New("policy unavailable")
	runTime := time.Date(2026, time.September, 21, 12, 0, 0, 0, time.UTC)
	logger := testenv.NewLogger(t)
	captured := &captureLoopsClient{}
	service := email.NewService(logger, captured, nil, true, email.WithEligibility(activityEmailEligibilityFunc(func(_ context.Context, orgID string, tmpl email.Template, queuedAt time.Time) error {
		require.Equal(t, "org-policy-error", orgID)
		require.Equal(t, email.TemplateKey(template), tmpl.Key())
		require.Equal(t, runTime, queuedAt)
		return failure
	})))
	var err error
	if template == "weekly_usage_summary" {
		activity := activities.NewWeeklyUsageSummary(logger, nil, nil, service, nil)
		err = activity.Send(t.Context(), activities.SendWeeklyUsageSummaryArgs{Target: activities.WeeklyUsageSummaryTarget{OrganizationID: "org-policy-error"}, RunTime: runTime})
	} else {
		activity := activities.NewCustomDomainHealth(logger, nil, nil, "", nil, "", service, nil)
		err = activity.NotifyOrgAdmins(t.Context(), activities.NotifyCustomDomainUnhealthyArgs{OrganizationID: "org-policy-error", CheckedAt: runTime})
	}
	require.ErrorIs(t, err, failure)
	require.Empty(t, captured.Sent())
}

func TestActivityEmailSuppressionAtDispatch_WeeklyUsageSummary(t *testing.T) {
	t.Parallel()
	assertActivityEmailSuppressionAtDispatch(t, "weekly_usage_summary")
}

func TestActivityEmailSuppressionAtDispatch_CustomDomain(t *testing.T) {
	t.Parallel()
	assertActivityEmailSuppressionAtDispatch(t, "custom_domain_unhealthy")
}

func assertActivityEmailSuppressionAtDispatch(t *testing.T, template string) {
	t.Helper()
	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "activity_email_suppression_dispatch")
	require.NoError(t, err)
	orgID := "org-activity-email-suppression-dispatch"
	seedCustomDomainAdminRecipient(t, db, orgID)
	runTime := time.Date(2026, time.September, 21, 12, 0, 0, 0, time.UTC)
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	captured := &captureLoopsClient{}
	checks := 0
	service := email.NewService(logger, captured, email.NewTemplateIDs(map[string]string{template: "suppression-test-template"}), true, email.WithEligibility(activityEmailEligibilityFunc(func(_ context.Context, id string, tmpl email.Template, queuedAt time.Time) error {
		require.Equal(t, orgID, id)
		require.Equal(t, email.TemplateKey(template), tmpl.Key())
		require.Equal(t, runTime, queuedAt)
		checks++
		if checks == 1 {
			return nil
		}
		return email.ErrSuppressed
	})))
	if template == "weekly_usage_summary" {
		chConn, err := infra.NewClickhouseClient(t)
		require.NoError(t, err)
		require.NoError(t, chrepo.New(chConn).InsertReadings(ctx, []chrepo.ReadingRow{
			weeklyMeterReading(orgID, metering.MeterAgentSessionStorage, 1_000_000, runTime.AddDate(0, 0, -1)),
		}))
		activity := activities.NewWeeklyUsageSummary(logger, db, chConn, service, customDomainTestOrgHosts(t))
		err = activity.Send(ctx, activities.SendWeeklyUsageSummaryArgs{
			Target: activities.WeeklyUsageSummaryTarget{OrganizationID: orgID, AccountType: string(billing.TierPayg), AnchorDay: 1}, RunTime: runTime,
		})
		require.NoError(t, err)
	} else {
		activity := activities.NewCustomDomainHealth(logger, db, nil, "custom-domain.example.com", nil, "", service, customDomainTestOrgHosts(t))
		require.NoError(t, activity.NotifyOrgAdmins(ctx, activities.NotifyCustomDomainUnhealthyArgs{
			CustomDomainID: uuid.New(), OrganizationID: orgID, Domain: "test.example.com", Issue: customdomains.HealthIssueDNSNotFound, CheckedAt: runTime,
		}))
	}
	require.Equal(t, 2, checks, "provider admission must recheck policy after the preflight")
	require.Empty(t, captured.Sent())
	require.Contains(t, logs.String(), `"msg":"email suppressed"`)
	require.Contains(t, logs.String(), `"`+string(attr.EmailTemplateKey)+`":"`+template+`"`)
	require.Contains(t, logs.String(), `"`+string(attr.EmailSuppressionReasonKey)+`":"organization_policy"`)
}

// A wildcard principal ID is not a valid concrete user principal. This fixture
// exercises recipient resolution failures without modifying database structure.
func seedInvalidActivityNotificationPrincipal(t *testing.T, db *pgxpool.Pool, organizationID string) {
	t.Helper()
	_, err := usersrepo.New(db).UpsertUser(t.Context(), usersrepo.UpsertUserParams{
		ID: urn.AllUsersPrincipalID, Email: "invalid-principal@example.test", DisplayName: "Invalid principal", PhotoUrl: conv.ToPGTextEmpty(""), Admin: false,
	})
	require.NoError(t, err)
	require.NoError(t, testrepo.New(db).CreateOrganizationUserRelationshipFixture(t.Context(), testrepo.CreateOrganizationUserRelationshipFixtureParams{
		OrganizationID: organizationID, UserID: conv.ToPGText(urn.AllUsersPrincipalID),
	}))
}
