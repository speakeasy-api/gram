package admin

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	trialsrepo "github.com/speakeasy-api/gram/server/internal/trials/repo"
	usagerepo "github.com/speakeasy-api/gram/server/internal/usage/repo"
	"github.com/stretchr/testify/require"
)

func TestBillingLifecycleSameTierAcceptedSources(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"trial", "billing"} {
		for _, state := range []string{"warning_pending", "purge_in_progress", "purged"} {
			t.Run(source+"/"+state, func(t *testing.T) {
				t.Parallel()
				ctx, _, db := newTestAdminService(t)
				org := "org_same_tier_placeholder"
				tier := "enterprise"
				if source == "billing" {
					tier = "payg"
				}
				seedOrg(t, ctx, db, orgFixture{id: org, name: "Lifecycle", slug: "same-tier", accountType: tier})
				encoded, err := json.Marshal(OrganizationLifecycleState{State: state, Generation: 7, Eligible: true, EpisodeID: "warning"})
				require.NoError(t, err)
				_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: 7, State: encoded})
				require.NoError(t, err)
				if source == "trial" {
					_, err = trialsrepo.New(db).RestoreOrganizationFromTrial(ctx, trialsrepo.RestoreOrganizationFromTrialParams{OrganizationID: org, AccountType: tier})
				} else {
					err = usagerepo.New(db).ActivatePaygOrganization(ctx, org)
				}
				if state == "warning_pending" {
					require.NoError(t, err)
				} else {
					require.Error(t, err)
				}
				tx := testenv.BeginTx(t, ctx, db)
				after, err := GetOrganizationLifecycleTx(ctx, tx, org)
				require.NoError(t, err)
				if state == "warning_pending" {
					require.EqualValues(t, 8, after.Generation)
					require.False(t, after.Eligible)
					require.Equal(t, "active", after.State)
				} else {
					require.EqualValues(t, 7, after.Generation)
					require.Equal(t, state, after.State)
				}
			})
		}
	}
}

func TestBillingLifecycleStalePolarDowngrade(t *testing.T) {
	t.Parallel()
	for _, tier := range []string{"payg", "enterprise"} {
		t.Run(tier, func(t *testing.T) {
			t.Parallel()
			ctx, _, db := newTestAdminService(t)
			org := "org_stale_polar_placeholder"
			seedOrg(t, ctx, db, orgFixture{id: org, name: "Lifecycle", slug: "polar", accountType: tier})
			encoded, err := json.Marshal(OrganizationLifecycleState{State: "active", Generation: 7})
			require.NoError(t, err)
			_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: 7, State: encoded})
			require.NoError(t, err)
			_, err = orgrepo.New(db).SetAccountTypeIfUnchanged(ctx, orgrepo.SetAccountTypeIfUnchangedParams{ID: org, GramAccountType: "free", PreviousAccountType: "pro"})
			require.ErrorIs(t, err, pgx.ErrNoRows)
			metadata, err := orgrepo.New(db).GetOrganizationMetadata(ctx, org)
			require.NoError(t, err)
			require.Equal(t, tier, metadata.GramAccountType)
			tx := testenv.BeginTx(t, ctx, db)
			after, err := GetOrganizationLifecycleTx(ctx, tx, org)
			require.NoError(t, err)
			require.EqualValues(t, 7, after.Generation)
		})
	}
}

func TestBillingLifecycleTrialChangesRejectedDuringPurge(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"convert", "extend", "change-date"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			ctx, svc, db, _ := newRearmService(t)
			org := "org_trial_purge_placeholder"
			seedOrg(t, ctx, db, orgFixture{id: org, name: "Lifecycle", slug: "trial-purge", accountType: "enterprise", whitelisted: true})
			seedTrial(t, ctx, db, trialFixture{orgID: org, tier: "enterprise", endsAt: time.Now().UTC().Add(time.Hour)})
			before := readTrial(t, ctx, db, org)
			encoded, err := json.Marshal(OrganizationLifecycleState{State: "purge_in_progress", Generation: 7})
			require.NoError(t, err)
			_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: 7, State: encoded})
			require.NoError(t, err)
			switch action {
			case "convert":
				_, err = svc.MarkEnterpriseTrialConverted(ctx, &gen.MarkEnterpriseTrialConvertedPayload{ID: org})
			case "extend":
				_, err = svc.ExtendTrial(ctx, &gen.ExtendTrialPayload{ID: org, Days: 1})
			default:
				_, err = svc.ChangeTrialEndDate(ctx, &gen.ChangeTrialEndDatePayload{ID: org, EndsAt: time.Now().UTC().Add(48 * time.Hour).Format(time.RFC3339)})
			}
			require.Error(t, err)
			require.Equal(t, before, readTrial(t, ctx, db, org))
		})
	}
}

func TestBillingLifecycleExistingPaygSubscriptionLink(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"warning_pending", "purge_in_progress"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			ctx, svc, db := newTestAdminService(t)
			org := "org_link_lifecycle_placeholder"
			fake := enableStripeCustomerLookup(svc)
			fake.subscriptionByID = subscriptionFor("cus_lifecycle_placeholder", "sub_lifecycle_placeholder", time.Now().UTC())
			seedPaygCustomer(t, ctx, db, org, "link-lifecycle", "cus_lifecycle_placeholder")
			encoded, err := json.Marshal(OrganizationLifecycleState{State: state, Generation: 7, Eligible: true, EpisodeID: "warning"})
			require.NoError(t, err)
			_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: 7, State: encoded})
			require.NoError(t, err)
			payload := &gen.SetStripeSubscriptionPayload{OrganizationID: org, StripeSubscriptionID: "sub_lifecycle_placeholder"}
			_, err = svc.SetStripeSubscription(ctx, payload)
			if state == "warning_pending" {
				require.NoError(t, err)
				_, err = svc.SetStripeSubscription(ctx, payload)
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			metadata, err := usagerepo.New(db).GetBillingMetadata(ctx, org)
			require.NoError(t, err)
			tx := testenv.BeginTx(t, ctx, db)
			after, err := GetOrganizationLifecycleTx(ctx, tx, org)
			require.NoError(t, err)
			if state == "warning_pending" {
				require.True(t, metadata.StripeSubscriptionID.Valid)
				require.EqualValues(t, 8, after.Generation, "same-identity retry does not advance lifecycle")
			} else {
				require.False(t, metadata.StripeSubscriptionID.Valid)
				require.EqualValues(t, 7, after.Generation)
			}
		})
	}
}
