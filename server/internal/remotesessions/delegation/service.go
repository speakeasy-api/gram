package delegation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// Delegation errors are deliberately stable and contain no provider payloads.
var (
	ErrTemporary = errors.New("delegation temporarily unavailable")
	// ErrProviderUnavailable marks a failed provider dependency, not local storage or signing.
	ErrProviderUnavailable = errors.New("delegation provider temporarily unavailable")
	ErrReauthentication    = errors.New("delegation reauthentication required")
	ErrConfiguration       = errors.New("delegation configuration requires remediation")

	// ErrStaleRegistration is the ErrConfiguration a retained delegation
	// reports when it predates the current trusted registration. Unlike other
	// configuration failures a fresh sign-in repairs it, because the sign-in
	// retains a delegation under the current registration. It matches
	// ErrConfiguration and reads the same, so callers that do not need the
	// distinction see no change.
	ErrStaleRegistration error = staleRegistrationError{}

	// ErrRetainedConfiguration identifies a saved sign-in paused for automatic retry.
	ErrRetainedConfiguration error = retainedConfigurationError{}
)

type retainedConfigurationError struct{}

func (retainedConfigurationError) Error() string { return ErrConfiguration.Error() }
func (retainedConfigurationError) Unwrap() error { return ErrConfiguration }

// staleRegistrationError is ErrStaleRegistration's type.
type staleRegistrationError struct{}

func (staleRegistrationError) Error() string { return ErrConfiguration.Error() }
func (staleRegistrationError) Unwrap() error { return ErrConfiguration }

// Assertion is an internal-only result, never a management API model.
type Assertion struct {
	value      string
	expiresAt  time.Time
	subject    string
	sessionID  uuid.UUID
	obtainedAt time.Time
}

func (a Assertion) Value() string        { return a.value }
func (a Assertion) ExpiresAt() time.Time { return a.expiresAt }

// Subject is the verified identity provider subject the retained assertion restates,
// distinct from the Speakeasy human it was retained for. Empty when unrecorded.
func (a Assertion) Subject() string { return a.subject }

// SessionID identifies the retained trusted issuer session the assertion came
// from. uuid.Nil when the store does not report one.
func (a Assertion) SessionID() uuid.UUID { return a.sessionID }

// ObtainedAt is when the human's latest sign-in retained the credential this
// assertion came from; zero when unrecorded. Routine refreshes keep it.
func (a Assertion) ObtainedAt() time.Time { return a.obtainedAt }

func (a Assertion) String() string               { return "[redacted delegation assertion]" }
func (a Assertion) GoString() string             { return a.String() }
func (a Assertion) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }
func (a Assertion) LogValue() slog.Value         { return slog.StringValue(a.String()) }

// Binding describes the human whose authority the caller must prove.
// Client identifiers alone never authorize use of a retained credential.
type Binding struct {
	OrganizationID string
	IssuerID       uuid.UUID
	ClientID       uuid.UUID
	HumanID        string
}

// Authorizer must check current issuer/client binding, organization
// access and human-delegation authority. Agent/workload authority is separate;
// retaining a human's credential never grants it to an autonomous agent.
type Authorizer interface {
	AuthorizeDelegation(context.Context, Binding) error
}

type OfflineStatus struct {
	UsableRefresh bool
	Refused       bool
}

type delegationCredential struct {
	id              uuid.UUID
	generation      int64
	claim           uuid.UUID
	assertion       secret
	assertionExpiry time.Time
	refresh         secret
	refreshExpiry   time.Time
	subject         secret
	nonce           secret
	config          string
	refusedAt       time.Time
	requestConfig   string
	status          string
	observedAt      time.Time
	obtainedAt      time.Time
	refreshedAt     time.Time
	retryAfter      time.Time
	updatedAt       time.Time
}

func (c delegationCredential) String() string               { return "[encrypted delegation credential]" }
func (c delegationCredential) GoString() string             { return c.String() }
func (c delegationCredential) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

type delegationStore interface {
	release(context.Context, Binding, int64, uuid.UUID) (bool, error)
	revoke(context.Context, Binding) error
	markRefreshAttempt(context.Context, Binding, int64, uuid.UUID, time.Time) (bool, error)
	load(context.Context, Binding) (delegationCredential, error)
	save(context.Context, Binding, int64, delegationCredential) (bool, error)
	claim(context.Context, Binding, int64, uuid.UUID, time.Time) (bool, error)
	finish(context.Context, Binding, int64, uuid.UUID, delegationCredential) (bool, error)
	clearExpired(context.Context, Binding, time.Time) error
}

// secretKeys opens a credential's stored secrets and checks, before a
// refresh, that the organization's key can store what it returns.
// *upstreamtokens.Tokens implements it.
type secretKeys interface {
	Open(ctx context.Context, db repo.DBTX, organizationID pgtype.Text, columns orgencryption.CopyColumns, stored orgencryption.Copies) (string, error)
	RequireUsable(ctx context.Context, db repo.DBTX, organizationID pgtype.Text) error
}

// Service lazily renews outbound credentials. A durable claim is never
// stolen after a lease timeout: an ambiguous rotating POST cannot be replayed.
// A new validated login is the recovery path for an abandoned claim.
type Service struct {
	store           delegationStore
	tokens          secretKeys
	now             func() time.Time
	loadBinding     func(context.Context, string, uuid.UUID, uuid.UUID) (Provider, error)
	loadProvider    func(context.Context, string, uuid.UUID, uuid.UUID) (Provider, error)
	refreshIdentity func(context.Context, Provider, string, string, string) (*RefreshResult, error)
	connections     *mcpconnectionattempts.Recorder
	refreshPaused   func(context.Context, Provider) bool
}

func New(db *pgxpool.Pool, tokens *upstreamtokens.Tokens, dependencies Dependencies) *Service {
	now := dependencies.Now
	if now == nil {
		now = time.Now
	}
	return &Service{store: &delegationRepository{db: db, tokens: tokens}, tokens: tokens, now: now, loadBinding: dependencies.LoadBinding, loadProvider: dependencies.LoadProvider, refreshIdentity: dependencies.RefreshIdentity, refreshPaused: dependencies.RefreshPaused, connections: dependencies.Connections}
}
func delegationBinding(p Provider, humanID string) Binding { return p.Binding(humanID) }
func validDelegationBinding(b Binding) bool {
	if b.OrganizationID == "" || b.IssuerID == uuid.Nil || b.ClientID == uuid.Nil || b.HumanID == "" {
		return false
	}
	subject, err := urn.ParseSessionSubject(urn.NewUserSubject(b.HumanID).String())
	return err == nil && subject.String() == urn.NewUserSubject(b.HumanID).String()
}

// errCredentialDecryption marks a Speakeasy key or ciphertext fault without exposing encrypted values.
var errCredentialDecryption = errors.New("stored credential could not be decrypted")

// open decrypts a value with the key its organization's transition state
// reads. A value that does not decrypt is a Speakeasy key or ciphertext fault,
// ErrConfiguration; a key that cannot open it right now is ErrTemporary, which
// never asks anyone to sign in again.
func (s *Service) open(ctx context.Context, b Binding, columns orgencryption.CopyColumns, value secret) (string, error) {
	if value.stored == nil {
		return value.plain, nil
	}
	if !upstreamtokens.Has(*value.stored) {
		return "", nil
	}
	plain, err := s.tokens.Open(ctx, nil, conv.ToPGText(b.OrganizationID), columns, *value.stored)
	switch {
	case err == nil:
		return plain, nil
	case orgencryption.IsUnreadable(err):
		return "", errors.Join(ErrConfiguration, errCredentialDecryption)
	default:
		return "", ErrTemporary
	}
}

// configurationRetryDelay paces renewal while an administrator fixes a refusal that kept the token.
const configurationRetryDelay = 5 * time.Minute

// maxRetryableDelay caps a provider's Retry-After.
const maxRetryableDelay = 5 * time.Minute

// retryableDelay waits at least a minute, longer when the provider asks.
func retryableDelay(retryAfter time.Duration) time.Duration {
	return min(max(retryAfter, time.Minute), maxRetryableDelay)
}

// configurationRetryLimit gives an administrator a weekend to fix the provider; past it a person signs in once.
const configurationRetryLimit = 72 * time.Hour

// refreshClaimLimit outlasts one renewal: identity chaining's 25 second attempt plus the 5 second write after it.
const refreshClaimLimit = 30 * time.Second

// A claim past the limit has nothing running behind it, and only a sign-in clears it.
func claimError(c delegationCredential, now time.Time) error {
	if c.updatedAt.Add(refreshClaimLimit).After(now) {
		return ErrTemporary
	}
	return ErrReauthentication
}

// A zero retryAfter means an erased credential; an old erased row with a stale one has no token, so it reads as needing sign-in.
func configurationFailureRetained(c delegationCredential) bool {
	return c.status == "configuration_failure" && !c.retryAfter.IsZero()
}

func configurationFailureBlocks(c delegationCredential, now time.Time) bool {
	return c.status == "configuration_failure" && (c.retryAfter.IsZero() || c.retryAfter.After(now))
}

// An erased row holds nothing an administrator could fix, and a sign-in replaces it.
func configurationFailureError(c delegationCredential) error {
	if c.retryAfter.IsZero() {
		return ErrReauthentication
	}
	return ErrRetainedConfiguration
}

func usableRefresh(c delegationCredential, now time.Time) bool {
	return (c.status == "durable_credential_present" || c.status == "temporary_failure" || configurationFailureRetained(c)) && c.refresh.present() && (c.refreshExpiry.IsZero() || c.refreshExpiry.After(now)) && c.claim == uuid.Nil
}
func (s *Service) OfflineStatus(ctx context.Context, p Provider, humanID string) (OfflineStatus, error) {
	if p == nil || !validDelegationBinding(delegationBinding(p, humanID)) {
		return OfflineStatus{}, ErrConfiguration
	}
	hash := p.OfflineConfigurationHash()
	if hash == "" {
		return OfflineStatus{}, ErrConfiguration
	}
	b := delegationBinding(p, humanID)
	if err := s.store.clearExpired(ctx, b, s.now()); err != nil {
		return OfflineStatus{}, ErrTemporary
	}
	c, err := s.store.load(ctx, b)
	if errors.Is(err, pgx.ErrNoRows) {
		return OfflineStatus{UsableRefresh: false, Refused: false}, nil
	}
	if err != nil {
		return OfflineStatus{}, ErrTemporary
	}
	// A sign-in must be able to replace a kept token that may be dead.
	return OfflineStatus{UsableRefresh: c.config == p.DelegationConfigurationHash() && usableRefresh(c, s.now()) && !configurationFailureRetained(c), Refused: c.requestConfig == hash && !c.refusedAt.IsZero()}, nil
}

// RetainVerifiedLogin is only called synchronously from AIM-70's authorized
// handoff. Missing refresh credentials must never invalidate a successful login.
func (s *Service) RetainVerifiedLogin(ctx context.Context, p Provider, humanID string, identity Identity, offlineRequested bool) error {
	if p == nil || identity == nil || identity.IssuerURL() != p.IssuerURL() || identity.SubjectID() == "" || !validDelegationBinding(delegationBinding(p, humanID)) {
		return ErrConfiguration
	}
	b := delegationBinding(p, humanID)
	// Preserve the one-shot handoff callback’s stable sentinel errors unchanged.
	return identity.WithCredentials(func(tokens Credentials) error { //nolint:wrapcheck // This boundary forwards the credential consumer error contract.
		now := s.now()
		hash := p.DelegationConfigurationHash()
		requestHash := p.OfflineConfigurationHash()
		if hash == "" || requestHash == "" {
			return ErrConfiguration
		}
		var assertion secret
		if identity.Expiration().After(now) {
			assertion = newSecret(tokens.IDToken())
		}
		refresh := newSecret(tokens.RefreshToken())
		subject := newSecret(identity.SubjectID())
		nonce := newSecret(identity.NonceValue())
		expiry := time.Time{}
		expiryKnown := false
		if reported := tokens.RefreshExpiresAt(); reported != nil {
			expiry = *reported
			expiryKnown = true
		} else if tokens.RefreshExpiresIn() > 0 && tokens.RefreshExpiresIn() <= int64((1<<63-1)/time.Second) {
			expiry = tokens.ReceivedAt().Add(time.Duration(tokens.RefreshExpiresIn()) * time.Second)
			expiryKnown = true
		}
		refreshExpired := expiryKnown && !expiry.After(now)
		if refreshExpired {
			refresh = erasedSecret()
			expiry = time.Time{}
		}
		for range 3 {
			current, err := s.store.load(ctx, b)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return ErrTemporary
			}
			next := current
			retained := configurationFailureRetained(current)
			// A callback installs a new generation; a late refresh cannot overwrite it.
			next.claim = uuid.Nil
			next.retryAfter = time.Time{}
			sameIdentity := current.config == hash && !current.subject.present() && !current.refresh.present()
			if current.config == hash && current.subject.present() {
				plain, e := s.open(ctx, b, upstreamtokens.TrustedIssuerSessionUpstreamSubject, current.subject)
				if e != nil {
					return e
				}
				// A kept token may be dead, so its subject must not block a new one.
				if plain != identity.SubjectID() && !retained {
					return ErrConfiguration
				}
				sameIdentity = plain == identity.SubjectID()
			}
			if !sameIdentity {
				var empty delegationCredential
				next = empty
				// A reset must not reopen outbound tokens an earlier sign-in invalidated.
				if current.config != "" {
					next.obtainedAt = now
				}
			}
			next.assertion = assertion
			next.assertionExpiry = identity.Expiration()
			if !assertion.present() {
				next.assertionExpiry = time.Time{}
			}
			next.subject = subject
			next.nonce = nonce
			next.config = hash
			next.observedAt = now
			// A preserved refresh family remains bound to its original login nonce.
			if !refresh.present() && sameIdentity && current.claim == uuid.Nil && !retained {
				next.nonce = current.nonce
			}
			// Do not resurrect a possibly spent refresh token from an in-flight claim.
			if refresh.present() {
				next.refresh = refresh
				next.refreshExpiry = expiry
				next.obtainedAt = now
			} else if refreshExpired || !sameIdentity || current.claim != uuid.Nil || retained {
				next.refresh = erasedSecret()
				next.refreshExpiry = time.Time{}
			}
			if !next.refreshExpiry.IsZero() && !next.refreshExpiry.After(now) {
				next.refresh = erasedSecret()
				next.refreshExpiry = time.Time{}
			}
			if !next.assertion.present() && !next.refresh.present() {
				next.subject = erasedSecret()
				next.nonce = erasedSecret()
			}
			next.status = "assertion_only"
			if !offlineRequested {
				if !p.OfflineRequested() {
					next.status = "offline_not_requested"
				} else if !p.OfflineSupported() {
					next.status = "offline_unsupported"
				}
			}
			if next.refresh.present() {
				next.status = "durable_credential_present"
				next.refusedAt = time.Time{}
				next.requestConfig = requestHash
			} else if offlineRequested {
				next.refusedAt = now
				next.requestConfig = requestHash
				next.status = "refused"
			}
			if !next.refusedAt.IsZero() && next.requestConfig == requestHash && !next.refresh.present() {
				next.status = "refused"
			}
			next = eraseExpiredDelegationSecrets(next, s.now())
			ok, e := s.store.save(ctx, b, current.generation, next)
			if e != nil {
				return ErrTemporary
			}
			if ok {
				return nil
			}
		}
		return ErrTemporary
	})
}

func (s *Service) RecordOfflineRefusal(ctx context.Context, p Provider, humanID string) error {
	if p == nil || !validDelegationBinding(delegationBinding(p, humanID)) {
		return ErrConfiguration
	}
	hash, requestHash := p.DelegationConfigurationHash(), p.OfflineConfigurationHash()
	if hash == "" || requestHash == "" {
		return ErrConfiguration
	}
	b := delegationBinding(p, humanID)
	if err := s.store.clearExpired(ctx, b, s.now()); err != nil {
		return ErrTemporary
	}
	for range 3 {
		c, err := s.store.load(ctx, b)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return ErrTemporary
		}
		// A concurrent callback may have obtained durable access already.
		if c.config == hash && (usableRefresh(c, s.now()) || c.claim != uuid.Nil) {
			return nil
		}
		if c.config != hash {
			c = clearDelegationSecrets(c)
		}
		c.refusedAt = s.now()
		c.requestConfig = requestHash
		c.config = hash
		c.status = "refused"
		c.observedAt = s.now()
		c = eraseExpiredDelegationSecrets(c, s.now())
		ok, e := s.store.save(ctx, b, c.generation, c)
		if e != nil {
			return ErrTemporary
		}
		if ok {
			s.recordRenewal(ctx, b, mcpconnectionattempts.CodeRenewalRefused)
			return nil
		}
	}
	return ErrTemporary
}

// Check reports whether the retained credential still belongs to the current
// trusted registration, after the caller proves current authority. One retained
// under an earlier registration is ErrStaleRegistration. It neither
// renews nor returns the credential and never contacts the provider. Callers
// releasing state derived from an earlier assertion use it so a changed
// registration revokes that state too.
func (s *Service) Check(ctx context.Context, b Binding, authority Authorizer) error {
	_, err := s.check(ctx, b, authority)
	return err
}

// CheckResolvable is Check plus whether Resolve could return an assertion now
// without the human signing in again: a retained assertion still outside
// Resolve's one-minute safety window, or a refresh grant it may renew with. A
// renewal in flight or backing off is ErrTemporary; a claim nothing is running
// behind is ErrReauthentication; one paused after a configuration failure is
// ErrConfiguration. Secrets Resolve would
// need that no longer decrypt are ErrConfiguration, as in Resolve. Like Check
// it never renews, claims or rewrites the credential and never contacts the
// provider.
func (s *Service) CheckResolvable(ctx context.Context, b Binding, authority Authorizer) error {
	c, err := s.check(ctx, b, authority)
	if err != nil {
		return err
	}
	now := s.now()
	switch {
	case c.claim != uuid.Nil:
		return claimError(c, now)
	case c.assertion.present() && c.assertionExpiry.After(now.Add(time.Minute)):
		_, err := s.assertion(ctx, b, c)
		return err
	case c.status == "reauthentication_required":
		return ErrReauthentication
	case c.retryAfter.After(now):
		return ErrTemporary
	case !usableRefresh(c, now):
		return ErrReauthentication
	}
	_, _, _, err = s.refreshSecrets(ctx, b, c)
	return err
}

// check is Check, returning the retained credential it judged.
func (s *Service) check(ctx context.Context, b Binding, authority Authorizer) (delegationCredential, error) {
	var none delegationCredential
	if authority == nil || !validDelegationBinding(b) {
		return none, ErrConfiguration
	}
	if err := authority.AuthorizeDelegation(ctx, b); err != nil {
		if definitiveDelegationFailure(err) {
			return none, ErrConfiguration
		}
		return none, ErrTemporary
	}
	p, err := s.loadBinding(ctx, b.OrganizationID, b.IssuerID, b.ClientID)
	if err != nil {
		if definitiveDelegationFailure(err) {
			return none, ErrConfiguration
		}
		return none, ErrTemporary
	}
	if p == nil || p.DelegationConfigurationHash() == "" {
		return none, ErrConfiguration
	}
	c, err := s.store.load(ctx, b)
	if errors.Is(err, pgx.ErrNoRows) {
		return none, ErrReauthentication
	}
	if err != nil {
		return none, ErrTemporary
	}
	if c.config != p.DelegationConfigurationHash() {
		return none, ErrStaleRegistration
	}
	if configurationFailureBlocks(c, s.now()) {
		return none, configurationFailureError(c)
	}
	return c, nil
}

// Resolve returns an assertion only after the caller proves current authority.
// It performs no proactive refresh and never falls back to another provider.
func (s *Service) Resolve(ctx context.Context, b Binding, authority Authorizer) (Assertion, error) {
	if authority == nil || !validDelegationBinding(b) {
		return Assertion{}, ErrConfiguration
	}
	if err := authority.AuthorizeDelegation(ctx, b); err != nil {
		if definitiveDelegationFailure(err) {
			return Assertion{}, ErrConfiguration
		}
		return Assertion{}, ErrTemporary
	}
	p, err := s.loadBinding(ctx, b.OrganizationID, b.IssuerID, b.ClientID)
	if err != nil {
		if definitiveDelegationFailure(err) {
			s.recordRenewal(ctx, b, mcpconnectionattempts.CodeRenewalMisconfigured)
			return Assertion{}, ErrConfiguration
		}
		return Assertion{}, ErrTemporary
	}
	if p == nil || p.DelegationConfigurationHash() == "" {
		s.recordRenewal(ctx, b, mcpconnectionattempts.CodeRenewalMisconfigured)
		return Assertion{}, ErrConfiguration
	}
	now := s.now()
	if err = s.store.clearExpired(ctx, b, now); err != nil {
		return Assertion{}, ErrTemporary
	}
	c, err := s.store.load(ctx, b)
	if errors.Is(err, pgx.ErrNoRows) {
		return Assertion{}, ErrReauthentication
	}
	if err != nil {
		return Assertion{}, ErrTemporary
	}
	if c.config != p.DelegationConfigurationHash() {
		s.recordRenewal(ctx, b, mcpconnectionattempts.CodeReauthenticationRequired, mcpconnectionattempts.Cause(renewalCauseConfigurationChanged))
		return Assertion{}, ErrStaleRegistration
	}
	if configurationFailureBlocks(c, now) {
		return Assertion{}, configurationFailureError(c)
	}
	if c.claim != uuid.Nil {
		return Assertion{}, claimError(c, now)
	}
	if c.assertion.present() && c.assertionExpiry.After(now.Add(time.Minute)) {
		return s.assertion(ctx, b, c)
	}
	// A successful refresh without an ID token cannot renew the portable path.
	// Keep its rotation, but do not spin through more grants on every tool call.
	if c.status == "reauthentication_required" {
		return Assertion{}, ErrReauthentication
	}
	if c.claim != uuid.Nil || c.retryAfter.After(now) {
		return Assertion{}, ErrTemporary
	}
	if !usableRefresh(c, now) {
		return Assertion{}, ErrReauthentication
	}
	// This says nothing about this person's token, so it leaves their credential state alone.
	if s.refreshPaused != nil && s.refreshPaused(ctx, p) {
		return Assertion{}, ErrConfiguration
	}
	claim := uuid.New()
	acquired, err := s.store.claim(ctx, b, c.generation, claim, now)
	if err != nil || !acquired {
		return Assertion{}, ErrTemporary
	}
	// Claim acquisition advances the generation. Keep its snapshot independent
	// of the reread, which may fail or return a superseding callback's row.
	claimed := c
	claimed.generation++
	// Until the POST starts, releasing our own claim cannot replay a spent token.
	// A callback or revocation that supersedes us is protected by release's CAS.
	refreshStarted := false
	defer func() {
		if !refreshStarted {
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_, _ = s.store.release(releaseCtx, b, claimed.generation, claim)
		}
	}()
	// Re-read after durable ownership. A concurrent callback can supersede us.
	c, err = s.store.load(ctx, b)
	if err != nil {
		s.recordLocalFault(ctx, b, err)
		return Assertion{}, ErrTemporary
	}
	if c.claim != claim {
		return Assertion{}, ErrTemporary
	}
	// Load full discovery and credentials only after obtaining durable ownership.
	p, err = s.loadProvider(ctx, b.OrganizationID, b.IssuerID, b.ClientID)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return Assertion{}, ErrTemporary
		}
		if definitiveDelegationFailure(err) {
			s.recordRenewal(ctx, b, mcpconnectionattempts.CodeRenewalMisconfigured)
			return Assertion{}, ErrConfiguration
		}
		code := mcpconnectionattempts.CodeInternalError
		if errors.Is(err, ErrProviderUnavailable) {
			// A retained failure keeps its own pacing, and a backoff on it would answer as misconfigured.
			if !configurationFailureRetained(c) {
				persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				return Assertion{}, s.recordRefreshFailure(persistCtx, b, c, claim, &RefreshError{Kind: RefreshSetupRetryable, SigningFailure: false, RetryAfter: 0})
			}
			code = mcpconnectionattempts.CodeRenewalRetryable
		}
		s.recordRenewal(ctx, b, code)
		return Assertion{}, ErrTemporary
	}
	if p == nil {
		s.recordRenewal(ctx, b, mcpconnectionattempts.CodeRenewalMisconfigured)
		return Assertion{}, ErrConfiguration
	}
	if p.DelegationConfigurationHash() != c.config {
		s.recordRenewal(ctx, b, mcpconnectionattempts.CodeReauthenticationRequired, mcpconnectionattempts.Cause(renewalCauseConfigurationChanged))
		return Assertion{}, ErrStaleRegistration
	}
	refresh, subject, nonce, err := s.refreshSecrets(ctx, b, c)
	if err != nil {
		code, cause := mcpconnectionattempts.CodeReauthenticationRequired, "secret_unreadable"
		switch {
		case errors.Is(err, errCredentialDecryption):
			code, cause = mcpconnectionattempts.CodeInternalError, "secret_undecryptable"
		case errors.Is(err, ErrTemporary):
			// The organization's key could not open the secrets right now; the provider was not asked.
			code, cause = mcpconnectionattempts.CodeTransientFailure, "key_unavailable"
		case errors.Is(err, errRetainedSubjectMissing):
			// Our stored record lost the subject the login retained.
			code, cause = mcpconnectionattempts.CodeInternalError, "retained_subject_missing"
		case errors.Is(err, ErrConfiguration):
			// Recorded as the configuration refusal the caller is answered with.
			code, cause = mcpconnectionattempts.CodeRenewalMisconfigured, "refresh_secret_missing"
		}
		s.recordRenewal(ctx, b, code, mcpconnectionattempts.Cause(cause))
		return Assertion{}, err
	}
	// A refresh may rotate the refresh token, and the only copy of the new one
	// is what the provider answers, so it must be storable before it is asked.
	if err := s.tokens.RequireUsable(ctx, nil, conv.ToPGText(b.OrganizationID)); err != nil {
		s.recordRenewal(ctx, b, mcpconnectionattempts.CodeTransientFailure, mcpconnectionattempts.Cause("token_storage_unready"))
		return Assertion{}, ErrTemporary
	}
	marked, err := s.store.markRefreshAttempt(ctx, b, c.generation, claim, s.now())
	if err != nil {
		s.recordLocalFault(ctx, b, err)
		return Assertion{}, ErrTemporary
	}
	if !marked {
		return Assertion{}, ErrTemporary
	}
	refreshStarted = true
	// From the POST onward, even a panic or local persistence failure is a
	// renewal outcome. Keep the spent claim held; recording must not retry it.
	renewalDecided := false
	defer func() {
		if !renewalDecided {
			s.recordRenewal(context.WithoutCancel(ctx), b, mcpconnectionattempts.CodeInternalError)
		}
	}()
	result, refreshErr := s.refreshIdentity(ctx, p, refresh, subject, nonce)
	// The caller's timeout must not prevent recording rotation or quarantining
	// an ambiguous generation. This bounded write is still CAS protected.
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if refreshErr != nil {
		var failure *RefreshError
		// A successful exchange followed by a failure may have spent the old
		// token. Preserve rotation only behind the held claim; never admit its
		// unverified assertion or automatically replay it. An invalid identity
		// erases the credential instead.
		invalidIdentity := errors.As(refreshErr, &failure) && failure.Kind == RefreshInvalidIdentity
		if result != nil && result.Credentials != nil && !invalidIdentity {
			refreshErr = &RefreshError{Kind: RefreshAmbiguous, SigningFailure: false, RetryAfter: 0}
			c.assertion = erasedSecret()
			c.assertionExpiry = time.Time{}
			// An echoed refresh token keeps its stored copies.
			if rotation := result.Credentials.RefreshToken(); rotation != "" && rotation != refresh {
				c.refresh = newSecret(rotation)
			}
			if expiry := result.Credentials.RefreshExpiresAt(); expiry != nil {
				c.refreshExpiry = *expiry
				if !expiry.After(s.now()) {
					c.refresh = erasedSecret()
				}
			}
		}
		renewalDecided = true
		return Assertion{}, s.recordRefreshFailure(persistCtx, b, c, claim, refreshErr)
	}
	if result == nil || result.Credentials == nil {
		renewalDecided = true
		return Assertion{}, s.recordRefreshFailure(persistCtx, b, c, claim, &RefreshError{Kind: RefreshAmbiguous, SigningFailure: false, RetryAfter: 0})
	}
	next := c
	next.observedAt = s.now()
	next.refreshedAt = s.now()
	next.status = "reauthentication_required"
	next.claim = uuid.Nil
	next.retryAfter = time.Time{}
	next.assertion = erasedSecret()
	next.assertionExpiry = time.Time{}
	// An echoed refresh token is not a rotation: its stored copies are kept
	// rather than sealed again.
	if rotation := result.Credentials.RefreshToken(); rotation != "" && rotation != refresh {
		next.refresh = newSecret(rotation)
	}
	// Lifetime updates are independent of token rotation. Omission cannot
	// remove a previously known bound.
	if expiry := result.Credentials.RefreshExpiresAt(); expiry != nil {
		next.refreshExpiry = *expiry
		if !expiry.After(s.now()) {
			next.refresh = erasedSecret()
		}
	}
	if !next.refreshExpiry.IsZero() && !next.refreshExpiry.After(s.now()) {
		next.refresh = erasedSecret()
		next.refreshExpiry = time.Time{}
	}
	// identityCause names why the renewal left no lasting identity token, if it did.
	identityCause := "identity_token_missing"
	if identity := result.Identity; identity != nil {
		defer identity.DiscardCredentials()
		identityCause = "identity_token_expiring"
		if !identity.Expiration().After(s.now()) {
			identityCause = "identity_token_expired"
		}
		if identity.SubjectID() != subject || identity.IssuerURL() != p.IssuerURL() {
			renewalDecided = true
			return Assertion{}, s.recordRefreshFailure(persistCtx, b, c, claim, &RefreshError{Kind: RefreshInvalidIdentity, SigningFailure: false, RetryAfter: 0})
		}
		if identity.Expiration().After(s.now()) {
			next.assertion = newSecret(result.Credentials.IDToken())
			next.assertionExpiry = identity.Expiration()
			next.status = "assertion_only"
			if next.refresh.present() {
				next.status = "durable_credential_present"
			}
		}
	}
	// Persist even when no ID token was returned: losing a rotated refresh token
	// must not cause a replay of the spent one. Such a response is not an assertion.
	live, liveErr := s.loadBinding(persistCtx, b.OrganizationID, b.IssuerID, b.ClientID)
	authorityErr := authority.AuthorizeDelegation(persistCtx, b)
	definitive := definitiveDelegationFailure(liveErr) || definitiveDelegationFailure(authorityErr) || (liveErr == nil && (live == nil || live.DelegationConfigurationHash() != c.config))
	quarantined := !definitive && (liveErr != nil || authorityErr != nil)
	if definitive {
		next = clearDelegationSecrets(next)
		next.status = "configuration_failure"
	} else if quarantined {
		// Preserve rotation, but do not expose it or replay this generation when
		// verification dependencies cannot establish current authority.
		next.claim = claim
		if configurationFailureRetained(c) {
			next.status = c.status
			next.retryAfter = c.retryAfter
		} else {
			next.status = "temporary_failure"
			next.retryAfter = s.now().Add(time.Minute)
		}
	}
	next = eraseExpiredDelegationSecrets(next, s.now())
	if (!next.assertion.present() || !next.assertionExpiry.After(s.now().Add(time.Minute))) && next.status != "configuration_failure" && !quarantined {
		next.status = "reauthentication_required"
	}
	ok, err := s.store.finish(persistCtx, b, c.generation, claim, next)
	if err != nil {
		return Assertion{}, ErrTemporary
	}
	if !ok {
		renewalDecided = true // A newer callback or revocation owns the outcome.
		return Assertion{}, ErrTemporary
	}
	if quarantined {
		renewalDecided = true
		s.recordRenewal(persistCtx, b, mcpconnectionattempts.CodeRenewalAmbiguous)
		return Assertion{}, ErrTemporary
	}
	if liveErr == nil && live != nil && live.DelegationConfigurationHash() != c.config {
		renewalDecided = true
		s.recordRenewal(persistCtx, b, mcpconnectionattempts.CodeReauthenticationRequired, mcpconnectionattempts.Cause(renewalCauseConfigurationChanged))
		return Assertion{}, ErrStaleRegistration
	}
	if next.status == "configuration_failure" {
		renewalDecided = true
		s.recordRenewal(persistCtx, b, mcpconnectionattempts.CodeRenewalMisconfigured)
		return Assertion{}, ErrConfiguration
	}
	if !next.assertion.present() || !next.assertionExpiry.After(s.now().Add(time.Minute)) {
		renewalDecided = true
		// The provider renewed but gave no identity token that lasts, so signing in again only defers this.
		s.recordRenewal(persistCtx, b, mcpconnectionattempts.CodeInvalidIdentity, mcpconnectionattempts.Cause(identityCause))
		return Assertion{}, ErrReauthentication
	}
	assertion, err := s.assertion(ctx, b, next)
	if err != nil {
		return Assertion{}, err
	}
	renewalDecided = true
	s.recordRenewal(persistCtx, b, mcpconnectionattempts.ResultRenewed)
	return assertion, nil
}

// Authorizers must use a stable configuration/reauthentication error for a
// definitive denial. Unclassified dependency failures must never erase secrets.
func definitiveDelegationFailure(err error) bool {
	return errors.Is(err, ErrConfiguration) || errors.Is(err, ErrReauthentication) || errors.Is(err, pgx.ErrNoRows)
}

func (s *Service) assertion(ctx context.Context, b Binding, c delegationCredential) (Assertion, error) {
	if !c.assertion.present() || !c.assertionExpiry.After(s.now().Add(time.Minute)) {
		return Assertion{}, ErrReauthentication
	}
	value, err := s.open(ctx, b, upstreamtokens.TrustedIssuerSessionIdentityAssertion, c.assertion)
	if err != nil {
		return Assertion{}, err
	}
	subject, err := s.open(ctx, b, upstreamtokens.TrustedIssuerSessionUpstreamSubject, c.subject)
	if err != nil {
		return Assertion{}, err
	}
	return Assertion{value: value, expiresAt: c.assertionExpiry, subject: subject, sessionID: c.id, obtainedAt: c.obtainedAt}, nil
}

// refreshSecrets decrypts what a renewal of c sends. A secret that does not
// decrypt, or a missing refresh token or subject, is ErrConfiguration.
func (s *Service) refreshSecrets(ctx context.Context, b Binding, c delegationCredential) (refresh, subject, nonce string, err error) {
	if refresh, err = s.open(ctx, b, upstreamtokens.TrustedIssuerSessionRefreshToken, c.refresh); err != nil {
		return "", "", "", err
	}
	if subject, err = s.open(ctx, b, upstreamtokens.TrustedIssuerSessionUpstreamSubject, c.subject); err != nil {
		return "", "", "", err
	}
	if nonce, err = s.open(ctx, b, upstreamtokens.TrustedIssuerSessionNonce, c.nonce); err != nil {
		return "", "", "", err
	}
	if subject == "" {
		return "", "", "", errRetainedSubjectMissing
	}
	if refresh == "" {
		return "", "", "", ErrConfiguration
	}
	return refresh, subject, nonce, nil
}
func clearDelegationSecrets(c delegationCredential) delegationCredential {
	c.assertion = erasedSecret()
	c.assertionExpiry = time.Time{}
	c.refresh = erasedSecret()
	c.refreshExpiry = time.Time{}
	c.subject = erasedSecret()
	c.nonce = erasedSecret()
	c.claim = uuid.Nil
	return c
}
func (s *Service) recordRefreshFailure(ctx context.Context, b Binding, c delegationCredential, claim uuid.UUID, cause error) error {
	decided := false
	defer func() {
		if !decided {
			s.recordRenewal(context.WithoutCancel(ctx), b, mcpconnectionattempts.CodeInternalError)
		}
	}()
	var failure *RefreshError
	if !errors.As(cause, &failure) {
		failure = &RefreshError{Kind: RefreshAmbiguous, SigningFailure: false, RetryAfter: 0}
	}
	next := c
	next.observedAt = s.now()
	next.claim = uuid.Nil
	next.retryAfter = time.Time{}
	outcome := ErrTemporary
	retained := configurationFailureRetained(c)
	kind := failure.Kind
	label := string(kind)
	// A token refused this long may be dead. A client rejection or a local setup fault says nothing about it.
	if (kind == RefreshConfiguration || kind == RefreshRetryable) && retained && !c.observedAt.IsZero() && !s.now().Before(c.observedAt.Add(configurationRetryLimit)) {
		kind, label = RefreshInvalidGrant, string(kind)+"_past_retry_limit"
	}
	switch kind {
	case RefreshInvalidGrant:
		next.refresh = erasedSecret()
		next.refreshExpiry = time.Time{}
		next.status = "reauthentication_required"
		if !next.assertionExpiry.After(s.now()) {
			next.assertion = erasedSecret()
			next.assertionExpiry = time.Time{}
			next.subject = erasedSecret()
			next.nonce = erasedSecret()
		}
		outcome = ErrReauthentication
	case RefreshConfiguration, RefreshClientRejected, RefreshSetup:
		// Nothing here says the refresh token is invalid.
		next.assertion = erasedSecret()
		next.assertionExpiry = time.Time{}
		next.status = "configuration_failure"
		next.retryAfter = s.now().Add(configurationRetryDelay)
		// Only token-shaped refusals start the clock; client/setup failures reset it.
		if kind != RefreshConfiguration {
			next.observedAt = time.Time{}
		} else if retained && !c.observedAt.IsZero() {
			next.observedAt = c.observedAt
		}
		outcome = ErrRetainedConfiguration
	case RefreshInvalidIdentity:
		next = clearDelegationSecrets(next)
		next.status = "configuration_failure"
		outcome = ErrReauthentication
	case RefreshRetryable, RefreshSetupRetryable:
		next.retryAfter = s.now().Add(retryableDelay(failure.RetryAfter))
		if retained {
			if !c.observedAt.IsZero() || kind == RefreshSetupRetryable {
				next.observedAt = c.observedAt
			}
			outcome = ErrRetainedConfiguration
		} else {
			next.status = "temporary_failure"
		}
	default:
		// The upstream may have rotated its token. Never clear/expire this claim;
		// reauthentication, not automatic replay, is the safe recovery path.
		next.claim = claim
		if retained {
			next.retryAfter = c.retryAfter
		} else {
			next.retryAfter = s.now().Add(time.Minute)
			next.status = "temporary_failure"
		}
	}
	next = eraseExpiredDelegationSecrets(next, s.now())
	ok, err := s.store.finish(ctx, b, c.generation, claim, next)
	if err != nil {
		return ErrTemporary
	}
	if !ok {
		decided = true
		return ErrTemporary
	}
	decided = true
	code := renewalHappened(kind)
	if failure.SigningFailure {
		code, label = mcpconnectionattempts.CodeInternalError, "signing_failure"
	}
	s.recordRenewal(ctx, b, code, mcpconnectionattempts.Cause(label))
	return outcome
}

// recordRenewal records a renewal's outcome, or a setup that stops one. A tool call served from the held assertion writes nothing.
func (s *Service) recordRenewal(ctx context.Context, b Binding, what mcpconnectionattempts.Happened, opts ...mcpconnectionattempts.Option) {
	human := urn.NewUserSubject(b.HumanID)
	s.connections.Once(ctx, mcpconnectionattempts.IdentityProviderScope(b.OrganizationID, mcpconnectionattempts.AppUnverified), mcpconnectionattempts.StepSignInRenewal, what,
		append([]mcpconnectionattempts.Option{mcpconnectionattempts.RemoteSessionIssuer(b.IssuerID), mcpconnectionattempts.RemoteSessionClient(b.ClientID), mcpconnectionattempts.Subject(&human)}, opts...)...)
}

// errRetainedSubjectMissing is a retained sign-in stored without its subject; callers still see ErrConfiguration.
var errRetainedSubjectMissing = fmt.Errorf("%w: retained subject missing", ErrConfiguration)

// renewalCauseConfigurationChanged is a sign-in retained under a company sign-in setup that has since changed.
const renewalCauseConfigurationChanged = "configuration_changed"

// recordLocalFault blames Speakeasy for a local failure, unless the caller disconnected.
func (s *Service) recordLocalFault(ctx context.Context, b Binding, err error) {
	if !errors.Is(err, context.Canceled) {
		s.recordRenewal(ctx, b, mcpconnectionattempts.CodeInternalError)
	}
}

func renewalHappened(kind RefreshFailure) mcpconnectionattempts.Code {
	switch kind {
	case RefreshInvalidGrant:
		return mcpconnectionattempts.CodeReauthenticationRequired
	case RefreshConfiguration, RefreshClientRejected, RefreshSetup:
		return mcpconnectionattempts.CodeRenewalMisconfigured
	case RefreshInvalidIdentity:
		return mcpconnectionattempts.CodeInvalidIdentity
	case RefreshRetryable, RefreshSetupRetryable:
		return mcpconnectionattempts.CodeRenewalRetryable
	case RefreshAmbiguous:
		return mcpconnectionattempts.CodeRenewalAmbiguous
	}
	return mcpconnectionattempts.CodeRenewalAmbiguous
}

// Revoke explicitly erases secrets. The caller must authorize administrative
// revocation or current same-human ownership before invoking this internal API.
func (s *Service) Revoke(ctx context.Context, b Binding, authority Authorizer) error {
	if authority == nil || !validDelegationBinding(b) {
		return ErrConfiguration
	}
	if err := authority.AuthorizeDelegation(ctx, b); err != nil {
		if definitiveDelegationFailure(err) {
			return ErrConfiguration
		}
		return ErrTemporary
	}
	if err := s.store.revoke(ctx, b); err != nil {
		return ErrTemporary
	}
	return nil
}

// Expiry is checked again immediately before every write, including after slow
// provider/configuration reads. Unknown refresh expiry remains unknown.
func eraseExpiredDelegationSecrets(c delegationCredential, now time.Time) delegationCredential {
	if !c.assertionExpiry.After(now) {
		c.assertion = erasedSecret()
		c.assertionExpiry = time.Time{}
	}
	if !c.refreshExpiry.IsZero() && !c.refreshExpiry.After(now) {
		c.refresh = erasedSecret()
		c.refreshExpiry = time.Time{}
	}
	if !c.assertion.present() && !c.refresh.present() {
		c.subject = erasedSecret()
		c.nonce = erasedSecret()
	}
	return c
}
