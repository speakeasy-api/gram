package usage

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/usage"
	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	audittestrepo "github.com/speakeasy-api/gram/server/internal/audit/audittest/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/outbox/events"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	featurerepo "github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	openrouterrepo "github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
	stripeclient "github.com/speakeasy-api/gram/server/internal/thirdparty/stripe"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	trialsrepo "github.com/speakeasy-api/gram/server/internal/trials/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usage/repo"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

type checkoutStripeClient struct {
	mu sync.Mutex

	customers                map[string]*stripeclient.Customer
	checkoutResults          map[string]checkoutStripeResult
	customerInputs           []stripeclient.CreateCustomerInput
	customerUpdates          []stripeclient.UpdateCustomerInput
	customerUpdateError      error
	checkoutInputs           []stripeclient.CreateCheckoutSessionInput
	customerError            error
	checkoutError            error
	afterCheckoutCreate      func()
	expireCheckoutError      error
	beforeCheckoutExpire     func(string)
	expiredCheckoutIDs       []string
	checkoutState            *stripeclient.CheckoutSessionState
	checkoutGetErr           error
	beforeCheckoutRead       func() error
	subscriptionState        *stripeclient.SubscriptionState
	subscriptionReadError    error
	subscriptionReadOptions  []stripeclient.GetSubscriptionOption
	subscriptionUpdateError  error
	subscriptionUpdates      []stripeclient.SetSubscriptionCancelAtPeriodEndInput
	afterSubscriptionUpdate  func()
	portalInputs             []stripeclient.CreatePortalSessionInput
	portalError              error
	portalCustomerIDOverride string
	publishableKey           string
}

type checkoutStripeResult struct {
	input  stripeclient.CreateCheckoutSessionInput
	id     string
	url    string
	secret string
}

func newCheckoutStripeClient() *checkoutStripeClient {
	return &checkoutStripeClient{
		customers:           make(map[string]*stripeclient.Customer),
		checkoutResults:     make(map[string]checkoutStripeResult),
		customerInputs:      make([]stripeclient.CreateCustomerInput, 0),
		checkoutInputs:      make([]stripeclient.CreateCheckoutSessionInput, 0),
		subscriptionUpdates: make([]stripeclient.SetSubscriptionCancelAtPeriodEndInput, 0),
		portalInputs:        make([]stripeclient.CreatePortalSessionInput, 0),
	}
}

func (c *checkoutStripeClient) CreateCustomer(_ context.Context, input stripeclient.CreateCustomerInput) (*stripeclient.Customer, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.customerInputs = append(c.customerInputs, input)
	if c.customerError != nil {
		return nil, c.customerError
	}
	if customer, ok := c.customers[input.IdempotencyKey]; ok {
		return customer, nil
	}
	customer := &stripeclient.Customer{ID: fmt.Sprintf("cus_%d", len(c.customers)+1)}
	c.customers[input.IdempotencyKey] = customer
	return customer, nil
}

func (c *checkoutStripeClient) GetCustomer(context.Context, string) (*stripeclient.CustomerDetails, error) {
	return nil, errors.New("unexpected Stripe customer lookup")
}

func (c *checkoutStripeClient) UpdateCustomer(_ context.Context, input stripeclient.UpdateCustomerInput) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.customerUpdates = append(c.customerUpdates, input)
	return c.customerUpdateError
}

func (c *checkoutStripeClient) CreateCheckoutSession(_ context.Context, input stripeclient.CreateCheckoutSessionInput) (*stripeclient.CheckoutSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.checkoutInputs = append(c.checkoutInputs, input)
	if c.checkoutError != nil {
		return nil, c.checkoutError
	}
	if result, ok := c.checkoutResults[input.IdempotencyKey]; ok {
		if !reflect.DeepEqual(result.input, input) {
			return nil, fmt.Errorf("idempotency key %q reused with different checkout input", input.IdempotencyKey)
		}
		if c.afterCheckoutCreate != nil {
			c.afterCheckoutCreate()
		}
		return &stripeclient.CheckoutSession{ID: result.id, URL: result.url, ClientSecret: result.secret}, nil
	}
	checkoutID := fmt.Sprintf("cs_%d", len(c.checkoutResults)+1)
	checkoutURL := fmt.Sprintf("https://checkout.stripe.test/%d", len(c.checkoutResults)+1)
	// Hosted sessions have no client secret. Only embedded sessions (ReturnURL set) do.
	checkoutSecret := ""
	if input.ReturnURL != "" {
		checkoutSecret = fmt.Sprintf("cs_test_secret_%d", len(c.checkoutResults)+1)
	}
	c.checkoutResults[input.IdempotencyKey] = checkoutStripeResult{input: input, id: checkoutID, url: checkoutURL, secret: checkoutSecret}
	if c.afterCheckoutCreate != nil {
		c.afterCheckoutCreate()
	}
	return &stripeclient.CheckoutSession{ID: checkoutID, URL: checkoutURL, ClientSecret: checkoutSecret}, nil
}

func (c *checkoutStripeClient) ExpireCheckoutSession(_ context.Context, id string) error {
	c.mu.Lock()
	err := c.expireCheckoutError
	hook := c.beforeCheckoutExpire
	if err == nil {
		c.expiredCheckoutIDs = append(c.expiredCheckoutIDs, id)
	}
	c.mu.Unlock()

	if err != nil {
		return err
	}
	if hook != nil {
		hook(id)
	}
	return nil
}

func (c *checkoutStripeClient) GetCheckoutSession(_ context.Context, id string) (*stripeclient.CheckoutSessionState, error) {
	if c.beforeCheckoutRead != nil {
		if err := c.beforeCheckoutRead(); err != nil {
			return nil, err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.checkoutGetErr != nil {
		return nil, c.checkoutGetErr
	}
	if c.checkoutState == nil {
		for _, result := range c.checkoutResults {
			if result.id != id {
				continue
			}
			status := "open"
			for _, expiredID := range c.expiredCheckoutIDs {
				if expiredID == id {
					status = "expired"
				}
			}
			return &stripeclient.CheckoutSessionState{ID: id, CustomerID: result.input.CustomerID, Status: status}, nil
		}
		return nil, errors.New("checkout session not found")
	}
	if c.checkoutState.ID != id {
		return nil, errors.New("checkout session not found")
	}
	state := *c.checkoutState
	return &state, nil
}

func (c *checkoutStripeClient) GetSubscription(_ context.Context, _ string, options ...stripeclient.GetSubscriptionOption) (*stripeclient.SubscriptionState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.subscriptionReadOptions = options
	if c.subscriptionReadError != nil {
		return nil, c.subscriptionReadError
	}
	if c.subscriptionState == nil {
		return nil, errors.New("subscription not found")
	}
	state := *c.subscriptionState
	return &state, nil
}

func (c *checkoutStripeClient) SetSubscriptionCancelAtPeriodEnd(_ context.Context, input stripeclient.SetSubscriptionCancelAtPeriodEndInput) (*stripeclient.SubscriptionState, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.subscriptionUpdates = append(c.subscriptionUpdates, input)
	// Separate from the read error so a test can fail the write alone: one
	// field for both would short-circuit at the read every lifecycle call makes
	// first, leaving the write's own failure path never exercised.
	if c.subscriptionUpdateError != nil {
		return nil, c.subscriptionUpdateError
	}
	if c.subscriptionState == nil {
		return nil, errors.New("subscription not found")
	}
	c.subscriptionState.CancelAtPeriodEnd = input.CancelAtPeriodEnd
	state := *c.subscriptionState
	if c.afterSubscriptionUpdate != nil {
		c.afterSubscriptionUpdate()
	}
	return &state, nil
}

func (c *checkoutStripeClient) CreatePortalSession(_ context.Context, input stripeclient.CreatePortalSessionInput) (*stripeclient.PortalSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.portalInputs = append(c.portalInputs, input)
	if c.portalError != nil {
		return nil, c.portalError
	}
	customerID := input.CustomerID
	if c.portalCustomerIDOverride != "" {
		customerID = c.portalCustomerIDOverride
	}
	return &stripeclient.PortalSession{ID: "bps_test", CustomerID: customerID, URL: "https://billing.stripe.test/session"}, nil
}

func (c *checkoutStripeClient) GetInvoice(context.Context, string) (*stripeclient.InvoiceState, error) {
	return nil, errors.New("not implemented")
}

func (c *checkoutStripeClient) CreateInvoiceItem(context.Context, stripeclient.CreateInvoiceItemInput) (*stripeclient.InvoiceItem, error) {
	return nil, errors.New("not implemented")
}

func (c *checkoutStripeClient) CreateCreditNote(context.Context, stripeclient.CreateCreditNoteInput) (*stripeclient.CreditNote, error) {
	return nil, errors.New("not implemented")
}

func (c *checkoutStripeClient) FindInvoiceItem(context.Context, stripeclient.FindInvoiceAllocationInput) (*stripeclient.InvoiceItem, error) {
	return nil, errors.New("not implemented")
}

func (c *checkoutStripeClient) FindCreditNote(context.Context, stripeclient.FindInvoiceAllocationInput) (*stripeclient.CreditNote, error) {
	return nil, errors.New("not implemented")
}

func (c *checkoutStripeClient) VerifyWebhook([]byte, string) (*stripeclient.WebhookEvent, error) {
	return nil, errors.New("not implemented")
}

func (c *checkoutStripeClient) ResolveGatewayPromotionCode(context.Context, string) (string, error) {
	return "", errors.New("promotion resolution is not used by billing")
}

func (c *checkoutStripeClient) PublishableKey() string {
	if c.publishableKey != "" {
		return c.publishableKey
	}
	return "pk_test_checkout"
}

func (c *checkoutStripeClient) Catalog() stripeclient.Catalog {
	return stripeclient.Catalog{PriceIDMCPEgress: "", PriceIDRiskScans: "", PriceIDTUM: "price_tum", PortalConfigurationID: "bpc_test"}
}

func (c *checkoutStripeClient) updates() []stripeclient.UpdateCustomerInput {
	c.mu.Lock()
	defer c.mu.Unlock()

	updates := make([]stripeclient.UpdateCustomerInput, len(c.customerUpdates))
	copy(updates, c.customerUpdates)
	return updates
}

func (c *checkoutStripeClient) snapshot() (int, []stripeclient.CreateCustomerInput, []stripeclient.CreateCheckoutSessionInput) {
	c.mu.Lock()
	defer c.mu.Unlock()

	customers := make([]stripeclient.CreateCustomerInput, len(c.customerInputs))
	copy(customers, c.customerInputs)
	checkouts := make([]stripeclient.CreateCheckoutSessionInput, len(c.checkoutInputs))
	copy(checkouts, c.checkoutInputs)
	return len(c.customers), customers, checkouts
}

func TestCheckoutStripeClientRejectsIdempotencyKeyReuseWithDifferentInput(t *testing.T) {
	t.Parallel()

	client := newCheckoutStripeClient()
	input := stripeclient.CreateCheckoutSessionInput{
		CustomerID:         "cus_first",
		OrganizationID:     "<ORG_ID>",
		OrganizationSlug:   "billing-test",
		SuccessURL:         "https://app.example.test/billing-test/billing",
		CancelURL:          "https://app.example.test/billing-test/billing",
		TrialEnd:           nil,
		BillingCycleAnchor: time.Date(2026, time.August, 15, 0, 0, 0, 0, time.UTC),
		IdempotencyKey:     "checkout-session:<ORG_ID>",
	}

	_, err := client.CreateCheckoutSession(t.Context(), input)
	require.NoError(t, err)
	input.CustomerID = "cus_second"
	_, err = client.CreateCheckoutSession(t.Context(), input)
	require.ErrorContains(t, err, "reused with different checkout input")
}

func TestNextStripeBillingCycleAnchor(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.August, 14, 13, 45, 0, 0, time.FixedZone("test", 2*60*60))
	trialAtMidnight := time.Date(2026, time.August, 21, 0, 0, 0, 0, time.UTC)
	trialDuringDay := time.Date(2026, time.August, 21, 9, 30, 0, 0, time.UTC)

	tests := []struct {
		name     string
		now      time.Time
		trialEnd *time.Time
		want     time.Time
	}{
		{
			name:     "immediate checkout uses next UTC midnight",
			now:      now,
			trialEnd: nil,
			want:     time.Date(2026, time.August, 15, 0, 0, 0, 0, time.UTC),
		},
		{
			name:     "immediate checkout at midnight still gets a free day stub",
			now:      time.Date(2026, time.August, 14, 0, 0, 0, 0, time.UTC),
			trialEnd: nil,
			want:     time.Date(2026, time.August, 15, 0, 0, 0, 0, time.UTC),
		},
		{
			name:     "midnight trial end is already aligned",
			now:      now,
			trialEnd: &trialAtMidnight,
			want:     trialAtMidnight,
		},
		{
			name:     "daytime trial end gets a free stub to midnight",
			now:      now,
			trialEnd: &trialDuringDay,
			want:     time.Date(2026, time.August, 22, 0, 0, 0, 0, time.UTC),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, nextStripeBillingCycleAnchor(tt.now, tt.trialEnd))
		})
	}
}

func TestNewStripeCheckoutIntent(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.August, 14, 13, 45, 0, 0, time.UTC)
	productTrialEnd := time.Date(2026, time.August, 21, 9, 30, 0, 0, time.UTC)

	t.Run("active product trial uses aligned Stripe trial end", func(t *testing.T) {
		t.Parallel()
		intent := newStripeCheckoutIntent("<ORG_ID>", now, &productTrialEnd)
		wantAnchor := time.Date(2026, time.August, 22, 0, 0, 0, 0, time.UTC)
		require.Equal(t, wantAnchor, intent.billingCycleAnchor)
		require.NotNil(t, intent.trialEnd)
		require.Equal(t, wantAnchor, *intent.trialEnd)
		require.Equal(t, now.Add(23*time.Hour+59*time.Minute), intent.expiresAt)
	})

	t.Run("immediate checkout expires at the next midnight anchor", func(t *testing.T) {
		t.Parallel()
		intent := newStripeCheckoutIntent("<ORG_ID>", now, nil)
		wantAnchor := time.Date(2026, time.August, 15, 0, 0, 0, 0, time.UTC)
		require.Equal(t, wantAnchor, intent.billingCycleAnchor)
		require.Nil(t, intent.trialEnd)
		require.Equal(t, wantAnchor.Add(-stripeCheckoutExpirySafetyMargin), intent.expiresAt)
	})

	t.Run("checkout near midnight moves to the following anchor", func(t *testing.T) {
		t.Parallel()
		nearMidnight := time.Date(2026, time.August, 14, 23, 45, 0, 0, time.UTC)
		intent := newStripeCheckoutIntent("<ORG_ID>", nearMidnight, nil)
		require.Equal(t, time.Date(2026, time.August, 16, 0, 0, 0, 0, time.UTC), intent.billingCycleAnchor)
		require.Equal(t, nearMidnight.Add(23*time.Hour+59*time.Minute), intent.expiresAt)
		require.GreaterOrEqual(t, intent.expiresAt.Sub(nearMidnight), minimumStripeCheckoutSessionLifetime)
		require.Less(t, intent.expiresAt, intent.billingCycleAnchor)
	})
}

type stripeCheckoutTestInstance struct {
	service *Service
	db      repo.DBTX
	stripe  *checkoutStripeClient
	orgID   string
	orgSlug string
	userID  string
	email   string
}

func newStripeCheckoutTestInstance(t *testing.T) *stripeCheckoutTestInstance {
	t.Helper()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	db, err := infra.CloneTestDatabase(t, "stripe_checkout")
	require.NoError(t, err)

	orgID := "org-" + uuid.NewString()[:8]
	orgSlug := "billing-" + uuid.NewString()[:8]
	_, err = orgrepo.New(db).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Billing Test Organization",
		Slug:        orgSlug,
		WorkosID:    conv.ToPGText("workos-" + orgID),
		Whitelisted: pgtype.Bool{Bool: false, Valid: true},
	})
	require.NoError(t, err)

	stripe := newCheckoutStripeClient()
	siteURL, err := url.Parse("https://app.example.test")
	require.NoError(t, err)
	authzEngine := authz.NewEngine(logger, db, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())

	service := &Service{
		tracer:        testenv.NewTracerProvider(t).Tracer("test"),
		logger:        logger,
		auth:          nil,
		authz:         authzEngine,
		serverURL:     nil,
		siteURL:       siteURL,
		db:            db,
		repo:          repo.New(db),
		billingRepo:   nil,
		orgRepo:       orgrepo.New(db),
		telemetryRepo: nil,
		auditLogger:   audit.NewLogger(),
		posthogClient: nil,
		openRouter:    openrouter.NewDevelopment(""),
		stripeClient:  stripe,
		stripeHandler: nil,
	}

	return &stripeCheckoutTestInstance{
		service: service,
		db:      db,
		stripe:  stripe,
		orgID:   orgID,
		orgSlug: orgSlug,
		userID:  "user-billing-admin",
		email:   "billing-admin@example.test",
	}
}

func (ti *stripeCheckoutTestInstance) context(t *testing.T, grants ...authz.Grant) context.Context {
	t.Helper()
	sessionID := "session-billing-test"
	ctx := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{
		ActiveOrganizationID:  ti.orgID,
		UserID:                ti.userID,
		SessionID:             &sessionID,
		OrganizationSlug:      ti.orgSlug,
		Email:                 &ti.email,
		AccountType:           "enterprise",
		HasActiveSubscription: false,
		Whitelisted:           false,
	})
	return authztest.WithExactGrants(t, ctx, grants...)
}

func (ti *stripeCheckoutTestInstance) adminContext(t *testing.T) context.Context {
	t.Helper()
	return ti.context(t, authz.NewGrant(authz.ScopeOrgAdmin, ti.orgID))
}

func seedExpiredCheckoutSession(t *testing.T, ti *stripeCheckoutTestInstance, sessionID string) stripeCheckoutIntent {
	t.Helper()
	preparedAt := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	proposal := newStripeCheckoutIntent(ti.orgID, preparedAt, nil)
	prepared, err := ti.service.prepareStripeCheckoutIntent(
		t.Context(),
		ti.orgID,
		"cus_test",
		preparedAt,
		proposal,
		pgtype.Text{String: "", Valid: false},
		pgtype.Text{String: "", Valid: false},
	)
	require.NoError(t, err)
	_, err = repo.New(ti.db).FinalizeStripeCheckoutIntent(t.Context(), repo.FinalizeStripeCheckoutIntentParams{
		StripeCheckoutSessionID:          sessionID,
		OrganizationID:                   ti.orgID,
		StripeCustomerID:                 "cus_test",
		StripeCheckoutIdempotencyKey:     prepared.idempotencyKey,
		StripeCheckoutBillingCycleAnchor: finiteTimestamptz(prepared.billingCycleAnchor),
		StripeCheckoutTrialEnd:           optionalTimestamptz(prepared.trialEnd),
		StripeCheckoutExpiresAt:          finiteTimestamptz(prepared.expiresAt),
	})
	require.NoError(t, err)
	require.LessOrEqual(t, prepared.expiresAt, time.Now().UTC())
	return prepared.stripeCheckoutIntent
}

func seedLegacyConvertedCheckout(t *testing.T, ti *stripeCheckoutTestInstance, preparedAt, trialEnd time.Time) (stripeclient.CreateCheckoutSessionInput, stripeCheckoutIntent) {
	t.Helper()
	return seedConvertedCheckout(t, ti, preparedAt, trialEnd, true)
}

// seedLegacyConvertedHostedCheckout stores a pre-deploy hosted receipt: the
// idempotency key has no embedded marker, and the Stripe input uses success
// and cancel URLs.
func seedLegacyConvertedHostedCheckout(t *testing.T, ti *stripeCheckoutTestInstance, preparedAt, trialEnd time.Time) (stripeclient.CreateCheckoutSessionInput, stripeCheckoutIntent) {
	t.Helper()
	return seedConvertedCheckout(t, ti, preparedAt, trialEnd, false)
}

func seedConvertedCheckout(t *testing.T, ti *stripeCheckoutTestInstance, preparedAt, trialEnd time.Time, embedded bool) (stripeclient.CreateCheckoutSessionInput, stripeCheckoutIntent) {
	t.Helper()
	require.NoError(t, trialsrepo.New(ti.db).CreateTrial(t.Context(), trialsrepo.CreateTrialParams{
		OrganizationID: ti.orgID,
		Tier:           "enterprise",
		EndsAt:         finiteTimestamptz(trialEnd),
	}))
	trial, err := trialsrepo.New(ti.db).GetTrial(t.Context(), ti.orgID)
	require.NoError(t, err)
	intent := newStripeCheckoutIntentForTrial(ti.orgID, preparedAt, &trialEnd, newStripeCheckoutTrialFingerprint(trial))
	if !embedded {
		// Freeze the historical hosted format rather than stripping the current
		// constructor's UI marker, which changes as Checkout evolves.
		intent.idempotencyKey = fmt.Sprintf("checkout-session:%s:%d:%d:%s:%s", ti.orgID, intent.billingCycleAnchor.Unix(), intent.expiresAt.Unix(), stripeCheckoutBrandingV1Marker, stripeCheckoutTrialFingerprintDigest(newStripeCheckoutTrialFingerprint(trial)))
		require.False(t, checkoutIntentEmbedded(intent.idempotencyKey))
	}
	prepared, err := ti.service.prepareStripeCheckoutIntent(
		t.Context(),
		ti.orgID,
		"cus_test",
		preparedAt,
		intent,
		pgtype.Text{},
		pgtype.Text{},
	)
	require.NoError(t, err)

	billingURL := ti.service.siteURL.JoinPath(ti.orgSlug, "billing").String()
	input := checkoutSessionInput(prepared.customerID, ti.orgID, ti.orgSlug, prepared.stripeCheckoutIntent, billingURL)
	checkout, err := ti.stripe.CreateCheckoutSession(t.Context(), input)
	require.NoError(t, err)
	_, err = repo.New(ti.db).FinalizeStripeCheckoutIntent(t.Context(), repo.FinalizeStripeCheckoutIntentParams{
		StripeCheckoutSessionID:          checkout.ID,
		OrganizationID:                   ti.orgID,
		StripeCustomerID:                 prepared.customerID,
		StripeCheckoutIdempotencyKey:     prepared.idempotencyKey,
		StripeCheckoutBillingCycleAnchor: finiteTimestamptz(prepared.billingCycleAnchor),
		StripeCheckoutTrialEnd:           optionalTimestamptz(prepared.trialEnd),
		StripeCheckoutExpiresAt:          finiteTimestamptz(prepared.expiresAt),
	})
	require.NoError(t, err)
	converted, err := trialsrepo.New(ti.db).MarkTrialConverted(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.EqualValues(t, 1, converted)
	return input, prepared.stripeCheckoutIntent
}

func requireOopsCode(t *testing.T, err error, code oops.Code) {
	t.Helper()
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, code, shareable.Code)
}

func TestCreateStripeCheckoutRequiresOrganizationAdmin(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	ctx := ti.context(t, authz.NewGrant(authz.ScopeOrgRead, ti.orgID))

	_, err := ti.service.CreateStripeCheckout(ctx, &gen.CreateStripeCheckoutPayload{})
	require.Error(t, err)
	requireOopsCode(t, err, oops.CodeForbidden)
	uniqueCustomers, _, checkouts := ti.stripe.snapshot()
	require.Zero(t, uniqueCustomers)
	require.Empty(t, checkouts)
}

func TestCreateStripeCheckoutRequiresPublishableKey(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	ti.stripe.publishableKey = "unset"

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.Error(t, err)
	requireOopsCode(t, err, oops.CodeUnavailable)
	_, _, checkouts := ti.stripe.snapshot()
	require.Empty(t, checkouts)
}

func TestCreateStripeCheckoutAllowsGatedOrganizationAdmin(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	ctx := ti.adminContext(t)
	ctx = contextvalues.SetRequestContext(ctx, &contextvalues.RequestContext{
		ReqID:       "request-checkout-test",
		ReqURL:      "",
		Host:        "",
		Method:      "",
		Referer:     "",
		RefererHost: "",
		UserAgent:   "",
	})
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.False(t, authCtx.Whitelisted)

	checkoutURL, err := ti.service.CreateStripeCheckout(ctx, &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	require.Equal(t, "cs_test_secret_1", checkoutURL.ClientSecret)
	require.Equal(t, "pk_test_checkout", checkoutURL.PublishableKey)

	uniqueCustomers, customers, checkouts := ti.stripe.snapshot()
	require.Equal(t, 1, uniqueCustomers)
	require.Len(t, customers, 1)
	require.Equal(t, "customer:"+ti.orgID, customers[0].IdempotencyKey)
	require.Len(t, checkouts, 1)
	require.Equal(t, "https://app.example.test/"+ti.orgSlug+"/billing"+"?session_id={CHECKOUT_SESSION_ID}", checkouts[0].ReturnURL)
	require.Empty(t, checkouts[0].SuccessURL)
	require.Empty(t, checkouts[0].CancelURL)
	require.Nil(t, checkouts[0].TrialEnd)
	require.GreaterOrEqual(t, checkouts[0].BillingCycleAnchor.Sub(checkouts[0].ExpiresAt), stripeCheckoutExpirySafetyMargin)
	require.Greater(t, checkouts[0].ExpiresAt, time.Now().UTC())
	require.LessOrEqual(t, checkouts[0].ExpiresAt.Sub(time.Now().UTC()), maximumStripeCheckoutSessionLifetime)
	require.Contains(t, checkouts[0].IdempotencyKey, "checkout-session:"+ti.orgID+":")
}

func TestCreateStripeCheckoutAlignsStripeTrialEndWithoutConvertingProductTrial(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	trialEnd := time.Now().Add(7 * 24 * time.Hour).UTC().Truncate(time.Microsecond)
	require.NoError(t, trialsrepo.New(ti.db).CreateTrial(t.Context(), trialsrepo.CreateTrialParams{
		OrganizationID: ti.orgID,
		Tier:           "enterprise",
		EndsAt:         pgtype.Timestamptz{Time: trialEnd, InfinityModifier: pgtype.Finite, Valid: true},
	}))

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	_, _, checkouts := ti.stripe.snapshot()
	require.Len(t, checkouts, 1)
	require.NotNil(t, checkouts[0].TrialEnd)
	wantAnchor := nextStripeBillingCycleAnchor(time.Now(), &trialEnd)
	require.Equal(t, wantAnchor, *checkouts[0].TrialEnd)
	require.Equal(t, wantAnchor, checkouts[0].BillingCycleAnchor)
	require.Less(t, checkouts[0].ExpiresAt, wantAnchor)

	storedTrial, err := trialsrepo.New(ti.db).GetTrial(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.True(t, trialEnd.Equal(storedTrial.EndsAt.Time))
	require.False(t, storedTrial.ConvertedAt.Valid)
}

func TestCreateStripeCheckoutStartsImmediatelyWhenTrialExpired(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	require.NoError(t, trialsrepo.New(ti.db).CreateTrial(t.Context(), trialsrepo.CreateTrialParams{
		OrganizationID: ti.orgID,
		Tier:           "enterprise",
		EndsAt:         pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	}))

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	_, _, checkouts := ti.stripe.snapshot()
	require.Len(t, checkouts, 1)
	require.Nil(t, checkouts[0].TrialEnd)
}

func TestCreateStripeCheckoutRejectsConcurrentTrialLifecycleChanges(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name   string
		mutate func(*testing.T, *stripeCheckoutTestInstance)
	}{
		{name: "extend", mutate: func(t *testing.T, ti *stripeCheckoutTestInstance) {
			t.Helper()
			_, err := trialsrepo.New(ti.db).ExtendTrial(t.Context(), trialsrepo.ExtendTrialParams{OrganizationID: ti.orgID, ExtendByDays: 1})
			require.NoError(t, err)
		}},
		{name: "rearm", mutate: func(t *testing.T, ti *stripeCheckoutTestInstance) {
			t.Helper()
			rows, err := trialsrepo.New(ti.db).ExpireAndDemoteTrialFixture(t.Context(), ti.orgID)
			require.NoError(t, err)
			require.EqualValues(t, 1, rows)
			_, err = trialsrepo.New(ti.db).RearmTrial(t.Context(), trialsrepo.RearmTrialParams{OrganizationID: ti.orgID, RearmForDays: 7})
			require.NoError(t, err)
		}},
		{name: "demote", mutate: func(t *testing.T, ti *stripeCheckoutTestInstance) {
			t.Helper()
			rows, err := trialsrepo.New(ti.db).DemoteTrialFixture(t.Context(), ti.orgID)
			require.NoError(t, err)
			require.EqualValues(t, 1, rows)
		}},
		{name: "convert", mutate: func(t *testing.T, ti *stripeCheckoutTestInstance) {
			t.Helper()
			rows, err := trialsrepo.New(ti.db).MarkTrialConverted(t.Context(), ti.orgID)
			require.NoError(t, err)
			require.EqualValues(t, 1, rows)
		}},
		{name: "delete", mutate: func(t *testing.T, ti *stripeCheckoutTestInstance) {
			t.Helper()
			rows, err := trialsrepo.New(ti.db).DeleteTrialFixture(t.Context(), ti.orgID)
			require.NoError(t, err)
			require.EqualValues(t, 1, rows)
		}},
		{name: "replace row", mutate: func(t *testing.T, ti *stripeCheckoutTestInstance) {
			t.Helper()
			rows, err := trialsrepo.New(ti.db).DeleteTrialFixture(t.Context(), ti.orgID)
			require.NoError(t, err)
			require.EqualValues(t, 1, rows)
			require.NoError(t, trialsrepo.New(ti.db).CreateTrial(t.Context(), trialsrepo.CreateTrialParams{
				OrganizationID: ti.orgID, Tier: "enterprise",
				EndsAt: pgtype.Timestamptz{Time: time.Now().UTC().Add(8 * 24 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
			}))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ti := newStripeCheckoutTestInstance(t)
			trialEnd := time.Now().UTC().Add(7 * 24 * time.Hour)
			require.NoError(t, trialsrepo.New(ti.db).CreateTrial(t.Context(), trialsrepo.CreateTrialParams{
				OrganizationID: ti.orgID, Tier: "enterprise",
				EndsAt: pgtype.Timestamptz{Time: trialEnd, InfinityModifier: pgtype.Finite, Valid: true},
			}))
			beforeOrganization, err := orgrepo.New(ti.db).GetOrganizationMetadata(t.Context(), ti.orgID)
			require.NoError(t, err)
			ti.stripe.afterCheckoutCreate = func() { test.mutate(t, ti) }

			_, err = ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
			require.Error(t, err)
			requireOopsCode(t, err, oops.CodeConflict)
			_, _, checkouts := ti.stripe.snapshot()
			require.Len(t, checkouts, 1)

			billingMetadata, readErr := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
			require.NoError(t, readErr)
			require.False(t, billingMetadata.StripeCheckoutSessionID.Valid)
			afterOrganization, readErr := orgrepo.New(ti.db).GetOrganizationMetadata(t.Context(), ti.orgID)
			require.NoError(t, readErr)
			require.Equal(t, beforeOrganization.GramAccountType, afterOrganization.GramAccountType)
			require.Equal(t, beforeOrganization.Whitelisted, afterOrganization.Whitelisted)
			for _, action := range []audit.Action{audit.ActionOrganizationEnterpriseTrialConverted, audit.ActionBillingMetadataCreateStripeCheckout} {
				count, countErr := audittest.AuditLogCountByAction(t.Context(), ti.db, action)
				require.NoError(t, countErr)
				require.Zero(t, count)
			}
			_, outboxErr := audittestrepo.New(ti.db).GetLatestOutboxPayloadByOrg(t.Context(), audittestrepo.GetLatestOutboxPayloadByOrgParams{
				OrganizationID: ti.orgID, EventType: string(events.OrganizationEnterpriseTrialV1.EventType()),
			})
			require.ErrorIs(t, outboxErr, pgx.ErrNoRows)
		})
	}
}

func TestCreateStripeCheckoutRotatesLifecycleStaleSessionAfterConflict(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	trialEnd := time.Now().UTC().Add(7 * 24 * time.Hour)
	require.NoError(t, trialsrepo.New(ti.db).CreateTrial(t.Context(), trialsrepo.CreateTrialParams{
		OrganizationID: ti.orgID, Tier: "enterprise",
		EndsAt: pgtype.Timestamptz{Time: trialEnd, InfinityModifier: pgtype.Finite, Valid: true},
	}))
	ti.stripe.afterCheckoutCreate = func() {
		ti.stripe.afterCheckoutCreate = nil
		_, err := trialsrepo.New(ti.db).ExtendTrial(t.Context(), trialsrepo.ExtendTrialParams{OrganizationID: ti.orgID, ExtendByDays: 1})
		require.NoError(t, err)
	}

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.Error(t, err)
	requireOopsCode(t, err, oops.CodeConflict)

	_, err = ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	require.Equal(t, []string{"cs_1"}, ti.stripe.expiredCheckoutIDs)
	_, _, checkouts := ti.stripe.snapshot()
	require.Len(t, checkouts, 3)
	require.Equal(t, checkouts[0].IdempotencyKey, checkouts[1].IdempotencyKey)
	require.NotEqual(t, checkouts[0].IdempotencyKey, checkouts[2].IdempotencyKey)
}

func TestCreateStripeCheckoutFailsClosedWhenLifecycleStaleSessionExpirationFails(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	trialEnd := time.Now().UTC().Add(7 * 24 * time.Hour)
	require.NoError(t, trialsrepo.New(ti.db).CreateTrial(t.Context(), trialsrepo.CreateTrialParams{
		OrganizationID: ti.orgID, Tier: "enterprise",
		EndsAt: pgtype.Timestamptz{Time: trialEnd, InfinityModifier: pgtype.Finite, Valid: true},
	}))
	ti.stripe.afterCheckoutCreate = func() {
		ti.stripe.afterCheckoutCreate = nil
		_, err := trialsrepo.New(ti.db).ExtendTrial(t.Context(), trialsrepo.ExtendTrialParams{OrganizationID: ti.orgID, ExtendByDays: 1})
		require.NoError(t, err)
	}
	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.Error(t, err)
	before, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	ti.stripe.expireCheckoutError = errors.New("expiration unavailable")

	_, err = ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.Error(t, err)
	requireOopsCode(t, err, oops.CodeUnavailable)
	_, _, checkouts := ti.stripe.snapshot()
	require.Len(t, checkouts, 2)
	after, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Equal(t, before.StripeCheckoutIdempotencyKey, after.StripeCheckoutIdempotencyKey)
	require.Equal(t, before.StripeCheckoutExpiresAt, after.StripeCheckoutExpiresAt)
	require.False(t, after.StripeCheckoutSessionID.Valid)
}

func TestExpireLifecycleStaleCheckoutSessionAcceptsConcurrentExpiration(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	now := time.Date(2026, time.August, 14, 12, 0, 0, 0, time.UTC)
	staleIntent := stripeCheckoutIntent{
		idempotencyKey:     "checkout-session:org:1:2:old-lifecycle",
		billingCycleAnchor: now.Add(7 * 24 * time.Hour),
		expiresAt:          now.Add(4 * time.Hour),
	}
	metadata := repo.BillingMetadatum{
		StripeCheckoutIdempotencyKey:     pgtype.Text{String: staleIntent.idempotencyKey, Valid: true},
		StripeCheckoutBillingCycleAnchor: finiteTimestamptz(staleIntent.billingCycleAnchor),
		StripeCheckoutExpiresAt:          finiteTimestamptz(staleIntent.expiresAt),
		StripeCheckoutSessionID:          pgtype.Text{String: "cs_stale", Valid: true},
	}
	ti.stripe.expireCheckoutError = errors.New("already expired")
	ti.stripe.checkoutState = &stripeclient.CheckoutSessionState{
		Partner: nil,
		ID:      "cs_stale", Status: "expired", CustomerID: "cus_test",
	}

	replaceKey, err := ti.service.expireLifecycleStaleCheckoutSession(
		t.Context(), metadata, "cus_test", ti.orgID, ti.orgSlug,
		stripeCheckoutIntent{idempotencyKey: "checkout-session:org:3:4:new-lifecycle"}, now,
	)
	require.NoError(t, err)
	require.Equal(t, pgtype.Text{String: staleIntent.idempotencyKey, Valid: true}, replaceKey)
}

func TestExpireLifecycleStaleCheckoutSessionReplacesHostedIntent(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	now := time.Date(2026, time.August, 14, 12, 0, 0, 0, time.UTC)
	staleIntent := stripeCheckoutIntent{
		idempotencyKey:     "checkout-session:org:1:2:return-abc:fingerprint",
		billingCycleAnchor: now.Add(7 * 24 * time.Hour),
		expiresAt:          now.Add(4 * time.Hour),
	}
	metadata := repo.BillingMetadatum{
		StripeCheckoutIdempotencyKey:     pgtype.Text{String: staleIntent.idempotencyKey, Valid: true},
		StripeCheckoutBillingCycleAnchor: finiteTimestamptz(staleIntent.billingCycleAnchor),
		StripeCheckoutExpiresAt:          finiteTimestamptz(staleIntent.expiresAt),
		StripeCheckoutSessionID:          pgtype.Text{String: "cs_hosted", Valid: true},
	}

	replaceKey, err := ti.service.expireLifecycleStaleCheckoutSession(
		t.Context(), metadata, "cus_test", ti.orgID, ti.orgSlug,
		stripeCheckoutIntent{idempotencyKey: "checkout-session:org:1:2:embedded:return-abc:fingerprint"}, now,
	)
	require.NoError(t, err)
	require.Equal(t, pgtype.Text{String: staleIntent.idempotencyKey, Valid: true}, replaceKey)
	require.Equal(t, []string{"cs_hosted"}, ti.stripe.expiredCheckoutIDs)
}

func TestExpireLifecycleStaleCheckoutSessionRejectsUnconfirmedConcurrentExpiration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		state    *stripeclient.CheckoutSessionState
		queryErr error
	}{
		{name: "open", state: &stripeclient.CheckoutSessionState{ID: "cs_stale", Status: "open", CustomerID: "cus_test"}},
		{name: "complete", state: &stripeclient.CheckoutSessionState{ID: "cs_stale", Status: "complete", CustomerID: "cus_test"}},
		{name: "subscription attached", state: &stripeclient.CheckoutSessionState{ID: "cs_stale", Status: "expired", CustomerID: "cus_test", SubscriptionID: "sub_1"}},
		{name: "mismatched customer", state: &stripeclient.CheckoutSessionState{ID: "cs_stale", Status: "expired", CustomerID: "cus_other"}},
		{name: "mismatched session", state: &stripeclient.CheckoutSessionState{ID: "cs_other", Status: "expired", CustomerID: "cus_test"}},
		{name: "unverifiable", queryErr: errors.New("query unavailable")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			ti := newStripeCheckoutTestInstance(t)
			now := time.Date(2026, time.August, 14, 12, 0, 0, 0, time.UTC)
			staleIntent := stripeCheckoutIntent{
				idempotencyKey:     "checkout-session:org:1:2:old-lifecycle",
				billingCycleAnchor: now.Add(7 * 24 * time.Hour),
				expiresAt:          now.Add(4 * time.Hour),
			}
			metadata := repo.BillingMetadatum{
				StripeCheckoutIdempotencyKey:     pgtype.Text{String: staleIntent.idempotencyKey, Valid: true},
				StripeCheckoutBillingCycleAnchor: finiteTimestamptz(staleIntent.billingCycleAnchor),
				StripeCheckoutExpiresAt:          finiteTimestamptz(staleIntent.expiresAt),
				StripeCheckoutSessionID:          pgtype.Text{String: "cs_stale", Valid: true},
			}
			ti.stripe.expireCheckoutError = errors.New("expiration failed")
			ti.stripe.checkoutState = test.state
			ti.stripe.checkoutGetErr = test.queryErr

			_, err := ti.service.expireLifecycleStaleCheckoutSession(
				t.Context(), metadata, "cus_test", ti.orgID, ti.orgSlug,
				stripeCheckoutIntent{idempotencyKey: "checkout-session:org:3:4:new-lifecycle"}, now,
			)
			require.Error(t, err)
			requireOopsCode(t, err, oops.CodeUnavailable)
		})
	}
}

func TestCreateStripeCheckoutFailsClosedWhenLifecycleStaleSessionRecoveryFails(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	trialEnd := time.Now().UTC().Add(7 * 24 * time.Hour)
	require.NoError(t, trialsrepo.New(ti.db).CreateTrial(t.Context(), trialsrepo.CreateTrialParams{
		OrganizationID: ti.orgID, Tier: "enterprise",
		EndsAt: pgtype.Timestamptz{Time: trialEnd, InfinityModifier: pgtype.Finite, Valid: true},
	}))
	ti.stripe.afterCheckoutCreate = func() {
		ti.stripe.afterCheckoutCreate = nil
		_, err := trialsrepo.New(ti.db).ExtendTrial(t.Context(), trialsrepo.ExtendTrialParams{OrganizationID: ti.orgID, ExtendByDays: 1})
		require.NoError(t, err)
	}
	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.Error(t, err)
	before, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	beforeOrganization, err := orgrepo.New(ti.db).GetOrganizationMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	ti.stripe.checkoutError = errors.New("session recovery unavailable")

	_, err = ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.Error(t, err)
	requireOopsCode(t, err, oops.CodeUnavailable)
	_, _, checkouts := ti.stripe.snapshot()
	require.Len(t, checkouts, 2)
	require.Equal(t, checkouts[0].IdempotencyKey, checkouts[1].IdempotencyKey)
	require.Empty(t, ti.stripe.expiredCheckoutIDs)
	ti.stripe.mu.Lock()
	remoteSessionCount := len(ti.stripe.checkoutResults)
	ti.stripe.mu.Unlock()
	require.Equal(t, 1, remoteSessionCount)
	after, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Equal(t, before.StripeCheckoutIdempotencyKey, after.StripeCheckoutIdempotencyKey)
	require.Equal(t, before.StripeCheckoutExpiresAt, after.StripeCheckoutExpiresAt)
	require.False(t, after.StripeCheckoutSessionID.Valid)
	afterOrganization, err := orgrepo.New(ti.db).GetOrganizationMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Equal(t, beforeOrganization.GramAccountType, afterOrganization.GramAccountType)
	require.Equal(t, beforeOrganization.Whitelisted, afterOrganization.Whitelisted)
	for _, action := range []audit.Action{audit.ActionOrganizationEnterpriseTrialConverted, audit.ActionBillingMetadataCreateStripeCheckout} {
		count, countErr := audittest.AuditLogCountByAction(t.Context(), ti.db, action)
		require.NoError(t, countErr)
		require.Zero(t, count)
	}
}

func TestCreateStripeCheckoutConcurrentLifecycleRotationCreatesOneReplacement(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	trialEnd := time.Now().UTC().Add(7 * 24 * time.Hour)
	require.NoError(t, trialsrepo.New(ti.db).CreateTrial(t.Context(), trialsrepo.CreateTrialParams{
		OrganizationID: ti.orgID, Tier: "enterprise",
		EndsAt: pgtype.Timestamptz{Time: trialEnd, InfinityModifier: pgtype.Finite, Valid: true},
	}))
	ti.stripe.afterCheckoutCreate = func() {
		ti.stripe.afterCheckoutCreate = nil
		_, err := trialsrepo.New(ti.db).ExtendTrial(t.Context(), trialsrepo.ExtendTrialParams{OrganizationID: ti.orgID, ExtendByDays: 1})
		require.NoError(t, err)
	}
	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.Error(t, err)

	expirationArrivals := make(chan string, 2)
	releaseExpiration := make(chan struct{})
	ti.stripe.beforeCheckoutExpire = func(id string) {
		expirationArrivals <- id
		<-releaseExpiration
	}
	type checkoutResult struct {
		session *gen.StripeEmbeddedCheckout
		err     error
	}
	results := make(chan checkoutResult, 2)
	ctx := ti.adminContext(t)
	for range 2 {
		go func() {
			session, callErr := ti.service.CreateStripeCheckout(ctx, &gen.CreateStripeCheckoutPayload{})
			results <- checkoutResult{session: session, err: callErr}
		}()
	}
	require.Equal(t, "cs_1", <-expirationArrivals)
	require.Equal(t, "cs_1", <-expirationArrivals)
	close(releaseExpiration)

	firstResults := []checkoutResult{<-results, <-results}
	finalSecrets := make([]string, 0, 2)
	for _, result := range firstResults {
		if result.err != nil {
			requireOopsCode(t, result.err, oops.CodeConflict)
			result.session, result.err = ti.service.CreateStripeCheckout(ctx, &gen.CreateStripeCheckoutPayload{})
		}
		require.NoError(t, result.err)
		finalSecrets = append(finalSecrets, result.session.ClientSecret)
	}
	require.Equal(t, finalSecrets[0], finalSecrets[1])
	require.NotEmpty(t, finalSecrets[0])
	require.NotEmpty(t, ti.stripe.expiredCheckoutIDs)
	for _, id := range ti.stripe.expiredCheckoutIDs {
		require.Equal(t, "cs_1", id)
	}
	ti.stripe.mu.Lock()
	remoteSessions := make(map[string]checkoutStripeResult, len(ti.stripe.checkoutResults))
	maps.Copy(remoteSessions, ti.stripe.checkoutResults)
	ti.stripe.mu.Unlock()
	require.Len(t, remoteSessions, 2)
	replacementCount := 0
	for _, result := range remoteSessions {
		if result.id == "cs_2" {
			replacementCount++
		}
	}
	require.Equal(t, 1, replacementCount)
	stored, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Equal(t, "cs_2", stored.StripeCheckoutSessionID.String)
}

func TestCreateStripeCheckoutAbandonedRetryPreservesEnterpriseTrialLifecycle(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	require.NoError(t, orgrepo.New(ti.db).SetAccountType(t.Context(), orgrepo.SetAccountTypeParams{
		GramAccountType: string(billing.TierEnterprise),
		ID:              ti.orgID,
	}))
	_, err := orgrepo.New(ti.db).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID:          ti.orgID,
		Name:        "Billing Test Organization",
		Slug:        ti.orgSlug,
		WorkosID:    conv.ToPGText("workos-" + ti.orgID),
		Whitelisted: pgtype.Bool{Bool: true, Valid: true},
	})
	require.NoError(t, err)

	trialEnd := time.Now().UTC().Add(8 * 24 * time.Hour).Truncate(time.Microsecond)
	require.NoError(t, trialsrepo.New(ti.db).CreateTrial(t.Context(), trialsrepo.CreateTrialParams{
		OrganizationID: ti.orgID,
		Tier:           "enterprise",
		EndsAt:         pgtype.Timestamptz{Time: trialEnd, InfinityModifier: pgtype.Finite, Valid: true},
	}))
	beforeTrial, err := trialsrepo.New(ti.db).GetTrial(t.Context(), ti.orgID)
	require.NoError(t, err)
	beforeOrganization, err := orgrepo.New(ti.db).GetOrganizationMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)

	keyQueries := openrouterrepo.New(ti.db)
	_, err = keyQueries.CreateOpenRouterPolicyRow(t.Context(), openrouterrepo.CreateOpenRouterPolicyRowParams{
		OrganizationID: ti.orgID,
		KeyType:        string(openrouter.KeyTypeChat),
		MonthlyCredits: 17,
	})
	require.NoError(t, err)
	require.NoError(t, testrepo.New(ti.db).SetOpenRouterAPIKeyClassificationFixture(t.Context(), testrepo.SetOpenRouterAPIKeyClassificationFixtureParams{
		Disabled:       true,
		DisableCauses:  []string{"admin_lock", "billing_inactive"},
		OrganizationID: ti.orgID,
		KeyType:        string(openrouter.KeyTypeChat),
	}))
	beforeKey, err := keyQueries.GetOpenRouterAPIKey(t.Context(), openrouterrepo.GetOpenRouterAPIKeyParams{
		OrganizationID: ti.orgID,
		KeyType:        string(openrouter.KeyTypeChat),
	})
	require.NoError(t, err)

	beforeFeatures := make(map[productfeatures.Feature]bool, len(productfeatures.TrialRuntimeFeatures))
	for _, featureName := range productfeatures.TrialRuntimeFeatures {
		enabled, featureErr := featurerepo.New(ti.db).IsFeatureEnabled(t.Context(), featurerepo.IsFeatureEnabledParams{
			OrganizationID: ti.orgID,
			FeatureName:    string(featureName),
		})
		require.NoError(t, featureErr)
		beforeFeatures[featureName] = enabled
	}

	firstURL, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	retriedURL, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	require.Equal(t, firstURL, retriedURL)

	afterTrial, err := trialsrepo.New(ti.db).GetTrial(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Equal(t, beforeTrial.Tier, afterTrial.Tier)
	require.Equal(t, beforeTrial.EndsAt, afterTrial.EndsAt)
	require.False(t, afterTrial.ConvertedAt.Valid)
	require.False(t, afterTrial.DemotedAt.Valid)

	afterOrganization, err := orgrepo.New(ti.db).GetOrganizationMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Equal(t, beforeOrganization.GramAccountType, afterOrganization.GramAccountType)
	require.Equal(t, beforeOrganization.Whitelisted, afterOrganization.Whitelisted)
	require.Equal(t, beforeOrganization.DisabledAt, afterOrganization.DisabledAt)

	afterKey, err := keyQueries.GetOpenRouterAPIKey(t.Context(), openrouterrepo.GetOpenRouterAPIKeyParams{
		OrganizationID: ti.orgID,
		KeyType:        string(openrouter.KeyTypeChat),
	})
	require.NoError(t, err)
	require.Equal(t, beforeKey.MonthlyCredits, afterKey.MonthlyCredits)
	require.Equal(t, beforeKey.DisableCauses, afterKey.DisableCauses)
	require.Equal(t, beforeKey.Disabled, afterKey.Disabled)
	require.Equal(t, openrouter.EffectiveDisabled(beforeKey.Disabled, beforeKey.DisableCauses), openrouter.EffectiveDisabled(afterKey.Disabled, afterKey.DisableCauses))

	for featureName, beforeEnabled := range beforeFeatures {
		afterEnabled, featureErr := featurerepo.New(ti.db).IsFeatureEnabled(t.Context(), featurerepo.IsFeatureEnabledParams{
			OrganizationID: ti.orgID,
			FeatureName:    string(featureName),
		})
		require.NoError(t, featureErr)
		require.Equal(t, beforeEnabled, afterEnabled)
	}

	conversionAuditCount, err := audittest.AuditLogCountByAction(t.Context(), ti.db, audit.ActionOrganizationEnterpriseTrialConverted)
	require.NoError(t, err)
	require.Zero(t, conversionAuditCount)
	checkoutAuditCount, err := audittest.AuditLogCountByAction(t.Context(), ti.db, audit.ActionBillingMetadataCreateStripeCheckout)
	require.NoError(t, err)
	require.EqualValues(t, 1, checkoutAuditCount)

	_, err = trialsrepo.New(ti.db).ExtendTrial(t.Context(), trialsrepo.ExtendTrialParams{
		OrganizationID: ti.orgID,
		ExtendByDays:   -30,
	})
	require.NoError(t, err)
	expiredTrials, err := trialsrepo.New(ti.db).ListExpiredTrials(t.Context())
	require.NoError(t, err)
	require.Contains(t, expiredTrials, ti.orgID)
	demotedTrial, err := trialsrepo.New(ti.db).MarkTrialDemoted(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.True(t, demotedTrial.DemotedAt.Valid)
	require.False(t, demotedTrial.ConvertedAt.Valid)
}

func TestCreateStripeCheckoutStartsImmediatelyWhenTrialConverted(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	now := time.Now().UTC()
	require.NoError(t, trialsrepo.New(ti.db).InsertTrialFixture(t.Context(), trialsrepo.InsertTrialFixtureParams{
		OrganizationID: ti.orgID,
		CreatedAt:      pgtype.Timestamptz{Time: now.Add(-24 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		EndsAt:         pgtype.Timestamptz{Time: now.Add(7 * 24 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		ConvertedAt:    pgtype.Timestamptz{Time: now.Add(-time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		DemotedAt:      pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
	}))

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	_, _, checkouts := ti.stripe.snapshot()
	require.Len(t, checkouts, 1)
	require.Nil(t, checkouts[0].TrialEnd)
}

func TestCreateStripeCheckoutReplaysLegacyConvertedTrialReceiptExactly(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	now := time.Now().UTC().Truncate(time.Second)
	ti.service.now = func() time.Time { return now }
	originalInput, originalIntent := seedLegacyConvertedCheckout(t, ti, now, now.Add(7*24*time.Hour))

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	_, _, checkouts := ti.stripe.snapshot()
	require.Len(t, checkouts, 2)
	require.Equal(t, originalInput, checkouts[1])
	require.NotNil(t, checkouts[1].TrialEnd)
	require.Equal(t, originalIntent.billingCycleAnchor, checkouts[1].BillingCycleAnchor)
	require.Equal(t, originalIntent.idempotencyKey, checkouts[1].IdempotencyKey)

	stored, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Equal(t, originalIntent.idempotencyKey, stored.StripeCheckoutIdempotencyKey.String)
	require.Equal(t, "cs_1", stored.StripeCheckoutSessionID.String)
}

func TestCreateStripeCheckoutReplacesLiveHostedLegacySession(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	now := time.Now().UTC().Truncate(time.Second)
	ti.service.now = func() time.Time { return now }
	originalInput, originalIntent := seedLegacyConvertedHostedCheckout(t, ti, now, now.Add(7*24*time.Hour))
	require.Empty(t, originalInput.ReturnURL)
	require.NotEmpty(t, originalInput.SuccessURL)
	require.NotEmpty(t, originalInput.CancelURL)

	checkout, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	require.NotEmpty(t, checkout.ClientSecret)

	require.Equal(t, []string{"cs_1"}, ti.stripe.expiredCheckoutIDs)
	_, _, checkouts := ti.stripe.snapshot()
	require.Len(t, checkouts, 2)
	require.Equal(t, originalInput, checkouts[0])
	require.NotEqual(t, originalIntent.idempotencyKey, checkouts[1].IdempotencyKey)
	require.NotEmpty(t, checkouts[1].ReturnURL)
	require.Empty(t, checkouts[1].SuccessURL)
	require.Empty(t, checkouts[1].CancelURL)
	require.Contains(t, checkouts[1].IdempotencyKey, ":"+stripeCheckoutFormMarker+":")
	require.Nil(t, checkouts[1].TrialEnd)

	stored, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Equal(t, checkouts[1].IdempotencyKey, stored.StripeCheckoutIdempotencyKey.String)
	require.NotEqual(t, "cs_1", stored.StripeCheckoutSessionID.String)
}

func TestCreateStripeCheckoutRejectsLegacyReplayAfterTrialLifecycleChange(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	now := time.Now().UTC().Truncate(time.Second)
	ti.service.now = func() time.Time { return now }
	_, originalIntent := seedLegacyConvertedCheckout(t, ti, now, now.Add(7*24*time.Hour))
	ti.stripe.afterCheckoutCreate = func() {
		err := testrepo.New(ti.db).RecreateTrialGenerationFixture(t.Context(), testrepo.RecreateTrialGenerationFixtureParams{
			Tier:                 "enterprise",
			CreatedAt:            finiteTimestamptz(now.Add(-time.Hour)),
			EndsAt:               finiteTimestamptz(now.Add(14 * 24 * time.Hour)),
			TargetOrganizationID: ti.orgID,
		})
		require.NoError(t, err)
	}

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.Error(t, err)
	requireOopsCode(t, err, oops.CodeConflict)

	stored, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Equal(t, originalIntent.idempotencyKey, stored.StripeCheckoutIdempotencyKey.String)
	require.Equal(t, "cs_1", stored.StripeCheckoutSessionID.String)
}

func TestCreateStripeCheckoutRotatesExpiredLegacyConvertedTrialReceipt(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	preparedAt := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	_, originalIntent := seedLegacyConvertedCheckout(t, ti, preparedAt, preparedAt.Add(7*24*time.Hour))
	now := originalIntent.expiresAt.Add(time.Second)
	ti.service.now = func() time.Time { return now }
	ti.stripe.checkoutState = &stripeclient.CheckoutSessionState{
		Partner:    nil,
		ID:         "cs_1",
		Status:     "expired",
		CustomerID: "cus_test",
	}

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	_, _, checkouts := ti.stripe.snapshot()
	require.Len(t, checkouts, 2)
	require.NotEqual(t, originalIntent.idempotencyKey, checkouts[1].IdempotencyKey)
	require.Nil(t, checkouts[1].TrialEnd)
	require.Greater(t, checkouts[1].ExpiresAt, now)

	stored, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Equal(t, checkouts[1].IdempotencyKey, stored.StripeCheckoutIdempotencyKey.String)
	require.Equal(t, "cs_2", stored.StripeCheckoutSessionID.String)
}

func TestCreateStripeCheckoutStartsImmediatelyWhenTrialDemoted(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	now := time.Now().UTC()
	require.NoError(t, trialsrepo.New(ti.db).InsertTrialFixture(t.Context(), trialsrepo.InsertTrialFixtureParams{
		OrganizationID: ti.orgID,
		CreatedAt:      pgtype.Timestamptz{Time: now.Add(-24 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		EndsAt:         pgtype.Timestamptz{Time: now.Add(7 * 24 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		ConvertedAt:    pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
		DemotedAt:      pgtype.Timestamptz{Time: now.Add(-time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	}))

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	_, _, checkouts := ti.stripe.snapshot()
	require.Len(t, checkouts, 1)
	require.Nil(t, checkouts[0].TrialEnd)
}

func TestCreateStripeCheckoutStartsPaygWhenTrialAtStripeMinimum(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	now := time.Date(2026, time.October, 5, 0, 0, 0, 0, time.UTC)
	ti.service.now = func() time.Time { return now }
	require.NoError(t, trialsrepo.New(ti.db).CreateTrial(t.Context(), trialsrepo.CreateTrialParams{
		OrganizationID: ti.orgID,
		Tier:           "enterprise",
		EndsAt:         pgtype.Timestamptz{Time: now.Add(48 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
	}))

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	_, _, checkouts := ti.stripe.snapshot()
	require.Len(t, checkouts, 1)
	require.Nil(t, checkouts[0].TrialEnd)
}

func TestCreateStripeCheckoutReusesStoredCustomer(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	require.NoError(t, repo.New(ti.db).CreateStripeBillingMetadataFixture(t.Context(), repo.CreateStripeBillingMetadataFixtureParams{
		OrganizationID:   ti.orgID,
		StripeCustomerID: pgtype.Text{String: "cus_stored", Valid: true},
	}))

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	uniqueCustomers, customers, checkouts := ti.stripe.snapshot()
	require.Zero(t, uniqueCustomers)
	require.Empty(t, customers)
	require.Len(t, checkouts, 1)
	require.Equal(t, "cus_stored", checkouts[0].CustomerID)
}

func TestCreateStripeCheckoutRejectsExistingSubscription(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	require.NoError(t, repo.New(ti.db).CreateStripeSubscriptionBillingMetadataFixture(t.Context(), repo.CreateStripeSubscriptionBillingMetadataFixtureParams{
		OrganizationID:       ti.orgID,
		StripeCustomerID:     pgtype.Text{String: "cus_subscribed", Valid: true},
		StripeSubscriptionID: pgtype.Text{String: "sub_existing", Valid: true},
	}))

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.Error(t, err)
	requireOopsCode(t, err, oops.CodeConflict)
	uniqueCustomers, customers, checkouts := ti.stripe.snapshot()
	require.Zero(t, uniqueCustomers)
	require.Empty(t, customers)
	require.Empty(t, checkouts)
}

// An enterprise contract is invoiced, and the webhook ignores a Checkout
// success for a contracted organization, so Checkout must not start: Stripe
// would bill a subscription nothing links. A running enterprise trial still
// starts one (TestCreateStripeCheckoutAbandonedRetryPreservesEnterpriseTrialLifecycle).
func TestCreateStripeCheckoutRejectsContractedEnterpriseOrganization(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name           string
		convertedTrial bool
	}{
		{name: "no trial"},
		{name: "converted enterprise trial", convertedTrial: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ti := newStripeCheckoutTestInstance(t)
			require.NoError(t, orgrepo.New(ti.db).SetAccountType(t.Context(), orgrepo.SetAccountTypeParams{
				ID:              ti.orgID,
				GramAccountType: "enterprise",
			}))
			if tc.convertedTrial {
				now := time.Now().UTC()
				require.NoError(t, trialsrepo.New(ti.db).InsertTrialFixture(t.Context(), trialsrepo.InsertTrialFixtureParams{
					OrganizationID: ti.orgID,
					Tier:           "enterprise",
					CreatedAt:      pgtype.Timestamptz{Time: now.Add(-48 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
					EndsAt:         pgtype.Timestamptz{Time: now.Add(-24 * time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
					ConvertedAt:    pgtype.Timestamptz{Time: now.Add(-time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
					DemotedAt:      pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
				}))
			}

			_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
			require.Error(t, err)
			requireOopsCode(t, err, oops.CodeConflict)
			require.ErrorContains(t, err, "enterprise contract")
			uniqueCustomers, customers, checkouts := ti.stripe.snapshot()
			require.Zero(t, uniqueCustomers)
			require.Empty(t, customers)
			require.Empty(t, checkouts)
		})
	}
}

func TestCreateStripeCheckoutSequentialRequestsCreateCustomerOnce(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	ctx := ti.adminContext(t)

	firstURL, err := ti.service.CreateStripeCheckout(ctx, &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	secondURL, err := ti.service.CreateStripeCheckout(ctx, &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	require.Equal(t, firstURL, secondURL)

	uniqueCustomers, customers, checkouts := ti.stripe.snapshot()
	require.Equal(t, 1, uniqueCustomers)
	require.Len(t, customers, 1)
	require.Len(t, checkouts, 2)
	require.Equal(t, checkouts[0].CustomerID, checkouts[1].CustomerID)
	require.Equal(t, checkouts[0].IdempotencyKey, checkouts[1].IdempotencyKey)
	require.Equal(t, checkouts[0], checkouts[1])
	require.Empty(t, ti.stripe.expiredCheckoutIDs)
	auditCount, err := audittest.AuditLogCountByAction(t.Context(), ti.db, audit.ActionBillingMetadataCreateStripeCheckout)
	require.NoError(t, err)
	require.EqualValues(t, 1, auditCount)
}

func TestPrepareStripeCheckoutIntentReusesAcrossMidnightAndRotatesAfterExpiry(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	beforeMidnight := time.Date(2026, time.August, 14, 23, 50, 0, 0, time.UTC)
	firstProposal := newStripeCheckoutIntent(ti.orgID, beforeMidnight, nil)
	first, err := ti.service.prepareStripeCheckoutIntent(t.Context(), ti.orgID, "cus_test", beforeMidnight, firstProposal, pgtype.Text{String: "", Valid: false}, pgtype.Text{String: "", Valid: false})
	require.NoError(t, err)

	afterMidnight := time.Date(2026, time.August, 15, 0, 10, 0, 0, time.UTC)
	secondProposal := newStripeCheckoutIntent(ti.orgID, afterMidnight, nil)
	require.NotEqual(t, firstProposal.idempotencyKey, secondProposal.idempotencyKey)
	second, err := ti.service.prepareStripeCheckoutIntent(t.Context(), ti.orgID, "cus_test", afterMidnight, secondProposal, pgtype.Text{String: "", Valid: false}, pgtype.Text{String: "", Valid: false})
	require.NoError(t, err)
	require.Equal(t, first.stripeCheckoutIntent, second.stripeCheckoutIntent)

	afterExpiry := first.expiresAt.Add(time.Second)
	replacementProposal := newStripeCheckoutIntent(ti.orgID, afterExpiry, nil)
	replacement, err := ti.service.prepareStripeCheckoutIntent(t.Context(), ti.orgID, "cus_test", afterExpiry, replacementProposal, pgtype.Text{String: "", Valid: false}, pgtype.Text{String: "", Valid: false})
	require.NoError(t, err)
	require.Equal(t, replacementProposal, replacement.stripeCheckoutIntent)
	require.NotEqual(t, first.idempotencyKey, replacement.idempotencyKey)
}

func TestPrepareStripeCheckoutIntentReplacesAttachedLifecycleStaleIntentBeforeLocalExpiry(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	now := time.Date(2026, time.August, 14, 12, 0, 0, 0, time.UTC)
	stale := stripeCheckoutIntent{
		idempotencyKey:     "checkout-session:org:1:2:old-lifecycle",
		billingCycleAnchor: now.Add(7 * 24 * time.Hour),
		expiresAt:          now.Add(4 * time.Hour),
	}
	prepared, err := ti.service.prepareStripeCheckoutIntent(
		t.Context(), ti.orgID, "cus_test", now, stale, pgtype.Text{}, pgtype.Text{},
	)
	require.NoError(t, err)
	_, err = repo.New(ti.db).FinalizeStripeCheckoutIntent(t.Context(), repo.FinalizeStripeCheckoutIntentParams{
		StripeCheckoutSessionID:          "cs_attached",
		OrganizationID:                   ti.orgID,
		StripeCustomerID:                 "cus_test",
		StripeCheckoutIdempotencyKey:     prepared.idempotencyKey,
		StripeCheckoutBillingCycleAnchor: finiteTimestamptz(prepared.billingCycleAnchor),
		StripeCheckoutTrialEnd:           optionalTimestamptz(prepared.trialEnd),
		StripeCheckoutExpiresAt:          finiteTimestamptz(prepared.expiresAt),
	})
	require.NoError(t, err)

	replacement := stripeCheckoutIntent{
		idempotencyKey:     "checkout-session:org:3:4:new-lifecycle",
		billingCycleAnchor: now.Add(8 * 24 * time.Hour),
		expiresAt:          now.Add(5 * time.Hour),
	}
	rotated, err := ti.service.prepareStripeCheckoutIntent(
		t.Context(), ti.orgID, "cus_test", now.Add(time.Minute), replacement, pgtype.Text{},
		pgtype.Text{String: stale.idempotencyKey, Valid: true},
	)
	require.NoError(t, err)
	require.Equal(t, replacement, rotated.stripeCheckoutIntent)
}

func TestPrepareStripeCheckoutIntentRejectsUnauthorizedAttachedLifecycleReplacement(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		replaceKey     string
		subscriptionID string
	}{
		{name: "mismatched lifecycle intent key", replaceKey: "checkout-session:org:wrong:lifecycle:key"},
		{name: "attached subscription", replaceKey: "checkout-session:org:1:2:old-lifecycle", subscriptionID: "sub_attached"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			ti := newStripeCheckoutTestInstance(t)
			now := time.Date(2026, time.August, 14, 12, 0, 0, 0, time.UTC)
			stale := stripeCheckoutIntent{
				idempotencyKey:     "checkout-session:org:1:2:old-lifecycle",
				billingCycleAnchor: now.Add(7 * 24 * time.Hour),
				expiresAt:          now.Add(4 * time.Hour),
			}
			prepared, err := ti.service.prepareStripeCheckoutIntent(
				t.Context(), ti.orgID, "cus_test", now, stale, pgtype.Text{}, pgtype.Text{},
			)
			require.NoError(t, err)
			_, err = repo.New(ti.db).FinalizeStripeCheckoutIntent(t.Context(), repo.FinalizeStripeCheckoutIntentParams{
				StripeCheckoutSessionID:          "cs_attached",
				OrganizationID:                   ti.orgID,
				StripeCustomerID:                 "cus_test",
				StripeCheckoutIdempotencyKey:     prepared.idempotencyKey,
				StripeCheckoutBillingCycleAnchor: finiteTimestamptz(prepared.billingCycleAnchor),
				StripeCheckoutTrialEnd:           optionalTimestamptz(prepared.trialEnd),
				StripeCheckoutExpiresAt:          finiteTimestamptz(prepared.expiresAt),
			})
			require.NoError(t, err)
			if test.subscriptionID != "" {
				require.NoError(t, repo.New(ti.db).SetStripeSubscriptionFixture(t.Context(), repo.SetStripeSubscriptionFixtureParams{
					StripeSubscriptionID: pgtype.Text{String: test.subscriptionID, Valid: true},
					OrganizationID:       ti.orgID,
				}))
			}
			before, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
			require.NoError(t, err)

			replacement := stripeCheckoutIntent{
				idempotencyKey:     "checkout-session:org:3:4:new-lifecycle",
				billingCycleAnchor: now.Add(8 * 24 * time.Hour),
				expiresAt:          now.Add(5 * time.Hour),
			}
			_, err = ti.service.prepareStripeCheckoutIntent(
				t.Context(), ti.orgID, "cus_test", now.Add(time.Minute), replacement, pgtype.Text{},
				pgtype.Text{String: test.replaceKey, Valid: true},
			)
			require.Error(t, err)
			requireOopsCode(t, err, oops.CodeConflict)

			after, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
			require.NoError(t, err)
			require.Equal(t, before, after)
		})
	}
}

func TestCreateStripeCheckoutDoesNotRotateCompletedExpiredSession(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	oldIntent := seedExpiredCheckoutSession(t, ti, "cs_completed")
	ti.stripe.checkoutState = &stripeclient.CheckoutSessionState{
		Partner:        nil,
		ID:             "cs_completed",
		Status:         "complete",
		CustomerID:     "cus_test",
		SubscriptionID: "sub_delayed_webhook",
	}

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.Error(t, err)
	requireOopsCode(t, err, oops.CodeConflict)
	_, _, checkouts := ti.stripe.snapshot()
	require.Empty(t, checkouts)

	stored, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Equal(t, oldIntent.idempotencyKey, stored.StripeCheckoutIdempotencyKey.String)
	require.Equal(t, "cs_completed", stored.StripeCheckoutSessionID.String)
}

func TestCreateStripeCheckoutRotatesStripeConfirmedExpiredSession(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	oldIntent := seedExpiredCheckoutSession(t, ti, "cs_expired")
	ti.stripe.checkoutState = &stripeclient.CheckoutSessionState{
		Partner:    nil,
		ID:         "cs_expired",
		Status:     "expired",
		CustomerID: "cus_test",
	}

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	_, _, checkouts := ti.stripe.snapshot()
	require.Len(t, checkouts, 1)
	require.NotEqual(t, oldIntent.idempotencyKey, checkouts[0].IdempotencyKey)

	stored, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Equal(t, checkouts[0].IdempotencyKey, stored.StripeCheckoutIdempotencyKey.String)
	require.Equal(t, "cs_1", stored.StripeCheckoutSessionID.String)
}

func TestCreateStripeCheckoutAuditsActingUserWithoutStripeMetadata(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	baseline, err := audittest.AuditLogCountByAction(t.Context(), ti.db, audit.ActionBillingMetadataCreateStripeCheckout)
	require.NoError(t, err)

	_, err = ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)

	after, err := audittest.AuditLogCountByAction(t.Context(), ti.db, audit.ActionBillingMetadataCreateStripeCheckout)
	require.NoError(t, err)
	require.Equal(t, baseline+1, after)
	record, err := audittest.LatestAuditLogByAction(t.Context(), ti.db, audit.ActionBillingMetadataCreateStripeCheckout)
	require.NoError(t, err)
	require.Equal(t, ti.userID, record.ActorID)
	require.Equal(t, string(urn.PrincipalTypeUser), record.ActorType)
	require.Equal(t, &ti.email, record.ActorDisplayName)
	require.Equal(t, "billing_metadata", record.SubjectType)
	require.Empty(t, record.Metadata)
	require.Empty(t, record.BeforeSnapshot)
	require.Empty(t, record.AfterSnapshot)
}

func TestCreateStripeCheckoutConcurrentDoubleClickCreatesOneCustomer(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	ctx := ti.adminContext(t)

	type result struct {
		session *gen.StripeEmbeddedCheckout
		err     error
	}
	results := make(chan result, 2)
	var wait sync.WaitGroup
	for range 2 {
		wait.Go(func() {
			checkoutURL, err := ti.service.CreateStripeCheckout(ctx, &gen.CreateStripeCheckoutPayload{})
			results <- result{session: checkoutURL, err: err}
		})
	}
	wait.Wait()
	close(results)

	for result := range results {
		require.NoError(t, result.err)
		require.NotEmpty(t, result.session.ClientSecret)
	}
	uniqueCustomers, customers, checkouts := ti.stripe.snapshot()
	require.Equal(t, 1, uniqueCustomers)
	require.NotEmpty(t, customers)
	require.LessOrEqual(t, len(customers), 2)
	for _, customer := range customers {
		require.Equal(t, "customer:"+ti.orgID, customer.IdempotencyKey)
	}
	require.Len(t, checkouts, 2)
	require.Equal(t, checkouts[0].IdempotencyKey, checkouts[1].IdempotencyKey)
	require.Equal(t, checkouts[0], checkouts[1])

	stored, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.True(t, stored.StripeCustomerID.Valid)
	require.Equal(t, "cus_1", stored.StripeCustomerID.String)
}

func TestCreateStripeCheckoutWaitsForBillingMetadataOrganizationLock(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	holder := testenv.BeginTx(t, t.Context(), ti.service.db)
	require.NoError(t, repo.New(holder).LockBillingMetadataOrganization(t.Context(), ti.orgID))

	ctx, cancel := context.WithCancel(ti.adminContext(t))
	done := make(chan struct{})
	var checkoutErr error
	go func() {
		defer close(done)
		_, checkoutErr = ti.service.CreateStripeCheckout(ctx, &gen.CreateStripeCheckoutPayload{})
	}()
	defer func() {
		cancel()
		cleanupCtx, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancelCleanup()
		select {
		case <-done:
		case <-cleanupCtx.Done():
			t.Error("Checkout did not return after cancellation during cleanup")
		}
	}()

	// The deadline guards the test; cancellation follows an observed lock wait.
	probeCtx, cancelProbe := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancelProbe()
	testenv.WaitForQueryBlockedBy(t, probeCtx, ti.service.db, testenv.BackendPID(holder), "%LockBillingMetadataOrganization%")
	cancel()
	select {
	case <-done:
	case <-probeCtx.Done():
		require.FailNow(t, "Checkout did not return after lock cancellation", "%v", probeCtx.Err())
	}
	require.ErrorIs(t, checkoutErr, context.Canceled)
	require.ErrorContains(t, checkoutErr, "lock billing metadata organization")

	_, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
	require.ErrorIs(t, err, pgx.ErrNoRows, "Checkout must not insert billing metadata before acquiring the organization lock")
	uniqueCustomers, customers, checkouts := ti.stripe.snapshot()
	require.Equal(t, 1, uniqueCustomers, "idempotent Stripe customer creation intentionally precedes the billing metadata lock")
	require.Len(t, customers, 1)
	require.Equal(t, "customer:"+ti.orgID, customers[0].IdempotencyKey)
	require.Empty(t, checkouts)

	require.NoError(t, holder.Rollback(t.Context()))
	checkoutURL, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)
	require.NotEmpty(t, checkoutURL.ClientSecret)
	uniqueCustomers, _, _ = ti.stripe.snapshot()
	require.Equal(t, 1, uniqueCustomers, "retry must reuse the Stripe customer created before cancellation")
}

func TestCreateStripeCheckoutPersistsIntentWhenCheckoutFails(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	ti.stripe.checkoutError = errors.New("Stripe unavailable")

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.Error(t, err)
	requireOopsCode(t, err, oops.CodeUnexpected)
	stored, err := repo.New(ti.db).GetBillingMetadata(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.True(t, stored.StripeCustomerID.Valid)
	require.True(t, stored.StripeCheckoutIdempotencyKey.Valid)
	require.True(t, stored.StripeCheckoutBillingCycleAnchor.Valid)
	require.True(t, stored.StripeCheckoutExpiresAt.Valid)
	require.False(t, stored.StripeCheckoutSessionID.Valid)

	count, err := audittest.AuditLogCountByAction(t.Context(), ti.db, audit.ActionBillingMetadataCreateStripeCheckout)
	require.NoError(t, err)
	require.Zero(t, count)
}

func TestCreateStripeCheckoutStampsOrganizationIdentity(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)

	_, customers, checkouts := ti.stripe.snapshot()
	require.Len(t, customers, 1)
	require.Equal(t, ti.orgID, customers[0].OrganizationID)
	require.Equal(t, ti.orgSlug, customers[0].OrganizationSlug)
	require.Equal(t, "Billing Test Organization", customers[0].OrganizationName)
	require.Equal(t, "free", customers[0].AccountType)
	require.Empty(t, customers[0].Email, "no alert email and no org admins: customer email stays unset")

	require.Len(t, checkouts, 1)
	require.Equal(t, ti.orgID, checkouts[0].OrganizationID)
	require.Empty(t, ti.stripe.updates(), "a freshly created customer must not also be updated")
}

func TestCreateStripeCheckoutUsesBillingAlertEmailForCustomer(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	_, err := repo.New(ti.db).UpsertBillingEmail(t.Context(), repo.UpsertBillingEmailParams{
		OrganizationID: ti.orgID,
		AlertEmail:     conv.ToPGText("finance@example.test"),
	})
	require.NoError(t, err)

	_, err = ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)

	_, customers, _ := ti.stripe.snapshot()
	require.Len(t, customers, 1)
	require.Equal(t, "finance@example.test", customers[0].Email)
}

func TestCreateStripeCheckoutFallsBackToOrganizationAdminEmail(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	ctx := t.Context()
	pool, ok := ti.db.(*pgxpool.Pool)
	require.True(t, ok, "test database must be a pgxpool.Pool to seed system role grants")
	require.NoError(t, authz.SeedSystemRoleGrants(ctx, pool, ti.orgID))
	_, err := usersrepo.New(ti.db).UpsertUser(ctx, usersrepo.UpsertUserParams{
		ID:          ti.userID,
		Email:       ti.email,
		DisplayName: "Billing Admin",
		PhotoUrl:    pgtype.Text{},
		Admin:       false,
	})
	require.NoError(t, err)
	_, err = orgrepo.New(ti.db).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: ti.orgID,
		UserID:         conv.ToPGText(ti.userID),
	})
	require.NoError(t, err)
	_, err = accessrepo.New(ti.db).UpsertOrganizationRoleAssignment(ctx, accessrepo.UpsertOrganizationRoleAssignmentParams{
		OrganizationID:     ti.orgID,
		WorkosUserID:       ti.userID,
		UserID:             conv.ToPGText(ti.userID),
		WorkosMembershipID: conv.ToPGText("membership_" + ti.userID),
		WorkosUpdatedAt:    conv.ToPGTimestamptz(time.Now().UTC()),
		WorkosLastEventID:  conv.ToPGTextEmpty(""),
		WorkosRoleSlug:     authz.SystemRoleAdmin,
	})
	require.NoError(t, err)

	_, err = ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)

	_, customers, _ := ti.stripe.snapshot()
	require.Len(t, customers, 1)
	require.Equal(t, ti.email, customers[0].Email)
}

func TestCreateStripeCheckoutRefreshesExistingCustomerIdentity(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	_, err := repo.New(ti.db).StoreStripeCustomer(t.Context(), repo.StoreStripeCustomerParams{
		OrganizationID:   ti.orgID,
		StripeCustomerID: conv.ToPGText("cus_existing"),
	})
	require.NoError(t, err)

	_, err = ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)

	uniqueCustomers, _, checkouts := ti.stripe.snapshot()
	require.Zero(t, uniqueCustomers, "existing customer must be reused")
	require.Len(t, checkouts, 1)
	require.Equal(t, "cus_existing", checkouts[0].CustomerID)

	updates := ti.stripe.updates()
	require.Len(t, updates, 1)
	require.Equal(t, "cus_existing", updates[0].CustomerID)
	require.Equal(t, ti.orgID, updates[0].OrganizationID)
	require.Equal(t, ti.orgSlug, updates[0].OrganizationSlug)
	require.Equal(t, "Billing Test Organization", updates[0].OrganizationName)
	require.Equal(t, "free", updates[0].AccountType)
}

func TestCreateStripeCheckoutOmitsUnknownAccountType(t *testing.T) {
	t.Parallel()

	ti := newStripeCheckoutTestInstance(t)
	require.NoError(t, orgrepo.New(ti.db).SetAccountType(t.Context(), orgrepo.SetAccountTypeParams{
		GramAccountType: "legacy-unknown",
		ID:              ti.orgID,
	}))

	_, err := ti.service.CreateStripeCheckout(ti.adminContext(t), &gen.CreateStripeCheckoutPayload{})
	require.NoError(t, err)

	_, customers, _ := ti.stripe.snapshot()
	require.Len(t, customers, 1)
	require.Empty(t, customers[0].AccountType, "values outside constants.AccountTypes must not reach Stripe")
}
