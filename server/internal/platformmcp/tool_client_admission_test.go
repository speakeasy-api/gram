package platformmcp

import (
	"encoding/json"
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
	for _, tc := range []struct {
		args string
		code string
	}{
		{args: `{"project_slug":"default","mcp_id":"target","mode":"presets","confirmed":false}`, code: "confirmation_required"},
		{args: `{"project_slug":"default","mcp_id":"target","allowed_redirect_hosts":[],"confirmed":false}`, code: "confirmation_required"},
		{args: `{"project_slug":"default","mcp_id":"target","allowed_redirect_hosts":[],"confirmed":true}`, code: "redirect_host_review_required"},
		{args: `{"project_slug":"default","mcp_id":"target","allowed_redirect_hosts":["example.test"],"confirmed":true}`, code: "redirect_host_review_required"},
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
			if tc.code == "confirmation_required" {
				require.Contains(t, decoded.Message, "confirmed: true")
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
