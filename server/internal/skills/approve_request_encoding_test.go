package skills_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	skillsclient "github.com/speakeasy-api/gram/server/gen/http/skills/client"
	gen "github.com/speakeasy-api/gram/server/gen/skills"
)

func TestApproveSuggestionRequestKeepsAnEmptyChangeIDList(t *testing.T) {
	t.Parallel()

	content := "---\nname: runbook\n---\n"
	encode := func(ids []string) map[string]json.RawMessage {
		body := skillsclient.NewApproveSuggestionRequestBody(&gen.ApproveSuggestionPayload{
			ID: "8f8f8f8f-0000-4000-8000-000000000000", Content: &content, ChangeIds: ids, Files: nil,
			SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
		})
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		var fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(raw, &fields))
		return fields
	}

	// With edited content an empty list takes none of the supporting-file
	// changes, while an omitted list is refused, so the two must differ on
	// the wire.
	require.JSONEq(t, `[]`, string(encode([]string{})["change_ids"]))
	require.JSONEq(t, `["a"]`, string(encode([]string{"a"})["change_ids"]))
	// An unset list is omitted: the schema does not allow null.
	_, present := encode(nil)["change_ids"]
	require.False(t, present)
}
