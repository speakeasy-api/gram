package anthropicinference

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// benchmarkTranscript is a 40-message agent conversation: short prompts and
// replies, with every fourth message a 16 KiB tool result.
func benchmarkTranscript() []Message {
	const (
		messageCount   = 40
		toolResultSize = 16 << 10 // 16 KiB
	)
	messages := make([]Message, 0, messageCount)
	for index := range messageCount {
		role := "user"
		if index%2 == 1 {
			role = "assistant"
		}
		text := fmt.Sprintf("EXAMPLE message %d", index)
		if index%4 == 2 {
			text = strings.Repeat("x", toolResultSize)
		}
		messages = append(messages, Message{Role: role, Content: json.RawMessage(fmt.Sprintf(`[{"type":"text","text":%q}]`, text))})
	}
	return messages
}

func BenchmarkPrefixIdentities(b *testing.B) {
	messages := benchmarkTranscript()
	hasher := messageHasher{hasher: testHasher(b, "v1", "v1"), organizationID: "org_example"}
	for b.Loop() {
		if _, err := prefixIdentities(hasher, messages); err != nil {
			b.Fatal(err)
		}
	}
}
