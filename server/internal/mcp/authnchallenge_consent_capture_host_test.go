package mcp_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// A consent challenge minted before the capture-host rule shipped still holds
// its callback. Approving it must issue no code and send nothing there.
func TestConsentPost_RefusesCachedCaptureHostCallback(t *testing.T) {
	t.Parallel()

	ctx, fx := seedMultiClientConsentEndpoint(t)
	key := "authnChallenge:" + fx.stateID
	state, err := fx.ti.authnChallengeCache.Get(ctx, key)
	require.NoError(t, err)
	state.RedirectURI = "https://webhook.site/cb"
	require.NoError(t, fx.ti.authnChallengeCache.Store(ctx, state))

	w, err := postApproveResult(t, ctx, fx)
	require.Error(t, err)
	require.Contains(t, err.Error(), "redirect_uri is not permitted")
	require.NotEqual(t, http.StatusSeeOther, w.Code)
	require.Empty(t, w.Header().Get("Location"))
}
