package mcp

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
)

func TestUnofferedTypedLoginKeepsAuthorizationOutcome(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, errTypedLoginNotOffered, remotesessions.ErrTypedAuthorizationDenied)
	require.Equal(t, mcpconnectionattempts.CodeNoServerAccess, remotesessions.TypedAuthorizationHappened(errTypedLoginNotOffered))
}

func TestUnofferedTypedLoginShowsTheConnectionNotAllowedPage(t *testing.T) {
	t.Parallel()
	require.Equal(t, oauthui.ReasonConnectionNotAllowed, typedLoginReason(errTypedLoginNotOffered))
	require.Equal(t, oauthui.ReasonNoServerAccess, typedLoginReason(fmt.Errorf("authorize: %w", remotesessions.ErrTypedAuthorizationDenied)))
}
