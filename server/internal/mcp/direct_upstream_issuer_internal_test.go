package mcp

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/remotesessions"
)

func TestDirectUpstreamIssuer(t *testing.T) {
	t.Parallel()

	column, provider := validUUID(uuid.New()), validUUID(uuid.New())

	require.Equal(t, provider, directUpstreamIssuer(column, &remotesessions.ServerAssociationIssuer{Known: true, Providers: 1, Provider: provider}))
	require.False(t, directUpstreamIssuer(column, &remotesessions.ServerAssociationIssuer{Known: true, Providers: 0, Provider: uuid.NullUUID{}}).Valid, "no association names no issuer")
	require.False(t, directUpstreamIssuer(column, &remotesessions.ServerAssociationIssuer{Known: true, Providers: 2, Provider: uuid.NullUUID{}}).Valid, "several providers name no single issuer")
	require.Equal(t, column, directUpstreamIssuer(column, nil), "a request that never read the associations keeps the column")
	require.Equal(t, column, directUpstreamIssuer(column, &remotesessions.ServerAssociationIssuer{Known: false, Providers: 0, Provider: uuid.NullUUID{}}), "an inbound issuer that binds no client keeps the column")
}
