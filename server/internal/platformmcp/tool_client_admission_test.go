package platformmcp

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// A mode change is a policy decision with an unrecoverable failure mode for end
// users, so the tool must refuse an unconfirmed call and say what to confirm.
func TestSetClientAdmissionRequiresConfirmationAndAValidMode(t *testing.T) {
	t.Parallel()

	registrar := newRegistrar(newTestMCPServer())
	// Register the live contract even without a database: each refusal below
	// must happen before trying to resolve the target.
	registerClientAdmissionTools(registrar, nil, nil)
	tool := descriptorByName(t, registrar, "set_mcp_client_admission")
	// A host change is approved from its preview, so its refusal points there.
	hostReview := []string{"get_mcp_client_admission", "proposed_redirect_hosts", "preview's note", "proposed_hosts as allowed_redirect_hosts", "redirect_host_review_token", "confirmed: true"}
	for _, tc := range []struct {
		args  string
		code  string
		says  []string
		omits []string
	}{
		{args: `{"project_slug":"default","mcp_id":"target","mode":"presets","confirmed":false}`, code: "confirmation_required", says: []string{"presets admits", "confirmed: true"}, omits: []string{"get_mcp_client_admission"}},
		{args: `{"project_slug":"default","mcp_id":"target","allowed_redirect_hosts":[],"confirmed":false}`, code: "confirmation_required", says: hostReview},
		{args: `{"project_slug":"default","mcp_id":"target","allowed_redirect_hosts":["example.test"],"confirmed":false}`, code: "confirmation_required", says: hostReview, omits: []string{"admits"}},
		{args: `{"project_slug":"default","mcp_id":"target","mode":"open","allowed_redirect_hosts":["example.test"],"confirmed":false}`, code: "confirmation_required", says: append(slices.Clone(hostReview), "open admits")},
		{args: `{"project_slug":"default","mcp_id":"target","allowed_redirect_hosts":[],"confirmed":true}`, code: "redirect_host_review_required", says: hostReview},
		{args: `{"project_slug":"default","mcp_id":"target","allowed_redirect_hosts":["example.test"],"confirmed":true}`, code: "redirect_host_review_required", says: hostReview, omits: []string{"admits"}},
		// A refreshed review of a combined write reconfirms the mode too.
		{args: `{"project_slug":"default","mcp_id":"target","mode":"open","allowed_redirect_hosts":["example.test"],"confirmed":true}`, code: "redirect_host_review_required", says: append(slices.Clone(hostReview), "open admits", "whole change", "mode only if the user confirmed it")},
		{args: `{"project_slug":"default","mcp_id":"target","allowed_redirect_hosts":["*.example.test"],"confirmed":true}`, code: "invalid_request"},
		{args: `{"project_slug":"default","mcp_id":"target","mode":"reporting","confirmed":true}`, code: "invalid_request"},
		{args: `{"project_slug":"default","mcp_id":"target","confirmed":true}`, code: "invalid_request"},
	} {
		t.Run(tc.args, func(t *testing.T) {
			t.Parallel()
			ctx := ContextWithPrincipal(t.Context(), registrationServicePrincipal())
			_, err := tool.Invoke(ctx, json.RawMessage(tc.args))
			var refusal *ToolRefusalError
			require.ErrorAs(t, err, &refusal)
			var decoded clientAdmissionErrorResult
			require.NoError(t, json.Unmarshal([]byte(refusal.Payload), &decoded))
			require.Equal(t, tc.code, decoded.Code)
			for _, want := range tc.says {
				require.Contains(t, decoded.Message, want)
			}
			for _, unwanted := range tc.omits {
				require.NotContains(t, decoded.Message, unwanted)
			}
		})
	}
}

// Each mode carries a different consequence for end users; the result explains
// the one that was applied rather than leaving the agent to invent it.
func TestClientAdmissionModeGuidanceCoversEveryResolvableMode(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"presets", "open", "disabled", "reporting"} {
		require.NotEmpty(t, modeGuidance(mode), "mode %q has no guidance", mode)
	}
	require.Empty(t, modeGuidance("not-a-mode"))
}

func TestClientAdmissionRegistrationGuidanceCoversEveryMode(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"enabled", "disabled"} {
		require.NotEmpty(t, registrationGuidance(mode), "mode %q has no guidance", mode)
	}
	require.Empty(t, registrationGuidance("not-a-mode"))
}

// The lockout warning accompanies exactly the state where no new client can
// onboard by itself, and the output always reports the DCR mode.
func TestClientAdmissionToolOutputWarnsOnlyWhenBothMechanismsAreOff(t *testing.T) {
	t.Parallel()

	output := clientAdmissionToolOutput("default", "mcp", ClientAdmission{Mode: "disabled", DynamicClientRegistrationMode: "enabled"}, "")
	require.Equal(t, "enabled", output.DynamicClientRegistrationMode)
	require.Empty(t, output.LockoutWarning)

	output = clientAdmissionToolOutput("default", "mcp", ClientAdmission{Mode: "presets", DynamicClientRegistrationMode: "disabled"}, "")
	require.Empty(t, output.LockoutWarning)

	output = clientAdmissionToolOutput("default", "mcp", ClientAdmission{Mode: "disabled", DynamicClientRegistrationMode: "disabled"}, "")
	require.Equal(t, clientLockoutWarning, output.LockoutWarning)
}

func TestClientAdmissionChangeRequiresAtLeastOneValidMode(t *testing.T) {
	t.Parallel()

	require.False(t, ClientAdmissionChange{}.valid())
	require.False(t, ClientAdmissionChange{Mode: "reporting"}.valid())
	require.False(t, ClientAdmissionChange{DynamicClientRegistrationMode: "open"}.valid())
	require.False(t, ClientAdmissionChange{Mode: "open", DynamicClientRegistrationMode: "off"}.valid())
	require.True(t, ClientAdmissionChange{Mode: "open"}.valid())
	require.True(t, ClientAdmissionChange{DynamicClientRegistrationMode: "disabled"}.valid())
	require.True(t, ClientAdmissionChange{Mode: "disabled", DynamicClientRegistrationMode: "disabled"}.valid())
}

func TestClientAdmissionToolErrorsAreBounded(t *testing.T) {
	t.Parallel()

	result, ok := clientAdmissionToolError(ErrClientAdmissionInvalid)
	require.True(t, ok)
	require.True(t, result.IsError)

	result, ok = clientAdmissionToolError(ErrClientAdmissionUnavailable)
	require.True(t, ok)
	require.True(t, result.IsError)

	// A registration the caller may not act on reaches the shared bounded
	// vocabulary rather than leaking a persistence error to the client.
	result, ok = clientAdmissionToolError(ErrRegistrationInvalid)
	require.True(t, ok)
	require.True(t, result.IsError)
}
