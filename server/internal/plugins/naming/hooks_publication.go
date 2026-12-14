package naming

import "encoding/json"

// PublishedHooksPlatforms returns an explicitly verified platform set. Nil
// preserves the historical unscoped contract when the field is absent. Empty
// means explicitly empty or malformed evidence and must not authorize delivery.
func PublishedHooksPlatforms(snapshot []byte) []string {
	if len(snapshot) == 0 {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(snapshot, &fields) != nil {
		return []string{}
	}
	raw, present := fields["hooks_published_platforms"]
	if !present {
		return nil
	}
	var platforms []string
	if json.Unmarshal(raw, &platforms) != nil || platforms == nil {
		return []string{}
	}
	for _, platform := range platforms {
		switch platform {
		case "claude", "cursor", "codex", "opencode", "copilot", "openclaw", "pi", "vibe":
		default:
			return []string{}
		}
	}
	return platforms
}
