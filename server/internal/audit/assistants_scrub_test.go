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
