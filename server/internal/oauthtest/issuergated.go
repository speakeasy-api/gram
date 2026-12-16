package oauthtest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	upstreamclientsrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets/clientsecretstest"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	toolsets_repo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// IssuerGatedToolsetOpts configures CreateIssuerGatedToolset.
type IssuerGatedToolsetOpts struct {
	// Slug prefix for the toolset. A UUID suffix is appended automatically.
	Slug string
	// IsPublic makes the canonical server public. Default false (private).
	IsPublic bool
	// UpstreamMetadata is RFC 8414 JSON describing the remote authorization
	// server (e.g. devidptest.Instance.OAuth21Metadata(t)). The helper reads
	// issuer / authorization_endpoint / token_endpoint / registration_endpoint
	// out of this document and DCR-registers a remote_session_client.
	UpstreamMetadata []byte
	// RemoteSessionCallbackBaseURL, when set, registers the static Speakeasy
	// /mcp/remote_login_callback URL. Tests that drive a real upstream
	// authorize flow should set this to the Speakeasy server URL.
	RemoteSessionCallbackBaseURL string
	// AuthnChallengeMode is "chain" or "interactive". Default "interactive".
	AuthnChallengeMode string
}

// IssuerGatedToolsetResult holds the rows created by CreateIssuerGatedToolset.
type IssuerGatedToolsetResult struct {
	Toolset toolsets_repo.Toolset
	// McpSlug is the slug of the platform endpoint that serves the toolset.
	McpSlug             string
	UserSessionIssuer   usersessions_repo.UserSessionIssuer
	RemoteSessionIssuer remotesessions_repo.RemoteSessionIssuer
	RemoteSessionClient remotesessions_repo.RemoteSessionClient
}

// CreateIssuerGatedToolset provisions a user_session_issuer + one
// remote_session_issuer + one DCR-registered remote_session_client wired to
// the provided upstream AS metadata, then creates a toolset bound to the
// user_session_issuer, and places the client explicitly on that hosted server.
// Used by integration tests that exercise the
// /mcp/{slug}/connect + /mcp/remote_login_callback handlers against a live
// dev-idp instance.
func CreateIssuerGatedToolset(
	t *testing.T,
	ctx context.Context,
	conn *pgxpool.Pool,
	enc *encryption.Client,
	authCtx *contextvalues.AuthContext,
	opts IssuerGatedToolsetOpts,
) IssuerGatedToolsetResult {
	t.Helper()

	require.NotNil(t, opts.UpstreamMetadata, "UpstreamMetadata is required")

	var meta struct {
		Issuer                string `json:"issuer"`
		AuthorizationEndpoint string `json:"authorization_endpoint"`
		TokenEndpoint         string `json:"token_endpoint"`
		RegistrationEndpoint  string `json:"registration_endpoint"`
		JwksURI               string `json:"jwks_uri"`
	}
	require.NoError(t, json.Unmarshal(opts.UpstreamMetadata, &meta))
	require.NotEmpty(t, meta.RegistrationEndpoint, "upstream must support DCR for issuer-gated tests")

	suffix := uuid.New().String()[:8]
	if opts.Slug == "" {
		opts.Slug = "issuer-gated"
	}
	slug := opts.Slug + "-" + suffix
	mode := opts.AuthnChallengeMode
	if mode == "" {
		mode = "interactive"
	}

	usersRepo := usersessions_repo.New(conn)
	remoteRepo := remotesessions_repo.New(conn)

	usi, err := usersRepo.CreateUserSessionIssuer(ctx, usersessions_repo.CreateUserSessionIssuerParams{
		ProjectID:          *authCtx.ProjectID,
		OrganizationID:     conv.ToPGText(authCtx.ActiveOrganizationID),
		Slug:               "usi-" + suffix,
		AuthnChallengeMode: mode,
		SessionDuration: pgtype.Interval{
			Microseconds: int64(time.Hour / time.Microsecond),
			Days:         0,
			Months:       0,
			Valid:        true,
		},
	})
	require.NoError(t, err)

	rsi, err := remoteRepo.CreateRemoteSessionIssuer(ctx, remotesessions_repo.CreateRemoteSessionIssuerParams{
		ProjectID:                         uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		Slug:                              "rsi-" + suffix,
		Issuer:                            meta.Issuer,
		AuthorizationEndpoint:             conv.ToPGText(meta.AuthorizationEndpoint),
		TokenEndpoint:                     conv.ToPGText(meta.TokenEndpoint),
		RegistrationEndpoint:              conv.ToPGText(meta.RegistrationEndpoint),
		JwksUri:                           conv.PtrToPGTextEmpty(conv.PtrEmpty(meta.JwksURI)),
		ScopesSupported:                   []string{},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		ResponseTypesSupported:            []string{"code"},
		TokenEndpointAuthMethodsSupported: []string{"client_secret_basic"},
		CodeChallengeMethodsSupported:     []string{"S256"},
		Oidc:                              false,
		Passthrough:                       false,
	})
	require.NoError(t, err)

	redirectURIs := []string{"http://localhost/unused"}
	if opts.RemoteSessionCallbackBaseURL != "" {
		// Speakeasy drives the upstream authorize with the canonical /mcp
		// remote-login callback on every surface, so register exactly that.
		redirectURIs = []string{strings.TrimRight(opts.RemoteSessionCallbackBaseURL, "/") + "/mcp/remote_login_callback"}
	}
	clientID, clientSecret := dcrRegister(t, ctx, meta.RegistrationEndpoint, "test-issuer-gated-"+suffix, redirectURIs)

	rsc, err := remoteRepo.CreateRemoteSessionClientFixture(ctx, remotesessions_repo.CreateRemoteSessionClientFixtureParams{
		ForwardClientName:     false,
		ProjectID:             conv.ToNullUUID(*authCtx.ProjectID),
		OrganizationID:        conv.ToPGTextEmpty(authCtx.ActiveOrganizationID),
		RemoteSessionIssuerID: rsi.ID,
		ClientID:              clientID,
		ClientSecretEncrypted: pgtype.Text{String: "", Valid: false},
		ClientIDIssuedAt:      pgtype.Timestamptz{Time: time.Now(), Valid: true},
		ClientSecretExpiresAt: pgtype.Timestamptz{Valid: false},
	})
	require.NoError(t, err)

	rsc, err = clientsecretstest.New(t, conn, enc).Set(ctx, conn, rsc.ID, clientsecrets.OwnerOf(rsc.OrganizationID, rsc.ProjectID), []byte(clientSecret), rsc.ClientSecretExpiresAt)
	require.NoError(t, err)

	toolset := createHostedToolset(t, ctx, conn, authCtx, hostedToolset{
		name: "Issuer-Gated MCP " + suffix, slug: slug, description: "Test toolset bound to user_session_issuer",
		public: opts.IsPublic, issuerID: uuid.NullUUID{UUID: usi.ID, Valid: true},
	})

	placed, err := upstreamclientsrepo.New(conn).AssociateMCPServerRemoteSessionClient(ctx, upstreamclientsrepo.AssociateMCPServerRemoteSessionClientParams{
		OrganizationID:        authCtx.ActiveOrganizationID,
		ProjectID:             toolset.ProjectID,
		McpServerID:           toolset.ID,
		RemoteSessionClientID: rsc.ID,
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, placed)

	return IssuerGatedToolsetResult{
		Toolset:             toolset,
		McpSlug:             slug,
		UserSessionIssuer:   usi,
		RemoteSessionIssuer: rsi,
		RemoteSessionClient: rsc,
	}
}

// dcrRegister POSTs an RFC 7591 client registration to the given endpoint
// and returns the issued (client_id, client_secret).
func dcrRegister(t *testing.T, ctx context.Context, endpoint, clientName string, redirectURIs []string) (string, string) {
	t.Helper()

	body, err := json.Marshal(map[string]any{
		"client_name":                clientName,
		"redirect_uris":              redirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "client_secret_basic",
	})
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, 2, resp.StatusCode/100, "DCR %s: %s", resp.Status, strings.TrimSpace(string(raw)))

	var out struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	require.NoError(t, json.Unmarshal(raw, &out))
	require.NotEmpty(t, out.ClientID)
	require.NotEmpty(t, out.ClientSecret)
	return out.ClientID, out.ClientSecret
}
