package remotesessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/speakeasy-api/gram/server/internal/dns"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/require"
)

type federatedHTTPDoerFunc func(*http.Request) (*http.Response, error)

func (f federatedHTTPDoerFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

func federatedPublicPolicy(t *testing.T) *guardian.Policy {
	t.Helper()
	return guardian.NewDefaultPolicy(testenv.NewTracerProvider(t), guardian.WithResolver(dns.NewMockResolver(dns.MockResolverConfig{
		LookupIPFunc: func(context.Context, string, string) ([]net.IP, error) { return []net.IP{net.ParseIP("1.2.3.4")}, nil },
	})))
}

// withStoredFederatedMetadata stores doc on the issuer row the way discovery
// does: the wire document, without absent members.
func withStoredFederatedMetadata(t *testing.T, issuer repo.RemoteSessionIssuer, doc wellknown.IssuerDocument, edit func(map[string]json.RawMessage)) repo.RemoteSessionIssuer {
	t.Helper()
	encoded, err := json.Marshal(doc)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(encoded, &fields))
	for name, value := range fields {
		if string(value) == "null" {
			delete(fields, name)
		}
	}
	if edit != nil {
		edit(fields)
	}
	issuer.Metadata, err = json.Marshal(fields)
	require.NoError(t, err)
	return issuer
}

func TestFederatedEndpointHostPolicy(t *testing.T) {
	t.Parallel()
	p := federatedFixture(t)
	policy := federatedPublicPolicy(t)
	require.NoError(t, validateFederatedMetadataHosts(t.Context(), policy, withStoredFederatedMetadata(t, p.issuer, p.metadata, nil)))
	for _, name := range []string{"issuer", "authorization", "token", "jwks"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := federatedFixture(t)
			issuer, doc := p.issuer, p.metadata
			switch name {
			case "issuer":
				issuer.Issuer = "https://10.0.0.1"
				doc.Issuer = issuer.Issuer
				doc.AuthorizationEndpoint = "https://10.0.0.1/authorize"
				doc.TokenEndpoint = "https://10.0.0.1/token"
				doc.JwksURI = "https://10.0.0.1/jwks"
			case "authorization":
				doc.AuthorizationEndpoint = "https://127.0.0.1/authorize"
			case "token":
				doc.TokenEndpoint = "https://169.254.169.254/token"
			case "jwks":
				doc.JwksURI = "https://[::1]/keys"
			}
			require.Error(t, validateFederatedMetadataHosts(t.Context(), policy, withStoredFederatedMetadata(t, issuer, doc, nil)))
		})
	}
	p.issuer.TunneledMcpServerID = uuid.NullUUID{UUID: uuid.New(), Valid: true}
	p.metadata.TokenEndpoint = "https://10.0.0.1/token"
	p.metadata.JwksURI = "https://10.0.0.1/keys"
	require.NoError(t, validateFederatedMetadataHosts(t.Context(), policy, withStoredFederatedMetadata(t, p.issuer, p.metadata, nil)), "a tunnel binding permits private server-side endpoints")
	p.metadata.AuthorizationEndpoint = "https://10.0.0.1/authorize"
	require.Error(t, validateFederatedMetadataHosts(t.Context(), policy, withStoredFederatedMetadata(t, p.issuer, p.metadata, nil)), "browser redirect does not use tunnel")
}

func TestFederatedStoredMetadataScopePresence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, scopes string
		enabled      bool
	}{
		{"omitted", "", true},
		{"empty", `[]`, false},
		{"excluded", `["openid","email"]`, false},
		{"advertised", `["openid","email","offline_access"]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := federatedFixture(t)
			issuer := withStoredFederatedMetadata(t, p.issuer, p.metadata, func(fields map[string]json.RawMessage) {
				delete(fields, "scopes_supported")
				if tc.scopes != "" {
					fields["scopes_supported"] = json.RawMessage(tc.scopes)
				}
			})
			doc, err := federatedStoredMetadata(issuer)
			require.NoError(t, err)
			p.metadata = doc
			policy, err := p.OfflinePolicy()
			require.NoError(t, err)
			require.Equal(t, tc.enabled, policy.Enabled)
		})
	}
}

// A legacy stored document may hold an explicit null where federated sign-in
// gives an omitted member a meaning, such as the client allowlist fallback
// for offline access. Federated sign-in refuses it until a refresh replaces it.
func TestFederatedStoredMetadataRejectsNullMembers(t *testing.T) {
	t.Parallel()
	for _, name := range federatedArrayMembers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := federatedFixture(t)
			issuer := withStoredFederatedMetadata(t, p.issuer, p.metadata, func(fields map[string]json.RawMessage) {
				fields[name] = json.RawMessage(`null`)
			})
			_, err := federatedStoredMetadata(issuer)
			require.ErrorContains(t, err, name+" is null")
		})
	}
}

func TestFederatedHostLookupClassification(t *testing.T) {
	t.Parallel()
	require.True(t, hostLookupUnavailable(fmt.Errorf("lookup: %w", &net.DNSError{Err: "timeout", Name: "idp.example.test", IsTimeout: true})))
	require.True(t, hostLookupUnavailable(fmt.Errorf("lookup: %w", &net.DNSError{Err: "server misbehaving", Name: "idp.example.test", IsTemporary: true})))
	require.True(t, hostLookupUnavailable(context.DeadlineExceeded))
	require.False(t, hostLookupUnavailable(&net.DNSError{Err: "no such host", Name: "idp.example.test", IsNotFound: true}))
	require.False(t, hostLookupUnavailable(errors.New("address is in a blocked range")))
}

// Sign-in reads only the stored document. Federated sign-in needs OpenID
// Connect ID tokens, so a stored document without them is refused, as is a row
// whose metadata was never discovered.
func TestFederatedStoredMetadataRequirements(t *testing.T) {
	t.Parallel()
	p := federatedFixture(t)
	doc, err := federatedStoredMetadata(withStoredFederatedMetadata(t, p.issuer, p.metadata, nil))
	require.NoError(t, err)
	require.Equal(t, p.metadata.TokenEndpoint, doc.TokenEndpoint)

	_, err = federatedStoredMetadata(p.issuer)
	require.ErrorContains(t, err, "no usable stored metadata")

	for name, edit := range map[string]func(map[string]json.RawMessage){
		"another issuer": func(f map[string]json.RawMessage) { f["issuer"] = json.RawMessage(`"https://idp.example.test/other"`) },
		"no jwks_uri":    func(f map[string]json.RawMessage) { delete(f, "jwks_uri") },
		"not OpenID":     func(f map[string]json.RawMessage) { delete(f, "id_token_signing_alg_values_supported") },
		"unknown algorithm": func(f map[string]json.RawMessage) {
			f["id_token_signing_alg_values_supported"] = json.RawMessage(`["none"]`)
		},
		"no S256": func(f map[string]json.RawMessage) {
			f["code_challenge_methods_supported"] = json.RawMessage(`["plain"]`)
		},
		"no code flow":  func(f map[string]json.RawMessage) { f["response_types_supported"] = json.RawMessage(`["token"]`) },
		"http jwks_uri": func(f map[string]json.RawMessage) { f["jwks_uri"] = json.RawMessage(`"http://idp.example.test/jwks"`) },
	} {
		_, err := federatedStoredMetadata(withStoredFederatedMetadata(t, p.issuer, p.metadata, edit))
		require.Error(t, err, name)
	}
}

func TestFederatedIssuerVersion(t *testing.T) {
	t.Parallel()
	p := federatedFixture(t)
	original := federatedIssuerVersion(p.issuer)
	changed := p.issuer
	changed.Jwks = []byte(`{"keys":[]}`)
	changed.UpdatedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
	changed.JwksFetchedAt = changed.UpdatedAt
	changed.MetadataFetchedAt = changed.UpdatedAt
	require.Equal(t, original, federatedIssuerVersion(changed), "cache-only changes do not invalidate login challenges")
	changed.AuthorizationResponseIssParameterSupported = pgtype.Bool{Bool: true, Valid: true}
	require.NotEqual(t, original, federatedIssuerVersion(changed))
	next, err := newFederatedProvider(p.organizationID, changed, p.client, p.metadata)
	require.NoError(t, err)
	require.NotEqual(t, p.Fingerprint(), next.Fingerprint())
	for _, change := range []func(){
		func() { changed.OrganizationID = pgtype.Text{String: "another-org", Valid: true} },
		func() { changed.TunneledMcpServerID = uuid.NullUUID{UUID: uuid.New(), Valid: true} },
		func() { changed.IDTokenSigningAlgValuesSupported = []string{"ES256"} },
		func() { changed.ScopeOverride = []string{"different"} },
	} {
		changed = p.issuer
		change()
		require.NotEqual(t, original, federatedIssuerVersion(changed))
	}
}

func TestFederatedAuthorizationReservedParameters(t *testing.T) {
	t.Parallel()
	p := federatedFixture(t)
	p.metadata.AuthorizationEndpoint += "?prompt=consent&scope=offline_access&client_id=attacker&nonce=wrong&code_challenge=wrong&code_challenge_method=plain&response_mode=fragment&response_type=token&request=attacker&request_uri=https%3A%2F%2Fattacker.example.test&approval_prompt=force&include_granted_scopes=true&tenant_hint=allowed"
	u, err := p.BuildAuthorizationURL("https://gram.example.test/callback", "state", "nonce", strings.Repeat("a", 43))
	require.NoError(t, err)
	q := u.Query()
	for _, name := range []string{"prompt", "request", "request_uri", "approval_prompt", "include_granted_scopes"} {
		require.Empty(t, q.Get(name))
	}
	require.Equal(t, "upstream-client", q.Get("client_id"))
	require.Equal(t, "openid email profile", q.Get("scope"))
	require.Equal(t, "nonce", q.Get("nonce"))
	require.Equal(t, "S256", q.Get("code_challenge_method"))
	require.NotEqual(t, "wrong", q.Get("code_challenge"))
	require.Equal(t, "code", q.Get("response_type"))
	require.Equal(t, "query", q.Get("response_mode"))
	require.Equal(t, "allowed", q.Get("tenant_hint"))
}
