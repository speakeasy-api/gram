package adminmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

const (
	testHealthServerID = "0b6a8f6e-6f0e-4d57-9d0c-3f1d2c0b9a11"
	testHealthIssuerID = "5d1f1a0e-2c3b-4a59-8e7f-1a2b3c4d5e6f"
	testHealthClientID = "9e8d7c6b-5a49-4382-a1b0-c9d8e7f6a5b4"
	testHealthRemoteID = "3c2b1a09-8f7e-4d6c-b5a4-938271605f4e"
	testHealthOtherID  = "7a6b5c4d-3e2f-4a1b-8c9d-0e1f2a3b4c5d"
)

type recordingServerHealthReader struct {
	*recordingProjectReader
	healthInput *gen.DescribeMcpServerHealthPayload
	health      *gen.AdminMcpServerHealth
	healthErr   error
	callsInput  *gen.GetMcpServerToolCallsPayload
	calls       *gen.AdminMcpServerToolCalls
	callsErr    error
	logger      *slog.Logger
}

func (r *recordingServerHealthReader) Logger() *slog.Logger { return r.logger }

func (r *recordingServerHealthReader) DescribeMcpServerHealth(_ context.Context, input *gen.DescribeMcpServerHealthPayload) (*gen.AdminMcpServerHealth, error) {
	r.healthInput = input
	return r.health, r.healthErr
}

func (r *recordingServerHealthReader) GetMcpServerToolCalls(_ context.Context, input *gen.GetMcpServerToolCallsPayload) (*gen.AdminMcpServerToolCalls, error) {
	r.callsInput = input
	return r.calls, r.callsErr
}

func testServerHealth() *gen.AdminMcpServerHealth {
	return &gen.AdminMcpServerHealth{
		Server:      &gen.AdminMcpServerHealthServer{ID: testHealthServerID, Name: "Example", Source: "remote", Visibility: "public", CreatedAt: "2026-01-01T00:00:00Z"},
		Correlation: &gen.AdminMcpServerHealthCorrelation{URLSlug: new("example"), McpServerID: new(testHealthServerID), ToolsetSlug: new("example-toolset")},
		UserSessionIssuer: &gen.AdminMcpServerHealthUserSessionIssuer{
			ID: testHealthIssuerID, Slug: "example-issuer", AuthnChallengeMode: "interactive",
			SessionDurationHours: 24, SessionInactivityTimeoutSeconds: new(int64(3600)),
			AttachmentScope: "project", ClientIDMetadataAdmissionMode: new("presets"),
			DynamicClientRegistrationAdmissionMode:             "enabled",
			DynamicClientRegistrationAdmissionModeUnrecognized: true,
			UseAuthenticationHost:                              true,
			AuthorizationServerMode:                            "shared",
			IssuerURLPinned:                                    true,
			TrustedRemoteSession:                               &gen.AdminMcpServerHealthTrustedRemoteSession{IssuerID: testHealthRemoteID, ClientID: "trusted-client"},
			OtherServersUsingIssuer:                            []*gen.AdminMcpServerHealthServerRef{{ID: testHealthOtherID, Name: "Other"}},
			CreatedAt:                                          "2026-01-02T00:00:00Z",
			Sessions: &gen.AdminMcpServerHealthUserSessions{
				DistinctSubjectsEver: 12, DistinctSubjectsInWindow: 4, FirstIssuedAt: new("2026-01-03T00:00:00Z"),
				LastIssuedAt: new("2026-09-01T12:30:00.123Z"), Live: 3,
			},
			RemoteSessionClients: []*gen.AdminMcpServerHealthRemoteSessionClient{
				testLimitedHealthClient(testHealthClientID, "dcr"),
				testHealthClient(testHealthOtherID, "cimd"),
			},
		},
		UpstreamAuth: &gen.AdminMcpServerHealthUpstreamAuth{
			Status: "configured", RequiresUpstreamAuth: true,
			AuthClients: []*gen.AdminMcpServerHealthAuthClient{{
				ID: testHealthOtherID, ClientType: "service_account", Source: "backfill", Enabled: true,
				RemoteSessionClientID: new(testHealthClientID), ServerCount: 2, HeaderCount: 1,
			}},
		},
		ResourceScopes: &gen.AdminMcpServerResourceScopes{
			ResourceURL: "https://mcp.example.test/mcp", PinnedScopes: []string{"read"}, AdvertisedScopesKnown: true,
			AdvertisedScopes: []string{"read", "write"}, ChallengeScopes: []string{}, SharedServerCount: 1,
			Clients: []*gen.AdminMcpServerResourceScopeClient{{
				ClientID: testHealthClientID, ScopeSource: "resource_pin", RequestedScopes: []string{"read"},
				UnadvertisedPinnedScopes: []string{}, PinWouldDecide: true,
			}},
		},
	}
}

func testToolCalls() *gen.AdminMcpServerToolCalls {
	return &gen.AdminMcpServerToolCalls{
		Type: "logging:enabled", WindowDays: new(14), Watermark: new("2026-09-28T00:00:00Z"),
		Outcomes:      &gen.AdminMcpServerToolCallOutcomes{Success: 90, Unauthorized: 5, ClientError: 2, ServerError: 1, Blocked: 1, Failed: 1, Unknown: 0},
		BucketSeconds: new(int64(86400)),
		Daily:         []*gen.AdminMcpServerToolCallBucket{{BucketStart: "2026-09-27T00:00:00Z", Total: 10, Failed: 1}},
	}
}

func testHealthClient(id, registration string) *gen.AdminMcpServerHealthRemoteSessionClient {
	return &gen.AdminMcpServerHealthRemoteSessionClient{
		ID: id, Registration: registration, TokenEndpointAuthMethod: new("client_secret_basic"),
		Scope: []string{"openid", "read"}, GrantTypes: []string{"authorization_code", "refresh_token"},
		AttachmentScope: "organization", UpstreamRejectedAt: new("2026-09-20T00:00:00Z"),
		Issuer: &gen.AdminMcpServerHealthRemoteSessionIssuer{
			ID: testHealthRemoteID, Slug: "upstream", Name: new("Upstream"), Issuer: "https://idp.example.test",
			AttachmentScope: "global", Networking: "public", Oidc: true, Pkce: "supported", CimdSupported: true,
			ScopeOverride: []string{"read"}, OmitScopeFallback: new(true), MetadataFetchedAt: new("2026-09-01T00:00:00Z"),
			MetadataLastErrorAt: new("2026-08-01T00:00:00Z"), JwksLastErrorAt: new("2026-08-02T00:00:00Z"),
		},
		Sessions: &gen.AdminMcpServerHealthRemoteSessions{
			LinkedSubjects: 3, Reauthorizations: 2, FirstLinkedAt: new("2026-02-01T00:00:00Z"),
			ValidationStatusCounts: map[string]int64{"valid": 2, "rejected_by_member": 1},
		},
	}
}

func testLimitedHealthClient(id, registration string) *gen.AdminMcpServerHealthRemoteSessionClient {
	client := testHealthClient(id, registration)
	client.SessionInactivityTimeoutSeconds = new(int64(86400))
	client.SessionMaximumDurationSeconds = new(int64(2592000))
	return client
}

func testServerHealthReads() *recordingServerHealthReader {
	projectReads := testProjectReads()
	projectReads.project = &gen.AdminProjectDetail{ID: testProjectID, OrganizationID: "org-a"}
	return &recordingServerHealthReader{recordingProjectReader: projectReads, health: testServerHealth(), calls: testToolCalls()}
}

func callServerHealthTool(t *testing.T, reads OrganizationReader, alter func(*Principal), args string) (string, json.RawMessage, bool) {
	t.Helper()
	principal := staffPrincipal()
	principal.staff = &contextvalues.AdminAuthContext{SessionID: "browser-session", OIDCSubject: "staff-subject", Email: principal.Email}
	if alter != nil {
		alter(&principal)
	}
	handler := NewRuntime(&testAuthenticator{principal: principal}, "", reads).Handler()
	request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"describe_mcp_server_health","arguments":`+args+`}}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Authorization", "Bearer test-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code)
	var message struct {
		Result struct {
			StructuredContent json.RawMessage `json:"structuredContent"`
			IsError           bool            `json:"isError"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &message))
	return response.Body.String(), message.Result.StructuredContent, message.Result.IsError
}

func healthArgs(window string) string {
	args := `{"organization_id":"org-a","project_id":"` + testProjectID + `","mcp_server_id":"` + testHealthServerID + `"`
	if window != "" {
		args += `,"window_days":` + window
	}
	return args + `}`
}

func TestDescribeMCPServerHealthExactTargetAndProjection(t *testing.T) {
	t.Parallel()
	reads := testServerHealthReads()
	body, data, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
	require.False(t, isError, body)
	require.Equal(t, &gen.GetProjectPayload{IDOrSlug: testProjectID, OrganizationIDOrSlug: new("org-a")}, reads.getInput)
	require.Equal(t, &gen.DescribeMcpServerHealthPayload{OrganizationID: "org-a", ProjectID: testProjectID, McpServerID: testHealthServerID, WindowDays: 14}, reads.healthInput)
	require.Equal(t, &gen.GetMcpServerToolCallsPayload{OrganizationID: "org-a", ProjectID: testProjectID, McpServerID: testHealthServerID, WindowDays: 14}, reads.callsInput)

	var output MCPServerHealth
	require.NoError(t, json.Unmarshal(data, &output))
	require.Equal(t, "org-a", output.OrganizationID)
	require.Equal(t, testProjectID, output.ProjectID)
	require.Equal(t, MCPServerHealthServer{ID: testHealthServerID, Name: "Example", Source: "remote", Visibility: "public", CreatedAt: "2026-01-01T00:00:00Z"}, output.Server)
	require.Equal(t, "example", *output.Correlation.URLSlug)
	require.Nil(t, output.LegacyAuth)
	require.NotNil(t, output.UserSessionIssuer)
	require.Equal(t, "shared", output.UserSessionIssuer.AuthorizationServerMode)
	require.Equal(t, "enabled", output.UserSessionIssuer.DynamicClientRegistrationAdmissionMode)
	require.True(t, output.UserSessionIssuer.DynamicClientRegistrationAdmissionModeUnrecognized)
	require.True(t, output.UserSessionIssuer.IssuerURLPinned)
	require.Len(t, output.UserSessionIssuer.RemoteSessionClients, 2)
	require.False(t, output.UserSessionIssuer.RemoteSessionClientsTruncated)
	require.Equal(t, MCPServerHealthRemoteClientTotals{
		Clients: 2, UpstreamRejected: 2, ValidationStatusCounts: MCPServerHealthValidationCounts{Valid: 4, RejectedByMember: 2},
	}, output.UserSessionIssuer.RemoteSessionClientTotals)
	require.Equal(t, 1, output.UserSessionIssuer.OtherServersUsingIssuerCount)
	require.False(t, output.UserSessionIssuer.OtherServersUsingIssuerTruncated)
	require.Equal(t, int64(24), output.UserSessionIssuer.SessionDurationHours)
	require.Equal(t, new(int64(3600)), output.UserSessionIssuer.SessionInactivityTimeoutSeconds)
	// Equal clients fall back to ID order.
	client := output.UserSessionIssuer.RemoteSessionClients[1]
	require.Equal(t, testHealthClientID, client.ID)
	require.Equal(t, new(int64(86400)), client.SessionInactivityTimeoutSeconds)
	require.Equal(t, new(int64(2592000)), client.SessionMaximumDurationSeconds)
	unlimited := output.UserSessionIssuer.RemoteSessionClients[0]
	require.Equal(t, testHealthOtherID, unlimited.ID)
	require.Nil(t, unlimited.SessionInactivityTimeoutSeconds)
	require.Nil(t, unlimited.SessionMaximumDurationSeconds)
	require.NotContains(t, string(data), `"session_maximum_duration_seconds":null`, "an unset limit is omitted")
	require.Equal(t, MCPServerHealthValidationCounts{Valid: 2, RejectedByMember: 1}, client.Sessions.ValidationStatusCounts)
	require.Equal(t, "https://idp.example.test", client.Issuer.Issuer)
	require.Equal(t, "2026-08-01T00:00:00Z", *client.Issuer.MetadataLastErrorAt)
	require.Equal(t, MCPServerHealthOutcomes{Success: 90, Unauthorized: 5, ClientError: 2, ServerError: 1, Blocked: 1, Failed: 1}, *output.ToolCalls.Outcomes)
	require.Equal(t, &MCPServerHealthResourceScopes{
		ResourceURL: "https://mcp.example.test/mcp", PinnedScopes: []string{"read"}, AdvertisedScopesKnown: true,
		AdvertisedScopes: []string{"read", "write"}, ChallengeScopes: []string{}, SharedServerCount: 1,
		Clients: []MCPServerHealthResourceScopeClient{{
			ClientID: testHealthClientID, ScopeSource: "resource_pin", RequestedScopes: []string{"read"},
			UnadvertisedPinnedScopes: []string{}, PinWouldDecide: true,
		}},
		ClientCount: 1,
	}, output.ResourceScopes)
	require.NotNil(t, output.UpstreamAuth)
	require.Equal(t, MCPServerHealthUpstream{Status: "configured", RequiresUpstreamAuth: true, AuthClients: []MCPServerHealthAuthClient{{
		ID: testHealthOtherID, ClientType: "service_account", Source: "backfill", Enabled: true,
		RemoteSessionClientID: new(testHealthClientID), ServerCount: 2, HeaderCount: 1,
	}}, AuthClientCount: 1}, *output.UpstreamAuth)

	// The daily series and bucket width are service-only.
	require.NotContains(t, string(data), "daily")
	require.NotContains(t, string(data), "bucket")
}

func TestDescribeMCPServerHealthWindowDays(t *testing.T) {
	t.Parallel()
	reads := testServerHealthReads()
	reads.calls.WindowDays = new(90)
	body, _, isError := callServerHealthTool(t, reads, nil, healthArgs("90"))
	require.False(t, isError, body)
	require.Equal(t, 90, reads.healthInput.WindowDays)
	require.Equal(t, 90, reads.callsInput.WindowDays)

	for _, window := range []string{"7", "-14", "31"} {
		reads := testServerHealthReads()
		body, _, isError := callServerHealthTool(t, reads, nil, healthArgs(window))
		require.True(t, isError, window)
		require.Contains(t, body, "window_days must be 14, 30 or 90")
		require.Nil(t, reads.healthInput)
	}

	// A service window that disagrees with the request is rejected.
	reads = testServerHealthReads()
	body, _, isError = callServerHealthTool(t, reads, nil, healthArgs("30"))
	require.True(t, isError)
	require.Contains(t, body, errServerHealthUnavailable.Error())
}

func TestDescribeMCPServerHealthLegacyAndLoggingDisabled(t *testing.T) {
	t.Parallel()
	reads := testServerHealthReads()
	reads.health.UserSessionIssuer = nil
	reads.health.LegacyAuth = new("external_oauth")
	reads.calls = &gen.AdminMcpServerToolCalls{Type: "logging:disabled"}
	body, data, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
	require.False(t, isError, body)
	var output MCPServerHealth
	require.NoError(t, json.Unmarshal(data, &output))
	require.Equal(t, "external_oauth", *output.LegacyAuth)
	require.Nil(t, output.UserSessionIssuer)
	require.Equal(t, MCPServerHealthToolCalls{Type: "logging:disabled"}, output.ToolCalls)
}

func TestDescribeMCPServerHealthWithoutURLSlug(t *testing.T) {
	t.Parallel()
	reads := testServerHealthReads()
	reads.health.Correlation.URLSlug = nil
	body, data, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
	require.False(t, isError, body)
	var output MCPServerHealth
	require.NoError(t, json.Unmarshal(data, &output))
	require.Nil(t, output.Correlation.URLSlug)
	require.NotContains(t, string(data), "url_slug")
}

func TestDescribeMCPServerHealthToolsetOnlyCorrelation(t *testing.T) {
	t.Parallel()
	reads := testServerHealthReads()
	reads.health.Server.Source = "toolset_only"
	reads.health.Correlation.McpServerID = nil
	reads.health.ResourceScopes = nil
	body, data, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
	require.False(t, isError, body)
	var output MCPServerHealth
	require.NoError(t, json.Unmarshal(data, &output))
	require.Nil(t, output.Correlation.MCPServerID)
	require.Equal(t, "example-toolset", *output.Correlation.ToolsetSlug)
}

func TestDescribeMCPServerHealthRejectsInexactTargets(t *testing.T) {
	t.Parallel()
	for name, args := range map[string]string{
		"project slug":  `{"organization_id":"org-a","project_id":"example","mcp_server_id":"` + testHealthServerID + `"}`,
		"padded server": `{"organization_id":"org-a","project_id":"` + testProjectID + `","mcp_server_id":" ` + testHealthServerID + `"}`,
		"missing org":   `{"project_id":"` + testProjectID + `","mcp_server_id":"` + testHealthServerID + `"}`,
	} {
		reads := testServerHealthReads()
		_, _, isError := callServerHealthTool(t, reads, nil, args)
		require.True(t, isError, name)
		require.Nil(t, reads.healthInput, name)
	}

	// A project in another organization never reaches the health read.
	reads := testServerHealthReads()
	reads.project.OrganizationID = "org-b"
	body, _, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
	require.True(t, isError)
	require.Contains(t, body, errHealthProjectNotFound.Error())
	require.Nil(t, reads.healthInput)
}

func TestDescribeMCPServerHealthUnavailableDependencies(t *testing.T) {
	t.Parallel()

	// Unverified staff.
	reads := testServerHealthReads()
	body, _, isError := callServerHealthTool(t, reads, func(p *Principal) { p.staff = nil }, healthArgs(""))
	require.True(t, isError)
	require.Contains(t, body, errServerHealthUnavailable.Error())
	require.Nil(t, reads.healthInput)

	// No health reader wired: the tool fails closed.
	projectReads := testProjectReads()
	projectReads.project = &gen.AdminProjectDetail{ID: testProjectID, OrganizationID: "org-a"}
	body, _, isError = callServerHealthTool(t, projectReads, nil, healthArgs(""))
	require.True(t, isError)
	require.Contains(t, body, errServerHealthUnavailable.Error())

	// Service error text is never echoed.
	reads = testServerHealthReads()
	reads.healthErr = errors.New("clickhouse: secret-bearing failure")
	body, _, isError = callServerHealthTool(t, reads, nil, healthArgs(""))
	require.True(t, isError)
	require.Contains(t, body, errServerHealthUnavailable.Error())
	require.NotContains(t, body, "secret-bearing")

	// A tool calls failure fails the whole tool; there is no partial result.
	reads = testServerHealthReads()
	reads.callsErr = errors.New("clickhouse: secret-bearing failure")
	body, data, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
	require.True(t, isError)
	require.Contains(t, body, errServerHealthUnavailable.Error())
	require.NotContains(t, body, "secret-bearing")
	require.NotContains(t, string(data), "example-issuer")
}

func TestDescribeMCPServerHealthFailsClosedOnMalformedResults(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*gen.AdminMcpServerHealth){
		"inexact issuer id":         func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.ID = "issuer" },
		"inexact trusted issuer id": func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.TrustedRemoteSession.IssuerID = "issuer" },
		"inexact other server id":   func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.OtherServersUsingIssuer[0].ID = "other" },
		"inexact client id":         func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.RemoteSessionClients[0].ID = "client" },
		"inexact remote issuer id": func(h *gen.AdminMcpServerHealth) {
			h.UserSessionIssuer.RemoteSessionClients[0].Issuer.ID = "remote"
		},
		"negative linked subjects": func(h *gen.AdminMcpServerHealth) {
			h.UserSessionIssuer.RemoteSessionClients[1].Sessions.LinkedSubjects = -1
		},
		"negative session duration": func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.SessionDurationHours = -1 },
		"inexact auth client id":    func(h *gen.AdminMcpServerHealth) { h.UpstreamAuth.AuthClients[0].ID = "auth" },
		"nil result":                nil,
		"nil server":                func(h *gen.AdminMcpServerHealth) { h.Server = nil },
		"auth client on no server":  func(h *gen.AdminMcpServerHealth) { h.UpstreamAuth.AuthClients[0].ServerCount = 0 },
		"other server":              func(h *gen.AdminMcpServerHealth) { h.Server.ID = testHealthOtherID },
		"unknown source":            func(h *gen.AdminMcpServerHealth) { h.Server.Source = "other" },
		"missing mcp server id":     func(h *gen.AdminMcpServerHealth) { h.Correlation.McpServerID = nil },
		"other mcp server id":       func(h *gen.AdminMcpServerHealth) { h.Correlation.McpServerID = new(testHealthOtherID) },
		"toolset_only with id":      func(h *gen.AdminMcpServerHealth) { h.Server.Source = "toolset_only" },
		"nil scope":                 func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.RemoteSessionClients[0].Scope = nil },
		"nil grant types":           func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.RemoteSessionClients[0].GrantTypes = nil },
		"nil validation counts": func(h *gen.AdminMcpServerHealth) {
			h.UserSessionIssuer.RemoteSessionClients[0].Sessions.ValidationStatusCounts = nil
		},
		"scopes on toolset":  func(h *gen.AdminMcpServerHealth) { h.Server.Source = "toolset" },
		"legacy with issuer": func(h *gen.AdminMcpServerHealth) { h.LegacyAuth = new("gram_private") },
		"nil user sessions":  func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.Sessions = nil },
		"negative live":      func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.Sessions.Live = -1 },
		"nil other server": func(h *gen.AdminMcpServerHealth) {
			h.UserSessionIssuer.OtherServersUsingIssuer = append(h.UserSessionIssuer.OtherServersUsingIssuer, nil)
		},
		"nil client past the cap": func(h *gen.AdminMcpServerHealth) {
			h.UserSessionIssuer.RemoteSessionClients = append(testHealthClients(maxHealthClients), nil)
		},
		"nil client":          func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.RemoteSessionClients[0] = nil },
		"nil remote issuer":   func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.RemoteSessionClients[0].Issuer = nil },
		"nil remote sessions": func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.RemoteSessionClients[0].Sessions = nil },
		"unknown status key": func(h *gen.AdminMcpServerHealth) {
			h.UserSessionIssuer.RemoteSessionClients[0].Sessions.ValidationStatusCounts["expired"] = 1
		},
		"negative status count": func(h *gen.AdminMcpServerHealth) {
			h.UserSessionIssuer.RemoteSessionClients[0].Sessions.ValidationStatusCounts["valid"] = -1
		},
	}
	for name, mutate := range cases {
		reads := testServerHealthReads()
		if mutate == nil {
			reads.health = nil
		} else {
			mutate(reads.health)
		}
		body, data, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
		require.True(t, isError, name)
		require.Contains(t, body, errServerHealthUnavailable.Error(), name)
		require.NotContains(t, string(data), "example-issuer", name)
	}

	callCases := map[string]func(*gen.AdminMcpServerToolCalls){
		"nil tool calls":       nil,
		"unknown tool calls":   func(c *gen.AdminMcpServerToolCalls) { c.Type = "logging:partial" },
		"disabled with counts": func(c *gen.AdminMcpServerToolCalls) { c.Type = "logging:disabled" },
		"enabled no outcomes":  func(c *gen.AdminMcpServerToolCalls) { c.Outcomes = nil },
		"negative outcome":     func(c *gen.AdminMcpServerToolCalls) { c.Outcomes.Failed = -1 },
		"disabled with bucket": func(c *gen.AdminMcpServerToolCalls) {
			*c = gen.AdminMcpServerToolCalls{Type: "logging:disabled", BucketSeconds: new(int64(86400))}
		},
		"disabled with daily": func(c *gen.AdminMcpServerToolCalls) {
			*c = gen.AdminMcpServerToolCalls{Type: "logging:disabled", Daily: []*gen.AdminMcpServerToolCallBucket{}}
		},
		"other window": func(c *gen.AdminMcpServerToolCalls) { c.WindowDays = new(30) },
	}
	for name, mutate := range callCases {
		reads := testServerHealthReads()
		if mutate == nil {
			reads.calls = nil
		} else {
			mutate(reads.calls)
		}
		body, data, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
		require.True(t, isError, name)
		require.Contains(t, body, errServerHealthUnavailable.Error(), name)
		require.NotContains(t, string(data), "example-issuer", name)
	}
}

func TestDescribeMCPServerHealthContextAvailability(t *testing.T) {
	t.Parallel()
	const workflow = "inspect one MCP server's authentication configuration, session counts and tool call outcomes"
	_, body, _ := callStaffReadTool(t, testServerHealthReads(), "get_admin_context", `{}`)
	require.Contains(t, body, workflow)
	_, body, _ = callStaffReadTool(t, testProjectReads(), "get_admin_context", `{}`)
	require.NotContains(t, body, workflow)
}

func TestDescribeMCPServerHealthOmitsResourceScopesOutsideBounds(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*gen.AdminMcpServerHealth){
		"nil pinned scopes":    func(h *gen.AdminMcpServerHealth) { h.ResourceScopes.PinnedScopes = nil },
		"nil challenge scopes": func(h *gen.AdminMcpServerHealth) { h.ResourceScopes.ChallengeScopes = nil },
		"negative shared":      func(h *gen.AdminMcpServerHealth) { h.ResourceScopes.SharedServerCount = -1 },
		"inexact scope client": func(h *gen.AdminMcpServerHealth) { h.ResourceScopes.Clients[0].ClientID = "client" },
		"nil scope client": func(h *gen.AdminMcpServerHealth) {
			h.ResourceScopes.Clients = append(h.ResourceScopes.Clients, nil)
		},
	}
	for name, alter := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reads := testServerHealthReads()
			alter(reads.health)
			body, data, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
			require.False(t, isError, body)
			var output MCPServerHealth
			require.NoError(t, json.Unmarshal(data, &output))
			require.Nil(t, output.ResourceScopes)
			require.Contains(t, output.NotShown, "resource_scopes")
			require.NotNil(t, output.UserSessionIssuer, "the rest of the report survives")
		})
	}
}

// testHealthClients builds n distinct clients. Every third was rejected by
// the upstream, every fifth has failed sessions, and linked subjects vary.
func testHealthClients(n int) []*gen.AdminMcpServerHealthRemoteSessionClient {
	clients := make([]*gen.AdminMcpServerHealthRemoteSessionClient, 0, n)
	for i := range n {
		client := testHealthClient(fmt.Sprintf("00000000-0000-4000-8000-%012d", i), "dcr")
		client.UpstreamRejectedAt = nil
		if i%3 == 0 {
			client.UpstreamRejectedAt = new("2026-09-20T00:00:00Z")
		}
		client.Sessions.LinkedSubjects = int64(i % 7)
		client.Sessions.ValidationStatusCounts = map[string]int64{"valid": int64(i % 4), "unknown": 1}
		if i%5 == 0 {
			client.Sessions.ValidationStatusCounts["inactive"] = int64(i % 11)
		}
		clients = append(clients, client)
	}
	return clients
}

func TestDescribeMCPServerHealthCutsRemoteSessionClientsAtTheCap(t *testing.T) {
	t.Parallel()
	for _, n := range []int{0, 1, maxHealthClients, maxHealthClients + 1, 4 * maxHealthClients} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			t.Parallel()
			clients := testHealthClients(n)
			var want MCPServerHealthRemoteClientTotals
			want.Clients = n
			for _, c := range clients {
				if c.UpstreamRejectedAt != nil {
					want.UpstreamRejected++
				}
				want.ValidationStatusCounts.Valid += c.Sessions.ValidationStatusCounts["valid"]
				want.ValidationStatusCounts.Inactive += c.Sessions.ValidationStatusCounts["inactive"]
				want.ValidationStatusCounts.Unknown += c.Sessions.ValidationStatusCounts["unknown"]
			}

			read := func(input []*gen.AdminMcpServerHealthRemoteSessionClient) MCPServerHealthUserIssuer {
				reads := testServerHealthReads()
				reads.health.UserSessionIssuer.RemoteSessionClients = input
				body, data, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
				require.False(t, isError, body)
				var output MCPServerHealth
				require.NoError(t, json.Unmarshal(data, &output))
				require.NotNil(t, output.UserSessionIssuer)
				return *output.UserSessionIssuer
			}
			issuer := read(clients)
			require.Len(t, issuer.RemoteSessionClients, min(n, maxHealthClients))
			require.Equal(t, n > maxHealthClients, issuer.RemoteSessionClientsTruncated)
			require.Equal(t, want, issuer.RemoteSessionClientTotals)
			require.Equal(t, int64(12), issuer.Sessions.DistinctSubjectsEver, "sign-in totals are untouched")

			ranks := map[string]healthClientRank{}
			for _, c := range clients {
				rank, err := rankHealthClient(c)
				require.NoError(t, err)
				ranks[c.ID] = rank
			}
			listed := make([]string, 0, len(issuer.RemoteSessionClients))
			for i, c := range issuer.RemoteSessionClients {
				listed = append(listed, c.ID)
				if i > 0 {
					require.Negative(t, compareHealthClients(ranks[listed[i-1]], ranks[c.ID]))
				}
			}
			// No unlisted client ranks above a listed one.
			if n > maxHealthClients {
				last := ranks[listed[maxHealthClients-1]]
				for _, c := range clients {
					if !slices.Contains(listed, c.ID) {
						require.Positive(t, compareHealthClients(ranks[c.ID], last))
					}
				}
			}

			// The same clients in another order give the same list.
			reversed := slices.Clone(clients)
			slices.Reverse(reversed)
			again := read(reversed)
			again2 := make([]string, 0, len(again.RemoteSessionClients))
			for _, c := range again.RemoteSessionClients {
				again2 = append(again2, c.ID)
			}
			require.Equal(t, listed, again2)
		})
	}
}

func TestDescribeMCPServerHealthCutsOtherListsAtTheCap(t *testing.T) {
	t.Parallel()
	reads := testServerHealthReads()
	others := make([]*gen.AdminMcpServerHealthServerRef, 0, maxHealthOtherServers+5)
	for i := range maxHealthOtherServers + 5 {
		others = append(others, &gen.AdminMcpServerHealthServerRef{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i), Name: "Other"})
	}
	reads.health.UserSessionIssuer.OtherServersUsingIssuer = others
	authClients := make([]*gen.AdminMcpServerHealthAuthClient, 0, maxHealthClients+3)
	for range maxHealthClients + 3 {
		authClients = append(authClients, &gen.AdminMcpServerHealthAuthClient{ID: testHealthOtherID, ClientType: "service_account", Source: "backfill", Enabled: true, ServerCount: 1})
	}
	reads.health.UpstreamAuth.AuthClients = authClients
	scopeClients := make([]*gen.AdminMcpServerResourceScopeClient, 0, maxHealthClients+2)
	for range maxHealthClients + 2 {
		scopeClients = append(scopeClients, &gen.AdminMcpServerResourceScopeClient{
			ClientID: testHealthClientID, ScopeSource: "resource_pin", RequestedScopes: []string{"read"}, UnadvertisedPinnedScopes: []string{},
		})
	}
	reads.health.ResourceScopes.Clients = scopeClients

	body, data, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
	require.False(t, isError, body)
	var output MCPServerHealth
	require.NoError(t, json.Unmarshal(data, &output))

	issuer := output.UserSessionIssuer
	require.Len(t, issuer.OtherServersUsingIssuer, maxHealthOtherServers)
	require.Equal(t, others[0].ID, issuer.OtherServersUsingIssuer[0].ID, "service order is kept")
	require.Equal(t, maxHealthOtherServers+5, issuer.OtherServersUsingIssuerCount)
	require.True(t, issuer.OtherServersUsingIssuerTruncated)

	require.Len(t, output.UpstreamAuth.AuthClients, maxHealthClients)
	require.Equal(t, maxHealthClients+3, output.UpstreamAuth.AuthClientCount)
	require.True(t, output.UpstreamAuth.AuthClientsTruncated)

	require.NotNil(t, output.ResourceScopes, "a long client list no longer drops the block")
	require.Len(t, output.ResourceScopes.Clients, maxHealthClients)
	require.Equal(t, maxHealthClients+2, output.ResourceScopes.ClientCount)
	require.True(t, output.ResourceScopes.ClientsTruncated)

	// One malformed entry past the cap still fails closed.
	reads = testServerHealthReads()
	reads.health.UpstreamAuth.AuthClients = append(slices.Clone(authClients), nil)
	body, _, isError = callServerHealthTool(t, reads, nil, healthArgs(""))
	require.True(t, isError)
	require.Contains(t, body, errServerHealthOutsideBounds.Error())
}

func TestDescribeMCPServerHealthNamesEachRefusal(t *testing.T) {
	t.Parallel()

	// A project the organization does not have.
	reads := testServerHealthReads()
	reads.err = oops.C(oops.CodeNotFound)
	body, _, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
	require.True(t, isError)
	require.Contains(t, body, errHealthProjectNotFound.Error())
	require.Nil(t, reads.healthInput)

	// A server the project does not have, directly or over HTTP.
	for name, err := range map[string]error{
		"shareable": oops.C(oops.CodeNotFound),
		"goa":       &goa.ServiceError{Name: "not_found", ID: "x", Message: "not found"},
	} {
		reads := testServerHealthReads()
		reads.healthErr = err
		body, _, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
		require.True(t, isError, name)
		require.Contains(t, body, errHealthServerNotFound.Error(), name)
	}

	// A failed read says so without echoing the cause.
	reads = testServerHealthReads()
	reads.healthErr = errors.New("database: secret-bearing failure")
	body, _, isError = callServerHealthTool(t, reads, nil, healthArgs(""))
	require.True(t, isError)
	require.Contains(t, body, errServerHealthReadFailed.Error())
	require.NotContains(t, body, "secret-bearing")

	// The failed read is logged.
	var readLogs bytes.Buffer
	reads = testServerHealthReads()
	reads.logger = slog.New(slog.NewJSONHandler(&readLogs, nil))
	reads.callsErr = errors.New("telemetry unavailable")
	_, _, isError = callServerHealthTool(t, reads, nil, healthArgs(""))
	require.True(t, isError)
	require.Contains(t, readLogs.String(), "read admin MCP server health")

	// A dropped report is logged with its section, and the caller is told.
	var logs bytes.Buffer
	reads = testServerHealthReads()
	reads.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	reads.health.UserSessionIssuer.RemoteSessionClients[0].Issuer.ID = "remote-secret-value"
	body, _, isError = callServerHealthTool(t, reads, nil, healthArgs(""))
	require.True(t, isError)
	require.Contains(t, body, errServerHealthOutsideBounds.Error())
	require.Contains(t, logs.String(), "drop admin MCP server health report")
	require.Contains(t, logs.String(), "MCP sign-in: remote session client: issuer.id invalid")
	require.Contains(t, logs.String(), testHealthServerID)
	require.NotContains(t, logs.String(), "remote-secret-value", "values are never logged")

	// Unverified staff still learn nothing.
	reads = testServerHealthReads()
	reads.healthErr = oops.C(oops.CodeNotFound)
	body, _, isError = callServerHealthTool(t, reads, func(p *Principal) { p.staff = nil }, healthArgs(""))
	require.True(t, isError)
	require.Contains(t, body, errServerHealthUnavailable.Error())
	require.NotContains(t, body, errHealthServerNotFound.Error())
}

func TestDescribeMCPServerHealthRanksRemoteSessionClients(t *testing.T) {
	t.Parallel()
	id := func(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }
	plain := func(i int, linked int64, counts map[string]int64, rejected bool) *gen.AdminMcpServerHealthRemoteSessionClient {
		c := testHealthClient(id(i), "dcr")
		c.UpstreamRejectedAt = nil
		if rejected {
			c.UpstreamRejectedAt = new("2026-09-20T00:00:00Z")
		}
		c.Sessions.LinkedSubjects = linked
		c.Sessions.ValidationStatusCounts = counts
		return c
	}
	// 10 rejected, 30 with failed sessions, 60 busy but healthy; ids run
	// against the expected order so input order cannot pass the test.
	clients := []*gen.AdminMcpServerHealthRemoteSessionClient{}
	for i := range 60 {
		clients = append(clients, plain(i, int64(100+i), map[string]int64{"valid": 5, "unknown": 9}, false))
	}
	for i := range 30 {
		// Half fail only by member rejection, half only as inactive.
		status := "inactive"
		if i%2 == 0 {
			status = "rejected_by_member"
		}
		clients = append(clients, plain(60+i, 0, map[string]int64{status: int64(1 + i%4)}, false))
	}
	for i := range 10 {
		clients = append(clients, plain(90+i, 0, map[string]int64{}, true))
	}
	reads := testServerHealthReads()
	reads.health.UserSessionIssuer.RemoteSessionClients = clients
	body, data, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
	require.False(t, isError, body)
	var output MCPServerHealth
	require.NoError(t, json.Unmarshal(data, &output))
	listed := output.UserSessionIssuer.RemoteSessionClients
	require.Len(t, listed, maxHealthClients)

	for i := range 10 {
		require.NotNil(t, listed[i].UpstreamRejectedAt, "rejected clients come first")
		require.Equal(t, id(90+i), listed[i].ID, "ties break by ascending ID")
	}
	for i := 10; i < 40; i++ {
		require.Nil(t, listed[i].UpstreamRejectedAt)
		failed := listed[i].Sessions.ValidationStatusCounts
		require.Positive(t, failed.Inactive+failed.RejectedByMember, "then clients with failed sessions")
		if i > 10 {
			prev := listed[i-1].Sessions.ValidationStatusCounts
			cur := listed[i].Sessions.ValidationStatusCounts
			require.GreaterOrEqual(t, prev.Inactive+prev.RejectedByMember, cur.Inactive+cur.RejectedByMember)
		}
	}
	// Unknown sessions are not failures; the busiest healthy clients fill the rest.
	for i := 40; i < maxHealthClients; i++ {
		require.Equal(t, int64(100+59-(i-40)), listed[i].Sessions.LinkedSubjects)
	}
	require.Equal(t, 100, output.UserSessionIssuer.RemoteSessionClientTotals.Clients)
	require.Equal(t, 10, output.UserSessionIssuer.RemoteSessionClientTotals.UpstreamRejected)
}

func TestDescribeMCPServerHealthChecksOnlyListedClientsForDisplayBounds(t *testing.T) {
	t.Parallel()
	wide := make([]string, maxHealthScopes+1)
	for i := range wide {
		wide[i] = fmt.Sprintf("scope-%d", i)
	}

	// A healthy, idle client ranks last and is cut, so its scope list is never shown.
	clients := testHealthClients(maxHealthClients + 1)
	idle := testHealthClient("ffffffff-ffff-4fff-bfff-ffffffffffff", "dcr")
	idle.UpstreamRejectedAt = nil
	idle.Sessions.LinkedSubjects = 0
	idle.Sessions.ValidationStatusCounts = map[string]int64{}
	idle.Scope = wide
	reads := testServerHealthReads()
	reads.health.UserSessionIssuer.RemoteSessionClients = append(slices.Clone(clients), idle)
	body, data, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
	require.False(t, isError, body)
	var output MCPServerHealth
	require.NoError(t, json.Unmarshal(data, &output))
	require.Len(t, output.UserSessionIssuer.RemoteSessionClients, maxHealthClients)
	require.Equal(t, maxHealthClients+2, output.UserSessionIssuer.RemoteSessionClientTotals.Clients)
	require.NotContains(t, string(data), idle.ID)

	// The same client listed is shown with its scope list cut.
	idle.UpstreamRejectedAt = new("2026-09-20T00:00:00Z")
	idle.Sessions.LinkedSubjects = 1000
	reads = testServerHealthReads()
	reads.health.UserSessionIssuer.RemoteSessionClients = append(slices.Clone(clients), idle)
	body, data, isError = callServerHealthTool(t, reads, nil, healthArgs(""))
	require.False(t, isError, body)
	output = MCPServerHealth{}
	require.NoError(t, json.Unmarshal(data, &output))
	require.Len(t, output.UserSessionIssuer.RemoteSessionClients, maxHealthClients)
	shown := healthClientByID(t, output, idle.ID)
	require.Len(t, shown.Scope, maxHealthScopes)
	require.Equal(t, 1, shown.ScopeMore)
}

func TestHealthNotFoundHonorsTheOuterError(t *testing.T) {
	t.Parallel()
	wrapped := oops.E(oops.CodeUnexpected, &goa.ServiceError{Name: "not_found", ID: "x", Message: "not found"}, "read")
	require.False(t, healthNotFound(wrapped))
	require.True(t, healthNotFound(oops.C(oops.CodeNotFound)))
	require.True(t, healthNotFound(&goa.ServiceError{Name: "not_found", ID: "x", Message: "not found"}))
}

func healthScopes(n int) []string {
	scopes := make([]string, 0, n)
	for i := range n {
		scopes = append(scopes, fmt.Sprintf("scope-%d", i))
	}
	return scopes
}

func callServerHealthWithLogs(t *testing.T, reads *recordingServerHealthReader) (MCPServerHealth, string, string) {
	t.Helper()
	var logs bytes.Buffer
	reads.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	body, data, isError := callServerHealthTool(t, reads, nil, healthArgs(""))
	require.False(t, isError, body)
	var output MCPServerHealth
	require.NoError(t, json.Unmarshal(data, &output))
	return output, string(data), logs.String()
}

func healthClientByID(t *testing.T, output MCPServerHealth, id string) MCPServerHealthRemoteSessionClient {
	t.Helper()
	require.NotNil(t, output.UserSessionIssuer)
	for _, c := range output.UserSessionIssuer.RemoteSessionClients {
		if c.ID == id {
			return c
		}
	}
	require.FailNow(t, "client not listed")
	return MCPServerHealthRemoteSessionClient{}
}

func TestDescribeMCPServerHealthCutsLongClientListsAndKeepsTheClient(t *testing.T) {
	t.Parallel()
	reads := testServerHealthReads()
	client := reads.health.UserSessionIssuer.RemoteSessionClients[0]
	client.Scope = healthScopes(190)
	client.GrantTypes = healthScopes(maxHealthGrantTypes + 4)
	client.Issuer.ScopeOverride = healthScopes(maxHealthScopes + 6)

	output, _, logs := callServerHealthWithLogs(t, reads)
	listed := healthClientByID(t, output, testHealthClientID)
	require.Equal(t, healthScopes(maxHealthScopes), listed.Scope, "the first entries are kept in order")
	require.Equal(t, 190-maxHealthScopes, listed.ScopeMore)
	require.Len(t, listed.GrantTypes, maxHealthGrantTypes)
	require.Equal(t, 4, listed.GrantTypesMore)
	require.Len(t, listed.Issuer.ScopeOverride, maxHealthScopes)
	require.Equal(t, 6, listed.Issuer.ScopeOverrideMore)
	require.Empty(t, listed.NotShown)
	require.Equal(t, "dcr", listed.Registration, "the rest of the client is shown")
	require.Equal(t, int64(3), listed.Sessions.LinkedSubjects)
	require.NotNil(t, output.ResourceScopes)

	require.Contains(t, logs, "trim admin MCP server health report")
	require.Contains(t, logs, "user_session_issuer.remote_session_clients.scope:over_limit")
	require.Contains(t, logs, "user_session_issuer.remote_session_clients.grant_types:over_limit")
	require.Contains(t, logs, "user_session_issuer.remote_session_clients.issuer.scope_override:over_limit")
	require.Contains(t, logs, testHealthServerID)
	require.NotContains(t, logs, "scope-100", "values are never logged")

	// A list within its cap has no count and no log line.
	output, data, logs := callServerHealthWithLogs(t, testServerHealthReads())
	require.Zero(t, healthClientByID(t, output, testHealthClientID).ScopeMore)
	require.NotContains(t, data, "scope_more")
	require.NotContains(t, data, "not_shown")
	require.NotContains(t, logs, "trim admin MCP server health report")
}

func TestDescribeMCPServerHealthMarksValuesItCannotShow(t *testing.T) {
	t.Parallel()
	const sentinel = "sentinel-value"
	long := sentinel + strings.Repeat("x", maxHealthValueLength)
	listed := func(h *gen.AdminMcpServerHealth) *gen.AdminMcpServerHealthRemoteSessionClient {
		return h.UserSessionIssuer.RemoteSessionClients[0]
	}
	cases := []struct {
		name   string
		mutate func(*gen.AdminMcpServerHealth)
		check  func(*testing.T, MCPServerHealth)
		note   string
	}{
		{"long issuer url", func(h *gen.AdminMcpServerHealth) {
			listed(h).Issuer.Issuer = "https://" + sentinel + strings.Repeat("a", maxHealthIssuerURL)
		}, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			c := healthClientByID(t, o, testHealthClientID)
			require.Equal(t, healthNotShown, c.Issuer.Issuer)
			require.Equal(t, []string{"issuer"}, c.Issuer.NotShown)
		}, "user_session_issuer.remote_session_clients.issuer.issuer:too_long"},
		{"long issuer name", func(h *gen.AdminMcpServerHealth) { listed(h).Issuer.Name = new(long) }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			c := healthClientByID(t, o, testHealthClientID)
			require.Equal(t, healthNotShown, *c.Issuer.Name)
			require.Contains(t, c.Issuer.NotShown, "name")
		}, "user_session_issuer.remote_session_clients.issuer.name:too_long"},
		{"long issuer slug", func(h *gen.AdminMcpServerHealth) { listed(h).Issuer.Slug = long }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, healthClientByID(t, o, testHealthClientID).Issuer.Slug)
		}, "user_session_issuer.remote_session_clients.issuer.slug:too_long"},
		{"unknown pkce", func(h *gen.AdminMcpServerHealth) { listed(h).Issuer.Pkce = sentinel }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, healthClientByID(t, o, testHealthClientID).Issuer.PKCE)
		}, "user_session_issuer.remote_session_clients.issuer.pkce:unknown_value"},
		{"unknown networking", func(h *gen.AdminMcpServerHealth) { listed(h).Issuer.Networking = sentinel }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, healthClientByID(t, o, testHealthClientID).Issuer.Networking)
		}, "user_session_issuer.remote_session_clients.issuer.networking:unknown_value"},
		{"unknown registration", func(h *gen.AdminMcpServerHealth) { listed(h).Registration = sentinel }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			c := healthClientByID(t, o, testHealthClientID)
			require.Equal(t, healthNotShown, c.Registration)
			require.Equal(t, []string{"registration"}, c.NotShown)
		}, "user_session_issuer.remote_session_clients.registration:unknown_value"},
		{"unknown auth method", func(h *gen.AdminMcpServerHealth) { listed(h).TokenEndpointAuthMethod = new(sentinel) }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, *healthClientByID(t, o, testHealthClientID).TokenEndpointAuthMethod)
		}, "user_session_issuer.remote_session_clients.token_endpoint_auth_method:unknown_value"},
		{"unscoped client attachment", func(h *gen.AdminMcpServerHealth) { listed(h).AttachmentScope = "project:" + sentinel }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, healthClientByID(t, o, testHealthClientID).AttachmentScope)
		}, "user_session_issuer.remote_session_clients.attachment_scope:unknown_value"},
		{"sub-hour client inactivity", func(h *gen.AdminMcpServerHealth) { listed(h).SessionInactivityTimeoutSeconds = new(int64(1800)) }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			c := healthClientByID(t, o, testHealthClientID)
			require.Nil(t, c.SessionInactivityTimeoutSeconds)
			require.Contains(t, c.NotShown, "session_inactivity_timeout_seconds")
		}, "user_session_issuer.remote_session_clients.session_inactivity_timeout_seconds:out_of_range"},
		{"zero client maximum", func(h *gen.AdminMcpServerHealth) { listed(h).SessionMaximumDurationSeconds = new(int64(0)) }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Nil(t, healthClientByID(t, o, testHealthClientID).SessionMaximumDurationSeconds)
		}, "user_session_issuer.remote_session_clients.session_maximum_duration_seconds:out_of_range"},
		{"bad rejected time", func(h *gen.AdminMcpServerHealth) { listed(h).UpstreamRejectedAt = new(sentinel) }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			c := healthClientByID(t, o, testHealthClientID)
			require.Nil(t, c.UpstreamRejectedAt)
			require.Contains(t, c.NotShown, "upstream_rejected_at")
			require.Equal(t, 2, o.UserSessionIssuer.RemoteSessionClientTotals.UpstreamRejected, "still counted as rejected")
		}, "user_session_issuer.remote_session_clients.upstream_rejected_at:invalid_time"},
		{"bad first linked time", func(h *gen.AdminMcpServerHealth) { listed(h).Sessions.FirstLinkedAt = new(sentinel) }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			c := healthClientByID(t, o, testHealthClientID)
			require.Nil(t, c.Sessions.FirstLinkedAt)
			require.Equal(t, []string{"first_linked_at"}, c.Sessions.NotShown)
		}, "user_session_issuer.remote_session_clients.sessions.first_linked_at:invalid_time"},
		{"unshowable scope entries", func(h *gen.AdminMcpServerHealth) { listed(h).Scope = []string{"read", "", long} }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			c := healthClientByID(t, o, testHealthClientID)
			require.Equal(t, []string{"read"}, c.Scope)
			require.Equal(t, 2, c.ScopeMore)
			require.Equal(t, []string{"scope"}, c.NotShown)
		}, "user_session_issuer.remote_session_clients.scope:invalid_entry"},
		{"long server name", func(h *gen.AdminMcpServerHealth) { h.Server.Name = long }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, o.Server.Name)
			require.Equal(t, []string{"name"}, o.Server.NotShown)
		}, "server.name:too_long"},
		{"unknown visibility", func(h *gen.AdminMcpServerHealth) { h.Server.Visibility = sentinel }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, o.Server.Visibility)
		}, "server.visibility:unknown_value"},
		{"unbounded fractional seconds", func(h *gen.AdminMcpServerHealth) {
			h.Server.CreatedAt = "2026-01-01T00:00:00." + strings.Repeat("1", maxHealthTimeLength) + "Z"
		}, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, o.Server.CreatedAt)
		}, "server.created_at:invalid_time"},
		{"bad server created_at", func(h *gen.AdminMcpServerHealth) { h.Server.CreatedAt = sentinel }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, o.Server.CreatedAt)
		}, "server.created_at:invalid_time"},
		{"empty url slug", func(h *gen.AdminMcpServerHealth) { h.Correlation.URLSlug = new("") }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Nil(t, o.Correlation.URLSlug)
			require.Equal(t, []string{"url_slug"}, o.Correlation.NotShown)
		}, "correlation.url_slug:invalid"},
		{"long toolset slug", func(h *gen.AdminMcpServerHealth) { h.Correlation.ToolsetSlug = new(long) }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Nil(t, o.Correlation.ToolsetSlug)
		}, "correlation.toolset_slug:invalid"},
		{"unknown authn mode", func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.AuthnChallengeMode = sentinel }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, o.UserSessionIssuer.AuthnChallengeMode)
			require.Equal(t, []string{"authn_challenge_mode"}, o.UserSessionIssuer.NotShown)
		}, "user_session_issuer.authn_challenge_mode:unknown_value"},
		{"raw dcr mode", func(h *gen.AdminMcpServerHealth) {
			h.UserSessionIssuer.DynamicClientRegistrationAdmissionMode = sentinel
		}, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, o.UserSessionIssuer.DynamicClientRegistrationAdmissionMode)
		}, "user_session_issuer.dynamic_client_registration_admission_mode:unknown_value"},
		{"unknown admission", func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.ClientIDMetadataAdmissionMode = new(sentinel) }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, *o.UserSessionIssuer.ClientIDMetadataAdmissionMode)
		}, "user_session_issuer.client_id_metadata_admission_mode:unknown_value"},
		{"zero issuer inactivity", func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.SessionInactivityTimeoutSeconds = new(int64(0)) }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Nil(t, o.UserSessionIssuer.SessionInactivityTimeoutSeconds)
		}, "user_session_issuer.session_inactivity_timeout_seconds:out_of_range"},
		{"bad last issued time", func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.Sessions.LastIssuedAt = new(sentinel) }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Nil(t, o.UserSessionIssuer.Sessions.LastIssuedAt)
			require.Equal(t, []string{"last_issued_at"}, o.UserSessionIssuer.Sessions.NotShown)
		}, "user_session_issuer.sessions.last_issued_at:invalid_time"},
		{"long trusted client id", func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.TrustedRemoteSession.ClientID = long }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, o.UserSessionIssuer.TrustedRemoteSession.ClientID)
			require.Equal(t, []string{"client_id"}, o.UserSessionIssuer.TrustedRemoteSession.NotShown)
		}, "user_session_issuer.trusted_remote_session.client_id:too_long"},
		{"empty trusted client id", func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.TrustedRemoteSession.ClientID = "" }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, o.UserSessionIssuer.TrustedRemoteSession.ClientID)
		}, "user_session_issuer.trusted_remote_session.client_id:empty"},
		{"unshowable advertised scopes", func(h *gen.AdminMcpServerHealth) { h.ResourceScopes.AdvertisedScopes = []string{"", long} }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Empty(t, o.ResourceScopes.AdvertisedScopes)
			require.Equal(t, 2, o.ResourceScopes.AdvertisedScopesMore)
			require.Equal(t, []string{"advertised_scopes"}, o.ResourceScopes.NotShown)
		}, "resource_scopes.advertised_scopes:invalid_entry"},
		{"long other server name", func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer.OtherServersUsingIssuer[0].Name = long }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, o.UserSessionIssuer.OtherServersUsingIssuer[0].Name)
			require.Equal(t, []string{"name"}, o.UserSessionIssuer.OtherServersUsingIssuer[0].NotShown)
		}, "user_session_issuer.other_servers_using_issuer.name:too_long"},
		{"unknown upstream status", func(h *gen.AdminMcpServerHealth) { h.UpstreamAuth.Status = sentinel }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, o.UpstreamAuth.Status)
		}, "upstream_auth.status:unknown_value"},
		{"unknown auth client type", func(h *gen.AdminMcpServerHealth) { h.UpstreamAuth.AuthClients[0].ClientType = sentinel }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, o.UpstreamAuth.AuthClients[0].ClientType)
			require.Equal(t, []string{"client_type"}, o.UpstreamAuth.AuthClients[0].NotShown)
		}, "upstream_auth.auth_clients.client_type:unknown_value"},
		{"unknown legacy", func(h *gen.AdminMcpServerHealth) { h.UserSessionIssuer = nil; h.LegacyAuth = new(sentinel) }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, *o.LegacyAuth)
			require.Equal(t, []string{"legacy_auth"}, o.NotShown)
		}, "report.legacy_auth:unknown_value"},
		{"empty resource url", func(h *gen.AdminMcpServerHealth) { h.ResourceScopes.ResourceURL = "" }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, o.ResourceScopes.ResourceURL)
			require.Equal(t, []string{"resource_url"}, o.ResourceScopes.NotShown)
		}, "resource_scopes.resource_url:empty"},
		{"too many pinned scopes", func(h *gen.AdminMcpServerHealth) {
			h.ResourceScopes.PinnedScopes = healthScopes(maxHealthPinnedScopes + 1)
		}, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Len(t, o.ResourceScopes.PinnedScopes, maxHealthPinnedScopes)
			require.Equal(t, 1, o.ResourceScopes.PinnedScopesMore)
		}, "resource_scopes.pinned_scopes:over_limit"},
		{"empty pinned scope", func(h *gen.AdminMcpServerHealth) { h.ResourceScopes.PinnedScopes = []string{""} }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Empty(t, o.ResourceScopes.PinnedScopes)
			require.NotNil(t, o.ResourceScopes.PinnedScopes)
			require.Equal(t, 1, o.ResourceScopes.PinnedScopesMore)
		}, "resource_scopes.pinned_scopes:invalid_entry"},
		{"unknown scope source", func(h *gen.AdminMcpServerHealth) { h.ResourceScopes.Clients[0].ScopeSource = sentinel }, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Equal(t, healthNotShown, o.ResourceScopes.Clients[0].ScopeSource)
			require.Equal(t, []string{"scope_source"}, o.ResourceScopes.Clients[0].NotShown)
		}, "resource_scopes.clients.scope_source:unknown_value"},
		{"too many requested scopes", func(h *gen.AdminMcpServerHealth) {
			h.ResourceScopes.Clients[0].RequestedScopes = healthScopes(maxHealthResourceScopes + 2)
		}, func(t *testing.T, o MCPServerHealth) {
			t.Helper()
			require.Len(t, o.ResourceScopes.Clients[0].RequestedScopes, maxHealthResourceScopes)
			require.Equal(t, 2, o.ResourceScopes.Clients[0].RequestedScopesMore)
		}, "resource_scopes.clients.requested_scopes:over_limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := testServerHealthReads()
			tc.mutate(reads.health)
			output, data, logs := callServerHealthWithLogs(t, reads)
			tc.check(t, output)
			require.NotContains(t, data, sentinel)
			require.Contains(t, logs, tc.note)
			require.NotContains(t, logs, sentinel, "values are never logged")
		})
	}

	calls := testServerHealthReads()
	calls.calls.Watermark = new(sentinel)
	output, data, logs := callServerHealthWithLogs(t, calls)
	require.Nil(t, output.ToolCalls.Watermark)
	require.Equal(t, []string{"watermark"}, output.ToolCalls.NotShown)
	require.Equal(t, int64(90), output.ToolCalls.Outcomes.Success)
	require.NotContains(t, data, sentinel)
	require.Contains(t, logs, "tool_calls.watermark:invalid_time")
}

func TestDescribeMCPServerHealthShowsSeveralUnshowableValuesAtOnce(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", maxHealthValueLength+1)
	clients := testHealthClients(maxHealthClients + 10)
	// The top-ranked client has several values the tool cannot show.
	top := clients[0]
	top.Sessions.LinkedSubjects = 1000
	top.Scope = healthScopes(190)
	top.GrantTypes = healthScopes(maxHealthGrantTypes + 1)
	top.Registration = "manual"
	top.Issuer.Issuer = "https://" + strings.Repeat("a", maxHealthIssuerURL)
	top.Issuer.Name = new(long)
	top.Issuer.Pkce = "maybe"
	// An unlisted client with bad display fields is never projected.
	idle := testHealthClient("ffffffff-ffff-4fff-bfff-ffffffffffff", "manual")
	idle.UpstreamRejectedAt = nil
	idle.Sessions.LinkedSubjects = 0
	idle.Sessions.ValidationStatusCounts = map[string]int64{}
	idle.Scope = healthScopes(500)
	idle.Issuer.Issuer = ""
	idle.Issuer.Networking = "vpn"
	reads := testServerHealthReads()
	reads.health.UserSessionIssuer.RemoteSessionClients = append(slices.Clone(clients), idle)
	reads.health.Server.Name = long

	output, data, logs := callServerHealthWithLogs(t, reads)
	listed := healthClientByID(t, output, top.ID)
	require.Len(t, listed.Scope, maxHealthScopes)
	require.Equal(t, 190-maxHealthScopes, listed.ScopeMore)
	require.Equal(t, 1, listed.GrantTypesMore)
	require.Equal(t, []string{"registration"}, listed.NotShown)
	require.ElementsMatch(t, []string{"issuer", "name", "pkce"}, listed.Issuer.NotShown)
	require.Equal(t, []string{"name"}, output.Server.NotShown)
	require.Len(t, output.UserSessionIssuer.RemoteSessionClients, maxHealthClients)
	require.Equal(t, maxHealthClients+11, output.UserSessionIssuer.RemoteSessionClientTotals.Clients)
	require.NotContains(t, data, idle.ID)
	require.NotContains(t, logs, "issuer.networking", "unlisted clients are not projected")
	for _, note := range []string{
		"server.name:too_long",
		"user_session_issuer.remote_session_clients.scope:over_limit",
		"user_session_issuer.remote_session_clients.grant_types:over_limit",
		"user_session_issuer.remote_session_clients.registration:unknown_value",
		"user_session_issuer.remote_session_clients.issuer.issuer:too_long",
		"user_session_issuer.remote_session_clients.issuer.name:too_long",
		"user_session_issuer.remote_session_clients.issuer.pkce:unknown_value",
	} {
		require.Contains(t, logs, note)
	}
	require.Equal(t, 1, strings.Count(logs, "trim admin MCP server health report"), "one line per report")
}
