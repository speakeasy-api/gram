package identitychaining

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
)

// acquire issues one ID-JAG from src and redeems it for an authorized
// selection. Nothing here replays a request after an ambiguous submission. The
// boolean reports whether an ID-JAG passed validation before redemption.
func (c *Chainer) acquire(ctx context.Context, logger *slog.Logger, req Request, sel selection, src tokenSource) (Token, Outcome, bool) {
	var none Token
	var resourceAS *remotesessions.TokenEndpoint
	ready := func() Outcome {
		endpoint, err := c.challenges.LoadClientTokenEndpoint(ctx, sel.clientID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return newOutcome(StageRedemption, ReasonStaleConfiguration, ConfidenceVerified, true)
		case errors.Is(err, remotesessions.ErrTokenEndpointConfiguration):
			return newOutcome(StageRedemption, ReasonConfigurationRequired, ConfidenceVerified, false)
		case err != nil:
			logger.ErrorContext(ctx, "load identity chaining resource client", attr.SlogError(err))
			return newOutcome(StageRedemption, ReasonTransientFailure, ConfidenceVerified, true)
		}
		if endpoint.IssuerID() != sel.remoteIssuerID || endpoint.ClientID() != sel.externalClientID || endpoint.Issuer() != sel.issuer {
			return newOutcome(StageRedemption, ReasonStaleConfiguration, ConfidenceVerified, true)
		}
		resourceAS = endpoint
		return success
	}
	// The redeemed token has to be stored, so the organization's key must be
	// able to seal it before anything is asked of a provider.
	if err := c.tokens.RequireUsable(ctx, nil, conv.ToPGText(req.OrganizationID)); err != nil {
		logger.WarnContext(ctx, "identity chaining credential cannot be stored right now", attr.SlogError(err))
		return none, newOutcome(StageRedemption, ReasonTransientFailure, ConfidenceVerified, true), false
	}
	grant, outcome := src.issue(ctx, logger, req, sel, ready)
	if !outcome.Succeeded() {
		return none, outcome, false
	}
	cred, outcome := c.redeem(ctx, logger, resourceAS, grant.value, sel)
	if !outcome.Succeeded() {
		return none, outcome, true
	}
	cred.trustedSessionID = grant.trustedSessionID
	cred.trustedObtainedAt = grant.trustedObtainedAt

	slot, err := c.publishSlot(ctx, logger, req, sel, cred)
	switch {
	case errors.Is(err, errConsentNotStored):
		// The consent page only needs the outcome; nothing was stored to
		// recheck. Remember it, so a reload does not redeem again.
		acceptedKey := cacheKey("identityChainingConsentAccepted", req, sel)
		if err := c.locks.Set(context.WithoutCancel(ctx), acceptedKey, true, consentAcceptedTTL); err != nil {
			logger.WarnContext(ctx, "record identity chaining consent acceptance", attr.SlogCacheKey(acceptedKey), attr.SlogError(err))
		}
		return Token{value: cred.accessToken, expiresAt: cred.expiresAt.Add(-accessExpirySkew)}, success, true
	case errors.Is(err, errStale):
		return none, newOutcome(StagePersistence, ReasonStaleConfiguration, ConfidenceVerified, true), true
	case err != nil:
		logger.ErrorContext(ctx, "publish identity chaining credential", attr.SlogError(err))
		// The grant was already redeemed.
		outcome := newOutcome(StagePersistence, ReasonTransientFailure, ConfidenceVerified, true)
		outcome.Submitted = true
		return none, outcome, true
	}
	// The delegation check can't join the publish transaction, so a
	// credential whose authority changed meanwhile is withdrawn at once.
	if outcome := src.checkReuse(ctx, req, sel); !outcome.Succeeded() {
		c.retire(ctx, logger, req, slot)
		return none, outcome, true
	}
	if outcome := c.stillServes(ctx, logger, req, sel); !outcome.Succeeded() {
		c.retire(ctx, logger, req, slot)
		return none, outcome, true
	}
	return Token{value: cred.accessToken, expiresAt: cred.expiresAt.Add(-accessExpirySkew)}, success, true
}

// exchangeGrant resolves the human's retained identity provider delegation and
// exchanges it at the trusted identity provider for a validated ID-JAG.
func (c *Chainer) exchangeGrant(ctx context.Context, logger *slog.Logger, req Request, sel selection, ready func() Outcome) (issuedGrant, Outcome) {
	var none issuedGrant
	binding := remotesessions.DelegationBinding{OrganizationID: req.OrganizationID, IssuerID: sel.trustedIssuerID, ClientID: sel.trustedClientID, HumanID: req.UserID}
	assertion, err := c.delegation.Resolve(ctx, binding, authority{db: c.db, req: req})
	if outcome := delegationOutcome(err); !outcome.Succeeded() {
		return none, outcome
	}
	// Subject continuity needs the verified identity provider subject the assertion
	// was retained with; a retained row without one predates that record.
	if assertion.Subject() == "" || assertion.SessionID() == uuid.Nil {
		return none, newOutcome(StageDelegation, ReasonReauthenticationRequired, ConfidenceVerified, false)
	}

	idp, err := c.challenges.LoadIdentityProviderEndpoint(ctx, c.keys, req.OrganizationID, sel.trustedIssuerID, sel.trustedClientID)
	if err != nil {
		return none, identityProviderLoadOutcome(err)
	}
	if outcome := ready(); !outcome.Succeeded() {
		return none, outcome
	}

	grant, outcome := exchange(ctx, idp, assertion.Value(), sel)
	if !outcome.Succeeded() {
		return none, outcome
	}
	if outcome = c.validateGrant(ctx, logger, idp, idp.Issuer(), grant, assertion.Subject(), sel); !outcome.Succeeded() {
		return none, outcome
	}
	return issuedGrant{value: grant, trustedSessionID: assertion.SessionID(), trustedObtainedAt: assertion.ObtainedAt()}, success
}

// exchange asks the trusted identity provider to exchange the human's ID token
// for an ID-JAG audience-bound to the resource authorization server. The
// identity provider's client authenticates; the resource client is only named
// in the grant.
func exchange(ctx context.Context, idp tokenPoster, idToken string, sel selection) (string, Outcome) {
	form := url.Values{}
	form.Set(oauthwire.ParamGrantType, oauthwire.GrantTypeTokenExchange)
	form.Set(oauthwire.ParamSubjectToken, idToken)
	form.Set(oauthwire.ParamSubjectTokenType, oauthwire.TokenTypeIDToken)
	form.Set(oauthwire.ParamRequestedTokenType, oauthwire.TokenTypeIDJAG)
	form.Set(oauthwire.ParamAudience, sel.audience)
	form.Set(oauthwire.ParamResource, sel.resource)
	if len(sel.scopes) > 0 {
		form.Set(oauthwire.ParamScope, strings.Join(sel.scopes, " "))
	}
	ctx, cancel := context.WithTimeout(ctx, legTimeout)
	defer cancel()
	tok, err := idp.Post(ctx, form)
	if err != nil {
		return "", classifyEndpointError(StageExchange, err)
	}
	if tok.IssuedTokenType() != oauthwire.TokenTypeIDJAG {
		return "", newOutcome(StageExchange, ReasonMalformedResponse, ConfidenceVerified, false)
	}
	return tok.AccessToken(), success
}

// validateGrant verifies the ID-JAG against the trusted identity provider's
// published keys before it leaves Speakeasy. No claim selects keys or trust.
func (c *Chainer) validateGrant(ctx context.Context, logger *slog.Logger, verifier assertionVerifier, idpIssuer, raw, upstreamSubject string, sel selection) Outcome {
	invalid := newOutcome(StageValidation, ReasonMalformedAssertion, ConfidenceVerified, false)
	var claims grantClaims
	header, err := verifier.VerifyAssertion(ctx, raw, &claims)
	if err != nil {
		if errors.Is(err, jwks.ErrKeyResolverFault) {
			logger.ErrorContext(ctx, "identity chaining assertion grant not verified; key set lookup failed inside Speakeasy", attr.SlogError(err))
		}
		if errors.Is(err, remotesessions.ErrJWTKeySetUnavailable) || errors.Is(err, jwks.ErrKeyResolverFault) {
			// The provider already issued this grant.
			outcome := newOutcome(StageValidation, ReasonTransientFailure, ConfidenceVerified, true)
			outcome.Submitted = true
			return outcome
		}
		logger.WarnContext(ctx, "identity chaining assertion grant failed verification", attr.SlogError(err))
		return invalid
	}
	if err := claims.check(header, idpIssuer, upstreamSubject, sel, c.now()); err != nil {
		logger.WarnContext(ctx, "identity chaining assertion grant rejected", attr.SlogError(err))
		if scopeErr, ok := errors.AsType[scopeError](err); ok {
			return newOutcome(StageValidation, scopeErr.reason, ConfidenceVerified, false)
		}
		return invalid
	}
	return success
}

// redeem presents the ID-JAG to the resource authorization server as an RFC
// 7523 JWT bearer grant. Any outbound refresh token is discarded; expiry
// renewal re-exchanges instead.
func (c *Chainer) redeem(ctx context.Context, logger *slog.Logger, resourceAS tokenPoster, grant string, sel selection) (credential, Outcome) {
	var none credential
	form := url.Values{}
	form.Set(oauthwire.ParamGrantType, oauthwire.GrantTypeJWTBearer)
	form.Set(oauthwire.ParamAssertion, grant)
	postCtx, cancel := context.WithTimeout(ctx, legTimeout)
	defer cancel()
	tok, err := resourceAS.Post(postCtx, form)
	if err != nil {
		return none, classifyEndpointError(StageRedemption, err)
	}
	malformed := newOutcome(StageRedemption, ReasonMalformedResponse, ConfidenceVerified, false)
	if tok.AccessToken() == "" || (tok.TokenType() != "" && !strings.EqualFold(tok.TokenType(), "bearer")) {
		return none, malformed
	}
	granted := sel.scopes
	if tok.ScopeReported() {
		granted = tok.Scopes()
		for _, scope := range sel.scopes {
			if !slices.Contains(granted, scope) {
				logger.WarnContext(ctx, "identity chaining token lacks requested scope",
					attr.SlogOAuthScope(strings.Join(sel.scopes, " ")), attr.SlogOAuthScopeGranted(granted), attr.SlogOAuthResource(sel.resource))
				return none, newOutcome(StageRedemption, ReasonInsufficientScope, ConfidenceVerified, false)
			}
		}
	}
	now := c.now()
	expiresAt := now.Add(unknownExpiryLifetime)
	if reported := tok.AccessExpiresAt(now); reported != nil {
		expiresAt = *reported
	}
	// A short-lived token serves this request and is simply not reused.
	if !expiresAt.After(now) {
		return none, malformed
	}
	if capped := now.Add(maxAccessLifetime); expiresAt.After(capped) {
		expiresAt = capped
	}
	return credential{
		accessToken:       tok.AccessToken(),
		expiresAt:         expiresAt,
		grantedScopes:     granted,
		refreshObserved:   tok.RefreshTokenReturned(),
		trustedSessionID:  uuid.Nil,
		trustedObtainedAt: time.Time{},
	}, success
}

// classifyEndpointError maps a token endpoint failure to an outcome.
// invalid_grant stays ambiguous: it does not prove expiry or missing trust.
func classifyEndpointError(stage Stage, err error) Outcome {
	// Our own route store failing is retryable, and nothing reached the provider.
	if errors.Is(err, tunnelrouting.ErrRouteStoreUnavailable) {
		return newOutcome(stage, ReasonTransientFailure, ConfidenceUnknown, true)
	}
	if errors.Is(err, remotesessions.ErrTokenEndpointConfiguration) {
		return newOutcome(stage, ReasonConfigurationRequired, ConfidenceVerified, false)
	}
	failure, ok := errors.AsType[*remotesessions.TokenEndpointError](err)
	if !ok {
		return newOutcome(stage, ReasonMalformedResponse, ConfidenceVerified, false)
	}
	outcome := classifyEndpointFailure(stage, failure)
	outcome.providerDescription = withoutLinks(failure.Description)
	// The request may have been processed before it failed.
	outcome.Submitted = outcome.Reason == ReasonTransientFailure
	return outcome
}

// withoutLinks is a provider's error_description with every link replaced, since a link may address a person or carry their state.
func withoutLinks(description string) string {
	words := strings.Fields(description)
	for i, word := range words {
		core := strings.TrimLeft(word, linkWrapping)
		lead := word[:len(word)-len(core)]
		trimmed := strings.TrimRight(core, linkWrapping)
		if isLink(trimmed) {
			words[i] = lead + "[link]" + core[len(trimmed):]
		}
	}
	return strings.Join(words, " ")
}

const linkWrapping = `.,;:!?()[]{}<>"'`

var (
	schemePrefix = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:[^\d\s]`)
	hostPath     = regexp.MustCompile(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,63}(/|$)`)
)

// isLink: has "://", starts with "www.", starts with a scheme and colon (mailto:x), or is a dotted host with a letters-only last label alone or before "/".
func isLink(word string) bool {
	return strings.Contains(word, "://") || strings.HasPrefix(strings.ToLower(word), "www.") || schemePrefix.MatchString(word) || hostPath.MatchString(word)
}

func classifyEndpointFailure(stage Stage, failure *remotesessions.TokenEndpointError) Outcome {
	switch {
	case failure.Transport, failure.Signing:
		return newOutcome(stage, ReasonTransientFailure, ConfidenceUnknown, true)
	case failure.StatusCode >= http.StatusInternalServerError, failure.StatusCode == http.StatusTooManyRequests, failure.StatusCode == http.StatusRequestTimeout,
		failure.Code == oautherr.CodeServerError, failure.Code == oautherr.CodeTemporarilyUnavailable:
		return newOutcome(stage, ReasonTransientFailure, ConfidenceInferred, true)
	}
	switch failure.Code {
	case oautherr.CodeInvalidTarget:
		return newOutcome(stage, ReasonInvalidTarget, ConfidenceInferred, false)
	case oautherr.CodeUnauthorizedClient, oautherr.CodeInvalidScope:
		return newOutcome(stage, ReasonScopePolicyDenied, ConfidenceInferred, false)
	case oautherr.CodeAccessDenied:
		return newOutcome(stage, ReasonAccessDenied, ConfidenceInferred, false)
	case oautherr.CodeInvalidClient:
		return newOutcome(stage, ReasonInvalidClient, ConfidenceInferred, false)
	case oautherr.CodeInvalidGrant, oautherr.CodeInvalidToken:
		return newOutcome(stage, ReasonInvalidGrant, ConfidenceUnknown, false)
	}
	return newOutcome(stage, ReasonUnknownRejection, ConfidenceUnknown, false)
}

func identityProviderLoadOutcome(err error) Outcome {
	switch {
	// Must precede the signing case: a signer outage joins both errors and stays retryable.
	case errors.Is(err, remotesessions.ErrFederatedUnavailable):
		return newOutcome(StageExchange, ReasonTransientFailure, ConfidenceVerified, true)
	case errors.Is(err, remotesessions.ErrFederatedConfiguration), errors.Is(err, remotesessions.ErrFederatedSigning):
		return newOutcome(StageExchange, ReasonConfigurationRequired, ConfidenceVerified, false)
	}
	return newOutcome(StageExchange, ReasonTransientFailure, ConfidenceVerified, true)
}
