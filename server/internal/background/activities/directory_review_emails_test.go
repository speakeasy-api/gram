package activities_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/directoryreview"
	reviewrepo "github.com/speakeasy-api/gram/server/internal/directoryreview/repo"
	"github.com/speakeasy-api/gram/server/internal/email"
	emailrepo "github.com/speakeasy-api/gram/server/internal/email/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	trialsrepo "github.com/speakeasy-api/gram/server/internal/trials/repo"
)

// mapUnheldAttribute maps an attribute value nobody holds and reconciles, so
// the organization gets one pending source_missing item.
func mapUnheldAttribute(t *testing.T, conn *pgxpool.Pool, organizationID, value string) {
	t.Helper()
	_, err := accessrepo.New(conn).InsertDirectoryAttributeRoleMapping(t.Context(), accessrepo.InsertDirectoryAttributeRoleMappingParams{
		OrganizationID: organizationID, AttributeKey: conv.ToPGText("department"), AttributeValue: conv.ToPGText(value),
		RoleUrn: "role:organization:00000000-0000-0000-0000-000000000001",
	})
	require.NoError(t, err)
	_, err = directoryreview.ReconcileOrganization(t.Context(), conn, organizationID)
	require.NoError(t, err)
}

func TestDirectoryReviewEmails_AnnounceThenRemind(t *testing.T) {
	t.Parallel()

	conn, err := infra.CloneTestDatabase(t, "directory_review_emails")
	require.NoError(t, err)
	organizationID := "org-directory-review-emails"
	adminEmail := seedCustomDomainAdminRecipient(t, conn, organizationID)
	mapUnheldAttribute(t, conn, organizationID, "Sales")
	start := time.Now()

	captured := &captureLoopsClient{sent: nil, failNext: 0}
	sender := activities.NewDirectoryReviewEmails(testenv.NewLogger(t), conn, email.NewService(testenv.NewLogger(t), captured, email.NewTemplateIDs(map[string]string{
		"directory_review_pending": "directory-review-pending-test-id",
	}), true), customDomainTestOrgHosts(t))
	send := func(at time.Time) {
		t.Helper()
		require.NoError(t, sender.Send(t.Context(), activities.SendDirectoryReviewEmailsArgs{Now: at}))
	}

	send(start.Add(5 * time.Minute))
	require.Empty(t, captured.Sent(), "new items wait out the quiet period")

	announcedAt := start.Add(activities.DirectoryReviewEmailQuietPeriod + time.Minute)
	send(announcedAt)
	sent := captured.Sent()
	require.Len(t, sent, 1)
	require.Equal(t, adminEmail, sent[0].Email)
	require.Equal(t, "directory-review-pending-test-id", sent[0].TransactionalID)
	require.NotEmpty(t, sent[0].IdempotencyKey)
	require.Equal(t, map[string]string{
		"organization_name":         "Test Org",
		"summary":                   "1 directory change needs a decision",
		"new_group_count":           "0",
		"new_attribute_value_count": "0",
		"source_missing_count":      "1",
		"review_url":                "https://app.example.com/" + organizationID + "/identity",
		"is_reminder":               "false",
	}, sent[0].DataVariables, "counts only: no attribute values or directory people")

	send(announcedAt.Add(time.Hour))
	require.Len(t, captured.Sent(), 1, "an announced item is not announced again")

	// Weekly reminders while the item stays pending, up to the cap.
	at := announcedAt
	for i := range activities.DirectoryReviewMaxReminders {
		at = at.Add(activities.DirectoryReviewReminderInterval)
		send(at)
		sent = captured.Sent()
		require.Len(t, sent, 2+i)
		require.Equal(t, "true", sent[len(sent)-1].DataVariables["is_reminder"])
		require.NotEqual(t, sent[len(sent)-2].IdempotencyKey, sent[len(sent)-1].IdempotencyKey)
	}
	send(at.Add(activities.DirectoryReviewReminderInterval))
	require.Len(t, captured.Sent(), 1+activities.DirectoryReviewMaxReminders, "reminders stop at the cap")

	// A new item is announced with every pending item counted, and restarts
	// the reminders.
	mapUnheldAttribute(t, conn, organizationID, "Marketing")
	send(time.Now().Add(activities.DirectoryReviewEmailQuietPeriod + time.Minute))
	sent = captured.Sent()
	require.Len(t, sent, 2+activities.DirectoryReviewMaxReminders)
	latest := sent[len(sent)-1].DataVariables
	require.Equal(t, "false", latest["is_reminder"])
	require.Equal(t, "2 directory changes need a decision", latest["summary"])
}

func TestDirectoryReviewEmails_SkipsOrganizationsThatOptedOut(t *testing.T) {
	t.Parallel()

	conn, err := infra.CloneTestDatabase(t, "directory_review_emails_opt_out")
	require.NoError(t, err)
	organizationID := "org-directory-review-emails-off"
	seedCustomDomainAdminRecipient(t, conn, organizationID)
	mapUnheldAttribute(t, conn, organizationID, "Sales")
	_, err = reviewrepo.New(conn).SetDirectoryReviewEmailsDisabled(t.Context(), reviewrepo.SetDirectoryReviewEmailsDisabledParams{
		OrganizationID: organizationID, Disabled: true,
	})
	require.NoError(t, err)

	captured := &captureLoopsClient{sent: nil, failNext: 0}
	sender := activities.NewDirectoryReviewEmails(testenv.NewLogger(t), conn, email.NewService(testenv.NewLogger(t), captured, email.NewTemplateIDs(map[string]string{
		"directory_review_pending": "directory-review-pending-test-id",
	}), true), customDomainTestOrgHosts(t))
	require.NoError(t, sender.Send(t.Context(), activities.SendDirectoryReviewEmailsArgs{Now: time.Now().Add(time.Hour)}))
	require.Empty(t, captured.Sent())
}

func TestDirectoryReviewEmails_SuppressedRetryRetiresEmailOnly(t *testing.T) {
	t.Parallel()
	conn, err := infra.CloneTestDatabase(t, "directory_review_suppressed_retry")
	require.NoError(t, err)
	organizationID := "org-directory-review-suppressed-retry"
	seedCustomDomainAdminRecipient(t, conn, organizationID)
	mapUnheldAttribute(t, conn, organizationID, "First")
	captured := &captureLoopsClient{sent: nil, failNext: 1}
	emails := email.NewService(testenv.NewLogger(t), captured, email.NewTemplateIDs(map[string]string{
		"directory_review_pending": "directory-review-pending-test-id",
	}), true, email.WithEligibility(email.NewDatabaseEligibility(conn)))
	sender := activities.NewDirectoryReviewEmails(testenv.NewLogger(t), conn, emails, customDomainTestOrgHosts(t))
	args := activities.SendDirectoryReviewEmailsArgs{Now: time.Now().Add(time.Hour)}
	require.Error(t, sender.Send(t.Context(), args), "provider failures remain retryable")

	err = adminrepo.New(conn).SetOrganizationEmailSuppression(t.Context(), adminrepo.SetOrganizationEmailSuppressionParams{ID: organizationID, Suppressed: true})
	require.NoError(t, err)
	// Concurrent retries must consume suppressed work without recording delivery.
	errs := make(chan error, 4)
	for range 4 {
		go func() { errs <- sender.Send(t.Context(), args) }()
	}
	for range 4 {
		require.NoError(t, <-errs)
	}
	require.Empty(t, captured.Sent())
	assertDirectoryReviewSuppressionPreservesState(t, conn, organizationID)
	pending, err := reviewrepo.New(conn).CountPendingDirectoryReviewItems(t.Context(), organizationID)
	require.NoError(t, err)
	require.EqualValues(t, 1, pending)

	err = adminrepo.New(conn).SetOrganizationEmailSuppression(t.Context(), adminrepo.SetOrganizationEmailSuppressionParams{ID: organizationID, Suppressed: false})
	require.NoError(t, err)
	require.NoError(t, sender.Send(t.Context(), args))
	require.Empty(t, captured.Sent(), "lifting suppression must not replay the old announcement")

	mapUnheldAttribute(t, conn, organizationID, "Second")
	require.NoError(t, sender.Send(t.Context(), args))
	sent := captured.Sent()
	require.Len(t, sent, 1)
	require.Equal(t, "1", sent[0].DataVariables["source_missing_count"], "fresh notifications exclude retired items")
	pending, err = reviewrepo.New(conn).CountPendingDirectoryReviewItems(t.Context(), organizationID)
	require.NoError(t, err)
	require.EqualValues(t, 2, pending, "both decisions remain pending")
}

func TestDirectoryReviewEmails_SuppressionRetiresReminders(t *testing.T) {
	t.Parallel()
	conn, err := infra.CloneTestDatabase(t, "directory_review_suppressed_reminder")
	require.NoError(t, err)
	organizationID := "org-directory-review-suppressed-reminder"
	seedCustomDomainAdminRecipient(t, conn, organizationID)
	mapUnheldAttribute(t, conn, organizationID, "First")
	captured := &captureLoopsClient{sent: nil, failNext: 0}
	emails := email.NewService(testenv.NewLogger(t), captured, email.NewTemplateIDs(map[string]string{
		"directory_review_pending": "directory-review-pending-test-id",
	}), true, email.WithEligibility(email.NewDatabaseEligibility(conn)))
	sender := activities.NewDirectoryReviewEmails(testenv.NewLogger(t), conn, emails, customDomainTestOrgHosts(t))
	announcedAt := time.Now().Add(time.Hour)
	require.NoError(t, sender.Send(t.Context(), activities.SendDirectoryReviewEmailsArgs{Now: announcedAt}))
	require.Len(t, captured.Sent(), 1)
	err = adminrepo.New(conn).SetOrganizationEmailSuppression(t.Context(), adminrepo.SetOrganizationEmailSuppressionParams{ID: organizationID, Suppressed: true})
	require.NoError(t, err)
	due := activities.SendDirectoryReviewEmailsArgs{Now: announcedAt.Add(activities.DirectoryReviewReminderInterval)}
	require.NoError(t, sender.Send(t.Context(), due))
	err = adminrepo.New(conn).SetOrganizationEmailSuppression(t.Context(), adminrepo.SetOrganizationEmailSuppressionParams{ID: organizationID, Suppressed: false})
	require.NoError(t, err)
	require.NoError(t, sender.Send(t.Context(), due))
	require.Len(t, captured.Sent(), 1, "suppressed reminders never replay")
	state, err := reviewrepo.New(conn).GetDirectoryReviewOrgState(t.Context(), organizationID)
	require.NoError(t, err)
	require.Zero(t, state.RemindersSent)
}

type directoryReviewEligibilityFunc func(context.Context, string, email.Template, time.Time) error

func (f directoryReviewEligibilityFunc) Check(ctx context.Context, organizationID string, template email.Template, queuedAt time.Time) error {
	return f(ctx, organizationID, template, queuedAt)
}

func TestDirectoryReviewEmails_SuppressionAtDispatchDoesNotRecordDelivery(t *testing.T) {
	t.Parallel()
	conn, err := infra.CloneTestDatabase(t, "directory_review_suppressed_dispatch")
	require.NoError(t, err)
	organizationID := "org-directory-review-suppressed-dispatch"
	seedCustomDomainAdminRecipient(t, conn, organizationID)
	mapUnheldAttribute(t, conn, organizationID, "First")
	captured := &captureLoopsClient{sent: nil, failNext: 0}
	checks := 0
	policy := directoryReviewEligibilityFunc(func(ctx context.Context, id string, template email.Template, queuedAt time.Time) error {
		checks++
		require.Equal(t, organizationID, id)
		require.False(t, queuedAt.IsZero())
		// The candidate was already read when suppression takes effect.
		err := adminrepo.New(conn).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: id, Suppressed: true})
		if err != nil {
			return fmt.Errorf("suppress organization email: %w", err)
		}
		if err := email.NewDatabaseEligibility(conn).Check(ctx, id, template, queuedAt); err != nil {
			return fmt.Errorf("check directory review email eligibility: %w", err)
		}
		return nil
	})
	emails := email.NewService(testenv.NewLogger(t), captured, email.NewTemplateIDs(map[string]string{
		"directory_review_pending": "directory-review-pending-test-id",
	}), true, email.WithEligibility(policy))
	sender := activities.NewDirectoryReviewEmails(testenv.NewLogger(t), conn, emails, customDomainTestOrgHosts(t))
	require.NoError(t, sender.Send(t.Context(), activities.SendDirectoryReviewEmailsArgs{Now: time.Now().Add(time.Hour)}))
	require.Equal(t, 1, checks)
	require.Empty(t, captured.Sent())
	assertDirectoryReviewSuppressionPreservesState(t, conn, organizationID)
}

func TestDirectoryReviewEmails_SuppressedWithoutRecipientsNeverRecordsDelivery_EmptyAudience(t *testing.T) {
	t.Parallel()
	assertDirectoryReviewSuppressedWithoutRecipientsNeverRecordsDelivery(t, false)
}

func TestDirectoryReviewEmails_SuppressedWithoutRecipientsNeverRecordsDelivery_FailedAudience(t *testing.T) {
	t.Parallel()
	assertDirectoryReviewSuppressedWithoutRecipientsNeverRecordsDelivery(t, true)
}

func assertDirectoryReviewSuppressedWithoutRecipientsNeverRecordsDelivery(t *testing.T, brokenResolution bool) {
	t.Helper()
	conn, err := infra.CloneTestDatabase(t, "directory_review_suppressed_empty")
	require.NoError(t, err)
	organizationID := "org-directory-review-suppressed-empty"
	seedCustomDomainAdminRecipient(t, conn, organizationID)
	err = adminrepo.New(conn).SetOrganizationEmailSuppression(t.Context(), adminrepo.SetOrganizationEmailSuppressionParams{ID: organizationID, Suppressed: true})
	require.NoError(t, err)
	// This item postdates the cutoff, so it still reaches the send preflight.
	mapUnheldAttribute(t, conn, organizationID, "First")
	require.NoError(t, testrepo.New(conn).ForceSoftDeleteOrganizationUserRelationshipsFixture(t.Context(), organizationID))
	if brokenResolution {
		seedInvalidActivityNotificationPrincipal(t, conn, organizationID)
	}
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	captured := &captureLoopsClient{sent: nil, failNext: 0}
	emails := email.NewService(testenv.NewLogger(t), captured, email.NewTemplateIDs(map[string]string{
		"directory_review_pending": "directory-review-pending-test-id",
	}), true, email.WithEligibility(email.NewDatabaseEligibility(conn)))
	sender := activities.NewDirectoryReviewEmails(logger, conn, emails, customDomainTestOrgHosts(t))
	require.NoError(t, sender.Send(t.Context(), activities.SendDirectoryReviewEmailsArgs{Now: time.Now().Add(time.Hour)}))
	require.Empty(t, captured.Sent())
	require.Contains(t, logs.String(), `"msg":"email suppressed"`)
	require.Contains(t, logs.String(), `"`+string(attr.OrganizationIDKey)+`":"`+organizationID+`"`)
	require.Contains(t, logs.String(), `"`+string(attr.EmailTemplateKey)+`":"directory_review_pending"`)
	require.Contains(t, logs.String(), `"`+string(attr.EmailSuppressionReasonKey)+`":"manual"`)
	assertDirectoryReviewSuppressionPreservesState(t, conn, organizationID)
}

func assertDirectoryReviewSuppressionPreservesState(t *testing.T, db *pgxpool.Pool, organizationID string) {
	t.Helper()
	state, err := reviewrepo.New(db).GetDirectoryReviewOrgState(t.Context(), organizationID)
	require.NoError(t, err)
	require.False(t, state.LastEmailedAt.Valid)
	require.False(t, state.EmailsDisabledAt.Valid)
	require.Zero(t, state.RemindersSent)
	pending, err := reviewrepo.New(db).CountPendingDirectoryReviewItems(t.Context(), organizationID)
	require.NoError(t, err)
	require.EqualValues(t, 1, pending)
	notified, err := testrepo.New(db).CountNotifiedPendingDirectoryReviewItemsFixture(t.Context(), organizationID)
	require.NoError(t, err)
	require.Zero(t, notified, "suppression must not claim delivery")
}

func TestDirectoryReviewEmailsSingleConnectionCommitsAnnouncementAndReminder(t *testing.T) {
	t.Parallel()

	db, err := infra.CloneTestDatabase(t, "directory_review_single_connection")
	require.NoError(t, err)
	orgID := "org-directory-single-connection"
	seedCustomDomainAdminRecipient(t, db, orgID)
	mapUnheldAttribute(t, db, orgID, "Sales")
	config := db.Config()
	config.MaxConns = 1
	single, err := pgxpool.NewWithConfig(t.Context(), config)
	require.NoError(t, err)
	defer single.Close()
	captured := &captureLoopsClient{}
	emails := email.NewService(testenv.NewLogger(t), captured, email.NewTemplateIDs(map[string]string{
		"directory_review_pending": "directory-review-pending-test-id",
	}), true, email.WithEligibility(email.NewDatabaseEligibility(single)))
	activity := activities.NewDirectoryReviewEmails(testenv.NewLogger(t), single, emails, customDomainTestOrgHosts(t))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	announcedAt := time.Now().UTC().Add(activities.DirectoryReviewEmailQuietPeriod + time.Minute)
	require.NoError(t, activity.Send(ctx, activities.SendDirectoryReviewEmailsArgs{Now: announcedAt}))
	require.Len(t, captured.Sent(), 1)
	state, err := reviewrepo.New(single).GetDirectoryReviewOrgState(ctx, orgID)
	require.NoError(t, err)
	require.True(t, state.LastEmailedAt.Valid)
	require.WithinDuration(t, announcedAt, state.LastEmailedAt.Time, time.Microsecond)
	candidates, err := reviewrepo.New(single).ListDirectoryReviewEmailCandidates(ctx)
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.Zero(t, candidates[0].UnannouncedCount, "announcement writes commit in admission transaction")
	require.NoError(t, activity.Send(ctx, activities.SendDirectoryReviewEmailsArgs{Now: announcedAt.Add(time.Hour)}))
	require.Len(t, captured.Sent(), 1, "committed bookkeeping prevents reannouncement")
	remindedAt := announcedAt.Add(activities.DirectoryReviewReminderInterval)
	require.NoError(t, activity.Send(ctx, activities.SendDirectoryReviewEmailsArgs{Now: remindedAt}))
	require.Len(t, captured.Sent(), 2)
	state, err = reviewrepo.New(single).GetDirectoryReviewOrgState(ctx, orgID)
	require.NoError(t, err)
	require.EqualValues(t, 1, state.RemindersSent)
	require.WithinDuration(t, remindedAt, state.LastEmailedAt.Time, time.Microsecond)
}

func TestDirectoryReviewEmailsLegacyConversionFiltersBeforeCounting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "directory_legacy_conversion")
	require.NoError(t, err)
	const org = "org-legacy-conversion"
	seedCustomDomainAdminRecipient(t, db, org)
	mapUnheldAttribute(t, db, org, "Before")
	converted, err := emailrepo.New(db).GetEmailObservationTimeFixture(ctx)
	require.NoError(t, err)
	require.NoError(t, trialsrepo.New(db).InsertTrialFixture(ctx, trialsrepo.InsertTrialFixtureParams{
		OrganizationID: org, Tier: "enterprise", CreatedAt: conv.ToPGTimestamptz(converted.Time.Add(-48 * time.Hour)), EndsAt: conv.ToPGTimestamptz(converted.Time.Add(-24 * time.Hour)), DemotedAt: conv.ToPGTimestamptz(converted.Time.Add(-time.Hour)), ConvertedAt: converted,
	}))
	// Model a conversion predating the cutoff trigger.
	require.NoError(t, emailrepo.New(db).ClearEmailSuppressionCutoffFixture(ctx, org))
	mapUnheldAttribute(t, db, org, "After")
	queries := reviewrepo.New(db)
	items, err := queries.ListPendingDirectoryReviewItems(ctx, org)
	require.NoError(t, err)
	require.Len(t, items, 2)
	candidates, err := queries.ListDirectoryReviewEmailCandidates(ctx)
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.ElementsMatch(t, []any{items[1].ID}, candidates[0].UnannouncedIds)
	captured := &captureLoopsClient{sent: nil, failNext: 0}
	emails := email.NewService(testenv.NewLogger(t), captured, email.NewTemplateIDs(map[string]string{"directory_review_pending": "directory-review-pending-test-id"}), true, email.WithEligibility(email.NewDatabaseEligibility(db)))
	sender := activities.NewDirectoryReviewEmails(testenv.NewLogger(t), db, emails, customDomainTestOrgHosts(t))
	require.NoError(t, sender.Send(ctx, activities.SendDirectoryReviewEmailsArgs{Now: time.Now().Add(time.Hour)}))
	require.Len(t, captured.Sent(), 1)
	require.Equal(t, "1", captured.Sent()[0].DataVariables["source_missing_count"])
	pending, err := queries.CountPendingDirectoryReviewItems(ctx, org)
	require.NoError(t, err)
	require.EqualValues(t, 2, pending)
}
