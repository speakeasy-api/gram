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

			addVersion := encodeThenDecode(t, srv.AddVersionSkillsPath(), cli.EncodeAddVersionRequest(goahttp.RequestEncoder), &gen.AddVersionPayload{
				ID: skillID, Content: "---\nname: x\n---\n", Files: test.files,
				DerivedFromVersionID: nil, ExpectedLatestVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
			}, func(r *http.Request) (any, error) {
				payload, err := srv.DecodeAddVersionRequest(nil, skillsRequestDecoder)(r)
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

			for _, decoded := range []any{addVersion, approve, create} {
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
