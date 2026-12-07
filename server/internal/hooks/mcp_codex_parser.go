package hooks

import (
	"strings"
)

// codexSanitizeToolName mirrors codex-rs sanitize_responses_api_tool_name
// (codex-rs/codex-mcp/src/mcp/mod.rs): every character outside [A-Za-z0-9_]
// becomes "_", and empty input becomes "_". Codex additionally appends a
// hash suffix when two sanitized namespaces collide — such entries simply
// fail to match here, which downstream consumers treat as no inventory
// objection.
func codexSanitizeToolName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	return b.String()
}
