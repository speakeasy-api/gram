package mcp

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/tunnel/wire"
)

type verifyMemberTools struct{ p *proxy.Proxy }

func (verifyMemberTools) Name() string { return "verify-member-tools" }
func (v verifyMemberTools) InterceptToolsCallRequest(ctx context.Context, call *proxy.ToolsCallRequest) error {
	if _, err := v.p.ListSessionTools(ctx, call.UserRequest.UserHTTPRequest); err != nil {
		return fmt.Errorf("verify member tools: %w", err)
	}
	return nil
}

func TestMemberVerificationKeepsReconnectChallenge(t *testing.T) {
	t.Parallel()
	const challenge = `Bearer error="invalid_token"`
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Method") != "tools/list" {
			t.Error("unexpected dispatch")
		}
		w.Header().Set(wire.HeaderTunnelAgentSession, "agent")
		w.Header().Set("WWW-Authenticate", challenge)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(gateway.Close)
	_, base := memberClientFixture(t, gateway.URL)
	build := func(ctx context.Context) (*proxy.Proxy, error) {
		p, err := base(ctx)
		if err != nil {
			return nil, err
		}
		p.Identity.TunneledMCPServerID = "tunnel"
		p.HeaderPolicy = proxy.HeaderPolicyTunneled
		p.AuthorizationOverride = "personal"
		p.ToolsCallRequestInterceptors = []proxy.ToolsCallRequestInterceptor{verifyMemberTools{p}}
		return p, nil
	}
	rt := &memberRoundTripper{memberAttempt: newMemberAttempt(build, true), deadline: time.Now().Add(time.Minute), closeFloor: time.Second}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ping","arguments":{}}}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := rt.RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	status, rejected := rt.rejection()
	require.True(t, rejected, "%v", err)
	require.Equal(t, http.StatusUnauthorized, status)
	require.Equal(t, []string{challenge}, rt.rejectedBy().challenges)
	require.True(t, rt.rejectedBy().authorizationSent)
	failure := memberClientFailure(t.Context(), testenv.NewLogger(t), rt, memberDial{tunneled: true, fix: func() memberFix { return memberFix{url: "https://example.test/connect"} }}, metaMember{slug: "example"}, err)
	require.ErrorContains(t, failure, "https://example.test/connect")
}
