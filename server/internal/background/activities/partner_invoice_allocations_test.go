package activities_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	backgroundrepo "github.com/speakeasy-api/gram/server/internal/background/activities/repo"
	usagerepo "github.com/speakeasy-api/gram/server/internal/usage/repo"
)

func TestPartnerDailyAllocationsWaiveInitialDayAndPreserveTwoMonthlyCycles(t *testing.T) {
	t.Parallel()
	checkMonthlyDailyAllocations(t, "partner_daily_cycles", true)
}

func TestLinkedDailyAllocationsWaiveInitialDayAndPreserveTwoMonthlyCycles(t *testing.T) {
	t.Parallel()
	checkMonthlyDailyAllocations(t, "linked_daily_cycles", false)
}

func checkMonthlyDailyAllocations(t *testing.T, name string, partner bool) {
	t.Helper()
	db, org, stripe, activity := setupAllocationTest(t, name)
	anchor := time.Date(2027, time.December, 31, 13, 17, 0, 0, time.UTC)
	firstEnd := time.Date(2028, time.January, 31, 13, 17, 0, 0, time.UTC)
	end := time.Date(2028, time.February, 29, 13, 17, 0, 0, time.UTC)
	q := usagerepo.New(db)
	customer := pgtype.Text{String: "cus_" + org, Valid: true}
	subscription := pgtype.Text{String: "sub_" + org, Valid: true}
	require.NoError(t, q.CreateStripeBillingMetadataFixture(t.Context(), usagerepo.CreateStripeBillingMetadataFixtureParams{
		OrganizationID:   org,
		StripeCustomerID: customer,
	}))
	_, err := q.ActivatePaygBillingMetadata(t.Context(), usagerepo.ActivatePaygBillingMetadataParams{
		OrganizationID:           org,
		StripeCustomerID:         customer,
		StripeSubscriptionID:     subscription,
		StripeBillingCycleAnchor: pgtype.Timestamptz{Time: anchor, InfinityModifier: pgtype.Finite, Valid: true},
		BillingCycleAnchorDay:    31,
	})
	require.NoError(t, err)
	if partner {
		require.NoError(t, q.InsertOrganizationPromotionApplicationFixture(t.Context(), usagerepo.InsertOrganizationPromotionApplicationFixtureParams{
			OrganizationID:        pgtype.Text{String: org, Valid: true},
			StripePromotionCodeID: "promo_partner",
			StripeSubscriptionID:  subscription,
			RedeemedAt:            pgtype.Timestamptz{Time: anchor, InfinityModifier: pgtype.Finite, Valid: true},
		}))
	}
	// The second webhook can arrive first. The anchor still establishes that its
	// opening day is a renewal boundary, not the first partial day.
	addStripeInvoice(t, db, stripe, org, "in_second", firstEnd, end, "draft", 0)
	now := end.Add(48 * time.Hour)
	checkSourceDays := func(invoiceID string, count int, firstDay string) {
		t.Helper()
		days, queryErr := backgroundrepo.New(db).ListOpenRouterInvoiceSourceDays(t.Context(), backgroundrepo.ListOpenRouterInvoiceSourceDaysParams{
			OrganizationID:   pgtype.Text{String: org, Valid: true},
			StripeInvoiceID:  invoiceID,
			BillableKeyTypes: []string{"chat"},
			Now:              pgtype.Timestamptz{Time: now, InfinityModifier: pgtype.Finite, Valid: true},
		})
		require.NoError(t, queryErr)
		require.Len(t, days, count)
		require.Equal(t, firstDay, days[0].SourceDay.Time.Format(time.DateOnly))
	}
	checkSourceDays("in_second", 29, "2028-01-31")
	cancelSubscription := func() {
		t.Helper()
		rowsAffected, cancelErr := q.DeactivatePaygBillingMetadata(t.Context(), usagerepo.DeactivatePaygBillingMetadataParams{
			OrganizationID:       org,
			StripeCustomerID:     customer,
			StripeSubscriptionID: subscription,
		})
		require.NoError(t, cancelErr)
		require.EqualValues(t, 1, rowsAffected)
	}
	if partner {
		// The redeemed partner anchor survives cancellation even if the first
		// invoice has not arrived to establish the renewal boundary.
		cancelSubscription()
		checkSourceDays("in_second", 29, "2028-01-31")
	}
	addStripeInvoice(t, db, stripe, org, "in_first", anchor, firstEnd, "draft", 0)
	for day := anchor.Truncate(24 * time.Hour); day.Before(end.Truncate(24 * time.Hour)); day = day.AddDate(0, 0, 1) {
		putDailySpend(t, db, org, day, "1.000000")
	}
	require.NoError(t, activity.Do(t.Context(), activities.SettleStripeInvoiceAllocationsArgs{Now: firstEnd.Add(48 * time.Hour)}))
	require.NoError(t, activity.Do(t.Context(), activities.SettleStripeInvoiceAllocationsArgs{Now: now}))
	require.NoError(t, activity.Do(t.Context(), activities.SettleStripeInvoiceAllocationsArgs{Now: now.Add(time.Hour)}))
	rows := listChatAllocationFixtures(t, db, org)
	count := 0
	for _, row := range rows {
		if row.Seq == 1 {
			count++
		}
	}
	require.Equal(t, 59, count) // Jan 1 through Feb 28, including Jan 31 exactly once.
	seen := map[string]bool{}
	for _, row := range rows {
		if row.Seq != 1 {
			continue
		}
		require.NotEqual(t, "2027-12-31:chat", row.SourceKey)
		require.False(t, seen[row.SourceKey])
		seen[row.SourceKey] = true
		if row.SourceKey == "2028-01-31:chat" {
			require.Equal(t, "in_second", row.OriginalInvoiceID.String)
		}
	}
	require.True(t, seen["2028-01-01:chat"])
	require.True(t, seen["2028-01-31:chat"])
	require.True(t, seen["2028-02-28:chat"])
	// Cancellation must not erase the original waiver cutoff before late settlement.
	if !partner {
		cancelSubscription()
	}
	// Existing allocations would otherwise hide a missing renewal boundary on retry.
	checkSourceDays("in_first", 30, "2028-01-01")
	checkSourceDays("in_second", 29, "2028-01-31")
	require.NoError(t, activity.Do(t.Context(), activities.SettleStripeInvoiceAllocationsArgs{Now: now.Add(2 * time.Hour)}))
	require.Len(t, listChatAllocationFixtures(t, db, org), len(rows))
	var cents int64
	for _, item := range stripe.itemInputs {
		cents += item.AmountCents
	}
	require.Equal(t, int64(5900), cents)
}
