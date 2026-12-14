package audit

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStripAssistantToolCallParamsJSON(t *testing.T) {
	t.Parallel()

	raw := []byte(`{"tool_name":"example","chat_id":"chat-1","params":{"value":1e400},"params_truncated":false}`)
	out, err := StripAssistantToolCallParamsJSON(raw)
	require.NoError(t, err)
	require.JSONEq(t, `{"tool_name":"example","chat_id":"chat-1"}`, string(out))

	onlyParams, err := StripAssistantToolCallParamsJSON([]byte(`{"params":{"a":1},"params_truncated":true}`))
	require.NoError(t, err)
	require.Nil(t, onlyParams)

	nonObject, err := StripAssistantToolCallParamsJSON([]byte(`["metadata"]`))
	require.NoError(t, err)
	require.Equal(t, []byte(`["metadata"]`), nonObject)
}

func TestStripRiskPolicyBypassNote(t *testing.T) {
	t.Parallel()

	require.True(t, HasRiskPolicyBypassNote(string(ActionRiskPolicyBypassRequestApprove)))
	require.False(t, HasRiskPolicyBypassNote(string(ActionRiskPolicyUpdate)))

	out, err := StripRiskPolicyBypassNote([]byte(`{"id":"req-1","note":"quoted content","status":"approved","n":1e400}`))
	require.NoError(t, err)
	require.NotContains(t, string(out), "note")
	require.Contains(t, string(out), `"n":1e400`, "other values are kept byte for byte")
	require.Contains(t, string(out), `"status":"approved"`)

	withoutNote := []byte(`{"id":"req-1"}`)
	out, err = StripRiskPolicyBypassNote(withoutNote)
	require.NoError(t, err)
	require.Equal(t, withoutNote, []byte(out))

	out, err = StripRiskPolicyBypassNote(nil)
	require.NoError(t, err)
	require.Nil(t, out)
}
