package usage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/usage"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	stripeclient "github.com/speakeasy-api/gram/server/internal/thirdparty/stripe"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usage/repo"
)

type demoBillingRepoSpy struct {
	billing.Repository

	mu              sync.Mutex
	topUpCalls      int
	portalCalls     int
	topUpReturnURL  string
	portalReturnURL string
}

func (s *demoBillingRepoSpy) CreateTopUpCheckout(_ context.Context, _, _, _ string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.topUpCalls++
	return s.topUpReturnURL, nil
}

func (s *demoBillingRepoSpy) CreateCustomerSession(_ context.Context, _ string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.portalCalls++
	return s.portalReturnURL, nil
}

type demoSpendCapSchedulerSpy struct {
	mu    sync.Mutex
	calls int
}

func (s *demoSpendCapSchedulerSpy) SetOpenRouterSpendCap(context.Context, string, string, openrouter.KeyType, int, urn.Principal, *string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	return nil
}

type demoTrialStripeClient struct {
	*checkoutStripeClient

	trialSetupCalls int
}

func (c *demoTrialStripeClient) CreateTrialSetupCheckoutSession(context.Context, stripeclient.CreateTrialSetupCheckoutSessionInput) (*stripeclient.CheckoutSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.trialSetupCalls++
	return &stripeclient.CheckoutSession{ID: "cs_trial_demo", ClientSecret: "cs_secret_demo"}, nil
}

func (c *demoTrialStripeClient) GetTrialSetupCheckoutSession(context.Context, string) (*stripeclient.TrialSetupCheckoutSessionState, error) {
	return nil, stripeclient.ErrCheckoutSessionNotFound
}

func (c *demoTrialStripeClient) DetachPaymentMethod(context.Context, string) error {
	return nil
}

func (c *demoTrialStripeClient) SetDefaultPaymentMethod(context.Context, string, string) error {
	return nil
}

func TestDemoOrganizationRefusesMutatingBillingMethods(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	db, err := infra.CloneTestDatabase(t, "usage_demo_refusal")
	require.NoError(t, err)

	_, err = orgrepo.New(db).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          constants.DemoOrganizationID,
		Name:        "Acme Demo Workspace",
		Slug:        "acme-demo",
		WorkosID:    conv.ToPGTextEmpty(""),
		Whitelisted: pgtype.Bool{Bool: false, Valid: true},
	})
	require.NoError(t, err)
	require.NoError(t, orgrepo.New(db).SetAccountType(ctx, orgrepo.SetAccountTypeParams{
		ID:              constants.DemoOrganizationID,
		GramAccountType: string(billing.TierPayg),
	}))

	// Seed billing metadata so Stripe portal, cancel, resume, and spend cap
	// routes would reach Stripe or OpenRouter without a demo organization gate.
	_, err = repo.New(db).StoreStripeCustomer(ctx, repo.StoreStripeCustomerParams{
		OrganizationID:   constants.DemoOrganizationID,
		StripeCustomerID: conv.ToPGText("cus_demo_existing"),
	})
	require.NoError(t, err)
	_, err = repo.New(db).ActivatePaygBillingMetadata(ctx, repo.ActivatePaygBillingMetadataParams{
		StripeSubscriptionID:     conv.ToPGText("sub_demo_existing"),
		StripeBillingCycleAnchor: pgtype.Timestamptz{Time: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC), InfinityModifier: pgtype.Finite, Valid: true},
		BillingCycleAnchorDay:    1,
		OrganizationID:           constants.DemoOrganizationID,
		StripeCustomerID:         conv.ToPGText("cus_demo_existing"),
	})
	require.NoError(t, err)

	stripeSpy := &demoTrialStripeClient{checkoutStripeClient: newCheckoutStripeClient()}
	stripeSpy.subscriptionState = &stripeclient.SubscriptionState{
		ID:                 "sub_demo_existing",
		CustomerID:         "cus_demo_existing",
		Status:             "active",
		CurrentPeriodStart: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
		CurrentPeriodEnd:   time.Date(2026, time.February, 1, 0, 0, 0, 0, time.UTC),
	}
	billingSpy := &demoBillingRepoSpy{
		topUpReturnURL:  "https://billing.example.com/topup",
		portalReturnURL: "https://billing.example.com/portal",
	}
	spendCapSpy := &demoSpendCapSchedulerSpy{}

	siteURL, err := url.Parse("https://app.example.com")
	require.NoError(t, err)
	serverURL, err := url.Parse("https://api.example.com")
	require.NoError(t, err)
	authzEngine := authz.NewEngine(logger, db, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())

	service := &Service{
		tracer:       testenv.NewTracerProvider(t).Tracer("test"),
		logger:       logger,
		authz:        authzEngine,
		serverURL:    serverURL,
		siteURL:      siteURL,
		db:           db,
		repo:         repo.New(db),
		billingRepo:  billingSpy,
		orgRepo:      orgrepo.New(db),
		auditLogger:  audit.NewLogger(),
		openRouter:   openrouter.NewDevelopment(""),
		keyRefresher: spendCapSpy,
		stripeClient: stripeSpy,
		now:          time.Now,
	}

	sessionID := "session-demo-billing"
	email := "visitor@example.com"
	demoCtx := contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
		ActiveOrganizationID: constants.DemoOrganizationID,
		OrganizationSlug:     "acme-demo",
		UserID:               "user_visitor_a",
		Email:                &email,
		SessionID:            &sessionID,
		AccountType:          "demo",
	})
	demoCtx, err = authzEngine.PrepareContext(demoCtx)
	require.NoError(t, err)

	tests := []struct {
		name string
		call func() error
	}{
		{
			name: "createStripeCheckout",
			call: func() error {
				_, err := service.CreateStripeCheckout(demoCtx, &gen.CreateStripeCheckoutPayload{})
				return err
			},
		},
		{
			name: "createTrialPaymentMethodCheckout",
			call: func() error {
				_, err := service.CreateTrialPaymentMethodCheckout(demoCtx, &gen.CreateTrialPaymentMethodCheckoutPayload{})
				return err
			},
		},
		{
			name: "createStripePortalSession",
			call: func() error {
				_, err := service.CreateStripePortalSession(demoCtx, &gen.CreateStripePortalSessionPayload{})
				return err
			},
		},
		{
			name: "cancelStripeSubscription",
			call: func() error {
				_, err := service.CancelStripeSubscription(demoCtx, &gen.CancelStripeSubscriptionPayload{})
				return err
			},
		},
		{
			name: "resumeStripeSubscription",
			call: func() error {
				_, err := service.ResumeStripeSubscription(demoCtx, &gen.ResumeStripeSubscriptionPayload{})
				return err
			},
		},
		{
			name: "createTopUpCheckout",
			call: func() error {
				_, err := service.CreateTopUpCheckout(demoCtx, &gen.CreateTopUpCheckoutPayload{})
				return err
			},
		},
		{
			name: "createCustomerSession",
			call: func() error {
				_, err := service.CreateCustomerSession(demoCtx, &gen.CreateCustomerSessionPayload{})
				return err
			},
		},
		{
			name: "setBillingEmail",
			call: func() error {
				_, err := service.SetBillingEmail(demoCtx, &gen.SetBillingEmailPayload{Email: new("billing@example.com")})
				return err
			},
		},
		{
			name: "setSpendCap",
			call: func() error {
				_, err := service.SetSpendCap(demoCtx, &gen.SetSpendCapPayload{MonthlyCredits: constants.MinimumPaygSpendCapUSD})
				return err
			},
		},
	}

	t.Run("methods", func(t *testing.T) {
		t.Parallel()
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				err := tc.call()
				var oopsErr *oops.ShareableError
				require.ErrorAs(t, err, &oopsErr)
				require.Equal(t, oops.CodeForbidden, oopsErr.Code)
				require.ErrorIs(t, err, authz.ErrReadOnlyOrganization)
			})
		}
	})

	t.Cleanup(func() {
		customerCount, customerInputs, checkoutInputs := stripeSpy.snapshot()
		require.Zero(t, customerCount)
		require.Empty(t, customerInputs)
		require.Empty(t, checkoutInputs)
		require.Empty(t, stripeSpy.updates())
		require.Empty(t, stripeSpy.portalInputs)
		require.Empty(t, stripeSpy.subscriptionUpdates)
		require.Zero(t, stripeSpy.trialSetupCalls)
		require.Zero(t, billingSpy.topUpCalls)
		require.Zero(t, billingSpy.portalCalls)
		require.Zero(t, spendCapSpy.calls)
	})
}

func TestOrdinaryOrganizationAllowsBillingCheckoutAndTopUp(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	billingSpy := &demoBillingRepoSpy{topUpReturnURL: "https://billing.example.com/topup"}
	serverURL, err := url.Parse("https://api.example.com")
	require.NoError(t, err)
	ti.service.billingRepo = billingSpy
	ti.service.serverURL = serverURL

	ctx := ti.context(t, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))

	checkout, err := ti.service.CreateStripeCheckout(ctx, &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	require.NotEmpty(t, checkout.ClientSecret)

	topUpURL, err := ti.service.CreateTopUpCheckout(ctx, &gen.CreateTopUpCheckoutPayload{})
	require.NoError(t, err)
	require.Equal(t, "https://billing.example.com/topup", topUpURL)
	require.Equal(t, 1, billingSpy.topUpCalls)
}

// demoTrialWebhookClient lets a webhook test reach the trial setup Checkout
// path and counts the Stripe lookups it makes.
type demoTrialWebhookClient struct {
	*fakeStripeWebhookClient
	trialSetupLookups atomic.Int32
	trialSetup        func(context.Context, string) (*stripeclient.TrialSetupCheckoutSessionState, error)
}

func (c *demoTrialWebhookClient) CreateTrialSetupCheckoutSession(context.Context, stripeclient.CreateTrialSetupCheckoutSessionInput) (*stripeclient.CheckoutSession, error) {
	return nil, errors.New("not implemented")
}

func (c *demoTrialWebhookClient) GetTrialSetupCheckoutSession(ctx context.Context, id string) (*stripeclient.TrialSetupCheckoutSessionState, error) {
	c.trialSetupLookups.Add(1)
	if c.trialSetup != nil {
		return c.trialSetup(ctx, id)
	}
	return nil, errors.New("stripe trial setup lookup unavailable")
}

func (c *demoTrialWebhookClient) SetDefaultPaymentMethod(context.Context, string, string) error {
	return errors.New("not implemented")
}

func (c *demoTrialWebhookClient) DetachPaymentMethod(context.Context, string) error {
	return errors.New("not implemented")
}

func TestStripeWebhookSkipsDemoOrganizationEvents(t *testing.T) {
	t.Parallel()

	const demoCustomerID = "demo_customer_placeholder"
	tests := []struct {
		name  string
		event stripeclient.WebhookEvent
	}{
		{
			name: "invoice created",
			event: stripeclient.WebhookEvent{
				ID:             "event_demo_invoice",
				Type:           "invoice.created",
				Created:        time.Time{},
				ObjectID:       "invoice_demo_placeholder",
				CustomerID:     demoCustomerID,
				SubscriptionID: "",
			},
		},
		{
			name: "setup checkout completed",
			event: stripeclient.WebhookEvent{
				ID:             "event_demo_setup_checkout",
				Type:           "checkout.session.completed",
				Created:        time.Time{},
				ObjectID:       "checkout_demo_placeholder",
				CustomerID:     demoCustomerID,
				SubscriptionID: "",
			},
		},
		{
			name: "async payment succeeded without subscription",
			event: stripeclient.WebhookEvent{
				ID:             "event_demo_async_succeeded",
				Type:           "checkout.session.async_payment_succeeded",
				Created:        time.Time{},
				ObjectID:       "checkout_demo_placeholder",
				CustomerID:     demoCustomerID,
				SubscriptionID: "",
			},
		},
		{
			name: "async payment failed without subscription",
			event: stripeclient.WebhookEvent{
				ID:             "event_demo_async_failed",
				Type:           "checkout.session.async_payment_failed",
				Created:        time.Time{},
				ObjectID:       "checkout_demo_placeholder",
				CustomerID:     demoCustomerID,
				SubscriptionID: "",
			},
		},
		{
			name: "subscription checkout completed",
			event: stripeclient.WebhookEvent{
				ID:             "event_demo_subscription_checkout",
				Type:           "checkout.session.completed",
				Created:        time.Time{},
				ObjectID:       "checkout_demo_placeholder",
				CustomerID:     demoCustomerID,
				SubscriptionID: "subscription_demo_placeholder",
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			service, db := newStripeWebhookService(t, "customer_placeholder", func(context.Context, *slog.Logger, pgx.Tx, string, *stripeclient.WebhookEvent, *stripeclient.CheckoutSessionState, *stripeclient.InvoiceState) (stripeWebhookResult, error) {
				t.Fatal("handler must not run for the demo organization")
				return stripeWebhookResult{}, nil
			})

			err := orgrepo.New(db).CreateOrganizationMetadata(t.Context(), orgrepo.CreateOrganizationMetadataParams{
				ID:   constants.DemoOrganizationID,
				Name: "Demo Workspace",
				Slug: "demo-workspace",
			})
			require.NoError(t, err)
			err = repo.New(db).CreateStripeBillingMetadataFixture(t.Context(), repo.CreateStripeBillingMetadataFixtureParams{
				OrganizationID:   constants.DemoOrganizationID,
				StripeCustomerID: pgtype.Text{String: demoCustomerID, Valid: true},
			})
			require.NoError(t, err)

			base, ok := service.stripeClient.(*fakeStripeWebhookClient)
			require.True(t, ok)
			client := &demoTrialWebhookClient{fakeStripeWebhookClient: base}
			service.stripeClient = client
			client.invoiceError = errors.New("stripe invoice lookup unavailable")
			client.checkoutError = errors.New("stripe checkout lookup unavailable")
			event := test.event
			client.verify = func(_ []byte, _ string) (*stripeclient.WebhookEvent, error) {
				return &event, nil
			}

			require.Equal(t, http.StatusOK, serveStripeWebhook(service, "{}").Code)
			require.Zero(t, client.invoiceCalls.Load(), "no Stripe invoice lookup for the demo organization")
			require.Zero(t, client.checkoutCalls.Load(), "no Stripe Checkout lookup for the demo organization")
			require.Zero(t, client.trialSetupLookups.Load(), "no Stripe trial setup lookup for the demo organization")
			count, err := repo.New(db).CountStripeWebhookReceiptsFixture(t.Context(), constants.DemoOrganizationID)
			require.NoError(t, err)
			require.Zero(t, count)
		})
	}
}

func TestStripeTrialSetupSkipsCustomerLinkedToDemoDuringLookup(t *testing.T) {
	t.Parallel()

	const customerID = "late_demo_customer_placeholder"
	service, db := newStripeWebhookService(t, "customer_placeholder", func(context.Context, *slog.Logger, pgx.Tx, string, *stripeclient.WebhookEvent, *stripeclient.CheckoutSessionState, *stripeclient.InvoiceState) (stripeWebhookResult, error) {
		t.Fatal("handler must not run for the demo organization")
		return stripeWebhookResult{}, nil
	})
	err := orgrepo.New(db).CreateOrganizationMetadata(t.Context(), orgrepo.CreateOrganizationMetadataParams{
		ID:   constants.DemoOrganizationID,
		Name: "Demo Workspace",
		Slug: "demo-workspace",
	})
	require.NoError(t, err)

	base, ok := service.stripeClient.(*fakeStripeWebhookClient)
	require.True(t, ok)
	client := &demoTrialWebhookClient{fakeStripeWebhookClient: base}
	// The customer is linked to the demo organization while the Stripe lookup
	// is in flight, after the early check found no link.
	client.trialSetup = func(ctx context.Context, id string) (*stripeclient.TrialSetupCheckoutSessionState, error) {
		err := repo.New(db).CreateStripeBillingMetadataFixture(context.WithoutCancel(ctx), repo.CreateStripeBillingMetadataFixtureParams{
			OrganizationID:   constants.DemoOrganizationID,
			StripeCustomerID: pgtype.Text{String: customerID, Valid: true},
		})
		if err != nil {
			return nil, fmt.Errorf("link customer to demo organization: %w", err)
		}
		return &stripeclient.TrialSetupCheckoutSessionState{
			ID:                id,
			Status:            "complete",
			TrialSetup:        true,
			OrganizationID:    constants.DemoOrganizationID,
			UserID:            "user_demo_visitor",
			CustomerID:        customerID,
			SetupIntentStatus: "succeeded",
			PaymentMethodID:   "pm_placeholder",
			CardFingerprint:   "fingerprint_placeholder",
		}, nil
	}
	service.stripeClient = client
	client.verify = func(_ []byte, _ string) (*stripeclient.WebhookEvent, error) {
		return &stripeclient.WebhookEvent{
			ID:             "event_late_demo_setup",
			Type:           "checkout.session.completed",
			Created:        time.Time{},
			ObjectID:       "checkout_late_demo",
			CustomerID:     customerID,
			SubscriptionID: "",
		}, nil
	}

	require.Equal(t, http.StatusOK, serveStripeWebhook(service, "{}").Code)
	require.EqualValues(t, 1, client.trialSetupLookups.Load())
	count, err := repo.New(db).CountStripeWebhookReceiptsFixture(t.Context(), constants.DemoOrganizationID)
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestStripeReceiptReplaySkipsDemoOrganizationRepair(t *testing.T) {
	t.Parallel()

	service, db := newStripeWebhookService(t, "customer_placeholder", nil)
	// A closed pool makes any repair that reaches the database fail.
	db.Close()

	for _, eventType := range []string{"checkout.session.completed", "customer.subscription.deleted"} {
		err := service.repairCommittedStripeLifecycleEvent(t.Context(), service.logger, repo.GetStripeWebhookReceiptRow{
			OrganizationID: constants.DemoOrganizationID,
			EventType:      eventType,
		})
		require.NoError(t, err, eventType)

		err = service.repairCommittedStripeLifecycleEvent(t.Context(), service.logger, repo.GetStripeWebhookReceiptRow{
			OrganizationID: stripeWebhookOrganizationID,
			EventType:      eventType,
		})
		require.Error(t, err, "repair for an ordinary organization reaches the database: %s", eventType)
	}
}
