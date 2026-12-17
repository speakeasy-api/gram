package skills

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	goahttp "goa.design/goa/v3/http"

	"github.com/stretchr/testify/require"

	cli "github.com/speakeasy-api/gram/server/gen/http/skills/client"
	srv "github.com/speakeasy-api/gram/server/gen/http/skills/server"
	gen "github.com/speakeasy-api/gram/server/gen/skills"
	"github.com/speakeasy-api/gram/server/gen/types"
)

// TestGeneratedClientKeepsOmittedFilesDistinctFromEmpty proves the Go client
// sends an explicit empty files list, which removes every supporting file,
// rather than dropping it and inheriting the base version's files.
func TestGeneratedClientKeepsOmittedFilesDistinctFromEmpty(t *testing.T) {
	t.Parallel()

	const skillID = "11111111-1111-4111-8111-111111111111"
	const suggestionID = "22222222-2222-4222-8222-222222222222"
	for _, test := range []struct {
		name   string
		files  []*types.SkillFileInput
		wantIn bool
	}{
		{name: "omitted", files: nil, wantIn: false},
		{name: "empty", files: []*types.SkillFileInput{}, wantIn: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			proposed := encodeThenDecode(t, srv.CreateChangeRequestSkillsPath(), cli.EncodeCreateChangeRequestRequest(goahttp.RequestEncoder), &gen.CreateChangeRequestPayload{
				ID: skillID, Title: "Change", Description: nil, Content: "---\nname: x\n---\n", Files: test.files, BaseVersionID: nil,
				SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
			}, func(r *http.Request) (any, error) {
				payload, err := srv.DecodeCreateChangeRequestRequest(nil, skillsRequestDecoder)(r)
				if err != nil {
					return nil, err
				}
				return payload.Files, nil
			})
			approve := encodeThenDecode(t, srv.ApproveSuggestionSkillsPath(), cli.EncodeApproveSuggestionRequest(goahttp.RequestEncoder), &gen.ApproveSuggestionPayload{
				ID: suggestionID, Content: nil, ChangeIds: nil, Files: test.files, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
			}, func(r *http.Request) (any, error) {
				payload, err := srv.DecodeApproveSuggestionRequest(nil, skillsRequestDecoder)(r)
				if err != nil {
					return nil, err
				}
				return payload.Files, nil
			})
			create := encodeThenDecode(t, srv.CreateSkillsPath(), cli.EncodeCreateRequest(goahttp.RequestEncoder), &gen.CreatePayload{
				Content: "---\nname: x\n---\n", Files: test.files, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
			}, func(r *http.Request) (any, error) {
				payload, err := srv.DecodeCreateRequest(nil, skillsRequestDecoder)(r)
				if err != nil {
					return nil, err
				}
				return payload.Files, nil
			})

			for _, decoded := range []any{proposed, approve, create} {
				files, ok := decoded.([]*types.SkillFileInput)
				require.True(t, ok)
				if test.wantIn {
					require.NotNil(t, files, "an empty list reaches the service as an empty list")
					require.Empty(t, files)
				} else {
					require.Nil(t, files, "omitted files reach the service as omitted")
				}
			}
		})
	}
}

// TestGeneratedClientOmitsUnsetChangeIDs proves the Go client leaves an unset
// change_ids out of the body, since the schema does not allow null, while an
// explicit empty list still reaches the wire as [].
func TestGeneratedClientOmitsUnsetChangeIDs(t *testing.T) {
	t.Parallel()

	const suggestionID = "22222222-2222-4222-8222-222222222222"
	const changeID = "33333333-3333-4333-8333-333333333333"
	for _, test := range []struct {
		name    string
		ids     []string
		present bool
		want    string
	}{
		{name: "nil", ids: nil, present: false, want: ""},
		{name: "empty", ids: []string{}, present: true, want: `[]`},
		{name: "set", ids: []string{changeID}, present: true, want: `["` + changeID + `"]`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			outbound := httptest.NewRequest(http.MethodPost, srv.ApproveSuggestionSkillsPath(), http.NoBody)
			require.NoError(t, cli.EncodeApproveSuggestionRequest(goahttp.RequestEncoder)(outbound, &gen.ApproveSuggestionPayload{
				ID: suggestionID, Content: nil, ChangeIds: test.ids, Files: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
			}))
			body, err := io.ReadAll(outbound.Body)
			require.NoError(t, err)
			var fields map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(body, &fields))
			raw, present := fields["change_ids"]
			require.Equal(t, test.present, present)
			if test.present {
				require.JSONEq(t, test.want, string(raw))
			}
		})
	}
}

func encodeThenDecode(t *testing.T, path string, encode func(*http.Request, any) error, payload any, decode func(*http.Request) (any, error)) any {
	t.Helper()

	outbound := httptest.NewRequest(http.MethodPost, path, http.NoBody)
	require.NoError(t, encode(outbound, payload))
	body, err := io.ReadAll(outbound.Body)
	require.NoError(t, err)
	require.True(t, json.Valid(body))

	inbound := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	inbound.Header.Set("Content-Type", "application/json")
	decoded, err := decode(inbound)
	require.NoError(t, err)
	return decoded
}
