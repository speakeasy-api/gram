// tokenservice.go is the MCP-runtime side of the outbound session flow.
// challenge.go drives the *login* leg (build authz URL, exchange code,
// persist tokens). This file drives the *use* leg: given a subject the
// MCP runtime has just authenticated via a Speakeasy inbound session JWT, find
// the outbound access token to forward on the request.
//
// Three entry points exposed:
//
//   - ResolveAccessToken: per-client primitive. Given a
//     remote_session_client id and a subject, returns the stored
//     outbound access token (refreshing if necessary) or empty string
//     if no usable token exists.
//   - ResolveAuthorization: resolves one tenant-qualified reviewed issuer
//     binding and returns its ephemeral access token plus safe identity
//     metadata for callers that must record authorization freshness.
//   - ResolveAccessTokens: the variant the MCP serving path calls.
//     Resolves one outbound token per remote_session_issuer the subject
//     has linked under the user_session_issuer, returning them as a
//     remote_session_issuer_id -> token map.
//
// Refresh is invoked only when the stored access_expires_at has passed,
// or is within AccessTokenExpirySkew of passing and a refresh grant is
// available. A still-valid access token short-circuits: no outbound
// token endpoint is contacted. A refresh that fails inside the skew
// window falls back to the stored token, which is still within its
// stated lifetime; only a failure past the deadline leaves no token.

package remotesessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth/principalcredential"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/inv"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/urls"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
)

// TokenEndpointClientAuth is the client authentication for one token endpoint
// request. Method must be resolved so that a Basic or Post client carries a
// non-empty secret and a secret-less client is public, as
// ResolveTokenEndpointAuthMethod guarantees.
type TokenEndpointClientAuth struct {
	Method                TokenEndpointAuthMethod
	RemoteSessionClientID uuid.UUID
	OrganizationID        string
	JSONWebKeySetID       uuid.UUID
	ClientID              string
	ClientSecret          string
	AssertionAudience     string
	AssertionSigner       TokenEndpointAssertionSigner
}

// NewTokenEndpointRequest assembles a request and owns client identification:
// callers must not put client_id or client_secret in form themselves. RFC 6749
// §2.3 allows exactly one placement for client credentials: Basic-auth clients
// identify via the Authorization header, everyone else (client_secret_post and
// public clients) via the body. Double-sending client_id is rejected by some
// upstreams (e.g. Pylon) as ambiguous client identification.
func NewTokenEndpointRequest(ctx context.Context, endpoint string, form url.Values, auth TokenEndpointClientAuth) (*http.Request, error) {
	if !urls.IsAbsoluteHTTPSOrLoopback(endpoint) {
		return nil, fmt.Errorf("token endpoint must be an absolute https URL, or http on loopback")
	}
	switch auth.Method {
	case TokenEndpointAuthMethodBasic:
		// Credentials ride the Authorization header only, set below once req
		// exists. Strip any body copies so a caller-seeded client_id cannot
		// reintroduce the double-send this function exists to prevent.
		form.Del("client_id")
		form.Del("client_secret")
	case TokenEndpointAuthMethodPost:
		form.Set("client_id", auth.ClientID)
		form.Set("client_secret", auth.ClientSecret)
	case TokenEndpointAuthMethodNone:
		form.Set("client_id", auth.ClientID)
	case TokenEndpointAuthMethodPrivateKeyJWT:
		if auth.AssertionSigner == nil {
			return nil, &tokenEndpointSigningError{err: errTokenEndpointSigningUnavailable}
		}
		assertion, err := auth.AssertionSigner.SignClientAssertion(ctx, ClientAssertionRequest{
			RemoteSessionClientID: auth.RemoteSessionClientID,
			OrganizationID:        auth.OrganizationID,
			JSONWebKeySetID:       auth.JSONWebKeySetID,
			ClientID:              auth.ClientID,
			Audience:              auth.AssertionAudience,
		})
		if err != nil {
			return nil, &tokenEndpointSigningError{err: fmt.Errorf("sign private_key_jwt client assertion: %w", err)}
		}
		form.Del("client_secret")
		form.Set("client_id", auth.ClientID)
		form.Set("client_assertion_type", oauthwire.ClientAssertionTypeJWTBearer)
		form.Set("client_assertion", assertion)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("build token endpoint request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if auth.Method == TokenEndpointAuthMethodBasic {
		// RFC 6749 §2.3.1: client credentials must be form-urlencoded before
		// going into the Basic authorization header. Upstreams that decode per
		// spec (e.g. Snowflake) reject raw credentials containing '+' or '%'.
		req.SetBasicAuth(url.QueryEscape(auth.ClientID), url.QueryEscape(auth.ClientSecret))
	}
	return req, nil
}

// ErrNoValidToken signals "there is an outbound session requirement for
// this toolset but the subject has no usable token." Callers (the MCP
// runtime) surface this as a fresh auth challenge so the user can
// re-link upstream.
//
// ErrRemoteSessionUnavailable and ErrRemoteSessionMisconfigured refine it for
// failures re-linking cannot repair, and both wrap it: a caller that only asks
// whether a usable token exists reads them as absent, while one that must pick
// a remedy matches them first.
var (
	ErrNoValidToken                 = errors.New("remotesessions: no valid token for subject")
	ErrNoRemoteSessionClientBinding = errors.New("remotesessions: no client binding for remote issuer")

	// ErrChosenClientUnbound means the client a credential chose is no longer
	// bound to its inbound session issuer, so its credential cannot be resolved
	// there. It wraps ErrNoValidToken: reconnecting records a fresh choice.
	ErrChosenClientUnbound         = fmt.Errorf("%w: chosen client is not bound to the inbound session issuer", ErrNoValidToken)
	ErrInvalidAuthorizationRequest = errors.New("remotesessions: invalid authorization request")

	// ErrRemoteSessionUnavailable means a required outbound token could not be
	// refreshed for a reason that clears on its own: the outbound token
	// endpoint answered 5xx or 429, could not be reached, or the attempt lost
	// to a concurrent rotation. The same request is expected to succeed later.
	ErrRemoteSessionUnavailable = fmt.Errorf("%w: outbound token endpoint temporarily unavailable", ErrNoValidToken)

	// ErrRemoteSessionMisconfigured means a required outbound token could not
	// be refreshed because the issuer or client configuration is broken: the
	// upstream refused the client's request, no usable token endpoint is
	// configured, or the client credentials or signing key cannot be used.
	// Re-linking goes through the same configuration, so only an
	// administrator can repair it.
	ErrRemoteSessionMisconfigured = fmt.Errorf("%w: outbound session client misconfigured", ErrNoValidToken)

	// ErrStoredSignInUnreadable means no stored token of the grant can be
	// decrypted and no refresh replaced them. Only a new sign-in recreates it.
	ErrStoredSignInUnreadable = fmt.Errorf("%w: stored sign-in unreadable", ErrNoValidToken)
)

// ResolvedAuthorization is the ephemeral result of resolving one reviewed
// outbound session issuer for a subject. AccessToken must remain in process and
// must never be persisted or logged by callers.
type ResolvedAuthorization struct {
	AccessToken            string
	RemoteSessionID        uuid.UUID
	RemoteSessionUpdatedAt time.Time
	RemoteSessionClientID  uuid.UUID
	RemoteSessionIssuerID  uuid.UUID

	// CredentialOwner is who AccessToken belongs to. A CredentialOwnerSelf
	// token is the client's own, so it has no grant row and RemoteSessionID
	// and RemoteSessionUpdatedAt are zero.
	CredentialOwner CredentialOwner
}

// remoteSessionLastUsedCutoff coalesces the last_used_at stamp so a busy
// binding writes at most one row per window. Matches the window used for
// user_sessions, so both legs of a brokered connection report liveness at the
// same resolution and a chain view can compare them directly.
const remoteSessionLastUsedCutoff = 5 * time.Minute

// ResolveAccessToken returns the outbound access token stored for the
// (client, subject) pair, refreshing via the upstream /token endpoint
// when the stored access_expires_at has passed (or is within
// AccessTokenExpirySkew of passing) and a refresh_token is present.
//
// Returns ("", nil) when there is no usable token for this binding —
// no row, expired with no refresh path, refresh failed past the
// deadline, nothing stored can be decrypted. The empty string is the "no token"
// signal; the caller decides whether absence is a challenge or a no-op.
//
// Returns errors for unexpected failures and ErrInvalidAuthorizationRequest
// for principal credentials, which must use the tenant-scoped resolver.
// "No token available" otherwise returns an empty string, not an error.
//
// The (subject, remote_session_client_id) pair is uniqueness-enforced
// by a partial index — at most one active row exists per binding, so
// the lookup is exact.
func (m *ChallengeManager) ResolveAccessToken(
	ctx context.Context,
	attribution RefreshAttribution,
	clientID uuid.UUID,
	subject urn.SessionSubject,
	resource string,
) (string, error) {
	resolved, err := m.resolveUpstreamToken(ctx, attribution, clientID, subject, resource)
	if errors.Is(err, ErrNoValidToken) {
		return "", nil
	}
	return resolved.Token, err
}

// resolveUpstreamToken is ResolveAccessToken's implementation. It returns the
// token together with the grant-time metadata of the row it was resolved
// from, so callers that need the recorded RFC 8707 resource read it from the
// same row load as the token instead of re-reading the row (which would cost
// a round trip and could pair the token with a different row's resource
// across a disconnect+reconnect). A zero-valued Token means "no usable
// token", exactly as ResolveAccessToken's empty string does.
func (m *ChallengeManager) resolveUpstreamToken(
	ctx context.Context,
	attribution RefreshAttribution,
	clientID uuid.UUID,
	subject urn.SessionSubject,
	resource string,
) (resolvedUpstreamToken, error) {
	var zero resolvedUpstreamToken
	// Workload credentials require a tenant-scoped owner lookup, just as
	// agent attachments require scoped resolution rather than this primitive.
	if actor, ok := contextvalues.AuthenticatedActor(ctx); ok && actor.Type == urn.PrincipalTypeWorkload {
		return zero, nil
	}
	if subject.Kind == urn.SessionSubjectKindWorkload {
		return zero, nil
	}

	if _, ok := principalcredential.FromContext(ctx); ok {
		// Principal credentials resolve only through the tenant-scoped path.
		return zero, ErrInvalidAuthorizationRequest
	}
	if _, attached, err := remoteSessionCallerPrincipal(ctx, subject); err != nil {
		return zero, err
	} else if attached {
		// A client-only lookup cannot establish the requesting configuration.
		return zero, nil
	}

	sess, err := remotesessions_repo.New(m.db).GetActiveRemoteSession(ctx, remotesessions_repo.GetActiveRemoteSessionParams{
		SubjectUrn:            subject,
		RemoteSessionClientID: clientID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return zero, nil
	case err != nil:
		return zero, fmt.Errorf("get active remote_session: %w", err)
	}

	resolved, err := m.resolveCredentialToken(ctx, attribution, sess, resource)
	if err != nil || resolved.Token == "" {
		return resolved, err
	}
	if m.beforeResolvedRecheck != nil {
		m.beforeResolvedRecheck()
	}
	// Refresh can block on an upstream request past either lifetime deadline.
	// Recheck the row the token came from before releasing it; this read
	// enforces both limits. This path adopts a concurrent winner's token on
	// that same row, and the token's generation is the one it was read from.
	// A reconnect since then keeps the row but replaces the grant, so a token
	// from the previous generation is not released.
	current, err := remotesessions_repo.New(m.db).GetActiveRemoteSession(ctx, remotesessions_repo.GetActiveRemoteSessionParams{
		SubjectUrn:            subject,
		RemoteSessionClientID: clientID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return zero, nil
	case err != nil:
		return zero, fmt.Errorf("recheck active remote_session: %w", err)
	}
	if current.ID != resolved.RemoteSessionID || current.GrantGeneration != resolved.RemoteSessionGrantGeneration {
		return zero, nil
	}
	return resolved, nil
}

// resolveCredentialToken operates only on the selected credential source.
// The authenticated caller in ctx is deliberately not rewritten to its owner.
func (m *ChallengeManager) resolveCredentialToken(ctx context.Context, attribution RefreshAttribution, sess remotesessions_repo.RemoteSession, resource string) (resolvedUpstreamToken, error) {
	var zero resolvedUpstreamToken
	selectedID := sess.ID
	selectedResource := conv.FromPGTextOrEmpty[string](sess.Resource)
	clientID := sess.RemoteSessionClientID
	// Rebinds sess to the row the token came from, so a refresh that backfilled
	// a legacy NULL resource routes on this same request. resolvedFromUpdatedAt
	// remains the original snapshot only when this resolution won the refresh.
	tok, sess, resolvedFromUpdatedAt, err := m.validateAndRefresh(ctx, attribution, sess, resource)
	if err != nil {
		// Reconnect routing stays an empty token; only the already-recorded fact travels.
		zero.refreshFailureRecorded = RefreshFailureRecorded(err)
		zero.refreshStepRecorded = RefreshStepRecorded(err)
		zero.renewalRefused = errors.Is(err, ErrNoValidToken) && renewalRefused(sess)
		// Nothing stored can be read, so only a new sign-in recreates the grant.
		// The entry keeps a gateway from calling the member without it.
		if errors.Is(err, errStoredTokenUnreadable) {
			unreadable := withRecordedRefresh(&storedSignInUnreadableError{remoteSessionID: selectedID, err: err}, zero)
			return failedSessionCredential(selectedID, clientID, selectedResource, unreadable, zero.refreshFailureRecorded, zero.refreshStepRecorded), unreadable
		}
		// A known-expired access token with no usable refresh grant is the
		// ordinary reconnect path. The downstream 401 carries the challenge;
		// logging every retry here would turn one stale session into noise.
		if errors.Is(err, ErrNoValidToken) {
			return zero, nil
		}
		// The caller left, which says nothing about the session; the outcome metric counts it.
		if refreshErr, ok := errors.AsType[*RefreshError](err); ok && refreshErr.Outcome == remotesessionmetrics.RefreshOutcomeCanceled {
			return zero, fmt.Errorf("refresh canceled: %w", err)
		}
		// validateAndRefresh errors only when a refresh was required (the
		// stored access token is past its deadline) and could not be
		// completed. The specific upstream answer is logged here because
		// callers only see its remedy: a failure only re-linking repairs
		// collapses to the same empty-token signal as "never linked" (the
		// pgx.ErrNoRows case above), while one that clears on its own or
		// needs an administrator comes back as its refined ErrNoValidToken.
		m.logger.WarnContext(ctx, "outbound session unusable: outbound token refresh failed", refreshFailureAttrs(sess, err)...)
		// A broken query is ours to fix: neither an outage nor a reconnect.
		if oops.IsStoreFailure(err) && !oops.IsInfrastructureFailure(err) {
			return failedSessionCredential(selectedID, clientID, selectedResource, &SessionOutageError{err: err}, false, false), fmt.Errorf("%w: %w", errRefreshStoreFault, err)
		}
		switch {
		case errors.Is(err, ErrRemoteSessionUnavailable):
			outage := &SessionOutageError{err: err}
			return failedSessionCredential(selectedID, clientID, selectedResource, outage, false, false), outage
		case errors.Is(err, ErrRemoteSessionMisconfigured):
			// Keep the bare remedy; only the already-recorded facts travel.
			misconfigured := withRecordedRefresh(ErrRemoteSessionMisconfigured, zero)
			if errors.Is(err, errStoredTokenHeldForAdministrator) {
				return failedSessionCredential(selectedID, clientID, selectedResource, misconfigured, zero.refreshFailureRecorded, zero.refreshStepRecorded), misconfigured
			}
			return zero, misconfigured
		}
		return zero, nil
	}

	if tok == "" || sess.ID != selectedID {
		// A refresh race may observe a reconnect. Never adopt its new grant.
		return zero, nil
	}

	return UpstreamToken{
		Token:                              tok,
		Resource:                           conv.FromPGTextOrEmpty[string](sess.Resource),
		CredentialOwner:                    CredentialOwnerSubject,
		RemoteSessionClientID:              clientID,
		RemoteSessionID:                    sess.ID,
		RemoteSessionGrantGeneration:       sess.GrantGeneration,
		RemoteSessionUpdatedAt:             sess.UpdatedAt.Time,
		RemoteSessionResolvedFromUpdatedAt: resolvedFromUpdatedAt,
		ClientCredentialErr:                nil,
		renewal:                            nil,
		refreshFailureRecorded:             false,
		refreshStepRecorded:                false,
		renewalRefused:                     false,
	}, nil
}

// ResolveAuthorization resolves exactly one outbound session issuer binding for a
// project inbound session issuer. It selects the client through the tenant-scoped
// attachment, then selects the direct user credential or the agent's explicit
// user-owned credential attachment, preserving shared refresh behavior.
//
// ErrNoRemoteSessionClientBinding means the reviewed issuer is not configured
// for this inbound session issuer. ErrNoValidToken means the binding exists but the
// subject has no usable authorization; a failed refresh may return one of its
// refinements, ErrRemoteSessionUnavailable or ErrRemoteSessionMisconfigured.
func (m *ChallengeManager) ResolveAuthorization(
	ctx context.Context,
	attribution RefreshAttribution,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
	remoteSessionIssuerID uuid.UUID,
	subject urn.SessionSubject,
	resource string,
) (ResolvedAuthorization, error) {
	if projectID == uuid.Nil || organizationID == "" || userSessionIssuerID == uuid.Nil || remoteSessionIssuerID == uuid.Nil || subject.IsZero() {
		return ResolvedAuthorization{}, ErrInvalidAuthorizationRequest
	}

	clients, err := m.listRemoteSessionClientRowsForUserSessionIssuer(ctx, projectID, organizationID, userSessionIssuerID, false)
	if err != nil {
		return ResolvedAuthorization{}, fmt.Errorf("list remote_session_clients: %w", err)
	}

	var bound *remotesessions_repo.ListRemoteSessionClientsForUserSessionIssuerRow
	for i, client := range clients {
		if client.RemoteSessionIssuerID != remoteSessionIssuerID {
			continue
		}
		if err := inv.Check("remotesessions.ResolveAuthorization",
			"at most one remote_session_client per (user_session_issuer, remote_session_issuer)", bound == nil,
		); err != nil {
			return ResolvedAuthorization{}, fmt.Errorf("invariant: %w", err)
		}
		bound = &clients[i]
	}
	if bound == nil {
		return ResolvedAuthorization{}, ErrNoRemoteSessionClientBinding
	}
	clientID := bound.ClientID

	var resolved UpstreamToken
	if CredentialOwner(bound.CredentialOwner) == CredentialOwnerSelf {
		// The caller names the upstream, so it stands in for the attachment
		// derivation when the client records no resource identifier.
		resolved, err = m.resolveClientCredential(ctx, ClientCredentialRequest{
			OrganizationID: organizationID,
			ClientID:       clientID,
			Resource:       clientCredentialRequestResource(*bound, resource),
		})
	} else {
		resolved, err = m.resolveCallerUpstreamToken(ctx, attribution, lookupSignIn, projectID, organizationID, userSessionIssuerID, clientID, subject, resource)
	}
	if err != nil {
		return ResolvedAuthorization{}, fmt.Errorf("resolve remote-session access token: %w", err)
	}
	if resolved.Token == "" {
		return ResolvedAuthorization{}, ErrNoValidToken
	}

	return ResolvedAuthorization{
		AccessToken:            resolved.Token,
		RemoteSessionID:        resolved.RemoteSessionID,
		RemoteSessionUpdatedAt: resolved.RemoteSessionUpdatedAt,
		RemoteSessionClientID:  clientID,
		RemoteSessionIssuerID:  remoteSessionIssuerID,
		CredentialOwner:        resolved.CredentialOwner,
	}, nil
}

// UpstreamToken is one resolved outbound credential entry, qualified by the
// identity recorded at grant time so callers can route it to the upstream it
// was minted for instead of selecting broadly or arbitrarily.
type UpstreamToken struct {
	// Token is the plaintext upstream bearer access token. It must remain in
	// process and must never be persisted or logged.
	Token string

	// Resource is the RFC 8707 resource indicator recorded on the credential
	// at code exchange — the upstream the grant was minted for. Empty when
	// the connect flow carried no resource indicator.
	Resource string

	// CredentialOwner is who the credential belongs to.
	//
	// A CredentialOwnerSelf token is the client's own. Its Resource is the one
	// its grant requested, empty when it requested none, and it routes by the
	// remote_session_issuer it is keyed under as well. It has no grant row
	// (the RemoteSession fields below are zero), and
	// RenewClientCredential replaces it after an upstream rejection. With an
	// empty Token it marks a self client whose credential could not be
	// obtained, which only ResolveAvailableAccessTokens returns, and
	// ClientCredentialErr says why.
	//
	// A CredentialOwnerSubject entry with ClientCredentialErr set is HeldWithoutToken.
	CredentialOwner CredentialOwner

	// RemoteSessionClientID is the remote_session_client the credential
	// belongs to.
	RemoteSessionClientID uuid.UUID

	// RemoteSessionID and RemoteSessionUpdatedAt identify the exact grant row
	// this token came from. Callers use the pair as a CAS snapshot when
	// persisting outcomes from work performed with this credential.
	RemoteSessionID        uuid.UUID
	RemoteSessionUpdatedAt time.Time

	// RemoteSessionGrantGeneration is the grant generation of the row the
	// token was read from. A reconnect keeps the row but replaces its grant,
	// so RecordUse stamps nothing once the generation has moved on.
	RemoteSessionGrantGeneration int64

	// RemoteSessionResolvedFromUpdatedAt identifies the grant snapshot loaded
	// before token resolution refreshed it.
	RemoteSessionResolvedFromUpdatedAt time.Time

	// ClientCredentialErr is why the self client this entry stands for has
	// no usable credential, classified as ErrClientCredentialMisconfigured or
	// ErrClientCredentialUnavailable, so a caller routing to that client
	// answers with the remedy instead of calling anonymously. Nil for a usable
	// token.
	ClientCredentialErr error

	// renewal is how RenewClientCredential replaces the self credential Token
	// came from; nil for any other token.
	renewal *clientCredentialRenewal

	// refreshFailureRecorded marks an empty entry whose failed refresh already wrote its row.
	refreshFailureRecorded bool

	// refreshStepRecorded marks an empty entry whose failed refresh already wrote its step on a carried attempt.
	refreshStepRecorded bool

	// renewalRefused marks an empty entry whose grant ended because its provider refused to renew it.
	renewalRefused bool
}

// withRecordedRefresh is remedy, keeping whether the empty entry's failed refresh already wrote its row or step.
func withRecordedRefresh(remedy error, entry UpstreamToken) error {
	errs := []error{remedy}
	if entry.refreshFailureRecorded {
		errs = append(errs, errRefreshFailureRecorded)
	}
	if entry.refreshStepRecorded {
		errs = append(errs, errRefreshStepRecorded)
	}
	if len(errs) == 1 {
		return remedy
	}
	return errors.Join(errs...)
}

// clientCredentialRenewal is what replacing a self credential needs: the
// credential to discard and the request that obtained it.
type clientCredentialRenewal struct {
	credential ClientCredential
	request    ClientCredentialRequest
}

// ResolveAccessTokens is the variant the MCP serving path calls. It
// resolves one outbound access token per remote_session_issuer the
// subject has linked under the user_session_issuer, keyed by
// remote_session_issuer_id, so downstream tool dispatch can forward the
// right token per upstream. Each entry carries the RFC 8707 resource
// recorded at grant time as its qualified outbound identity.
//
//   - Issuer has no bound remote_session_clients: returns (nil, nil). The
//     toolset has no outbound session requirement to satisfy.
//   - Every bound client has a usable token: returns the
//     remote_session_issuer_id -> token map.
//   - Any bound client lacks a usable token: returns ErrNoValidToken. The
//     MCP runtime surfaces this as a re-auth challenge so the user can
//     re-link the missing upstream via {routeBase}/{slug}/connect — the
//     "any attached outbound session missing or invalid" rule from AIS-136.
//     When a client fails to refresh and no client needs re-linking, the
//     error is that client's refined ErrRemoteSessionMisconfigured or
//     ErrRemoteSessionUnavailable, so the caller can name a remedy the user
//     can act on. Re-linking outranks both because the user can take it
//     themselves. Resolution stops at the first failed refresh and judges
//     the remaining clients from stored state, so a request with several
//     unreachable upstreams waits on one refresh rather than all of them.
//
// A self client contributes the credential it holds for itself, whoever the
// subject is. One that cannot be obtained fails resolution with
// ErrClientCredentialMisconfigured or ErrClientCredentialUnavailable; it never
// asks for re-linking, which nobody can do for it.
//
// Current intent (all-or-nothing): resolution fails if ANY attached upstream
// is missing or invalid, even when the request only needs a different one.
// Toolset dispatch is what still requires this — it has no per-tool
// remote_session_issuer mapping (AIS-152), so a partial map would silently
// dispatch a tool with no credential instead of challenging. Meta MCP
// endpoints route per member by recorded resource instead, so they resolve
// through ResolveAvailableAccessTokens and tolerate gaps.
// The cost is that one expired upstream blocks every tool on the issuer, and
// a proxied request to a still-linked upstream, until it is re-linked.
//
// A runtime invariant asserts that no two bound clients target the same
// remote_session_issuer. This is the application-level counterpart to the
// attach-time guard in clienthandlers.go and keeps the map keys unambiguous.
func (m *ChallengeManager) ResolveAccessTokens(
	ctx context.Context,
	attribution RefreshAttribution,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
	subject urn.SessionSubject,
) (map[uuid.UUID]UpstreamToken, error) {
	return m.resolveBoundAccessTokens(ctx, attribution, projectID, organizationID, userSessionIssuerID, subject, false)
}

type availabilityCheckKey struct{}

// CheckAccessTokens validates connection availability without recording use.
// Refresh remains allowed, but consent is not a proxied upstream tool call.
//
// Self clients are skipped without obtaining their credential. Nothing the
// subject connects or attaches supplies it, so it cannot decide whether the
// subject may proceed, and obtaining it here would wait on an outbound token
// endpoint while callers hold admission locks. A broken self credential is
// reported when a request needs it.
//
// When mcpServerID is valid the check covers that proxied server's own clients,
// as ResolveServerAccessTokens does; otherwise it covers every client the
// issuer binds.
func (m *ChallengeManager) CheckAccessTokens(ctx context.Context, attribution RefreshAttribution, projectID uuid.UUID, organizationID string, issuerID uuid.UUID, subject urn.SessionSubject, mcpServerID uuid.NullUUID) error {
	checkCtx := context.WithValue(ctx, availabilityCheckKey{}, true)
	if mcpServerID.Valid {
		_, err := m.ResolveServerAccessTokens(checkCtx, attribution, projectID, organizationID, issuerID, subject, mcpServerID.UUID, false)
		return err
	}
	_, err := m.ResolveAccessTokens(checkCtx, attribution, projectID, organizationID, issuerID, subject)
	return err
}

// requiredServerClients decides which of the clients bound to the issuer an MCP
// server's callers need. It is the one rule for this: the runtime enforces it and
// the management API reports it, so settings cannot disagree with what callers
// are asked for.
//
// A server with no associated client bound to the issuer needs the clients no
// other server claims, so a client nothing explains stays fail-closed. When every
// client belongs to another server, or the server explicitly detached the rest,
// it has no outbound credential to require, which is what a session records as a
// no-auth choice for it.
func requiredServerClients(ctx context.Context, q *remotesessions_repo.Queries, organizationID string, userSessionIssuerID, mcpServerID uuid.UUID, clientIDs []uuid.UUID) ([]uuid.UUID, ServerAssociationIssuer, error) {
	var association ServerAssociationIssuer
	if len(clientIDs) == 0 {
		return nil, association, nil
	}
	uses, err := q.DescribeBoundClientUse(ctx, remotesessions_repo.DescribeBoundClientUseParams{
		McpServerID:            mcpServerID,
		OrganizationID:         organizationID,
		UserSessionIssuerID:    userSessionIssuerID,
		RemoteSessionClientIds: clientIDs,
	})
	if err != nil {
		return nil, association, fmt.Errorf("describe bound client use: %w", err)
	}
	var own, unclaimed []uuid.UUID
	for _, use := range uses {
		association = AssociationIssuerFromProviders(use.AssociationProviderIds)
		switch {
		case use.AssociatedWithMcpServer:
			own = append(own, use.RemoteSessionClientID)
		case clientUnclaimed(use):
			unclaimed = append(unclaimed, use.RemoteSessionClientID)
		}
	}
	if len(own) == 0 {
		return unclaimed, association, nil
	}
	return own, association, nil
}

// BoundUserSessionIssuerClients lists the clients bound to userSessionIssuerID
// that serving admits for a server in projectID. A hosted server resolves
// every one of them; a proxied server narrows them with RequiredServerClients.
// It reads through dbtx, so a caller holding a transaction sees its own
// uncommitted writes.
func BoundUserSessionIssuerClients(ctx context.Context, dbtx remotesessions_repo.DBTX, organizationID string, projectID, userSessionIssuerID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := listRemoteSessionClientRows(ctx, dbtx, projectID, organizationID, userSessionIssuerID, false)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ClientID)
	}
	return ids, nil
}

// RequiredServerClients reports which of boundClientIDs, the clients
// BoundUserSessionIssuerClients lists for the server's project, a proxied MCP
// server's callers need, by the rule serving applies. It reads through dbtx,
// so a caller holding a transaction sees its own uncommitted writes.
func RequiredServerClients(ctx context.Context, dbtx remotesessions_repo.DBTX, organizationID string, userSessionIssuerID, mcpServerID uuid.UUID, boundClientIDs []uuid.UUID) ([]uuid.UUID, error) {
	required, _, err := requiredServerClients(ctx, remotesessions_repo.New(dbtx), organizationID, userSessionIssuerID, mcpServerID, boundClientIDs)
	if err != nil {
		return nil, err
	}
	return required, nil
}

// clientUnclaimed reports that nothing says whether a bound client is the
// configured server's: it has no association, no other server has one, and the
// server has not explicitly detached it.
func clientUnclaimed(use remotesessions_repo.DescribeBoundClientUseRow) bool {
	return !use.AssociatedWithMcpServer && len(use.OtherMcpServerIds) == 0 && !use.DetachedFromMcpServer
}

// ServerAssociationIssuer is the outbound issuer an MCP server's live client
// associations give, read alongside the clients its callers need.
type ServerAssociationIssuer struct {
	// Known reports that the associations were read. They are read with the
	// issuer's bound clients, so this is false when the issuer binds none.
	Known bool

	// Providers is how many distinct live providers the associations name.
	Providers int64

	// Provider is that provider when Providers is 1.
	Provider uuid.NullUUID
}

// AssociationIssuerFromProviders is the outbound issuer a server's live client
// associations give, from the distinct providers they name: the provider when
// there is exactly one, and none when there are several or none. It is the one
// place that rule is applied to providers read from the database.
func AssociationIssuerFromProviders(providerIDs []uuid.UUID) ServerAssociationIssuer {
	association := ServerAssociationIssuer{Known: true, Providers: int64(len(providerIDs)), Provider: uuid.NullUUID{UUID: uuid.Nil, Valid: false}}
	if len(providerIDs) == 1 {
		association.Provider = uuid.NullUUID{UUID: providerIDs[0], Valid: true}
	}
	return association
}

// ServerAccessTokens is a caller's credentials for one proxied MCP server and
// the outbound issuer its associations give.
type ServerAccessTokens struct {
	// Tokens are the credentials keyed by outbound session issuer.
	Tokens map[uuid.UUID]UpstreamToken

	// Association is the server's outbound issuer as its associations give it.
	Association ServerAssociationIssuer
}

// ResolveServerAccessTokens resolves the caller's credentials for one proxied
// MCP server that shares an inbound session issuer with other servers: only the
// clients requiredServerClients names are required, so a client another server
// on the issuer signs in through cannot refuse this server's callers. Each
// credential still routes to the backend by its recorded resource.
func (m *ChallengeManager) ResolveServerAccessTokens(
	ctx context.Context,
	attribution RefreshAttribution,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
	subject urn.SessionSubject,
	mcpServerID uuid.UUID,
	skipUnusable bool,
) (ServerAccessTokens, error) {
	var resolved ServerAccessTokens
	clients, err := m.listRemoteSessionClientRowsForUserSessionIssuer(ctx, projectID, organizationID, userSessionIssuerID, false)
	if err != nil {
		return resolved, fmt.Errorf("list remote_session_clients: %w", err)
	}
	if len(clients) == 0 {
		return resolved, nil
	}
	ids := make([]uuid.UUID, 0, len(clients))
	for _, client := range clients {
		ids = append(ids, client.ClientID)
	}
	required, association, err := requiredServerClients(ctx, remotesessions_repo.New(m.db), organizationID, userSessionIssuerID, mcpServerID, ids)
	if err != nil {
		return resolved, err
	}
	resolved.Association = association
	if len(required) == 0 {
		return resolved, nil
	}
	clients = slices.DeleteFunc(clients, func(client remotesessions_repo.ListRemoteSessionClientsForUserSessionIssuerRow) bool {
		return !slices.Contains(required, client.ClientID)
	})
	resolved.Tokens, err = m.resolveClientTokens(ctx, attribution, lookupSignIn, projectID, organizationID, userSessionIssuerID, subject, clients, skipUnusable)
	return resolved, err
}

// ResolveAvailableAccessTokens is the partial-resolution variant the meta MCP
// serving path calls. Per-client resolution is identical to
// ResolveAccessTokens, but a bound client without a usable token is skipped
// instead of failing the whole map: gateway member dispatch routes each
// credential by its recorded resource, so a member whose provider is not
// connected degrades member-scoped while every other member keeps serving.
// Returns the resolvable subset — possibly empty — and errors only on
// infrastructure failures, never on missing or expired grants. A self client
// whose credential cannot be obtained, and a connection whose refresh failed in
// an outage, keep an entry with an empty Token and
// UpstreamToken.ClientCredentialErr set, so routing to it names the remedy
// instead of calling anonymously.
func (m *ChallengeManager) ResolveAvailableAccessTokens(
	ctx context.Context,
	attribution RefreshAttribution,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
	subject urn.SessionSubject,
) (map[uuid.UUID]UpstreamToken, error) {
	return m.resolveBoundAccessTokens(ctx, attribution, projectID, organizationID, userSessionIssuerID, subject, true)
}

// ResolveClientAccessTokens resolves the caller's credential for one chosen
// client, with the per-client behavior of ResolveAccessTokens, or of
// ResolveAvailableAccessTokens when skipUnusable is set. The result holds at
// most one entry, keyed by the client's outbound session issuer.
//
// The client must still be bound to the inbound session issuer and visible to
// the project: otherwise it returns ErrChosenClientUnbound, even when
// skipUnusable is set, and never another client's credential.
func (m *ChallengeManager) ResolveClientAccessTokens(
	ctx context.Context,
	attribution RefreshAttribution,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
	subject urn.SessionSubject,
	clientID uuid.UUID,
	skipUnusable bool,
) (map[uuid.UUID]UpstreamToken, error) {
	clients, err := m.listRemoteSessionClientRowsForUserSessionIssuer(ctx, projectID, organizationID, userSessionIssuerID, false)
	if err != nil {
		return nil, fmt.Errorf("list remote_session_clients: %w", err)
	}
	chosen := slices.DeleteFunc(clients, func(c remotesessions_repo.ListRemoteSessionClientsForUserSessionIssuerRow) bool {
		return c.ClientID != clientID
	})
	if len(chosen) == 0 {
		return nil, ErrChosenClientUnbound
	}
	return m.resolveClientTokens(ctx, attribution, lookupSignIn, projectID, organizationID, userSessionIssuerID, subject, chosen, skipUnusable)
}

// ResolveAssociatedAccessTokens resolves the caller's credentials for the
// clients associated with one MCP server, with the per-client behavior of
// ResolveAccessTokens, or of ResolveAvailableAccessTokens when skipUnusable
// is set. Only associated clients the inbound session issuer still binds for the
// project are resolved, since the caller signs in to them through it. Clients
// the issuer binds for other servers are never resolved, so they cannot
// collide with this server's credentials.
func (m *ChallengeManager) ResolveAssociatedAccessTokens(
	ctx context.Context,
	attribution RefreshAttribution,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
	subject urn.SessionSubject,
	associatedClientIDs map[uuid.UUID]bool,
	skipUnusable bool,
) (map[uuid.UUID]UpstreamToken, error) {
	if len(associatedClientIDs) == 0 {
		return nil, nil
	}
	clients, err := m.listRemoteSessionClientRowsForUserSessionIssuer(ctx, projectID, organizationID, userSessionIssuerID, false)
	if err != nil {
		return nil, fmt.Errorf("list remote_session_clients: %w", err)
	}
	clients = slices.DeleteFunc(clients, func(c remotesessions_repo.ListRemoteSessionClientsForUserSessionIssuerRow) bool {
		return !associatedClientIDs[c.ClientID]
	})
	if len(clients) == 0 {
		return nil, nil
	}
	return m.resolveClientTokens(ctx, attribution, lookupSignIn, projectID, organizationID, userSessionIssuerID, subject, clients, skipUnusable)
}

func (m *ChallengeManager) resolveBoundAccessTokens(
	ctx context.Context,
	attribution RefreshAttribution,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
	subject urn.SessionSubject,
	skipUnusable bool,
) (map[uuid.UUID]UpstreamToken, error) {
	clients, err := m.listRemoteSessionClientRowsForUserSessionIssuer(ctx, projectID, organizationID, userSessionIssuerID, false)
	if err != nil {
		return nil, fmt.Errorf("list remote_session_clients: %w", err)
	}
	if len(clients) == 0 {
		return nil, nil
	}
	return m.resolveClientTokens(ctx, attribution, lookupSignIn, projectID, organizationID, userSessionIssuerID, subject, clients, skipUnusable)
}

// resolveClientTokens resolves the caller's credential for each of clients,
// keyed by outbound session issuer.
func (m *ChallengeManager) resolveClientTokens(
	ctx context.Context,
	attribution RefreshAttribution,
	lookup tokenLookup,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
	subject urn.SessionSubject,
	clients []remotesessions_repo.ListRemoteSessionClientsForUserSessionIssuerRow,
	skipUnusable bool,
) (map[uuid.UUID]UpstreamToken, error) {

	// Assert the per-(user_session_issuer, remote_session_issuer) uniqueness
	// invariant up front, before resolving any tokens. Folding this into the
	// token loop would let an unusable first client short-circuit with
	// ErrNoValidToken and hide a duplicate that comes later — masking the very
	// drift this backstop exists to surface.
	seen := make(map[uuid.UUID]bool, len(clients))
	for _, c := range clients {
		if err := inv.Check("remotesessions.ResolveAccessTokens",
			"at most one remote_session_client per (user_session_issuer, remote_session_issuer)", !seen[c.RemoteSessionIssuerID],
		); err != nil {
			return nil, fmt.Errorf("invariant: %w", err)
		}
		seen[c.RemoteSessionIssuerID] = true
	}

	availabilityCheck := ctx.Value(availabilityCheckKey{}) == true
	selfResources, err := m.selfClientResources(ctx, organizationID, clients, availabilityCheck)
	if err != nil {
		return nil, err
	}

	tokens := make(map[uuid.UUID]UpstreamToken, len(clients))
	for i, c := range clients {
		self := CredentialOwner(c.CredentialOwner) == CredentialOwnerSelf
		if self && availabilityCheck {
			continue
		}

		var resolved UpstreamToken
		var selfResource string
		if self {
			selfResource = clientCredentialRequestResource(c, selfResources[c.ClientID])
			if ctx.Value(hostedTokenResourceKey{}) == true && selfResource != "" {
				err = ErrNoValidToken
				// Preserve the unavailable entry without making it routeable as
				// a resource-qualified token or contacting the provider.
				selfResource = ""
			} else {
				resolved, err = m.resolveClientCredential(ctx, ClientCredentialRequest{
					OrganizationID: organizationID,
					ClientID:       c.ClientID,
					Resource:       selfResource,
				})
			}
		} else {
			// The grant-time metadata (the recorded RFC 8707 resource) comes
			// from the same row load that produced the token, so a
			// disconnect+reconnect between two reads can never pair an old
			// token with a new row's resource.
			// No endpoint-level fallback: a refresh of a legacy NULL-resource
			// row derives the client's own resource in RefreshNow.
			resolved, err = m.resolveCallerUpstreamToken(ctx, attribution, lookup, projectID, organizationID, userSessionIssuerID, c.ClientID, subject, "")
		}
		switch {
		case errors.Is(err, ErrNoValidToken):
			if skipUnusable {
				switch {
				case self:
					tokens[c.RemoteSessionIssuerID] = unavailableClientCredential(c.ClientID, selfResource, err)
				case resolved.HeldWithoutToken():
					tokens[c.RemoteSessionIssuerID] = resolved
				}
				attribution.skipped.Note(projectID, c.RemoteSessionIssuerID, c.ClientID, err)
				continue
			}
			if i == len(clients)-1 {
				return nil, err
			}
			// A refined failure can still be outranked by a later client that
			// needs re-linking. Resolving the rest could cost one failing
			// outbound refresh each, so their stored state decides instead.
			reconnect, rerr := m.storedGrantsNeedReconnect(ctx, lookup, projectID, organizationID, userSessionIssuerID, clients[i+1:], subject)
			if rerr != nil {
				return nil, rerr
			}
			if reconnect.Needed {
				// The re-link is about a different client, so its gate row is not a duplicate.
				return nil, ErrNoValidToken
			}
			return nil, err
		case errors.Is(err, errRefreshStoreFault) && skipUnusable:
			m.logger.ErrorContext(ctx, "gateway member refresh hit a store fault", attr.SlogRemoteSessionClientID(c.ClientID.String()), attr.SlogError(err))
			tokens[c.RemoteSessionIssuerID] = resolved
			continue
		case err != nil:
			return nil, fmt.Errorf("resolve access token: %w", err)
		case resolved.Token == "":
			if skipUnusable {
				attribution.skipped.Note(projectID, c.RemoteSessionIssuerID, c.ClientID, withRecordedRefresh(noValidToken(c.ClientID, resolved), resolved))
				continue
			}
			return nil, withRecordedRefresh(noValidToken(c.ClientID, resolved), resolved)
		default:
			tokens[c.RemoteSessionIssuerID] = resolved
		}
	}
	return tokens, nil
}

// selfClientResources derives, for each self client among clients, the
// upstream its attached MCP servers name, in one load. The derivation is only
// the fallback for a client that records no resource identifier, and an
// availability check obtains no self credential, so it loads nothing then.
func (m *ChallengeManager) selfClientResources(ctx context.Context, organizationID string, clients []remotesessions_repo.ListRemoteSessionClientsForUserSessionIssuerRow, availabilityCheck bool) (map[uuid.UUID]string, error) {
	if availabilityCheck {
		return nil, nil
	}

	var ids []uuid.UUID
	for _, c := range clients {
		if CredentialOwner(c.CredentialOwner) == CredentialOwnerSelf && (!c.ResourceIdentifier.Valid || c.ResourceIdentifier.String == "") {
			ids = append(ids, c.ClientID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}

	attachments, err := attachmentsForClients(ctx, m.db, organizationID, ids)
	if err != nil {
		return nil, err
	}

	resources := make(map[uuid.UUID]string, len(ids))
	for _, id := range ids {
		resources[id] = clientUpstreamResource(attachments[id])
	}

	return resources, nil
}

// unavailableClientCredential is the entry ResolveAvailableAccessTokens keeps
// for a self client whose credential for resource could not be obtained, for
// err. It carries the resource so it routes exactly as the credential would.
func unavailableClientCredential(clientID uuid.UUID, resource string, err error) UpstreamToken {
	return UpstreamToken{
		Token:                              "",
		Resource:                           resource,
		CredentialOwner:                    CredentialOwnerSelf,
		RemoteSessionClientID:              clientID,
		RemoteSessionID:                    uuid.Nil,
		RemoteSessionGrantGeneration:       0,
		RemoteSessionUpdatedAt:             time.Time{},
		RemoteSessionResolvedFromUpdatedAt: time.Time{},
		ClientCredentialErr:                err,
		renewal:                            nil,
		refreshFailureRecorded:             false,
		refreshStepRecorded:                false,
		renewalRefused:                     false,
	}
}

// failedSessionCredential keeps the identity of a grant that could not be used, so its failure routes and pins as its token would.
func failedSessionCredential(sessionID, clientID uuid.UUID, resource string, failure error, refreshFailureRecorded, refreshStepRecorded bool) UpstreamToken {
	return UpstreamToken{
		Token:                              "",
		Resource:                           resource,
		CredentialOwner:                    CredentialOwnerSubject,
		RemoteSessionClientID:              clientID,
		RemoteSessionID:                    sessionID,
		RemoteSessionGrantGeneration:       0,
		RemoteSessionUpdatedAt:             time.Time{},
		RemoteSessionResolvedFromUpdatedAt: time.Time{},
		ClientCredentialErr:                failure,
		renewal:                            nil,
		refreshFailureRecorded:             refreshFailureRecorded,
		refreshStepRecorded:                refreshStepRecorded,
		renewalRefused:                     false,
	}
}

// SessionOutageError is a subject's connection whose refresh failed in an outage.
type SessionOutageError struct{ err error }

func (e *SessionOutageError) Error() string { return e.err.Error() }

func (e *SessionOutageError) Unwrap() []error { return []error{ErrRemoteSessionUnavailable, e.err} }

// RetryAfter is how long to wait before retrying err, zero when unknown.
func RetryAfter(err error) time.Duration {
	if refreshErr, ok := errors.AsType[*RefreshError](err); ok {
		return refreshErr.retryAfter
	}
	return 0
}

// OutageKindOf is the outage the connect page shows for err's refresh, none when unknown.
func OutageKindOf(err error) RefreshOutageKind {
	if refreshErr, ok := errors.AsType[*RefreshError](err); ok {
		return refreshErr.visibleOutage
	}
	return RefreshOutageNone
}

// errRefreshStoreFault marks a broken query or write: a retry can't help, and it fails only this member on a gateway.
var errRefreshStoreFault = errors.New("refresh store fault")

// TokenEndpointCausedOutage reports a client credential outage the token endpoint caused,
// not signing, our own stores or our own tunnel forwarding.
func TokenEndpointCausedOutage(err error) bool {
	endpoint, ok := errors.AsType[*TokenEndpointError](err)
	return ok && !endpoint.Signing && !endpoint.speakeasyFault
}

// OutageProviderHost is the issuer host behind a provider outage; a tunneled provider's stays off the page.
func OutageProviderHost(err error) string {
	refreshErr, ok := errors.AsType[*RefreshError](err)
	if !ok || refreshErr.visibleOutage != RefreshOutageProvider {
		return ""
	}
	parsed, perr := url.Parse(refreshErr.IssuerURL)
	if perr != nil {
		return ""
	}
	return parsed.Hostname()
}

// RefreshBusy reports a deferred refresh with no outage the connect page can see. It keeps
// that page's meaning on purpose: a cooldown whose record can't be read, or our own slow
// setup, also reads as busy here, though ConnectionOutageHappened records them differently.
func RefreshBusy(err error) bool {
	refreshErr, ok := errors.AsType[*RefreshError](err)
	return ok && refreshErr.Outcome == remotesessionmetrics.RefreshOutcomeDeferred && refreshErr.visibleOutage == RefreshOutageNone && OutageAddress(err) == guardian.AddressFine
}

// HeldWithoutToken reports a subject's connection kept without a token so routing never calls its server without it.
func (t UpstreamToken) HeldWithoutToken() bool {
	return t.CredentialOwner == CredentialOwnerSubject && t.Token == "" && t.ClientCredentialErr != nil
}

// SignInUnreadable reports a subject's connection with nothing stored that can be read; only a new sign-in replaces it.
func (t UpstreamToken) SignInUnreadable() bool {
	return t.CredentialOwner == CredentialOwnerSubject && errors.Is(t.ClientCredentialErr, ErrStoredSignInUnreadable)
}

// SessionUnavailable reports a subject's connection that an outage stopped refreshing.
func (t UpstreamToken) SessionUnavailable() bool {
	return t.CredentialOwner == CredentialOwnerSubject && errors.Is(t.ClientCredentialErr, ErrRemoteSessionUnavailable)
}

// RemoteSessionsNeedReconnect reports whether any outbound session subject must
// hold under the inbound session issuer is missing or can no longer be renewed,
// judged from stored state alone, including token expiry and readability. It never
// contacts an upstream, so a grant that would fail its next refresh reads as
// renewable until that refresh has run and cleared it.
//
// It agrees with ResolveAccessTokens on every case that resolution reports as
// plain ErrNoValidToken once any refresh has been attempted, which is what
// lets a caller refuse to extend a session the MCP runtime keeps rejecting
// without adding upstream latency or side effects of its own.
func (m *ChallengeManager) RemoteSessionsNeedReconnect(
	ctx context.Context,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
	subject urn.SessionSubject,
) (Reconnect, error) {
	clients, err := m.listRemoteSessionClientRowsForUserSessionIssuer(ctx, projectID, organizationID, userSessionIssuerID, false)
	if err != nil {
		return reconnectNeeded(false), fmt.Errorf("list remote_session_clients: %w", err)
	}
	return m.storedGrantsNeedReconnect(ctx, lookupSignIn, projectID, organizationID, userSessionIssuerID, clients, subject)
}

// ClientNeedsReconnect is RemoteSessionsNeedReconnect for one client the
// caller chose: only that client's stored credential decides, and a client
// no longer bound to the inbound session issuer needs reconnecting.
func (m *ChallengeManager) ClientNeedsReconnect(
	ctx context.Context,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
	subject urn.SessionSubject,
	clientID uuid.UUID,
) (Reconnect, error) {
	clients, err := m.listRemoteSessionClientRowsForUserSessionIssuer(ctx, projectID, organizationID, userSessionIssuerID, false)
	if err != nil {
		return reconnectNeeded(false), fmt.Errorf("list remote_session_clients: %w", err)
	}
	chosen := slices.IndexFunc(clients, func(c remotesessions_repo.ListRemoteSessionClientsForUserSessionIssuerRow) bool {
		return c.ClientID == clientID
	})
	if chosen < 0 {
		return Reconnect{Needed: true, ClientID: clientID, RenewalRefused: false}, nil
	}
	return m.storedGrantsNeedReconnect(ctx, lookupSignIn, projectID, organizationID, userSessionIssuerID, clients[chosen:chosen+1], subject)
}

// storedGrantsNeedReconnect reports whether the stored credential the caller
// would resolve for any of clients needs re-linking. It selects the credential
// source exactly as resolveCallerUpstreamToken does and applies
// validateAndRefresh's reconnect conditions without refreshing. Self clients
// are never re-linked, because no subject connects them.
func (m *ChallengeManager) storedGrantsNeedReconnect(
	ctx context.Context,
	lookup tokenLookup,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
	clients []remotesessions_repo.ListRemoteSessionClientsForUserSessionIssuerRow,
	subject urn.SessionSubject,
) (Reconnect, error) {
	return m.storedGrantsNeedReconnectForResource(ctx, lookup, projectID, organizationID, userSessionIssuerID, clients, subject, nil)
}

func (m *ChallengeManager) storedGrantsNeedReconnectForResource(
	ctx context.Context,
	lookup tokenLookup,
	projectID uuid.UUID,
	organizationID string,
	userSessionIssuerID uuid.UUID,
	clients []remotesessions_repo.ListRemoteSessionClientsForUserSessionIssuerRow,
	subject urn.SessionSubject,
	resource *string,
) (Reconnect, error) {
	// The auth client resolver serves principal credentials from the
	// authorizing user's session, as resolveCallerUpstreamToken does. The
	// sign-in lookup keeps its existing reconnect check unchanged, so behavior
	// with the resolver off stays as it was; aligning it is a separate change.
	var authorizer *string
	// A workload served as its agent is judged by the agent's attachments
	// alone, as resolveCallerUpstreamToken serves it.
	_, permitted, asAgent := workloadActsAsAgent(ctx, subject)
	if credential, ok := principalcredential.FromContext(ctx); ok && lookup == lookupAuthClient && !asAgent {
		authorizer = &credential.Credential.AuthorizerUserID
	} else if keyAuthorizer, ok := principalAPIKeyAuthorizer(ctx, subject); ok && lookup == lookupAuthClient {
		authorizer = &keyAuthorizer
	}
	var principalID uuid.UUID
	var attached bool
	if authorizer == nil {
		var err error
		principalID, attached, err = remoteSessionCallerPrincipal(ctx, subject)
		if err != nil {
			return reconnectNeeded(false), err
		}
	}
	var workloadOwner string
	if actor, ok := contextvalues.AuthenticatedActor(ctx); ok && actor.Type == urn.PrincipalTypeWorkload && !asAgent {
		admission, err := m.workloadCredentialOwner(ctx, projectID, organizationID, subject)
		if err != nil {
			return reconnectNeeded(false), err
		}
		workloadOwner = admission.OwnerUserID
	} else if subject.Kind == urn.SessionSubjectKindWorkload {
		return reconnectNeeded(false), ErrInvalidAuthorizationRequest
	}
	q := remotesessions_repo.New(m.db)
	now := time.Now()
	for _, c := range clients {
		if CredentialOwner(c.CredentialOwner) == CredentialOwnerSelf {
			continue
		}
		var sess remotesessions_repo.RemoteSession
		var err error
		switch {
		case workloadOwner != "":
			sess, err = tenantUserRemoteSession(ctx, q, lookup, urn.NewUserSubject(workloadOwner), c.ClientID, projectID, organizationID, userSessionIssuerID)
		case authorizer != nil:
			if *authorizer == "" {
				return reconnectNeeded(true), nil
			}
			sess, err = tenantUserRemoteSession(ctx, q, lookup, urn.NewUserSubject(*authorizer), c.ClientID, projectID, organizationID, userSessionIssuerID)
		case attached:
			sess, err = q.GetPrincipalRemoteSessionBinding(ctx, remotesessions_repo.GetPrincipalRemoteSessionBindingParams{
				ProjectID:             projectID,
				OrganizationID:        organizationID,
				PrincipalID:           principalID,
				UserSessionIssuerID:   userSessionIssuerID,
				RemoteSessionClientID: c.ClientID,
			})
		default:
			sess, err = activeUserRemoteSession(ctx, q, lookup, subject, c.ClientID, projectID, organizationID)
		}
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return Reconnect{Needed: true, ClientID: c.ClientID, RenewalRefused: false}, nil
		case err != nil:
			return reconnectNeeded(false), fmt.Errorf("get remote_session for reconnect check: %w", err)
		}
		if resource != nil && sess.Resource.String != *resource {
			return Reconnect{Needed: true, ClientID: c.ClientID, RenewalRefused: false}, nil
		}
		if attached && sess.SubjectUrn.Kind != urn.SessionSubjectKindUser {
			return Reconnect{Needed: true, ClientID: c.ClientID, RenewalRefused: false}, nil
		}
		// A workload is judged by the attachment its auth client check
		// permitted, and by no other.
		if asAgent && sess.ID != permitted {
			return Reconnect{Needed: true, ClientID: c.ClientID, RenewalRefused: false}, nil
		}
		// The rule resolution uses: a live readable access token serves, even
		// inside the expiry skew, and a readable usable refresh token renews.
		// A key that cannot open them right now is not a reason to reconnect.
		if readStoredTokens(ctx, m.tokens, sess, now).needsSignIn() {
			return grantReconnect(sess), nil
		}
	}
	return reconnectNeeded(false), nil
}

// validateAndRefresh returns the outbound access token for sess, refreshing
// via the upstream /token endpoint when the token is past its usable window
// and a refresh_token is present.
//
// The returned row is the one the token came from — sess when the stored token
// was served as-is, and the post-refresh row otherwise (the CAS write's
// RETURNING row, or the concurrent winner's re-read row when this caller lost
// the race) — so the caller reads grant-time metadata, notably the possibly
// just-backfilled RFC 8707 resource, from the same row as the token.
//
// The usable window depends on what the upstream told us:
//   - access_expires_at set: the upstream-stated expiry governs. With a usable
//     refresh grant, a token within AccessTokenExpirySkew of it is refreshed
//     before it is forwarded rather than rejected upstream mid-request; with
//     none, the token is forwarded until the deadline itself. A refresh that
//     fails inside the skew window falls back to the stored token until the
//     deadline; only a failure past the deadline is an error.
//   - access_expires_at NULL: no expiry was reported, so the stored access
//     token is served as-is. A refresh token does not imply that access expires.
//
// Scheduled auto-refresh separately exercises unused refresh grants. Its
// failure must not turn an access token with no known expiry into a reconnect.
func (m *ChallengeManager) validateAndRefresh(
	ctx context.Context,
	attribution RefreshAttribution,
	sess remotesessions_repo.RemoteSession,
	resource string,
) (string, remotesessions_repo.RemoteSession, time.Time, error) {
	if ctx.Value(hostedTokenResourceKey{}) == true && sess.Resource.String != "" {
		return "", sess, sess.UpdatedAt.Time, ErrNoValidToken
	}
	now := time.Now()
	if !authorizationUsable(sess, now) {
		return "", sess, sess.UpdatedAt.Time, ErrNoValidToken
	}

	stored := readStoredTokens(ctx, m.tokens, sess, now)
	if stored.keyErr != nil {
		// The grant may be fine; only the organization's key could not open
		// it right now, so nobody is asked to sign in again.
		return "", sess, sess.UpdatedAt.Time, &storedTokenKeyError{err: stored.keyErr}
	}
	if stored.unreadable {
		m.reportUnreadable(ctx, sess, stored)
		return "", sess, sess.UpdatedAt.Time, stored.err()
	}
	// Nothing stored can serve or renew it, so no refresh is sent.
	if !stored.usable {
		return "", sess, sess.UpdatedAt.Time, ErrNoValidToken
	}
	if stored.accessErr != nil {
		// A refresh (RFC 6749 section 6) stores a new pair under the current key.
		m.logger.ErrorContext(ctx, "outbound session stored access token could not be decrypted; renewing it", storedTokenAttrs(m.tokens, sess, stored.accessErr)...)
	}

	hasRefresh := hasRefreshToken(sess)

	// The skew and its refresh-grant condition are pinned by
	// accessTokenUsable's unit tests; they cover this path only while the
	// deadline check stays on the shared predicate rather than inlined.
	if stored.access != "" && accessTokenUsable(sess, now) {
		return stored.access, sess, sess.UpdatedAt.Time, nil
	}

	if !hasRefresh {
		return "", sess, sess.UpdatedAt.Time, ErrNoValidToken
	}

	if stored.access != "" && accessTokenLive(sess, now) {
		// An unreadable refresh token is never sent, nor one the organization's
		// key cannot open right now; the stored access token serves until its deadline.
		if _, err := openRefreshToken(ctx, m.tokens, sess); err != nil {
			if orgencryption.IsUnreadable(err) {
				m.refresher.refreshTokenUnreadable(ctx, sess, err)
			}
			return stored.access, sess, sess.UpdatedAt.Time, nil
		}
	}

	res, err := m.refresher.RefreshNow(ctx, sess, resource, remotesessionmetrics.RefreshTriggerRequest, attribution)
	if stored.accessErr != nil {
		return m.renewedUnreadableAccess(ctx, sess, res, err)
	}
	if err != nil {
		// Inside the skew window the stored token is still within its stated
		// lifetime, so a refresh that fails there — an upstream 5xx or 429, a
		// lock cache blip — leaves it exactly as usable as it was before the
		// attempt. Forwarding it keeps the early refresh a pure optimization:
		// nobody is sent to reconnect while holding a token that still works.
		// Past the deadline there is nothing to fall back to.
		if stored.access == "" || !accessTokenLive(sess, time.Now()) {
			return "", sess, sess.UpdatedAt.Time, err
		}
		m.logger.WarnContext(ctx, "outbound session refresh failed inside the expiry skew; forwarding the stored access token until its deadline", refreshFailureAttrs(sess, err)...)
		return stored.access, sess, sess.UpdatedAt.Time, nil
	}
	// SourceUpdatedAt comes from the post-lock snapshot actually refreshed. An
	// adopted concurrent winner instead identifies its final snapshot.
	// remotesessionmetrics.RefreshOutcomeSessionInactive lands here as an empty token, which the
	// caller treats the same as "never linked".
	return res.AccessToken, res.Session, res.SourceUpdatedAt, nil
}

// refreshFailureAttrs is the attribute set a failed request-path refresh is
// logged with. The reason is the public-safe TokenRefreshError.Reason when
// there is one, joined by the error code the upstream answered with when its
// body carried one. The issuer URL and outcome are the ones the
// outbound refresh metric recorded for the attempt, so the log line joins to
// its series; the user id is what lets "how many users are affected" be
// answered, since a client id is one row per provider connection, not per
// user.
func refreshFailureAttrs(sess remotesessions_repo.RemoteSession, err error) []any {
	reason := "outbound token refresh failed"
	code := ""
	if refreshErr, ok := errors.AsType[*TokenRefreshError](err); ok {
		reason = refreshErr.Reason
		code = refreshErr.UpstreamCode()
	}
	args := []any{
		attr.SlogRemoteSessionID(sess.ID.String()),
		attr.SlogRemoteSessionClientID(sess.RemoteSessionClientID.String()),
		attr.SlogUserSessionIssuerID(sess.UserSessionIssuerID.String()),
		attr.SlogOAuthFailureReason(reason),
		attr.SlogError(err),
	}
	if code != "" {
		args = append(args, attr.SlogOAuthError(code))
	}
	if failure, ok := errors.AsType[*RefreshError](err); ok {
		args = append(args, attr.SlogOAuthIssuer(failure.IssuerURL), attr.SlogOutcome(string(failure.Outcome)))
	}
	if sess.SubjectUrn.Kind == urn.SessionSubjectKindUser {
		args = append(args, attr.SlogUserID(sess.SubjectUrn.ID))
	}
	return args
}

// refreshSessionTokens POSTs grant_type=refresh_token to the outbound token
// endpoint and persists the new token pair on success, returning the updated
// remote_session row and the decoded token response the caller restates
// identity from after the lease is released.
//
// The caller supplies the session's client + issuer row, read after the
// single-flight lock so the POST runs on current configuration. The POST is
// an external call, so q must be a pool-bound querier, never a
// transaction-bound one.
//
// Operator-actionable failures (unreadable stored token, missing token
// endpoint, an upstream rejection, no access token returned) come back as a
// *TokenRefreshError carrying a public-safe Reason, so callers can distinguish
// them from internal infrastructure errors and surface the Reason.
func (s *RefreshService) refreshSessionTokens(
	ctx context.Context,
	q *remotesessions_repo.Queries,
	client remotesessions_repo.GetRemoteSessionClientWithIssuerByIDRow,
	sess remotesessions_repo.RemoteSession,
	resource string,
	postDeadline time.Time,
	sendBy time.Time,
) (remotesessions_repo.RemoteSession, tokenResponse, error) {
	var zero remotesessions_repo.RemoteSession
	var noToken tokenResponse

	if !client.TokenEndpoint.Valid || client.TokenEndpoint.String == "" {
		return zero, noToken, newTokenRefreshError("the Authorization Server has no token endpoint configured", nil, refreshRemedyAdministrator)
	}
	if !urls.IsAbsoluteHTTPSOrLoopback(client.TokenEndpoint.String) {
		return zero, noToken, newTokenRefreshError("the Authorization Server's token endpoint is not an https URL; check the Authorization Server's configuration", nil, refreshRemedyAdministrator)
	}

	refreshToken, err := s.readRefreshToken(ctx, sess)
	if err != nil {
		return zero, noToken, err
	}

	// A refresh may rotate the refresh token at the provider, and the only
	// copy of the new one is what it answers, so the tokens must be storable
	// before the provider is asked. A key that is unusable right now leaves the
	// grant intact; the refresh is only retried later.
	if err := s.tokens.RequireUsable(ctx, nil, sess.OrganizationID); err != nil {
		return zero, noToken, newTokenRefreshError("the session's tokens cannot be stored right now; try again shortly", err, refreshRemedyRetry)
	}

	var clientSecret string
	if stored := clientsecrets.Stored(client.ClientSecretEncrypted, client.ClientSecretOrgEncrypted); clientsecrets.Has(stored) && client.TokenEndpointAuthMethod.String != string(TokenEndpointAuthMethodPrivateKeyJWT) {
		clientSecret, err = s.secrets.Open(ctx, nil, clientsecrets.OwnerOf(client.ClientOrganizationID, uuid.NullUUID{UUID: uuid.Nil, Valid: false}), stored)
		switch {
		case orgencryption.IsUnreadable(err):
			return zero, noToken, newTokenRefreshError("the client secret could not be read; check the issuer's configuration", err, refreshRemedyAdministrator)
		case err != nil:
			// The grant is intact; the client secret only could not be opened
			// right now, so the user is never asked to sign in again.
			return zero, noToken, newTokenRefreshError("the client secret could not be opened right now; try again shortly", err, refreshRemedyRetry)
		}
	}

	authMethod, err := ResolveTokenEndpointAuthMethod(client.TokenEndpointAuthMethod.String, clientSecret)
	if err != nil {
		return zero, noToken, newTokenRefreshError("the client's authentication configuration is invalid; check the issuer's configuration", err, refreshRemedyAdministrator)
	}
	assertionAudience, err := ResolveTokenEndpointAuthAudience(
		client.TokenEndpointAuthAudienceFormat.String,
		clientAssertionIssuer(client.IssuerMetadata, client.IssuerUrl),
		client.TokenEndpoint.String,
	)
	if err != nil && authMethod == TokenEndpointAuthMethodPrivateKeyJWT {
		return zero, noToken, newTokenRefreshError("the client's assertion audience is invalid; check the issuer's configuration", err, refreshRemedyAdministrator)
	}

	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	if audience := conv.FromPGTextOrEmpty[string](client.ClientAudience); audience != "" {
		form.Set("audience", audience)
	}
	// An operator's false keeps the resource off the refresh grant; the
	// session still carries it for routing.
	sendResource := resource != "" && (!client.ResourceIndicatorSupported.Valid || client.ResourceIndicatorSupported.Bool)
	if sendResource {
		form.Set("resource", resource)
	}

	// One deadline bounds both POSTs so an unresponsive upstream cannot
	// outlive the single-flight lease; the persist below still runs on ctx.
	postCtx, cancel := context.WithDeadline(ctx, postDeadline)
	defer cancel()

	clientAuth := TokenEndpointClientAuth{
		Method:                authMethod,
		RemoteSessionClientID: client.ClientID,
		OrganizationID:        client.ClientOrganizationID.String,
		JSONWebKeySetID:       client.JsonWebKeySetID.UUID,
		ClientID:              client.ExternalClientID,
		ClientSecret:          clientSecret,
		AssertionAudience:     assertionAudience,
		AssertionSigner:       s.assertions,
	}
	headers, err := directIssuerHeaders(postCtx, s.db, s.secrets, client.RemoteSessionIssuerID, client.TunneledMcpServerID)
	switch {
	case orgencryption.IsUnreadable(err):
		return zero, noToken, newTokenRefreshError("the Authorization Server's static headers could not be read; check the issuer's configuration", err, refreshRemedyAdministrator)
	case err != nil:
		return zero, noToken, newTokenRefreshError("Could not load Authorization Server headers.", err, refreshRemedyRetry)
	}
	// Opening secrets and keys can block. A grant past its local lifetime is
	// never presented; once the POST starts, its answer is kept as usual so a
	// rotated refresh token is not lost.
	if !sendBy.IsZero() && !time.Now().Before(sendBy) {
		return zero, noToken, errScheduledGrantIneligible
	}
	tok, err := s.postRefreshGrant(postCtx, client, form, clientAuth, headers)
	if refreshErr, ok := errors.AsType[*TokenRefreshError](err); ok && sendResource && refreshErr.invalidTarget() {
		// RFC 8707 invalid_target rejects this resource; the grant itself may
		// still refresh without it, as the login did.
		s.logger.DebugContext(ctx, "identity provider rejected the RFC 8707 resource parameter on refresh; retrying without it",
			attr.SlogOAuthIssuer(client.IssuerUrl),
			attr.SlogRemoteSessionClientID(sess.RemoteSessionClientID.String()),
			attr.SlogOAuthResource(resource),
			attr.SlogError(err),
		)
		form.Del("resource")
		tok, err = s.postRefreshGrant(postCtx, client, form, clientAuth, headers)
	}
	if err != nil {
		return zero, noToken, err
	}

	// An echoed or omitted refresh token keeps its stored copies: sealing it
	// again would read as a rotation to anything comparing the columns.
	refreshRotated := tok.RefreshToken != "" && tok.RefreshToken != refreshToken

	// No reported expiry ⇒ NULL (no known expiry), matching the code
	// exchange. Never fabricate a deadline the upstream did not assert.
	now := time.Now()
	accessExpires := tok.AccessExpiresAt(now)
	refreshTimeout, refreshTimeoutReported := tok.RefreshTokenTimeoutSeconds()
	refreshExpires := conv.PtrToPGTimestamptz(expirationDeadline(now, refreshTimeout, refreshTimeoutReported))

	// Keep the grant's known deadline unless this response reports a usable lifetime.
	authorizationExpires := sess.AuthorizationExpiresAt
	if lifetime, reported := tok.AuthorizationLifetimeSeconds(); reported {
		authorizationExpires = conv.PtrToPGTimestamptz(expirationDeadline(now, lifetime, true))
	}
	scopes := tok.scopesForIssuer(client.IssuerUrl)
	if !tok.ScopeReported() {
		// RFC 6749 §6: an omitted scope means the refreshed token retains the
		// original grant's scope.
		scopes = sess.Scopes
	}

	// CAS on the updated_at read before the POST: overwriting a row someone
	// else rotated would persist a refresh token the provider has already
	// consumed. A revocation mid-POST drops the row out of scope too.
	updated, err := s.storeRefreshedSession(ctx, sess, remotesessions_repo.UpdateRefreshedRemoteSessionIfUnchangedParams{
		SubjectUrn:             sess.SubjectUrn,
		RemoteSessionClientID:  sess.RemoteSessionClientID,
		AccessExpiresAt:        conv.PtrToPGTimestamptz(accessExpires),
		AuthorizationExpiresAt: authorizationExpires,
		RefreshExpiresAt:       refreshExpires,
		RefreshTokenRotated:    refreshRotated,
		Scopes:                 scopes,
		BackfillResource:       conv.ToPGTextEmpty(resource), // the query's COALESCE/NULLIF keeps a stored binding and rejects an empty stamp
		ExpectedUpdatedAt:      sess.UpdatedAt,
	}, upstreamtokens.RemoteSessionTokens{AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken, KeepRefreshToken: !refreshRotated})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return zero, noToken, newTokenRefreshError("the session was rotated by another request or revoked while this refresh was in flight; reload to see its current state", errRefreshNotApplied, refreshRemedyRetry)
		}
		s.logger.ErrorContext(ctx, "provider issued tokens that could not be stored; the connection may need reconnecting",
			attr.SlogRemoteSessionID(sess.ID.String()),
			attr.SlogRemoteSessionClientID(sess.RemoteSessionClientID.String()),
			attr.SlogOAuthIssuer(client.IssuerUrl),
			attr.SlogError(err),
		)
		return zero, noToken, fmt.Errorf("persist refreshed session: %w: %w", errRefreshOutcomeNotStored, err)
	}

	// Whether the provider rotates refresh tokens, and how long it says they
	// live, is what tells an upstream expiry policy apart from an outbound
	// revocation when a later refresh fails with invalid_grant.
	refreshedAttrs := []any{
		attr.SlogRemoteSessionID(sess.ID.String()),
		attr.SlogRemoteSessionClientID(sess.RemoteSessionClientID.String()),
		attr.SlogOAuthIssuer(client.IssuerUrl),
		attr.SlogOAuthRefreshTokenRotated(refreshRotated),
	}
	if refreshTimeoutReported {
		refreshedAttrs = append(refreshedAttrs, attr.SlogOAuthRefreshTokenLifetime(refreshTimeout))
	}
	s.logger.InfoContext(ctx, "upstream outbound session tokens refreshed", refreshedAttrs...)

	return updated, tok, nil
}

// storeRefreshedSession writes a refresh's result in one short transaction:
// the compare-and-swap on everything but the tokens, then the tokens through
// the seam. pgx.ErrNoRows means the compare-and-swap lost; any other error
// from the token write rolls back the whole refresh, so the row never holds
// the new deadlines with the old tokens.
func (s *RefreshService) storeRefreshedSession(ctx context.Context, sess remotesessions_repo.RemoteSession, params remotesessions_repo.UpdateRefreshedRemoteSessionIfUnchangedParams, tokens upstreamtokens.RemoteSessionTokens) (remotesessions_repo.RemoteSession, error) {
	var zero remotesessions_repo.RemoteSession

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return zero, fmt.Errorf("begin refreshed session write: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	updated, err := remotesessions_repo.New(dbtx).UpdateRefreshedRemoteSessionIfUnchanged(ctx, params)
	if err != nil {
		return zero, fmt.Errorf("update refreshed session: %w", err)
	}

	stored, err := s.tokens.SetRemoteSession(ctx, dbtx, updated.ID, updated.OrganizationID, tokens)
	if err != nil {
		return zero, fmt.Errorf("store refreshed tokens of %s: %w", sess.ID, err)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return zero, fmt.Errorf("commit refreshed session write: %w", err)
	}

	return stored, nil
}

// identityRestatementBudget bounds one restatement on a context detached from
// the request: an ID-token verify, a JWT access-token verify, and the write.
const identityRestatementBudget = 2*idTokenVerifyBudget + 5*time.Second

// restateIdentity writes what a refresh said about the grant's owner after the
// tokens are stored, outside the lease. Any rejection, including a different
// subject (§12.2), keeps the identity verified at the exchange.
func (s *RefreshService) restateIdentity(
	ctx context.Context,
	q *remotesessions_repo.Queries,
	client remotesessions_repo.GetRemoteSessionClientWithIssuerByIDRow,
	sess remotesessions_repo.RemoteSession,
	tok tokenResponse,
	previousSubject string,
) remotesessions_repo.RemoteSession {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), identityRestatementBudget)
	defer cancel()

	attrs := []slog.Attr{
		attr.SlogOAuthIssuer(client.IssuerUrl),
		attr.SlogRemoteSessionClientID(sess.RemoteSessionClientID.String()),
		attr.SlogUserSessionIssuerID(sess.UserSessionIssuerID.String()),
	}
	var identity *UpstreamIdentity
	interfaces := map[string]interfaceRecord{}
	var access jwtAccessTokenResult
	directKeys := directKeySetClient{
		db: s.db, secrets: s.secrets, policy: s.policy,
		issuerID: client.RemoteSessionIssuerID,
	}
	idTokenRejected := storedInterfaceRecords(sess.Enrichment)[IdentitySourceIDToken].Status == interfaceStatusRejected
	// A bound issuer's key set is only readable over its tunnel, so without one
	// this token cannot be verified at all. Treated like an issuer that
	// publishes no key set — skipped, not rejected and not fetched over direct
	// egress — so the steps below still run and the stored identity stands.
	idTokenTransport, transportErr := directKeys.transport(s.tunnels, client.TunneledMcpServerID)
	if transportErr != nil {
		logIdentityFailure(ctx, s.logger, "refresh id token not verified; key set transport unavailable", transportErr, attrs...)
	}
	if tok.IDToken != "" && client.JwksUri.Valid && client.JwksUri.String != "" && transportErr == nil {
		verified, err := s.idTokens.Verify(ctx, tok.IDToken, IDTokenExpectation{
			issuer:              client.IssuerUrl,
			clientID:            client.ExternalClientID,
			jwksURI:             client.JwksUri.String,
			issuerID:            client.RemoteSessionIssuerID,
			tunneledMcpServerID: client.TunneledMcpServerID,
			transport:           idTokenTransport,
			signingAlgs:         client.IDTokenSigningAlgValuesSupported,
			nonce:               "",
			subject:             previousSubject,
		})
		switch {
		case errors.Is(err, errIDTokenVerificationDisabled):
			// Silence, not a rejection: the JWT step below may still run.
		case errors.Is(err, jwks.ErrKeyResolverFault):
			// Speakeasy's own fault, not a verdict on the token: nothing is marked rejected.
			s.logger.LogAttrs(ctx, slog.LevelError, "refresh id token not verified; key set lookup failed inside Speakeasy", append([]slog.Attr{attr.SlogError(err)}, attrs...)...)
		case err != nil:
			idTokenRejected = true
			logIdentityFailure(ctx, s.logger, "refresh id token rejected; stored identity kept", err, attrs...)
			noteUnknownSigningKey(ctx, s.issuerMetadata, client, err)
		default:
			// A verified ID token supersedes an exchange-time rejection for this grant.
			if idTokenRejected {
				interfaces[IdentitySourceIDToken] = interfaceRecord{Status: interfaceStatusOK, At: time.Now(), HTTPStatus: 0, Reason: ""}
			}
			idTokenRejected = false
			identity = &verified
		}
	}
	needsIdentity := identity == nil && (!sess.IdentitySource.Valid || slices.Contains(overwritableIdentitySources(IdentitySourceJWTAccessToken), sess.IdentitySource.String))
	needsScope := !tok.ScopeReported()
	if s.enricher != nil && !idTokenRejected && (needsIdentity || needsScope) {
		target := enrichmentTargetFromClient(client, "", s.secrets)
		target.directKeys = directKeys
		target.resource = conv.FromPGTextOrEmpty[string](sess.Resource)
		access = s.enricher.jwtAccessToken(ctx, target, tok.AccessToken)
		s.enricher.rejectJWTForOtherSubject(ctx, target, &access, previousSubject)
		if access.ran {
			interfaces[IdentitySourceJWTAccessToken] = access.interfaceRecord
		}
		if needsIdentity && access.ok() {
			identity = access.identity
		}
	}
	enrichment, err := buildEnrichment(tok, identity, interfaces, access.retained())
	if err != nil {
		logIdentityFailure(ctx, s.logger, "enrichment document dropped; stored document kept", err, attrs...)
	}
	if identity == nil && len(interfaces) == 0 && (enrichment == nil || tokenResponseUnchanged(sess.Enrichment, tok.extras())) {
		return sess
	}

	cols := identity.columns()
	var scopes []string
	if !tok.ScopeReported() && access.ok() && access.scopePresent {
		scopes = access.scopes
	}
	restated, err := q.UpdateRemoteSessionIdentity(ctx, remotesessions_repo.UpdateRemoteSessionIdentityParams{
		Scopes:                scopes,
		OverwritableSources:   overwritableIdentitySources(cols.Source.String),
		ID:                    sess.ID,
		SubjectUrn:            sess.SubjectUrn,
		RemoteSessionClientID: sess.RemoteSessionClientID,
		UpstreamSubject:       cols.Subject,
		UpstreamEmail:         cols.Email,
		UpstreamDisplayName:   cols.DisplayName,
		IdentitySource:        cols.Source,
		Enrichment:            enrichment,
		ExpectedUpdatedAt:     sess.UpdatedAt,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// updated_at moved during verification: a reconnect, a revocation, or
		// another refresh's rotation. No column tells those apart, so a retry
		// could stamp this grant's identity onto a reconnected one; the
		// restatement is best-effort and the stored identity stands.
		return sess
	}
	if err != nil {
		s.logger.LogAttrs(ctx, slog.LevelError, "persist restated outbound session identity", append([]slog.Attr{attr.SlogError(err)}, attrs...)...)
		return sess
	}
	return restated
}

// postRefreshGrant sends one refresh_token grant and decodes the token set
// it returns. An upstream rejection comes back as a *TokenRefreshError.
func (s *RefreshService) postRefreshGrant(
	ctx context.Context,
	client remotesessions_repo.GetRemoteSessionClientWithIssuerByIDRow,
	form url.Values,
	clientAuth TokenEndpointClientAuth,
	headers issuerHeaders,
) (tokenResponse, error) {
	var zero tokenResponse

	req, err := NewTokenEndpointRequest(ctx, client.TokenEndpoint.String, form, clientAuth)
	if err != nil {
		if clientAssertionUnconfigured(err) {
			return zero, newTokenRefreshError("the client's assertion signing key is not configured; check the issuer's configuration", err, refreshRemedyAdministrator)
		}
		return zero, fmt.Errorf("new refresh request: %w", err)
	}

	doer, err := upstreamHTTPDoer(noRedirectClient(s.policy.PooledClient()), s.tunnels, client.TunneledMcpServerID, headers)
	if err != nil {
		return zero, newTokenRefreshError("the tunnel transport for this Authorization Server is unavailable", fmt.Errorf("%w: %w", errRefreshTunnelTransport, err), refreshRemedyRetry)
	}

	resp, err := doer.Do(req)
	if errors.Is(err, tunnelrouting.ErrRouteStoreUnavailable) || errors.Is(err, tunnelrouting.ErrTransportConfiguration) {
		return zero, fmt.Errorf("post refresh: %w", err)
	}
	if err != nil {
		return zero, fmt.Errorf("post refresh: %w: %w", errRefreshUpstreamUnreachable, err)
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	// Read before the body so an unreadable body keeps the tunnel gateway's own error status.
	tunnelError := resp.Header.Get(tunnelrouting.ErrorHeader)
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return zero, fmt.Errorf("read refresh response: %w: %w: %w", errRefreshUpstreamUnreachable, errRefreshUnusableAnswer, tunnelrouting.WithGatewayStatus(err, tunnelError))
	}
	if resp.StatusCode/100 != 2 {
		refreshErr := newTokenRefreshErrorFromHTTP(client.IssuerUrl, resp.StatusCode, resp.Status, body)
		refreshErr.tunnelError = tunnelError
		refreshErr.retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		return zero, refreshErr
	}
	var tok tokenResponse
	if err := json.Unmarshal(body, &tok); err != nil {
		return zero, fmt.Errorf("decode refresh response: %w: %w", errRefreshUnusableAnswer, err)
	}
	tok.raw = body
	if tok.AccessToken == "" {
		if refreshErr, ok := newTokenRefreshErrorFromSuccessBody(client.IssuerUrl, resp.StatusCode, resp.Status, body); ok {
			return zero, refreshErr
		}
		return zero, newTokenRefreshError("the Authorization Server returned no access token", errRefreshUnusableAnswer, refreshRemedyAdministrator)
	}
	return tok, nil
}

// resolvedUpstreamToken carries the same grant snapshot through caller resolution.
type resolvedUpstreamToken = UpstreamToken

// RecordUse records that this token's grant was sent upstream: call it where
// the token is attached to an outbound request, whatever the request's
// outcome, never where it only resolved. Writes are coalesced to one per
// remoteSessionLastUsedCutoff. The write matches only the exact grant the
// token came from while it is inside both of its registration's lifetime
// limits, so a stamp cannot revive an expired or replaced grant. A token with
// no grant row, such as a client's own credential, records nothing.
//
// The stamp never locks the client row. It can wait for the grant row while
// a limit change or the stored-deadlines backfill commits, but for at most
// useStampLockTimeout: past that it gives up, counts the skip and returns
// ErrUseStampSkipped, and the request goes ahead unstamped.
func (t UpstreamToken) RecordUse(ctx context.Context, db UseStampDB) error {
	if t.Token == "" || t.RemoteSessionID == uuid.Nil {
		return nil
	}
	now := time.Now()
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		q := remotesessions_repo.New(tx)
		if _, err := q.SetRemoteSessionLockTimeout(ctx, lockTimeoutSetting(useStampLockTimeout)); err != nil {
			return fmt.Errorf("bound use stamp wait: %w", err)
		}
		if err := q.TouchRemoteSessionLastUsed(ctx, remotesessions_repo.TouchRemoteSessionLastUsedParams{
			ID:                    t.RemoteSessionID,
			RemoteSessionClientID: t.RemoteSessionClientID,
			GrantGeneration:       t.RemoteSessionGrantGeneration,
			NowTs:                 pgtype.Timestamptz{Time: now, Valid: true, InfinityModifier: pgtype.Finite},
			UsedCutoff:            pgtype.Timestamptz{Time: now.Add(-remoteSessionLastUsedCutoff), Valid: true, InfinityModifier: pgtype.Finite},
		}); err != nil {
			return fmt.Errorf("stamp remote session use: %w", err)
		}
		return nil
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.LockNotAvailable {
		useStampSkips().Add(ctx, 1)
		return fmt.Errorf("record remote session use: %w", ErrUseStampSkipped)
	}
	if err != nil {
		return fmt.Errorf("record remote session use: %w", err)
	}
	return nil
}

// UseStampDB starts the transaction a use stamp runs in.
type UseStampDB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// useStampLockTimeout bounds how long a use stamp waits for its grant row.
const useStampLockTimeout = 500 * time.Millisecond

// ErrUseStampSkipped reports that a use stamp gave up waiting for its grant
// row; the use was not recorded.
var ErrUseStampSkipped = errors.New("use stamp skipped: grant row busy")

var useStampSkips = sync.OnceValue(func() metric.Int64Counter {
	const name = "remote_session.use_stamp.skipped"
	options := []metric.Int64CounterOption{
		metric.WithDescription("Use stamps that gave up waiting for a grant row held by deadline maintenance"),
		metric.WithUnit("{stamp}"),
	}
	counter, err := otel.GetMeterProvider().Meter("github.com/speakeasy-api/gram/server/internal/remotesessions").Int64Counter(name, options...)
	if err != nil {
		counter, _ = noop.NewMeterProvider().Meter("").Int64Counter(name, options...)
	}
	return counter
})

// lockTimeoutSetting formats d for lock_timeout, in whole milliseconds and at
// least one: zero would mean no timeout.
func lockTimeoutSetting(d time.Duration) string {
	return strconv.FormatInt(max(d.Milliseconds(), 1), 10) + "ms"
}
