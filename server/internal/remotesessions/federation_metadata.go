package remotesessions

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

// updated_at changes on JWKS cache writes as well as administrator edits. Bind
// the effective configuration instead, excluding only cache state/timestamps.
// Ownership, attachment tier, stored metadata/policies and tunnel are included.
func federatedIssuerVersion(issuer repo.RemoteSessionIssuer) string {
	issuer.Jwks = nil
	issuer.JwksFetchedAt = pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	issuer.JwksCacheExpiresAt = pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	issuer.JwksLastErrorAt = pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	issuer.JwksLastError = pgtype.Text{String: "", Valid: false}
	issuer.JwksEtag = pgtype.Text{String: "", Valid: false}
	issuer.MetadataFetchedAt = pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	issuer.MetadataLastErrorAt = pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	issuer.MetadataLastError = pgtype.Text{String: "", Valid: false}
	issuer.MetadataLastErrorUrl = pgtype.Text{String: "", Valid: false}
	issuer.UpdatedAt = pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	encoded, _ := json.Marshal(federatedIssuerSnapshot(issuer))
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// federatedStoredMetadata reads the merged metadata document discovery stored
// on the issuer row and checks it can serve federated sign-in. Sign-in reads
// only this copy: it never runs discovery or resolves a metadata host.
func federatedStoredMetadata(issuer repo.RemoteSessionIssuer) (wellknown.IssuerDocument, error) {
	doc, err := decodeStoredIssuerDocument(issuer)
	if err != nil {
		return wellknown.IssuerDocument{}, fmt.Errorf("issuer has no usable stored metadata; refresh its metadata: %w", err)
	}
	if err := rejectNullFederatedMembers(issuer.Metadata); err != nil {
		return wellknown.IssuerDocument{}, err
	}
	if err := validateFederatedMetadata(issuer, doc); err != nil {
		return wellknown.IssuerDocument{}, err
	}
	return doc, nil
}

// federatedArrayMembers are the metadata lists federated sign-in reads. The
// stored decoder tolerates a legacy JSON null as an omitted member, but for
// these an omission has a meaning (such as falling back to the client's scope
// allowlist), so a null must not stand in for one.
var federatedArrayMembers = []string{"scopes_supported", "response_types_supported", "token_endpoint_auth_methods_supported", "code_challenge_methods_supported", "id_token_signing_alg_values_supported"}

func rejectNullFederatedMembers(metadata []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(metadata, &members); err != nil {
		return fmt.Errorf("issuer has no usable stored metadata; refresh its metadata: %w", err)
	}
	for _, name := range federatedArrayMembers {
		if raw, ok := members[name]; ok && bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("issuer metadata %s is null; refresh its metadata", name)
		}
	}
	return nil
}

// validateFederatedMetadata checks the capabilities federated sign-in needs
// from an issuer's metadata: OpenID Connect ID tokens signed with an algorithm
// the verifier accepts, an HTTPS JWKS URI, the authorization code flow and S256
// PKCE. The exact issuer match is the shared discovery's issuer check.
func validateFederatedMetadata(issuer repo.RemoteSessionIssuer, doc wellknown.IssuerDocument) error {
	issuerURL, err := url.Parse(issuer.Issuer)
	if err != nil || !wellknown.ValidIssuerDiscoveryURL(issuerURL) || issuerURL.RawQuery != "" || issuerURL.Fragment != "" {
		return errors.New("issuer URL is not a valid identity provider issuer")
	}
	switch {
	case doc.Issuer != issuer.Issuer:
		return errors.New("issuer metadata names a different issuer")
	case doc.AuthorizationEndpoint == "", doc.TokenEndpoint == "":
		return errors.New("issuer metadata advertises no authorization or token endpoint")
	case doc.JwksURI == "":
		return errors.New("issuer metadata advertises no jwks_uri")
	case len(doc.IDTokenSigningAlgValuesSupported) == 0:
		return errors.New("issuer metadata does not advertise OpenID Connect ID token signing algorithms")
	}
	if err := wellknown.ValidateIssuerMetadataEndpoints(doc, issuerURL); err != nil {
		return fmt.Errorf("issuer metadata endpoints are invalid: %w", err)
	}
	for _, endpoint := range []string{doc.AuthorizationEndpoint, doc.TokenEndpoint, doc.JwksURI} {
		u, err := url.Parse(endpoint)
		if err != nil || u.Fragment != "" || u.User != nil {
			return fmt.Errorf("issuer metadata endpoint %q is invalid", endpoint)
		}
	}
	if jwksURL, err := url.Parse(doc.JwksURI); err != nil || jwksURL.Scheme != "https" {
		return errors.New("issuer metadata jwks_uri must use https")
	}
	if doc.ResponseTypesSupported != nil && !slices.Contains(doc.ResponseTypesSupported, "code") {
		return errors.New("issuer metadata does not advertise the code response type")
	}
	if len(doc.CodeChallengeMethodsSupported) > 0 && !slices.Contains(doc.CodeChallengeMethodsSupported, "S256") {
		return errors.New("issuer metadata does not advertise S256 PKCE")
	}
	if _, err := acceptedIDTokenAlgorithms(doc.IDTokenSigningAlgValuesSupported); err != nil {
		return fmt.Errorf("issuer metadata: %w", err)
	}
	return nil
}

// ErrFederatedHostLookupUnavailable marks a host check that could not finish
// because DNS timed out or failed temporarily. It says nothing about whether
// the host is allowed, so callers retry instead of refusing the metadata.
var ErrFederatedHostLookupUnavailable = errors.New("identity provider host lookup is temporarily unavailable")

func hostLookupUnavailable(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	dnsErr, ok := errors.AsType[*net.DNSError](err)
	return ok && (dnsErr.IsTimeout || dnsErr.IsTemporary)
}

// validateFederatedMetadataHosts applies Guardian's host policy to the stored
// metadata's endpoints. It resolves DNS, so it runs when trust is configured
// and when the issuer's metadata is written, never during sign-in. A tunnel
// binding permits private server-side endpoints only: browser redirects never
// traverse that tunnel and remain policy checked.
func validateFederatedMetadataHosts(ctx context.Context, policy *guardian.Policy, issuer repo.RemoteSessionIssuer) error {
	doc, err := federatedStoredMetadata(issuer)
	if err != nil {
		return err
	}
	if policy == nil {
		return errors.New("no outbound host policy to validate identity provider hosts")
	}
	check := func(rawURL string, tunneled bool) error {
		if tunneled {
			return nil
		}
		u, err := url.Parse(rawURL)
		if err != nil {
			return fmt.Errorf("identity provider endpoint %q is invalid", rawURL)
		}
		// The policy's reason stays out of the message: it can name resolved
		// addresses and blocked ranges.
		if err := policy.ValidateHost(ctx, u.Hostname()); err != nil {
			if hostLookupUnavailable(err) {
				return fmt.Errorf("%w: identity provider host %q could not be resolved", ErrFederatedHostLookupUnavailable, u.Hostname())
			}
			return fmt.Errorf("identity provider host %q is not allowed by the outbound network policy", u.Hostname())
		}
		return nil
	}
	if err := check(doc.AuthorizationEndpoint, false); err != nil {
		return err
	}
	for _, endpoint := range []string{issuer.Issuer, doc.TokenEndpoint, doc.JwksURI} {
		if err := check(endpoint, issuer.TunneledMcpServerID.Valid); err != nil {
			return err
		}
	}
	return nil
}
