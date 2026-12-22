package remotesessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
)

// buildIssuerDraft projects a fetched metadata document into the draft the
// three fetchMetadata handlers return. They differ only in what they authorize
// against, so the projection lives here: the rule about which advertised values
// are safe to carry into a create form should not be able to drift between
// tiers.
func buildIssuerDraft(doc wellknown.IssuerDocument, issuerURL string, warnings []string) *types.RemoteSessionIssuerDraft {
	return &types.RemoteSessionIssuerDraft{
		Issuer:                              conv.Default(doc.Issuer, issuerURL),
		AuthorizationEndpoint:               conv.PtrEmpty(doc.AuthorizationEndpoint),
		TokenEndpoint:                       conv.PtrEmpty(doc.TokenEndpoint),
		RevocationEndpoint:                  conv.PtrEmpty(doc.RevocationEndpoint),
		RegistrationEndpoint:                conv.PtrEmpty(doc.RegistrationEndpoint),
		JwksURI:                             conv.PtrEmpty(doc.JwksURI),
		ServiceDocumentation:                conv.PtrEmpty(doc.ServiceDocumentation),
		OpPolicyURI:                         conv.PtrEmpty(doc.OpPolicyURI),
		OpTosURI:                            conv.PtrEmpty(doc.OpTosURI),
		ScopesSupported:                     doc.ScopesSupported,
		GrantTypesSupported:                 doc.GrantTypesSupported,
		AuthorizationGrantProfilesSupported: orEmptySlice(doc.AuthorizationGrantProfilesSupported),
		ResponseTypesSupported:              doc.ResponseTypesSupported,
		TokenEndpointAuthMethodsSupported:   doc.TokenEndpointAuthMethodsSupported,

		// Copied as-is, nil included, so absent stays distinguishable from
		// advertised-empty for as long as the draft lives. The dashboard's
		// discovery flow still captures omission as an empty array when it
		// submits the create form — discovery ran, so "advertises nothing" is
		// a captured fact — while hand-typed setups omit the field and store
		// NULL ("never captured").
		CodeChallengeMethodsSupported: doc.CodeChallengeMethodsSupported,

		ClientIDMetadataDocumentSupported: doc.ClientIDMetadataDocumentSupported,

		UserinfoEndpoint:                           conv.PtrEmpty(doc.UserinfoEndpoint),
		IntrospectionEndpoint:                      conv.PtrEmpty(doc.IntrospectionEndpoint),
		IntrospectionEndpointAuthMethodsSupported:  doc.IntrospectionEndpointAuthMethodsSupported,
		IDTokenSigningAlgValuesSupported:           doc.IDTokenSigningAlgValuesSupported,
		ClaimsSupported:                            doc.ClaimsSupported,
		BackchannelLogoutSupported:                 doc.BackchannelLogoutSupported,
		AuthorizationResponseIssParameterSupported: doc.AuthorizationResponseIssParameterSupported,

		// Speakeasy behavior flags and operator knobs, not discovered metadata. A
		// draft never proposes them; the operator opts in on the create form.
		Oidc:                       false,
		Passthrough:                false,
		ScopeOverride:              nil,
		ResourceIndicatorSupported: nil,
		DiscoveryWarnings:          warnings,
	}
}

// mapDiscoveryError turns the errors discovery raises into the response a fetch
// or refresh handler returns for them.
//
// A document that was read fine and is merely not one Speakeasy will persist is
// always a 422: nothing about retrying changes the answer, and the upstream is
// the caller's own authorization server.
//
// Whether an unreachable or unparseable upstream is the caller's fault depends
// on which method asked, so callers pass the code. On fetchMetadata the caller
// supplied the URL, and a host that does not resolve is a typo: 400, and
// customer IdP misconfiguration stays out of Speakeasy's error budget. On
// refreshMetadata the caller supplied only an issuer id and Speakeasy chose the URL
// from the stored row, so the same failure means an upstream Speakeasy depends on is
// down or slow. That is a 502 — it is not caller error, and SDK retry policies
// treat 4xx as terminal, which would make a thirty-second outage look permanent.
func mapDiscoveryError(ctx context.Context, logger *slog.Logger, err error, unreachable oops.Code) error {
	msg, _ := discoveryFailureMessage(err)
	_, untrusted := errors.AsType[*wellknown.UntrustedIssuerDocumentError](err)
	_, fetchFailed := errors.AsType[*wellknown.IssuerDiscoveryError](err)
	_, keySetFetchFailed := errors.AsType[*keySetRefreshError](err)
	switch {
	case untrusted:
		return oops.E(oops.CodeInvalid, err, "%s", msg).LogError(ctx, logger)
	case fetchFailed, keySetFetchFailed:
		return oops.E(unreachable, err, "%s", msg).LogError(ctx, logger)
	default:
		// Unreachable today: wellknown.DiscoverIssuerMetadata only ever returns the two
		// types above. An unexpected error is Speakeasy's to explain rather than
		// the caller's to correct.
		return oops.E(oops.CodeUnexpected, err, "%s", msg).LogError(ctx, logger)
	}
}

// discoveryFailureMessage describes a discovery failure in text safe to store
// on the issuer row and show to its operators: it names well-known URLs and
// upstream statuses but never dial errors or the outbound policy's internals.
// transient reports whether the failure says nothing about what the issuer
// serves, so a retry later may succeed.
func discoveryFailureMessage(err error) (msg string, transient bool) {
	if ude, ok := errors.AsType[*wellknown.UntrustedIssuerDocumentError](err); ok {
		return ude.Reason, false
	}
	if de, ok := errors.AsType[*wellknown.IssuerDiscoveryError](err); ok {
		return de.UserMessage(), de.Transient()
	}
	if ke, ok := errors.AsType[*keySetRefreshError](err); ok {
		return fmt.Sprintf("Could not refresh the JWK Set at %s", ke.uri), true
	}
	return "issuer metadata could not be fetched", false
}

// refreshIssuerMetadata re-reads an existing issuer's upstream RFC 8414
// metadata document and projects it into the parameters that persist it.
//
// The signature is deliberately narrow: a stored issuer row and the outbound
// policy in, update parameters and warnings out. It touches no auth context, no
// Goa payload, and no database handle, so all three tier handlers share it
// despite authorizing and loading their rows differently — and so a future
// scheduled refresh can call it straight from a Temporal activity, with the
// workflow owning retry, rate limiting, and fan-out, rather than reimplementing
// discovery or driving the HTTP endpoint from inside the worker.
//
// It performs no database work at all, which is what lets callers run it before
// opening the transaction that writes the result. Discovery is a network round
// trip to a third party under a ten-second budget; running it inside the
// transaction would hold a pooled connection open for the duration.
//
// Only RFC 8414-derived columns are represented in the returned parameters.
// Speakeasy's own behavior and display fields cannot be expressed through them —
// see UpdateRemoteSessionIssuerDiscoveredMetadata, which has no parameter for
// slug, issuer, name, logo, client setup documentation, oidc, or passthrough.
//
// logger receives the discovery probe records, which name only the issuer
// host; it must not already carry the full issuer URL.
func refreshIssuerMetadata(ctx context.Context, logger *slog.Logger, policy *guardian.Policy, resolver *jwks.Resolver, tunnels *tunnelrouting.HTTPClient, issuer repo.RemoteSessionIssuer, headers issuerHeaders) (repo.UpdateRemoteSessionIssuerDiscoveredMetadataParams, []string, error) {
	var zero repo.UpdateRemoteSessionIssuerDiscoveredMetadataParams

	transport, err := issuerTunnelTransport(tunnels, issuer.TunneledMcpServerID)
	if err != nil {
		return zero, nil, fmt.Errorf("discover issuer metadata: %w", wellknown.NewIssuerDiscoveryError(issuer.Issuer, wellknown.MergedIssuerDiscoveryMode, fmt.Errorf("select issuer discovery transport: %w", err)))
	}
	keyTransport := transport
	if transport == nil && len(headers.values) > 0 {
		keyTransport, err = issuerJWKSClient(policy.Client(), headers)
		if err != nil {
			return zero, nil, err
		}
		transport, err = headers.wrap(wellknown.IssuerDiscoveryHTTPClient(policy, wellknown.MergedIssuerDiscoveryMode))
		if err != nil {
			return zero, nil, err
		}
	}
	discovered, err := wellknown.IssuerDiscoverer{
		Caller: issuerRefreshDiscovery,
		Mode:   wellknown.MergedIssuerDiscoveryMode,
		Client: transport,
		Policy: policy,
		Logger: logger,
	}.Discover(ctx, issuer.Issuer)
	if err != nil {
		return zero, nil, fmt.Errorf("discover issuer metadata: %w", err)
	}
	// A partial read is useful for a draft, but cannot replace a complete
	// stored snapshot: omitted members may belong to the unreadable family.
	if discovered.UnreadableErr != nil {
		return zero, nil, discovered.UnreadableErr
	}
	doc := discovered.Document

	if err := vetDiscoveredDocument(doc, issuer.Issuer); err != nil {
		return zero, nil, err
	}
	if len(headers.values) > 0 {
		if problem := issuerHostProblem(issuer.Issuer, discoveredIssuerEndpoints(doc)); problem != "" {
			return zero, nil, &wellknown.UntrustedIssuerDocumentError{Reason: problem}
		}
	}

	// Persist only evidence read during this discovery. Metadata stores the
	// merged document, not the individual candidates or member provenance.
	// Even for the same issuer, filling gaps from it could resurrect a grant,
	// profile, or endpoint the readable primary has now omitted. An unreadable
	// candidate fails the refresh above rather than borrowing old evidence.

	// The key set rides the issuer's binding like the discovery document that
	// advertised it. An issuer inside a customer network publishes its
	// jwks_uri there too, and a direct fetch of it would fail every refresh
	// and stamp a last-error on a provider that is working.
	keySet, err := refreshIssuerKeySet(ctx, resolver, keyTransport, doc.JwksURI, issuer)
	if err != nil {
		return zero, nil, err
	}

	return discoveredMetadataParams(doc, discovered.UnreadableURL, discovered.UnreadableErr, keySet, issuer), discovered.Warnings, nil
}

type refreshedIssuerKeySet struct {
	document  json.RawMessage
	fetchedAt pgtype.Timestamptz
	expiresAt pgtype.Timestamptz
	etag      string
}

func refreshIssuerKeySet(ctx context.Context, resolver *jwks.Resolver, transport httpDoer, jwksURI string, issuer repo.RemoteSessionIssuer) (refreshedIssuerKeySet, error) {
	var zero refreshedIssuerKeySet
	if jwksURI == "" {
		return zero, nil
	}

	source, err := jwks.NewRemoteSource(jwksURI)
	if err != nil {
		return zero, &wellknown.UntrustedIssuerDocumentError{Reason: fmt.Sprintf("metadata document advertises an invalid jwks_uri: %v", err)}
	}
	if transport != nil {
		source = source.WithTransport(transport)
	}

	cache := jwks.CacheState{Document: nil, ETag: "", ExpiresAt: time.Time{}, RefreshedAt: time.Time{}, LastErrorAt: time.Time{}, LastError: "", Revision: ""}
	if issuer.JwksUri.Valid && issuer.JwksUri.String == jwksURI {
		cache.Document = json.RawMessage(issuer.Jwks)
		cache.ETag = conv.FromPGTextOrEmpty[string](issuer.JwksEtag)
		if issuer.JwksFetchedAt.Valid {
			cache.RefreshedAt = issuer.JwksFetchedAt.Time
		}
	}
	// ExpiresAt deliberately remains zero: this is the explicit refresh
	// operation, so it must consult the upstream even when the stored cache is
	// still fresh. A usable stored document and ETag still enable a 304.
	result, err := resolver.Resolve(ctx, source, cache)
	if err != nil {
		if errors.Is(err, jwks.ErrKeySetInvalid) || errors.Is(err, jwks.ErrKeySetTooLarge) || errors.Is(err, jwks.ErrPrivateKeyMaterial) || errors.Is(err, jwks.ErrSymmetricKeyMaterial) {
			return zero, &wellknown.UntrustedIssuerDocumentError{Reason: "jwks_uri did not return a valid public JWK Set"}
		}
		return zero, &keySetRefreshError{uri: jwksURI, cause: err}
	}
	if result.Outcome != jwks.CacheOutcomeRefreshed && result.Outcome != jwks.CacheOutcomeNotModified {
		return zero, fmt.Errorf("explicit JWKS refresh unexpectedly returned %q", result.Outcome)
	}

	now := time.Now()
	return refreshedIssuerKeySet{
		document:  result.Document,
		fetchedAt: pgtype.Timestamptz{Time: now, InfinityModifier: pgtype.Finite, Valid: true},
		expiresAt: pgtype.Timestamptz{Time: now.Add(result.TTL), InfinityModifier: pgtype.Finite, Valid: true},
		etag:      result.ETag,
	}, nil
}

type keySetRefreshError struct {
	uri   string
	cause error
}

func (e *keySetRefreshError) Error() string {
	return fmt.Sprintf("refresh key set at %s: %v", e.uri, e.cause)
}
func (e *keySetRefreshError) Unwrap() error { return e.cause }

// vetDiscoveredDocument is the distrust gate a fetched document must pass
// before it may overwrite an issuer's stored metadata. Speakeasy distrusts the
// whole document rather than salvaging parts of it: a refresh overwrites
// metadata that currently works, so a document that deviates on anything
// load-bearing is more likely to be a captive portal, an error page rendered
// as JSON, or a misconfigured gateway than a genuine change the operator wants
// persisted.
//
// The issuer claim is checked first. The update query cannot write the issuer
// column, so the stored URL is never repointed; what the check prevents is
// adopting some *other* authorization server's endpoints, which would send
// users somewhere else at the next sign-in.
//
// The served issuer must match byte-for-byte, including path and trailing slashes.
// A fallback discovery location is not permission to adopt its origin's issuer.
//
// An issuer advertising neither endpoint is unusable for OAuth. Discovery
// returns such a document as a last resort when no probe candidate yields a
// better one, which on create leaves the operator to fill the endpoints in by
// hand. Persisting it over an issuer that currently has working endpoints
// would break every session it mints.
func vetDiscoveredDocument(doc wellknown.IssuerDocument, issuerURL string) error {
	switch {
	case doc.Issuer == "":
		return &wellknown.UntrustedIssuerDocumentError{
			Reason: fmt.Sprintf("metadata document at %s advertises no issuer", issuerURL),
		}
	case doc.Issuer != issuerURL:
		return &wellknown.UntrustedIssuerDocumentError{
			Reason: fmt.Sprintf("metadata document advertises issuer %q, but this Authorization Server is configured as %q; refusing to adopt another authorization server's metadata", truncateForMessage(doc.Issuer), issuerURL),
		}
	case doc.AuthorizationEndpoint == "":
		return &wellknown.UntrustedIssuerDocumentError{
			Reason: fmt.Sprintf("metadata document at %s advertises no authorization_endpoint", issuerURL),
		}
	case doc.TokenEndpoint == "":
		return &wellknown.UntrustedIssuerDocumentError{
			Reason: fmt.Sprintf("metadata document at %s advertises no token_endpoint", issuerURL),
		}
	default:
		return nil
	}
}

// discoveredMetadataParams maps a vetted document onto the parameters that
// persist it over issuer's row. unreadable is the well-known URL discovery
// could not read this run, or "" when every candidate answered.
func discoveredMetadataParams(doc wellknown.IssuerDocument, unreadable string, unreadableErr *wellknown.IssuerDiscoveryError, keySet refreshedIssuerKeySet, issuer repo.RemoteSessionIssuer) repo.UpdateRemoteSessionIssuerDiscoveredMetadataParams {
	return repo.UpdateRemoteSessionIssuerDiscoveredMetadataParams{
		// An endpoint the issuer has stopped advertising arrives here as an
		// empty string, which the query clears to NULL. Manual endpoint
		// overrides are not preserved: they are rare to nonexistent, and
		// keeping them would make a refresh's result depend on invisible
		// history rather than on what the issuer advertises right now.
		AuthorizationEndpoint: doc.AuthorizationEndpoint,
		TokenEndpoint:         doc.TokenEndpoint,
		// Deliberately absent from vetDiscoveredDocument: an issuer that
		// advertises no revocation endpoint is the common case, not a signal
		// that the document is untrustworthy. It clears to NULL like any other
		// endpoint the issuer has stopped advertising, and revoking a session
		// against such an issuer stays a local soft-delete.
		RevocationEndpoint:                  doc.RevocationEndpoint,
		RegistrationEndpoint:                doc.RegistrationEndpoint,
		JwksUri:                             doc.JwksURI,
		Jwks:                                string(keySet.document),
		JwksFetchedAt:                       keySet.fetchedAt,
		JwksCacheExpiresAt:                  keySet.expiresAt,
		JwksEtag:                            keySet.etag,
		ServiceDocumentation:                doc.ServiceDocumentation,
		OpPolicyUri:                         doc.OpPolicyURI,
		OpTosUri:                            doc.OpTosURI,
		ScopesSupported:                     orEmptySlice(doc.ScopesSupported),
		GrantTypesSupported:                 orEmptySlice(doc.GrantTypesSupported),
		AuthorizationGrantProfilesSupported: orEmptySlice(doc.AuthorizationGrantProfilesSupported),
		ResponseTypesSupported:              orEmptySlice(doc.ResponseTypesSupported),
		TokenEndpointAuthMethodsSupported:   orEmptySlice(doc.TokenEndpointAuthMethodsSupported),

		// orEmptySlice is load-bearing here beyond its NOT NULL siblings: this
		// column is nullable, and a refresh is the capture event, so a document
		// omitting the field must persist the empty array ("captured; the
		// upstream advertises nothing") — never NULL, which would revert the
		// row to "never captured".
		CodeChallengeMethodsSupported: orEmptySlice(doc.CodeChallengeMethodsSupported),

		ClientIDMetadataDocumentSupported: doc.ClientIDMetadataDocumentSupported,

		// Session-enrichment capabilities. A refresh is the capture event for
		// these nullable columns too: an omitted endpoint clears to NULL, an
		// omitted array persists as empty, an omitted flag as false.
		UserinfoEndpoint:                           doc.UserinfoEndpoint,
		IntrospectionEndpoint:                      doc.IntrospectionEndpoint,
		IntrospectionEndpointAuthMethodsSupported:  orEmptySlice(doc.IntrospectionEndpointAuthMethodsSupported),
		IDTokenSigningAlgValuesSupported:           orEmptySlice(doc.IDTokenSigningAlgValuesSupported),
		ClaimsSupported:                            orEmptySlice(doc.ClaimsSupported),
		BackchannelLogoutSupported:                 doc.BackchannelLogoutSupported,
		AuthorizationResponseIssParameterSupported: doc.AuthorizationResponseIssParameterSupported,
		Metadata: string(wellknown.RetainableIssuerDocument(doc.Raw())),

		// Record incomplete discovery without claiming that omitted members
		// were definitively withdrawn by the unreadable candidate.
		MetadataLastError:    wellknown.UnreadableCandidateMessage(unreadable, unreadableErr),
		MetadataLastErrorUrl: unreadable,

		// The identity the update re-asserts, so a concurrent move or issuer
		// rename aborts the write instead of applying it to a row Speakeasy no
		// longer holds the same authorization over.
		ID:             issuer.ID,
		Issuer:         issuer.Issuer,
		ProjectID:      issuer.ProjectID,
		OrganizationID: issuer.OrganizationID,
	}
}

// refreshConflictMessage is what a caller reports when the shared update
// matches no rows: the load succeeded, so the row existed and the caller was
// allowed to write it, and only a concurrent move, rename, or delete explains
// the miss.
const refreshConflictMessage = "the Authorization Server changed while its metadata was being fetched; retry the refresh"

func sameMetadataRefreshSnapshot(a, b repo.RemoteSessionIssuer) bool {
	return sameTimestamp(a.MetadataFetchedAt, b.MetadataFetchedAt) && sameTimestamp(a.UpdatedAt, b.UpdatedAt)
}

// discoveryRetryURL is the well-known URL a transient failure left unread, or "" when the failure is definitive.
func discoveryRetryURL(err error) string {
	if de, ok := errors.AsType[*wellknown.IssuerDiscoveryError](err); ok && de.Transient() {
		return de.WellKnownURL
	}
	if ke, ok := errors.AsType[*keySetRefreshError](err); ok {
		return ke.uri
	}
	return ""
}

// Five seconds gives the single bookkeeping write time to finish after request
// cancellation without letting database contention prolong cleanup indefinitely.
const issuerDiscoveryFailureRecordTimeout = 5 * time.Second

// recordIssuerDiscoveryFailure records the attempt without modifying the last
// successful snapshot. The observed identity and timestamps prevent a failed
// in-flight request from overwriting a newer refresh or a concurrent tier move.
// A superseded failure record is only skipped bookkeeping: unlike a successful
// refresh whose snapshot cannot be saved, it must not hide the discovery error.
func (s *Service) recordIssuerDiscoveryFailure(ctx context.Context, logger *slog.Logger, existing repo.RemoteSessionIssuer, discoveryErr error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), issuerDiscoveryFailureRecordTimeout)
	defer cancel()

	msg, _ := discoveryFailureMessage(discoveryErr)
	rows, err := repo.New(s.db).RecordRemoteSessionIssuerMetadataRefreshFailure(ctx, repo.RecordRemoteSessionIssuerMetadataRefreshFailureParams{
		MetadataLastError:         msg,
		MetadataLastErrorUrl:      discoveryRetryURL(discoveryErr),
		ObservedMetadataFetchedAt: existing.MetadataFetchedAt,
		ObservedUpdatedAt:         existing.UpdatedAt,
		ID:                        existing.ID,
		Issuer:                    existing.Issuer,
		ProjectID:                 existing.ProjectID,
		OrganizationID:            existing.OrganizationID,
	})
	if err != nil {
		logger.ErrorContext(ctx, "record issuer discovery failure", attr.SlogError(err))
	}
	if err == nil && rows == 0 {
		logger.WarnContext(ctx, "issuer discovery failure record skipped after concurrent update")
	}
	return mapDiscoveryError(ctx, logger, discoveryErr, oops.CodeGatewayError)
}
