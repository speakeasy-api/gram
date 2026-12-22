package remotesessions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"

	"github.com/google/uuid"

	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

// maxTokenEndpointResponseBytes bounds a token endpoint response. Token
// responses are a few KiB; 64 KiB matches the other token grants.
const maxTokenEndpointResponseBytes = 64 << 10 // 64 KiB

// ErrTokenEndpointConfiguration marks a client whose stored registration
// cannot authenticate at its issuer's token endpoint.
var ErrTokenEndpointConfiguration = errors.New("remotesessions: token endpoint configuration requires remediation")

// TokenEndpoint is an authorization server's token endpoint bound to one
// registered client, its authentication and its issuer's egress, including a
// tunnel. It formats redacted: it holds the client's credentials.
type TokenEndpoint struct {
	endpoint string
	issuer   string
	issuerID uuid.UUID
	doer     httpDoer
	auth     TokenEndpointClientAuth

	// tunneled marks an endpoint reached through a tunnel, whose dials are to our own gateway.
	tunneled bool
}

// Issuer is the authorization server's issuer identifier.
func (e *TokenEndpoint) Issuer() string { return e.issuer }

// IssuerID is the outbound session issuer row the endpoint belongs to.
func (e *TokenEndpoint) IssuerID() uuid.UUID { return e.issuerID }

// ClientID is the client_id the authorization server knows the client by.
func (e *TokenEndpoint) ClientID() string { return e.auth.ClientID }

// AuthMethod is how the endpoint authenticates the client.
func (e *TokenEndpoint) AuthMethod() TokenEndpointAuthMethod { return e.auth.Method }

func (e *TokenEndpoint) String() string               { return "[token endpoint]" }
func (e *TokenEndpoint) GoString() string             { return e.String() }
func (e *TokenEndpoint) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }
func (e *TokenEndpoint) LogValue() slog.Value         { return slog.StringValue(e.String()) }

// Post sends one grant authenticated as the endpoint's client and returns a
// successful response carrying an access token. Provider rejections, transport
// failures and signing failures are *TokenEndpointError; a client assertion key
// that is missing is ErrTokenEndpointConfiguration; it never retries.
func (e *TokenEndpoint) Post(ctx context.Context, form url.Values) (TokenResponse, error) {
	var none TokenResponse
	req, err := NewTokenEndpointRequest(ctx, e.endpoint, form, e.auth)
	if err != nil {
		if _, ok := errors.AsType[*tokenEndpointSigningError](err); ok {
			// A missing key fails every attempt the same way, so it is the administrator's to repair.
			if errors.Is(err, errClientAssertionKeyUnconfigured) || errors.Is(err, pgx.ErrNoRows) {
				return none, fmt.Errorf("sign client assertion: %w", ErrTokenEndpointConfiguration)
			}
			return none, &TokenEndpointError{StatusCode: 0, Code: "", Description: "", Transport: false, Signing: true, address: guardian.AddressFine, issuer: "", speakeasyFault: false}
		}
		return none, fmt.Errorf("build token request: %w", err)
	}
	req.Header.Set("User-Agent", constants.UserAgent)
	resp, err := e.doer.Do(req)
	if errors.Is(err, tunnelrouting.ErrRouteStoreUnavailable) {
		return none, fmt.Errorf("post token: %w", err)
	}
	if err != nil {
		return none, &TokenEndpointError{StatusCode: 0, Code: "", Description: "", Transport: true, Signing: false, address: guardian.AddressFailureOf(err, e.tunneled), issuer: e.issuer, speakeasyFault: e.tunneled && speakeasyTunnelFault("", err)}
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })
	// Only a tunnel's own gateway sets the error status (it strips any copy from the provider's
	// response), so a direct provider's header is ignored. It is read before the body so a
	// failed read keeps it.
	speakeasyFault := e.tunneled && speakeasyTunnelFault(resp.Header.Get(tunnelrouting.ErrorHeader), nil)
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenEndpointResponseBytes+1))
	if err != nil {
		return none, &TokenEndpointError{StatusCode: resp.StatusCode, Code: "", Description: "", Transport: true, Signing: false, address: guardian.AddressFine, issuer: "", speakeasyFault: speakeasyFault}
	}
	if len(body) > maxTokenEndpointResponseBytes {
		return none, fmt.Errorf("token response exceeds %d bytes", maxTokenEndpointResponseBytes)
	}
	if resp.StatusCode/100 != 2 {
		code, description := "", ""
		if parsed, ok := oautherr.ParseTokenError(body); ok {
			code, description = tokenEndpointErrorCode(parsed.Code), providerErrorDescriptionField(body)
		}
		return none, &TokenEndpointError{StatusCode: resp.StatusCode, Code: code, Description: description, Transport: false, Signing: false, address: guardian.AddressFine, issuer: "", speakeasyFault: speakeasyFault}
	}
	tok, err := DecodeTokenResponse(body)
	if err != nil {
		return none, err
	}
	if tok.AccessToken() == "" {
		if parsed, ok := oautherr.ParseTokenError(body); ok {
			return none, &TokenEndpointError{StatusCode: resp.StatusCode, Code: tokenEndpointErrorCode(parsed.Code), Description: providerErrorDescriptionField(body), Transport: false, Signing: false, address: guardian.AddressFine, issuer: "", speakeasyFault: false}
		}
		return none, errors.New("token response has no access_token")
	}
	return tok, nil
}

// LoadClientTokenEndpoint binds an outbound session client to its issuer's token
// endpoint. A missing client is pgx.ErrNoRows; a registration that cannot
// authenticate is ErrTokenEndpointConfiguration.
func (m *ChallengeManager) LoadClientTokenEndpoint(ctx context.Context, clientID uuid.UUID) (*TokenEndpoint, error) {
	client, err := repo.New(m.db).GetRemoteSessionClientWithIssuerByID(ctx, clientID)
	if err != nil {
		return nil, fmt.Errorf("read client token endpoint: %w", err)
	}
	return m.clientTokenEndpoint(ctx, client)
}

func (m *ChallengeManager) clientTokenEndpoint(ctx context.Context, client repo.GetRemoteSessionClientWithIssuerByIDRow) (*TokenEndpoint, error) {
	return m.BindTokenEndpoint(ctx, TokenEndpointRegistration{
		ClientID:                        client.ClientID,
		OrganizationID:                  client.ClientOrganizationID.String,
		ExternalClientID:                client.ExternalClientID,
		ClientSecret:                    clientsecrets.Stored(client.ClientSecretEncrypted, client.ClientSecretOrgEncrypted),
		TokenEndpointAuthMethod:         client.TokenEndpointAuthMethod.String,
		TokenEndpointAuthAudienceFormat: client.TokenEndpointAuthAudienceFormat.String,
		JSONWebKeySetID:                 client.JsonWebKeySetID,
		IssuerID:                        client.RemoteSessionIssuerID,
		IssuerURL:                       client.IssuerUrl,
		IssuerMetadata:                  client.IssuerMetadata,
		TokenEndpoint:                   client.TokenEndpoint.String,
		TunneledMcpServerID:             client.TunneledMcpServerID,
	})
}

// Only stored issuers reached directly can supply request headers. A draft
// registration and a tunnel both keep their existing transport unchanged.
func directIssuerHeaders(ctx context.Context, db repo.DBTX, secrets *clientsecrets.Secrets, issuerID uuid.UUID, tunnelID uuid.NullUUID) (issuerHeaders, error) {
	if issuerID == uuid.Nil || tunnelID.Valid {
		var none issuerHeaders
		return none, nil
	}
	return loadIssuerHeaders(ctx, db, secrets, issuerID)
}

// BindTokenEndpoint binds a stored registration to its issuer's token endpoint.
// A registration that cannot authenticate, including one whose stored secret
// does not decrypt, is ErrTokenEndpointConfiguration. A secret that cannot be
// opened right now, such as when the organization's key is unavailable, is a
// retryable error, never ErrTokenEndpointConfiguration.
func (m *ChallengeManager) BindTokenEndpoint(ctx context.Context, reg TokenEndpointRegistration) (*TokenEndpoint, error) {
	if reg.TokenEndpoint == "" {
		return nil, ErrTokenEndpointConfiguration
	}

	secret := ""
	if clientsecrets.Has(reg.ClientSecret) && reg.TokenEndpointAuthMethod != string(TokenEndpointAuthMethodPrivateKeyJWT) {
		var err error
		secret, err = m.secrets.Open(ctx, nil, clientsecrets.OwnerOf(conv.ToPGTextEmpty(reg.OrganizationID), uuid.NullUUID{UUID: uuid.Nil, Valid: false}), reg.ClientSecret)
		switch {
		case orgencryption.IsUnreadable(err):
			return nil, ErrTokenEndpointConfiguration
		case err != nil:
			return nil, fmt.Errorf("open client secret: %w", err)
		}
	}

	method, err := ResolveTokenEndpointAuthMethod(reg.TokenEndpointAuthMethod, secret)
	if err != nil || (method == TokenEndpointAuthMethodPrivateKeyJWT && !reg.JSONWebKeySetID.Valid) {
		return nil, ErrTokenEndpointConfiguration
	}

	audience, err := ResolveTokenEndpointAuthAudience(reg.TokenEndpointAuthAudienceFormat, clientAssertionIssuer(reg.IssuerMetadata, reg.IssuerURL), reg.TokenEndpoint)
	if err != nil && method == TokenEndpointAuthMethodPrivateKeyJWT {
		return nil, ErrTokenEndpointConfiguration
	}

	var headers issuerHeaders
	if m.db != nil {
		headers, err = directIssuerHeaders(ctx, m.db, m.secrets, reg.IssuerID, reg.TunneledMcpServerID)
		switch {
		case orgencryption.IsUnreadable(err):
			return nil, ErrTokenEndpointConfiguration
		case err != nil:
			return nil, fmt.Errorf("load token endpoint headers: %w", err)
		}
	}

	doer, err := upstreamHTTPDoer(noRedirectClient(m.policy.PooledClient()), m.tunnels, reg.TunneledMcpServerID, headers)
	if err != nil {
		return nil, ErrTokenEndpointConfiguration
	}

	return &TokenEndpoint{
		endpoint: reg.TokenEndpoint,
		issuer:   reg.IssuerURL,
		issuerID: reg.IssuerID,
		doer:     doer,
		tunneled: reg.TunneledMcpServerID.Valid,
		auth: TokenEndpointClientAuth{
			Method:                method,
			RemoteSessionClientID: reg.ClientID,
			OrganizationID:        reg.OrganizationID,
			JSONWebKeySetID:       reg.JSONWebKeySetID.UUID,
			ClientID:              reg.ExternalClientID,
			ClientSecret:          secret,
			AssertionAudience:     audience,
			AssertionSigner:       m.assertions,
		},
	}, nil
}
