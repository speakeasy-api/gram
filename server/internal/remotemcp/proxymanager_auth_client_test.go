package remotemcp

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestBuildWithAuthClientHeadersKeepsServerHeaders(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	manager := NewProxyManager(logger, testenv.NewTracerProvider(t), testenv.NewMeterProvider(t), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	server := &remotemcprepo.RemoteMcpServer{ID: uuid.New(), Url: "https://example.com/mcp"}
	headers := []remotemcprepo.RemoteMcpServerHeader{
		{Name: "Authorization", Value: pgtype.Text{String: "Bearer server", Valid: true}},
		{Name: "X-Api-Key", Value: pgtype.Text{String: "server-key", Valid: true}, IsSecret: true},
		{Name: "X-Forwarded-Key", ValueFromRequestHeader: pgtype.Text{String: "X-Caller", Valid: true}},
		{Name: "X-Workspace", Value: pgtype.Text{String: "server-ws", Valid: true}},
	}
	client := []proxy.ConfiguredHeader{{Name: "x_api_key", StaticValue: "client-key"}}

	built := manager.Build(logger, server, uuid.NewString(), headers, mcpservers.VisibilityPrivate, "organization-id", "project-id", "", "", nil, WithAuthClientHeaders(client))
	require.Equal(t, []proxy.ConfiguredHeader{
		{Name: "Authorization", StaticValue: "Bearer server"},
		{Name: "X-Forwarded-Key", ValueFromRequestHeader: "X-Caller"},
		{Name: "X-Workspace", StaticValue: "server-ws"},
		{Name: "x_api_key", StaticValue: "client-key"},
	}, built.Headers, "the client's value replaces only the server header of the same name")
	require.Equal(t, built.Headers, SentHeaders(headers, WithAuthClientHeaders(client)))

	legacy := manager.Build(logger, server, uuid.NewString(), headers, mcpservers.VisibilityPrivate, "organization-id", "project-id", "", "", nil)
	require.Equal(t, []proxy.ConfiguredHeader{
		{Name: "Authorization", StaticValue: "Bearer server"},
		{Name: "X-Api-Key", StaticValue: "server-key", IsSecret: true},
		{Name: "X-Forwarded-Key", ValueFromRequestHeader: "X-Caller"},
		{Name: "X-Workspace", StaticValue: "server-ws"},
	}, legacy.Headers, "without a resolved client every server header is kept, in order")

	for i, want := range []bool{true, true, false, false} {
		require.Equal(t, want, isConfiguredCredential(legacy.Headers[i]), legacy.Headers[i].Name)
	}

	none := manager.Build(logger, server, uuid.NewString(), headers, mcpservers.VisibilityPrivate, "organization-id", "project-id", "", "", nil, WithAuthClientHeaders(nil))
	require.Equal(t, legacy.Headers, none.Headers, "a no-auth choice or a client with no headers sends every server header")
}
