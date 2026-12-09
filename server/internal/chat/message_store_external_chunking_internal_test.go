package chat

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/chat/repo"
)

func TestExternalWriteChunks(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		bodyBytes   []int
		maxMessages int
		maxBytes    int
		want        []int
	}{
		{name: "empty", bodyBytes: nil, maxMessages: 100, maxBytes: 256, want: nil},
		{name: "message bound", bodyBytes: bytesEach(250, 1), maxMessages: 100, maxBytes: 1 << 20, want: []int{100, 100, 50}},
		// Block rows of one message each repeat its whole content array.
		{name: "byte bound with repeated raw arrays", bodyBytes: bytesEach(5, 128), maxMessages: 100, maxBytes: 256, want: []int{2, 2, 1}},
		{name: "exactly at the byte bound", bodyBytes: []int{128, 128, 1}, maxMessages: 100, maxBytes: 256, want: []int{2, 1}},
		{name: "oversized message alone", bodyBytes: []int{10, 500, 10}, maxMessages: 100, maxBytes: 100, want: []int{1, 1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var writes []ExternalMessageWrite
			for _, n := range tc.bodyBytes {
				writes = append(writes, ExternalMessageWrite{Params: repo.CreateExternalChatMessageParams{ContentRaw: bytes.Repeat([]byte("x"), n)}})
			}

			chunks := externalWriteChunks(writes, tc.maxMessages, tc.maxBytes)

			var sizes []int
			var flattened []ExternalMessageWrite
			for _, chunk := range chunks {
				sizes = append(sizes, len(chunk))
				flattened = append(flattened, chunk...)
			}
			require.Equal(t, tc.want, sizes)
			require.Equal(t, writes, flattened, "chunks keep every write in order")
		})
	}
}

func bytesEach(count, n int) []int {
	sizes := make([]int, count)
	for i := range sizes {
		sizes[i] = n
	}
	return sizes
}
