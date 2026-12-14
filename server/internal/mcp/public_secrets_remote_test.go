package mcp_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
)

// remoteHeader is one header a test stores on a remote MCP server.
type remoteHeader struct {
	name        string
	value       string
	fromRequest string
	secret      bool
}

// storeRemoteHeader stores the header as the management API does: a secret
// value is encrypted.
func storeRemoteHeader(t *testing.T, ctx context.Context, ti *testInstance, projectID, remoteID uuid.UUID, header remoteHeader) {
	t.Helper()
	_, err := remotemcp.NewHeaders(ti.logger, ti.conn, ti.enc).CreateServerHeader(ctx, remotemcprepo.CreateServerHeaderParams{
		RemoteMcpServerID:      remoteID,
		ProjectID:              projectID,
		Name:                   header.name,
		Description:            conv.PtrToPGText(nil),
		IsRequired:             false,
		IsSecret:               header.secret,
		Value:                  conv.PtrToPGTextEmpty(&header.value),
		ValueFromRequestHeader: conv.PtrToPGTextEmpty(&header.fromRequest),
	})
	require.NoError(t, err)
}

// publicRemoteFixture is a public server over a remote MCP server, with no
// sign-in, so a caller without a Speakeasy credential reaches it anonymously.
type publicRemoteFixture struct {
	upstream *headerRecordingUpstream
	slug     string
	orgID    string
}

func setupPublicRemoteFixture(t *testing.T, ctx context.Context, ti *testInstance, headers ...remoteHeader) *publicRemoteFixture {
	t.Helper()
	authCtx := requireProjectAuthContext(t, ctx)
	upstream := newHeaderRecordingUpstream(t, "X-Api-Key", "Authorization")
	slug := "public-remote-" + uuid.NewString()[:8]
	_, remote := createRemoteMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, upstream.server.URL, slug, "public", uuid.Nil)
	for _, header := range headers {
		storeRemoteHeader(t, ctx, ti, *authCtx.ProjectID, remote.ID, header)
	}
	return &publicRemoteFixture{upstream: upstream, slug: slug, orgID: authCtx.ActiveOrganizationID}
}

// callAnonymously sends initialize with no Speakeasy credential.
func (f *publicRemoteFixture) callAnonymously(t *testing.T, ti *testInstance, headers map[string]string) (int, string) {
	t.Helper()
	resp := servePublicViaMCPErrHandle(t, ti, f.slug, makeInitializeBody(), headers)
	return resp.Code, resp.Body.String()
}

var storedAPIKey = remoteHeader{name: "X-Api-Key", value: "stored-remote-key", fromRequest: "", secret: true}

// An organization with no recorded choice blocks anonymous use of a public
// remote server's stored credential: the request is refused before it
// reaches the upstream. Allowing it in the organization lets the same request
// through with the stored value.
func TestPublicSecrets_RemoteAnonymousCallRefusedUntilAllowed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupPublicRemoteFixture(t, ctx, ti, storedAPIKey)

	code, body := fx.callAnonymously(t, ti, nil)
	require.Contains(t, body, "blocks anonymous use", "status=%d", code)
	require.NotContains(t, body, "X-Api-Key", "an anonymous refusal must not name the headers")
	require.NotContains(t, body, storedAPIKey.value)
	names, _ := fx.upstream.requests()
	require.Empty(t, names, "a refused request must not reach the upstream")

	setPublicSecretsBlocked(t, ctx, ti, fx.orgID, false)
	code, body = fx.callAnonymously(t, ti, nil)
	require.Equal(t, http.StatusOK, code, "body=%s", body)
	_, markers := fx.upstream.requests()
	require.NotEmpty(t, markers)
	require.Equal(t, storedAPIKey.value, markers[len(markers)-1]["X-Api-Key"])
}

// A caller of the server's organization keeps using the stored credential.
func TestPublicSecrets_RemoteOrganizationCallerUnaffected(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupPublicRemoteFixture(t, ctx, ti, storedAPIKey)

	w, err := servePublicHTTP(t, ctx, ti, fx.slug, makeInitializeBody(), "", nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
	_, markers := fx.upstream.requests()
	require.NotEmpty(t, markers)
	require.Equal(t, storedAPIKey.value, markers[0]["X-Api-Key"])
}

// Only a header that sends a credential the organization stored counts: a
// secret, or a fixed Authorization. A plain header, and a header whose value
// the caller supplies, do not.
func TestPublicSecrets_RemoteOnlyStoredCredentialsCount(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	cases := []struct {
		name    string
		header  remoteHeader
		refused bool
	}{
		{name: "secret header", header: storedAPIKey, refused: true},
		{name: "fixed authorization", header: remoteHeader{name: "authorization", value: "Bearer stored-token", fromRequest: "", secret: false}, refused: true},
		{name: "plain header", header: remoteHeader{name: "X-Region", value: "eu", fromRequest: "", secret: false}, refused: false},
		{name: "caller's own value", header: remoteHeader{name: "X-Api-Key", value: "", fromRequest: "X-Caller-Key", secret: true}, refused: false},
	}
	for _, tc := range cases {
		fx := setupPublicRemoteFixture(t, ctx, ti, tc.header)
		code, body := fx.callAnonymously(t, ti, map[string]string{"X-Caller-Key": "caller-key"})
		names, _ := fx.upstream.requests()
		if tc.refused {
			require.Contains(t, body, "blocks anonymous use", "%s: status=%d", tc.name, code)
			require.Empty(t, names, "%s: a refused request must not reach the upstream", tc.name)
			continue
		}
		require.Equal(t, http.StatusOK, code, "%s: body=%s", tc.name, body)
		require.NotEmpty(t, names, tc.name)
	}
}

// A gateway without sign-in serves anonymous callers its public members. A
// remote member that sends a stored credential is refused for them, and its
// upstream never sees the tool call.
func TestPublicSecrets_GatewayRemoteMemberRefusedForAnonymousCaller(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	authCtx := requireProjectAuthContext(t, ctx)
	projectID := *authCtx.ProjectID

	metaSlug := "meta-secrets-" + uuid.NewString()[:8]
	meta := createMetaMcpEndpoint(t, ctx, ti.conn, projectID, authCtx.ActiveOrganizationID, metaSlug, uuid.Nil)
	upstream := newRecordingUpstream(t, "ping")
	memberID := seedMetaMemberWithUpstream(t, ctx, ti.conn, projectID, meta.ID, "Member", "member", 0, upstream.url)
	member, err := mcpserversrepo.New(ti.conn).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: memberID, ProjectID: projectID})
	require.NoError(t, err)
	storeRemoteHeader(t, ctx, ti, projectID, member.RemoteMcpServerID.UUID, storedAPIKey)

	rpc := executeMetaTool(t, ti, metaSlug, "", "member--ping")
	text, isError := metaToolResultText(t, rpc)
	require.True(t, isError, "an anonymous call must not use the member's stored credential: %s", text)
	require.Contains(t, text, "blocks anonymous use")
	require.NotContains(t, text, "X-Api-Key", "an anonymous refusal must not name the headers")
	require.Zero(t, upstream.toolCalls(), "the member's upstream must not see the call")

	setPublicSecretsBlocked(t, ctx, ti, authCtx.ActiveOrganizationID, false)
	rpc = executeMetaTool(t, ti, metaSlug, "", "member--ping")
	text, isError = metaToolResultText(t, rpc)
	require.False(t, isError, "an allowing organization serves the member: %s", text)
	require.Equal(t, 1, upstream.toolCalls())
}
