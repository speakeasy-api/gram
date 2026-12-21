package usage

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/usage"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	stripeclient "github.com/speakeasy-api/gram/server/internal/thirdparty/stripe"
	trialsrepo "github.com/speakeasy-api/gram/server/internal/trials/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usage/repo"
)

const (
	minimumStripeCheckoutTrialLead       = 48 * time.Hour
	minimumStripeCheckoutSessionLifetime = 30 * time.Minute
	maximumStripeCheckoutSessionLifetime = 24 * time.Hour
	stripeCheckoutExpirySafetyMargin     = time.Minute

	// stripeCheckoutReturnBasePrefix marks the intent key segment that records
	// the Checkout return base URL.
	stripeCheckoutReturnBasePrefix = "return-"
	// stripeCheckoutEmbeddedMarker marks intents created for embedded Checkout.
	// Hosted intents lack it, so a live hosted session is expired instead of
	// replayed: Stripe rejects an idempotency key whose parameters changed.
	stripeCheckoutEmbeddedMarker = "embedded"
	stripeCheckoutFormMarker     = "form-prototype"
	// Persist the appearance version so older intents keep their original parameters.
	stripeCheckoutBrandingV1Marker     = "branding-v1"
	stripeCheckoutBrandingDarkV1Marker = "branding-dark-v1"
	// stripeCheckoutSavedCardsV1Marker marks intents that offer the customer's
	// saved cards, so older intents replay without that parameter.
	stripeCheckoutSavedCardsV1Marker = "saved-cards-v1"
	// stripeCheckoutSessionIDTemplate is the literal Stripe replaces before redirect.
	stripeCheckoutSessionIDTemplate = "{CHECKOUT_SESSION_ID}"
	// maxStripeIdempotencyKeyLength is the longest idempotency key Stripe accepts.
	maxStripeIdempotencyKeyLength = 255
)

type stripeCheckoutIntent struct {
	idempotencyKey     string
	billingCycleAnchor time.Time
	trialEnd           *time.Time
	expiresAt          time.Time
}

type stripeCheckoutTrialFingerprint struct {
	organizationID string
	tier           string
	endsAt         time.Time
	convertedAt    *time.Time
	demotedAt      *time.Time
	createdAt      time.Time
	updatedAt      time.Time
}

type preparedStripeCheckoutIntent struct {
	stripeCheckoutIntent
	customerID string
}

type stripeCheckoutLegacyReplay struct {
	sessionID string
	intent    stripeCheckoutIntent
}

// stripeOrganizationIdentity is stamped onto the Stripe Customer only; Checkout
// requests replay byte-for-byte under their idempotency key.
type stripeOrganizationIdentity struct {
	name        string
	slug        string
	accountType string
	email       string
}

// stripeOrganizationIdentity resolves the identity from organization metadata. The
// customer email prefers the billing alert email and falls back to the first
// organization admin; it stays empty when neither exists. Account types outside
// constants.AccountTypes are dropped rather than leaked into the contract.
func (s *Service) stripeOrganizationIdentity(ctx context.Context, organizationID string, billingMetadata repo.BillingMetadatum) (stripeOrganizationIdentity, error) {
	organization, err := s.orgRepo.GetOrganizationMetadata(ctx, organizationID)
	if err != nil {
		return stripeOrganizationIdentity{}, oops.E(oops.CodeUnexpected, err, "failed to load organization for billing").LogError(ctx, s.logger)
	}

	email := ""
	if billingMetadata.AlertEmail.Valid && billingMetadata.AlertEmail.String != "" {
		email = billingMetadata.AlertEmail.String
	} else {
		admins, adminErr := authz.ResolveOrganizationAdminEmails(ctx, s.db, organizationID)
		if adminErr != nil {
			s.logger.WarnContext(ctx, "failed to resolve organization admin emails for Stripe customer", attr.SlogError(adminErr))
		}
		if len(admins) > 0 {
			email = admins[0]
		}
	}

	accountType := organization.GramAccountType
	if !constants.IsAccountType(accountType) {
		s.logger.WarnContext(ctx, "organization account type is outside the Stripe metadata contract; omitting it", attr.SlogOrganizationID(organizationID))
		accountType = ""
	}

	return stripeOrganizationIdentity{
		name:        organization.Name,
		slug:        organization.Slug,
		accountType: accountType,
		email:       email,
	}, nil
}

// resolveStripeCustomer returns the organization's Stripe customer, creating
// one when billing metadata names none. An existing customer's identity is
// refreshed on a best-effort basis. The caller persists a new customer ID.
func (s *Service) resolveStripeCustomer(ctx context.Context, organizationID, organizationSlug string, billingMetadata repo.BillingMetadatum, identity stripeOrganizationIdentity) (string, error) {
	if billingMetadata.StripeCustomerID.Valid && billingMetadata.StripeCustomerID.String != "" {
		customerID := billingMetadata.StripeCustomerID.String
		// Best effort: keep identity and contract metadata current on customers created
		// before the contract existed, or whose name/email/account type changed.
		if updateErr := s.stripeClient.UpdateCustomer(ctx, stripeclient.UpdateCustomerInput{
			CustomerID:       customerID,
			OrganizationID:   organizationID,
			OrganizationSlug: organizationSlug,
			OrganizationName: identity.name,
			Email:            identity.email,
			AccountType:      identity.accountType,
		}); updateErr != nil {
			s.logger.WarnContext(ctx, "failed to refresh Stripe customer identity", attr.SlogError(updateErr))
		}
		return customerID, nil
	}
	customer, err := s.stripeClient.CreateCustomer(ctx, stripeclient.CreateCustomerInput{
		OrganizationID:   organizationID,
		OrganizationSlug: organizationSlug,
		OrganizationName: identity.name,
		Email:            identity.email,
		AccountType:      identity.accountType,
		IdempotencyKey:   fmt.Sprintf("customer:%s", organizationID),
	})
	if err != nil {
		return "", oops.E(oops.CodeUnexpected, err, "failed to create Stripe customer").LogError(ctx, s.logger)
	}
	return customer.ID, nil
}

type stripeCheckoutSessionExpirer interface {
	ExpireCheckoutSession(context.Context, string) error
}

func (s *Service) CreateStripeCheckout(ctx context.Context, payload *gen.CreateStripeCheckoutPayload) (*gen.StripeEmbeddedCheckout, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ActiveOrganizationID == "" {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}

	if s.stripeClient == nil || s.siteURL == nil || !stripeclient.IsConfigured(s.stripeClient.PublishableKey()) {
		return nil, oops.E(oops.CodeUnavailable, nil, "self-serve billing is temporarily unavailable").LogWarn(ctx, s.logger)
	}

	promotionCodeID, err := s.stripeCheckoutPromotionCodeID(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, err
	}

	theme := ""
	if payload != nil {
		theme = payload.Theme
	}

	now := s.checkoutNow()
	var productTrialEnd *time.Time
	var expectedTrial *stripeCheckoutTrialFingerprint
	unconvertedEnterpriseTrial := false
	trial, err := trialsrepo.New(s.db).GetTrial(ctx, authCtx.ActiveOrganizationID)
	switch {
	case err == nil:
		unconvertedEnterpriseTrial = trial.Tier == "enterprise" && !trial.ConvertedAt.Valid
		expectedTrial = newStripeCheckoutTrialFingerprint(trial)
		if promotionCodeID == "" && trial.Tier == "enterprise" && !trial.ConvertedAt.Valid && !trial.DemotedAt.Valid && trial.EndsAt.Valid && trial.EndsAt.Time.After(now) {
			end := trial.EndsAt.Time.UTC()
			productTrialEnd = &end
		}
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "failed to check the trial lifecycle").LogError(ctx, s.logger)
	}
	// Record the return base on every new intent, the site URL included, so a
	// replay rebuilds the original URLs even after the site URL changes. Only a
	// base URL too long for Stripe's key limit is left out; log it, since that
	// intent would fail to replay across a site URL change.
	returnBaseURL := s.platformHostBaseURL(ctx, s.siteURL)
	proposedIntent, recorded := withStripeCheckoutReturnBase(
		withStripeCheckoutTheme(newStripeCheckoutIntentForTrial(authCtx.ActiveOrganizationID, now, productTrialEnd, expectedTrial), theme),
		returnBaseURL,
	)
	if !recorded {
		s.logger.WarnContext(ctx, "stripe checkout return base too long to record in idempotency key",
			attr.SlogURLFull(returnBaseURL),
		)
	}

	billingMetadata, err := repo.New(s.db).GetBillingMetadata(ctx, authCtx.ActiveOrganizationID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to get billing metadata").LogError(ctx, s.logger)
	}
	if err == nil && billingMetadata.StripeSubscriptionID.Valid {
		return nil, oops.E(oops.CodeConflict, nil, "the organization already has a Stripe subscription").LogWarn(ctx, s.logger)
	}

	legacyReplay, err := legacyConvertedStripeCheckoutReplay(billingMetadata, expectedTrial, now)
	if err != nil {
		return nil, oops.E(oops.CodeUnavailable, err, "failed to recover the previous Stripe Checkout intent").LogWarn(ctx, s.logger)
	}
	// A live embedded receipt can be replayed. A hosted receipt cannot: Stripe
	// returns no client secret for it, and this endpoint rejects that response.
	// Leave the new embedded intent so the hosted session is expired and replaced.
	if legacyReplay != nil && checkoutIntentUsesForm(legacyReplay.intent.idempotencyKey) {
		proposedIntent = legacyReplay.intent
	} else if proposedIntent.trialEnd != nil && proposedIntent.trialEnd.Sub(now) <= minimumStripeCheckoutTrialLead {
		proposedIntent, _ = withStripeCheckoutReturnBase(
			withStripeCheckoutTheme(newStripeCheckoutIntentForTrial(authCtx.ActiveOrganizationID, now, nil, expectedTrial), theme),
			returnBaseURL,
		)
	}

	identity, identityErr := s.stripeOrganizationIdentity(ctx, authCtx.ActiveOrganizationID, billingMetadata)
	if identityErr != nil {
		return nil, identityErr
	}
	// An enterprise contract is invoiced, and the webhook ignores a Checkout
	// success for a contracted organization, so one that paid here would be
	// billed by Stripe with nothing linked. Refuse before any Stripe call. A
	// running enterprise trial is also on the enterprise tier, and Checkout is
	// how it converts.
	if identity.accountType == "enterprise" && !unconvertedEnterpriseTrial {
		return nil, oops.E(oops.CodeConflict, nil, "organizations on an enterprise contract are invoiced and cannot start self-serve Checkout").LogWarn(ctx, s.logger)
	}

	customerID, err := s.resolveStripeCustomer(ctx, authCtx.ActiveOrganizationID, authCtx.OrganizationSlug, billingMetadata, identity)
	if err != nil {
		return nil, err
	}
	replaceLifecycleIntentKey, err := s.expireLifecycleStaleCheckoutSession(ctx, billingMetadata, customerID, authCtx.ActiveOrganizationID, authCtx.OrganizationSlug, proposedIntent, now)
	if err != nil {
		return nil, err
	}
	replaceExpiredSessionID, err := s.expiredCheckoutSessionForReplacement(ctx, billingMetadata, customerID, now)
	if err != nil {
		return nil, err
	}

	if replaceExpiredSessionID.Valid {
		// Authorize replacement of this exact intent even before its scheduled
		// expiry; the preparation transaction still protects concurrent winners.
		replaceLifecycleIntentKey = billingMetadata.StripeCheckoutIdempotencyKey
		legacyReplay = nil
		proposedIntent = withStripeCheckoutTheme(newStripeCheckoutIntentForTrial(authCtx.ActiveOrganizationID, now, productTrialEnd, expectedTrial), theme)
		if proposedIntent.trialEnd != nil && proposedIntent.trialEnd.Sub(now) <= minimumStripeCheckoutTrialLead {
			proposedIntent = withStripeCheckoutTheme(newStripeCheckoutIntentForTrial(authCtx.ActiveOrganizationID, now, nil, expectedTrial), theme)
		}
		// Anchors and expiry can be identical to the expired session's. Derive a
		// stable replacement key from its ID so retries cannot replay that session.
		digest := sha256.Sum256([]byte(replaceExpiredSessionID.String))
		proposedIntent.idempotencyKey = strings.Replace(proposedIntent.idempotencyKey, "checkout-session:", fmt.Sprintf("checkout-session-%x:", digest[:12]), 1)
		proposedIntent, _ = withStripeCheckoutReturnBase(proposedIntent, returnBaseURL)
	}

	var preparedIntent preparedStripeCheckoutIntent
	var checkout *stripeclient.CheckoutSession
	for attempt := range 2 {
		preparedIntent, err = s.prepareStripeCheckoutIntent(ctx, authCtx.ActiveOrganizationID, customerID, now, proposedIntent, replaceExpiredSessionID, replaceLifecycleIntentKey)
		if err != nil {
			return nil, err
		}
		if legacyReplay != nil && !preparedIntent.expiresAt.After(s.checkoutNow()) {
			return nil, oops.E(oops.CodeConflict, nil, "the previous Stripe Checkout session expired while it was being recovered").LogWarn(ctx, s.logger)
		}
		// A reused live intent keeps the return host it was created on, even when
		// this request arrived on another host.
		billingURL, err := stripeCheckoutBillingURL(preparedIntent.idempotencyKey, s.siteURL, authCtx.OrganizationSlug)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "stored Stripe Checkout intent is incomplete").LogError(ctx, s.logger)
		}

		checkoutInput := checkoutSessionInput(
			preparedIntent.customerID,
			authCtx.ActiveOrganizationID,
			authCtx.OrganizationSlug,
			preparedIntent.stripeCheckoutIntent,
			billingURL,
		)
		checkoutInput.PromotionCodeID = promotionCodeID
		checkout, err = s.stripeClient.CreateCheckoutSession(ctx, checkoutInput)
		if err == nil {
			break
		}
		if attempt != 0 || proposedIntent.trialEnd != nil || preparedIntent.trialEnd == nil ||
			preparedIntent.idempotencyKey == proposedIntent.idempotencyKey ||
			!errors.Is(err, stripeclient.ErrCheckoutTrialEndInvalid) {
			return nil, oops.E(oops.CodeUnexpected, err, "failed to create Stripe Checkout session").LogError(ctx, s.logger)
		}
		// Stripe rejected the original parameters, rather than returning a
		// previously created session. Replace this exact intent and retry once;
		// ambiguous failures (including timeouts) must keep the original key.
		replaceLifecycleIntentKey = pgtype.Text{String: preparedIntent.idempotencyKey, Valid: true}
	}
	if checkout.ID == "" || checkout.ClientSecret == "" {
		return nil, oops.E(oops.CodeUnexpected, nil, "Stripe Checkout did not return a complete embedded session").LogError(ctx, s.logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to finalize Stripe Checkout").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	err = validateStripeCheckoutTrialTx(ctx, dbtx, authCtx.ActiveOrganizationID, expectedTrial, preparedIntent, legacyReplay, s.checkoutNow())
	if err != nil {
		if errors.Is(err, errStripeCheckoutTrialLifecycleChanged) || isStripeCheckoutCASConflict(err) {
			return nil, oops.E(oops.CodeConflict, err, "trial lifecycle changed while Stripe Checkout was being created").LogWarn(ctx, s.logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "failed to validate enterprise trial during Stripe Checkout").LogError(ctx, s.logger)
	}

	finalized, err := repo.New(dbtx).FinalizeStripeCheckoutIntent(ctx, repo.FinalizeStripeCheckoutIntentParams{
		StripeCheckoutSessionID:          checkout.ID,
		OrganizationID:                   authCtx.ActiveOrganizationID,
		StripeCustomerID:                 preparedIntent.customerID,
		StripeCheckoutIdempotencyKey:     preparedIntent.idempotencyKey,
		StripeCheckoutBillingCycleAnchor: finiteTimestamptz(preparedIntent.billingCycleAnchor),
		StripeCheckoutTrialEnd:           optionalTimestamptz(preparedIntent.trialEnd),
		StripeCheckoutExpiresAt:          finiteTimestamptz(preparedIntent.expiresAt),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) || isStripeCheckoutCASConflict(err) {
			return nil, oops.E(oops.CodeConflict, err, "billing state changed while Checkout was being created").LogWarn(ctx, s.logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "failed to finalize Stripe Checkout").LogError(ctx, s.logger)
	}

	if finalized.AttachedNewSession {
		if err := s.auditLogger.LogBillingMetadataCreateStripeCheckout(ctx, dbtx, audit.LogBillingMetadataCreateStripeCheckoutEvent{
			OrganizationID:     authCtx.ActiveOrganizationID,
			Actor:              urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
			ActorDisplayName:   authCtx.Email,
			ActorSlug:          nil,
			BillingMetadataURN: urn.NewBillingMetadata(finalized.BillingMetadataID),
		}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "failed to record Stripe Checkout audit event").LogError(ctx, s.logger)
		}
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to finalize Stripe Checkout").LogError(ctx, s.logger)
	}

	return &gen.StripeEmbeddedCheckout{
		ClientSecret:   checkout.ClientSecret,
		PublishableKey: s.stripeClient.PublishableKey(),
	}, nil
}

func checkoutSessionInput(customerID, organizationID, organizationSlug string, intent stripeCheckoutIntent, billingURL string) stripeclient.CreateCheckoutSessionInput {
	input := stripeclient.CreateCheckoutSessionInput{
		PromotionCodeID:              "",
		EmbeddedBrandingV1:           false,
		EmbeddedBrandingDarkV1:       false,
		EmbeddedForm:                 false,
		RedisplaySavedPaymentMethods: strings.Contains(intent.idempotencyKey, ":"+stripeCheckoutSavedCardsV1Marker+":"),
		CustomerID:                   customerID,
		OrganizationID:               organizationID,
		OrganizationSlug:             organizationSlug,
		SuccessURL:                   "",
		CancelURL:                    "",
		ReturnURL:                    "",
		TrialEnd:                     intent.trialEnd,
		BillingCycleAnchor:           intent.billingCycleAnchor,
		ExpiresAt:                    intent.expiresAt,
		IdempotencyKey:               intent.idempotencyKey,
	}
	if checkoutIntentEmbedded(intent.idempotencyKey) {
		input.ReturnURL = stripeCheckoutEmbeddedReturnURL(billingURL)
		input.EmbeddedForm = checkoutIntentUsesForm(intent.idempotencyKey)
		input.EmbeddedBrandingV1 = strings.Contains(intent.idempotencyKey, ":"+stripeCheckoutBrandingV1Marker+":")
		input.EmbeddedBrandingDarkV1 = strings.Contains(intent.idempotencyKey, ":"+stripeCheckoutBrandingDarkV1Marker+":")
		return input
	}
	input.SuccessURL = billingURL
	input.CancelURL = billingURL
	return input
}

func checkoutIntentEmbedded(idempotencyKey string) bool {
	return strings.Contains(idempotencyKey, ":"+stripeCheckoutEmbeddedMarker+":") || checkoutIntentUsesForm(idempotencyKey)
}

func checkoutIntentUsesForm(key string) bool {
	return strings.Contains(key, ":"+stripeCheckoutFormMarker+":")
}

func stripeCheckoutEmbeddedReturnURL(billingURL string) string {
	return billingURL + "?session_id=" + stripeCheckoutSessionIDTemplate
}

func (s *Service) prepareStripeCheckoutIntent(
	ctx context.Context,
	organizationID string,
	customerID string,
	preparedAt time.Time,
	proposed stripeCheckoutIntent,
	replaceExpiredSessionID pgtype.Text,
	replaceLifecycleIntentKey pgtype.Text,
) (preparedStripeCheckoutIntent, error) {
	// Remote verification must not retain an organization lock or transaction.
	observed, observedKey, err := s.pendingPartnerCheckout(ctx, organizationID)
	if err != nil {
		return preparedStripeCheckoutIntent{}, err
	}
	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return preparedStripeCheckoutIntent{}, oops.E(oops.CodeUnexpected, err, "failed to prepare Stripe Checkout").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	queries := repo.New(dbtx)
	// Serialize first writes before either unique index sees a concurrent insert.
	if err := queries.LockBillingMetadataOrganization(ctx, organizationID); err != nil {
		return preparedStripeCheckoutIntent{}, oops.E(oops.CodeUnexpected, err, "lock billing metadata organization").LogError(ctx, s.logger)
	}
	// Activation uses this same organization advisory lock before recording a redemption.
	redeemed, err := queries.HasRedeemedSelectedPromotion(ctx, organizationID)
	if err != nil {
		return preparedStripeCheckoutIntent{}, oops.E(oops.CodeUnexpected, err, "check promotion redemption history").LogError(ctx, s.logger)
	}
	if redeemed {
		return preparedStripeCheckoutIntent{}, oops.E(oops.CodeConflict, nil, "this organization's promotion has already been redeemed; contact support to restart billing without reusing this promotion")
	}
	stored, err := queries.StoreStripeCustomer(ctx, repo.StoreStripeCustomerParams{
		OrganizationID:   organizationID,
		StripeCustomerID: pgtype.Text{String: customerID, Valid: true},
	})
	if err != nil {
		if isStripeCheckoutCASConflict(err) {
			return preparedStripeCheckoutIntent{}, oops.E(oops.CodeConflict, err, "billing state changed while Checkout was being prepared").LogWarn(ctx, s.logger)
		}
		return preparedStripeCheckoutIntent{}, oops.E(oops.CodeUnexpected, err, "failed to store Stripe customer").LogError(ctx, s.logger)
	}
	if !stored.StripeCustomerID.Valid || stored.StripeCustomerID.String != customerID {
		return preparedStripeCheckoutIntent{}, oops.E(oops.CodeConflict, nil, "billing customer changed while Checkout was being prepared").LogWarn(ctx, s.logger)
	}

	application, applicationErr := orgrepo.New(dbtx).GetOrganizationPromotionApplication(ctx, organizationID)
	if applicationErr != nil && !errors.Is(applicationErr, pgx.ErrNoRows) {
		return preparedStripeCheckoutIntent{}, fmt.Errorf("load pending partner application: %w", applicationErr)
	}
	if applicationErr == nil && !application.RedeemedAt.Valid && stored.StripeCheckoutSessionID.Valid {
		if observed == nil || observedKey != stored.StripeCheckoutIdempotencyKey || observed.ID != stored.StripeCheckoutSessionID.String {
			return preparedStripeCheckoutIntent{}, oops.E(oops.CodeConflict, nil, "partner Checkout binding changed during verification; retry")
		}
		current := observed
		if current == nil || current.ID != stored.StripeCheckoutSessionID.String || current.CustomerID != customerID {
			return preparedStripeCheckoutIntent{}, errors.New("partner Checkout state does not match persisted intent")
		}
		if current.Status == "complete" {
			return preparedStripeCheckoutIntent{}, oops.E(oops.CodeConflict, nil, "partner Checkout is still being reconciled; do not start another subscription")
		}
	}

	prepared, err := queries.PrepareStripeCheckoutIntent(ctx, repo.PrepareStripeCheckoutIntentParams{
		StripeCheckoutIdempotencyKey:     proposed.idempotencyKey,
		StripeCheckoutBillingCycleAnchor: finiteTimestamptz(proposed.billingCycleAnchor),
		StripeCheckoutTrialEnd:           optionalTimestamptz(proposed.trialEnd),
		StripeCheckoutExpiresAt:          finiteTimestamptz(proposed.expiresAt),
		PreparedAt:                       finiteTimestamptz(preparedAt),
		TrialFingerprint:                 checkoutIntentTrialFingerprint(proposed.idempotencyKey),
		OrganizationID:                   organizationID,
		StripeCustomerID:                 customerID,
		ReplaceExpiredSessionID:          replaceExpiredSessionID,
		ReplaceLifecycleIntentKey:        replaceLifecycleIntentKey,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) || isStripeCheckoutCASConflict(err) {
			return preparedStripeCheckoutIntent{}, oops.E(oops.CodeConflict, err, "billing state changed while Checkout was being prepared").LogWarn(ctx, s.logger)
		}
		return preparedStripeCheckoutIntent{}, oops.E(oops.CodeUnexpected, err, "failed to prepare Stripe Checkout").LogError(ctx, s.logger)
	}

	intent, err := checkoutIntentFromRow(prepared)
	if err != nil {
		return preparedStripeCheckoutIntent{}, oops.E(oops.CodeUnexpected, err, "stored Stripe Checkout intent is incomplete").LogError(ctx, s.logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return preparedStripeCheckoutIntent{}, oops.E(oops.CodeUnexpected, err, "failed to prepare Stripe Checkout").LogError(ctx, s.logger)
	}

	return preparedStripeCheckoutIntent{
		stripeCheckoutIntent: intent,
		customerID:           customerID,
	}, nil
}

func isStripeCheckoutCASConflict(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == pgerrcode.DeadlockDetected || pgErr.Code == pgerrcode.SerializationFailure)
}

// stripeCheckoutPromotionCodeID reads the immutable promotion code ID captured during partner
// signup. Do not resolve it from current offer configuration: Checkout retries
// must keep the same parameters even after deployment configuration changes.
func (s *Service) stripeCheckoutPromotionCodeID(ctx context.Context, organizationID string) (string, error) {
	application, err := s.orgRepo.GetOrganizationPromotionApplication(ctx, organizationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", oops.E(oops.CodeUnexpected, err, "failed to load promotion application for billing").LogError(ctx, s.logger)
	}
	// Refuse before stale-intent recovery can replay a Stripe create request.
	// prepareStripeCheckoutIntent repeats this check under the activation lock.
	if application.RedeemedAt.Valid {
		return "", oops.E(oops.CodeConflict, nil, "this organization's promotion has already been redeemed; contact support to restart billing without reusing this promotion")
	}
	return application.StripePromotionCodeID, nil
}

func (s *Service) checkoutNow() time.Time {
	if s.now == nil {
		return time.Now().UTC().Truncate(time.Second)
	}
	return s.now().UTC().Truncate(time.Second)
}

func (s *Service) expireLifecycleStaleCheckoutSession(
	ctx context.Context,
	metadata repo.BillingMetadatum,
	customerID, organizationID, organizationSlug string,
	proposed stripeCheckoutIntent,
	now time.Time,
) (pgtype.Text, error) {
	sameLifecycle := metadata.StripeCheckoutIdempotencyKey.Valid &&
		checkoutIntentTrialFingerprint(metadata.StripeCheckoutIdempotencyKey.String) == checkoutIntentTrialFingerprint(proposed.idempotencyKey) &&
		checkoutIntentEmbedded(metadata.StripeCheckoutIdempotencyKey.String) == checkoutIntentEmbedded(proposed.idempotencyKey) &&
		checkoutIntentUsesForm(metadata.StripeCheckoutIdempotencyKey.String) == checkoutIntentUsesForm(proposed.idempotencyKey)
	if !metadata.StripeCheckoutIdempotencyKey.Valid || !metadata.StripeCheckoutExpiresAt.Valid ||
		!metadata.StripeCheckoutExpiresAt.Time.After(now) || sameLifecycle {
		return pgtype.Text{String: "", Valid: false}, nil
	}

	staleIntent, err := checkoutIntentFromMetadata(metadata)
	if err != nil {
		return pgtype.Text{}, oops.E(oops.CodeUnavailable, err, "failed to recover the previous Stripe Checkout intent").LogWarn(ctx, s.logger)
	}
	sessionID := ""
	if metadata.StripeCheckoutSessionID.Valid {
		sessionID = metadata.StripeCheckoutSessionID.String
	} else {
		// Same idempotency key as the original request, so the input must match it exactly.
		billingURL, urlErr := stripeCheckoutBillingURL(staleIntent.idempotencyKey, s.siteURL, organizationSlug)
		if urlErr != nil {
			return pgtype.Text{}, oops.E(oops.CodeUnavailable, urlErr, "failed to recover the previous Stripe Checkout intent").LogWarn(ctx, s.logger)
		}
		promotionCodeID, err := s.stripeCheckoutPromotionCodeID(ctx, organizationID)
		if err != nil {
			return pgtype.Text{}, err
		}
		checkoutInput := checkoutSessionInput(
			customerID, organizationID, organizationSlug, staleIntent, billingURL,
		)
		checkoutInput.PromotionCodeID = promotionCodeID
		stale, createErr := s.stripeClient.CreateCheckoutSession(ctx, checkoutInput)
		if createErr != nil || stale == nil || stale.ID == "" {
			return pgtype.Text{}, oops.E(oops.CodeUnavailable, createErr, "failed to recover the previous Stripe Checkout session").LogWarn(ctx, s.logger)
		}
		sessionID = stale.ID
	}
	expirer, ok := s.stripeClient.(stripeCheckoutSessionExpirer)
	if !ok {
		return pgtype.Text{}, oops.E(oops.CodeUnavailable, nil, "Stripe Checkout expiration is unavailable").LogWarn(ctx, s.logger)
	}
	if err := expirer.ExpireCheckoutSession(ctx, sessionID); err != nil {
		state, retrieveErr := s.stripeClient.GetCheckoutSession(ctx, sessionID)
		if retrieveErr != nil || state == nil || state.ID != sessionID || state.CustomerID != customerID || state.Status != "expired" || state.SubscriptionID != "" {
			return pgtype.Text{}, oops.E(oops.CodeUnavailable, err, "failed to expire the previous Stripe Checkout session").LogWarn(ctx, s.logger)
		}
	}
	return pgtype.Text{String: staleIntent.idempotencyKey, Valid: true}, nil
}

func (s *Service) expiredCheckoutSessionForReplacement(
	ctx context.Context,
	metadata repo.BillingMetadatum,
	customerID string,
	now time.Time,
) (pgtype.Text, error) {
	if !metadata.StripeCheckoutSessionID.Valid {
		return pgtype.Text{String: "", Valid: false}, nil
	}

	sessionID := metadata.StripeCheckoutSessionID.String
	state, err := s.stripeClient.GetCheckoutSession(ctx, sessionID)
	if err != nil {
		return pgtype.Text{String: "", Valid: false}, oops.E(oops.CodeUnavailable, err, "failed to verify the previous Stripe Checkout session").LogWarn(ctx, s.logger)
	}
	if state == nil || state.ID != sessionID || state.CustomerID != customerID {
		return pgtype.Text{String: "", Valid: false}, oops.E(oops.CodeUnavailable, nil, "previous Stripe Checkout state does not match billing metadata").LogWarn(ctx, s.logger)
	}
	// Stripe can expire a session before its scheduled expiry. Conversely, an
	// open session remains reusable only while its durable intent is live.
	if state.Status == "open" && state.SubscriptionID == "" &&
		metadata.StripeCheckoutExpiresAt.Valid && metadata.StripeCheckoutExpiresAt.Time.After(now) {
		return pgtype.Text{String: "", Valid: false}, nil
	}
	if state.Status != "expired" || state.SubscriptionID != "" {
		return pgtype.Text{String: "", Valid: false}, oops.E(oops.CodeConflict, nil, "the previous Stripe Checkout session is still being reconciled").LogWarn(ctx, s.logger)
	}

	return pgtype.Text{String: sessionID, Valid: true}, nil
}

func checkoutIntentFromMetadata(metadata repo.BillingMetadatum) (stripeCheckoutIntent, error) {
	return checkoutIntentFromFields(metadata.StripeCheckoutIdempotencyKey, metadata.StripeCheckoutBillingCycleAnchor, metadata.StripeCheckoutTrialEnd, metadata.StripeCheckoutExpiresAt)
}

func checkoutIntentFromRow(row repo.PrepareStripeCheckoutIntentRow) (stripeCheckoutIntent, error) {
	return checkoutIntentFromFields(row.StripeCheckoutIdempotencyKey, row.StripeCheckoutBillingCycleAnchor, row.StripeCheckoutTrialEnd, row.StripeCheckoutExpiresAt)
}

func checkoutIntentFromFields(idempotencyKey pgtype.Text, billingCycleAnchor, storedTrialEnd, expiresAt pgtype.Timestamptz) (stripeCheckoutIntent, error) {
	if !idempotencyKey.Valid || !billingCycleAnchor.Valid || !expiresAt.Valid {
		return stripeCheckoutIntent{}, errors.New("required Checkout intent field is null")
	}

	var trialEnd *time.Time
	if storedTrialEnd.Valid {
		value := storedTrialEnd.Time.UTC()
		trialEnd = &value
	}

	return stripeCheckoutIntent{
		idempotencyKey:     idempotencyKey.String,
		billingCycleAnchor: billingCycleAnchor.Time.UTC(),
		trialEnd:           trialEnd,
		expiresAt:          expiresAt.Time.UTC(),
	}, nil
}

func legacyConvertedStripeCheckoutReplay(metadata repo.BillingMetadatum, trial *stripeCheckoutTrialFingerprint, now time.Time) (*stripeCheckoutLegacyReplay, error) {
	if trial == nil || trial.convertedAt == nil || trial.demotedAt != nil ||
		metadata.StripeSubscriptionID.Valid ||
		!metadata.StripeCustomerID.Valid || metadata.StripeCustomerID.String == "" ||
		!metadata.StripeCheckoutSessionID.Valid || metadata.StripeCheckoutSessionID.String == "" ||
		!metadata.StripeCheckoutExpiresAt.Valid || !metadata.StripeCheckoutExpiresAt.Time.After(now) {
		return nil, nil
	}

	intent, err := checkoutIntentFromMetadata(metadata)
	if err != nil {
		return nil, err
	}
	if intent.trialEnd == nil ||
		!intent.trialEnd.Equal(intent.billingCycleAnchor) ||
		!intent.trialEnd.Equal(nextStripeBillingCycleAnchor(now, &trial.endsAt)) ||
		checkoutIntentTrialFingerprint(intent.idempotencyKey) == stripeCheckoutTrialFingerprintDigest(trial) {
		return nil, nil
	}

	return &stripeCheckoutLegacyReplay{
		sessionID: metadata.StripeCheckoutSessionID.String,
		intent:    intent,
	}, nil
}

// withStripeCheckoutTheme selects an immutable preset only for newly proposed intents.
// Persisted intents are replayed unchanged, even when the requested theme changes.
func withStripeCheckoutTheme(intent stripeCheckoutIntent, theme string) stripeCheckoutIntent {
	if theme == "dark" {
		intent.idempotencyKey = strings.Replace(intent.idempotencyKey, ":"+stripeCheckoutBrandingV1Marker+":", ":"+stripeCheckoutBrandingDarkV1Marker+":", 1)
	}
	return intent
}

func newStripeCheckoutIntent(organizationID string, now time.Time, productTrialEnd *time.Time) stripeCheckoutIntent {
	return newStripeCheckoutIntentForTrial(organizationID, now, productTrialEnd, nil)
}

func newStripeCheckoutIntentForTrial(organizationID string, now time.Time, productTrialEnd *time.Time, trial *stripeCheckoutTrialFingerprint) stripeCheckoutIntent {
	now = now.UTC().Truncate(time.Second)
	anchor := nextStripeBillingCycleAnchor(now, productTrialEnd)
	if productTrialEnd == nil && anchor.Sub(now) < minimumStripeCheckoutSessionLifetime+stripeCheckoutExpirySafetyMargin {
		anchor = anchor.AddDate(0, 0, 1)
	}

	expiresAt := anchor.Add(-stripeCheckoutExpirySafetyMargin)
	latestExpiration := now.Add(maximumStripeCheckoutSessionLifetime - stripeCheckoutExpirySafetyMargin)
	if latestExpiration.Before(expiresAt) {
		expiresAt = latestExpiration
	}

	var stripeTrialEnd *time.Time
	if productTrialEnd != nil {
		alignedTrialEnd := anchor
		stripeTrialEnd = &alignedTrialEnd
	}

	return stripeCheckoutIntent{
		idempotencyKey:     fmt.Sprintf("checkout-session:%s:%d:%d:%s:%s:%s:%s", organizationID, anchor.Unix(), expiresAt.Unix(), stripeCheckoutFormMarker, stripeCheckoutBrandingV1Marker, stripeCheckoutSavedCardsV1Marker, stripeCheckoutTrialFingerprintDigest(trial)),
		billingCycleAnchor: anchor,
		trialEnd:           stripeTrialEnd,
		expiresAt:          expiresAt,
	}
}

func newStripeCheckoutTrialFingerprint(trial trialsrepo.Trial) *stripeCheckoutTrialFingerprint {
	return &stripeCheckoutTrialFingerprint{
		organizationID: trial.OrganizationID, tier: trial.Tier, endsAt: trial.EndsAt.Time.UTC(),
		convertedAt: checkoutOptionalTime(trial.ConvertedAt), demotedAt: checkoutOptionalTime(trial.DemotedAt),
		createdAt: trial.CreatedAt.Time.UTC(), updatedAt: trial.UpdatedAt.Time.UTC(),
	}
}

func stripeCheckoutTrialFingerprintDigest(trial *stripeCheckoutTrialFingerprint) string {
	if trial == nil {
		return "none"
	}
	payload := fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s\x00%s\x00%s", trial.organizationID, trial.tier, trial.endsAt.Format(time.RFC3339Nano), checkoutOptionalTimeString(trial.convertedAt), checkoutOptionalTimeString(trial.demotedAt), trial.createdAt.Format(time.RFC3339Nano), trial.updatedAt.Format(time.RFC3339Nano))
	sum := sha256.Sum256([]byte(payload))
	return fmt.Sprintf("%x", sum[:12])
}

func checkoutIntentTrialFingerprint(idempotencyKey string) string {
	for index := len(idempotencyKey) - 1; index >= 0; index-- {
		if idempotencyKey[index] == ':' {
			return idempotencyKey[index+1:]
		}
	}
	return ""
}

// withStripeCheckoutReturnBase records the return base URL in the intent key,
// just before the trial fingerprint, which stays the last segment. It records
// the site URL too. Stripe replays a key only with byte-identical input, so
// every replay of the intent derives its return URLs from the key rather than
// from the request host or the current site URL. The base URL is base64url
// encoded because the key's segments are colon-separated. A base URL too long
// to fit in Stripe's idempotency key limit is left out, so Checkout returns to
// the site URL and the second result is false: such an intent is not safe to
// replay across a site URL change.
func withStripeCheckoutReturnBase(intent stripeCheckoutIntent, returnBaseURL string) (stripeCheckoutIntent, bool) {
	separator := strings.LastIndexByte(intent.idempotencyKey, ':')
	key := intent.idempotencyKey[:separator] + ":" + stripeCheckoutReturnBasePrefix +
		base64.RawURLEncoding.EncodeToString([]byte(returnBaseURL)) + intent.idempotencyKey[separator:]
	if len(key) > maxStripeIdempotencyKeyLength {
		return intent, false
	}
	intent.idempotencyKey = key
	return intent, true
}

// stripeCheckoutBillingURL returns the Checkout success and cancel URL for an
// intent key: the billing page on the return base URL recorded in the key, or
// on siteURL for a key that records none. Keys without a return segment were
// issued for the site host before every key recorded one; they keep resolving
// to the current site URL as they always have.
func stripeCheckoutBillingURL(idempotencyKey string, siteURL *url.URL, organizationSlug string) (string, error) {
	base := siteURL
	segments := strings.Split(idempotencyKey, ":")
	if len(segments) >= 2 {
		if encoded, ok := strings.CutPrefix(segments[len(segments)-2], stripeCheckoutReturnBasePrefix); ok {
			raw, err := base64.RawURLEncoding.DecodeString(encoded)
			if err != nil {
				return "", fmt.Errorf("decode Checkout return base URL: %w", err)
			}
			base, err = url.Parse(string(raw))
			if err != nil {
				return "", fmt.Errorf("parse Checkout return base URL: %w", err)
			}
		}
	}
	return base.JoinPath(organizationSlug, "billing").String(), nil
}

func checkoutOptionalTime(value pgtype.Timestamptz) *time.Time {
	if !value.Valid {
		return nil
	}
	result := value.Time.UTC()
	return &result
}

func checkoutOptionalTimeString(value *time.Time) string {
	if value == nil {
		return "null"
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func finiteTimestamptz(value time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: value.UTC(), InfinityModifier: pgtype.Finite, Valid: true}
}

func optionalTimestamptz(value *time.Time) pgtype.Timestamptz {
	if value == nil {
		return pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	}
	return finiteTimestamptz(*value)
}

func nextStripeBillingCycleAnchor(now time.Time, trialEnd *time.Time) time.Time {
	start := now.UTC()
	if trialEnd != nil {
		start = trialEnd.UTC()
	}

	midnight := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
	if trialEnd != nil && start.Equal(midnight) {
		return midnight
	}
	return midnight.AddDate(0, 0, 1)
}

// pendingPartnerCheckout observes only the saved session. The caller compares
// both session and intent key under the billing lock before using this read.
// Open can become complete while we wait, but the same intent can only be replayed;
// replacing it still requires the existing exact-key/expired-session CAS guards.
func (s *Service) pendingPartnerCheckout(ctx context.Context, organizationID string) (*stripeclient.CheckoutSessionState, pgtype.Text, error) {
	metadata, err := repo.New(s.db).GetBillingMetadata(ctx, organizationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, pgtype.Text{String: "", Valid: false}, nil
	}
	if err != nil {
		return nil, pgtype.Text{String: "", Valid: false}, fmt.Errorf("load pending Checkout binding: %w", err)
	}
	if !metadata.StripeCheckoutSessionID.Valid {
		return nil, pgtype.Text{String: "", Valid: false}, nil
	}
	application, err := s.orgRepo.GetOrganizationPromotionApplication(ctx, organizationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, pgtype.Text{String: "", Valid: false}, nil
	}
	if err != nil {
		return nil, pgtype.Text{String: "", Valid: false}, fmt.Errorf("load pending partner acceptance: %w", err)
	}
	if application.RedeemedAt.Valid {
		return nil, pgtype.Text{String: "", Valid: false}, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	current, err := s.stripeClient.GetCheckoutSession(readCtx, metadata.StripeCheckoutSessionID.String)
	if err != nil {
		return nil, pgtype.Text{String: "", Valid: false}, fmt.Errorf("verify pending partner Checkout: %w", err)
	}
	return current, metadata.StripeCheckoutIdempotencyKey, nil
}
