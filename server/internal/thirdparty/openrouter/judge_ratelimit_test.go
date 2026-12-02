package openrouter

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestJudgeRateLimitKey(t *testing.T) {
	t.Parallel()

	t.Run("buckets per model", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "model:google/gemini-3.1-flash-lite", JudgeRateLimitKey("google/gemini-3.1-flash-lite"))
		require.NotEqual(t, JudgeRateLimitKey("google/gemini-3.1-flash-lite"), JudgeRateLimitKey("other/model"))
	})

	t.Run("a de-listed model buckets under the model it resolves to", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, "model:"+ResolveModel("anthropic/not-a-real-model"), JudgeRateLimitKey("anthropic/not-a-real-model"))
	})
}
