package catalogue

import (
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

const editsBaseRecord = `{
  "server": {
    "name": "com.example/mcp",
    "version": "1.0.0",
    "description": "Example's hosted MCP server.",
    "remotes": [{"type": "streamable-http", "url": "https://mcp.example.com/mcp"}]
  },
  "_meta": {"com.speakeasy.ai/catalog": {"authSetup": "automatic", "supportsDcr": true}}
}`

func editsFS(record string) fstest.MapFS {
	return fstest.MapFS{"com.example/mcp/versions/1.0.0.json": {Data: []byte(record)}}
}

func TestCheckEdits(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		head string
		want []string
	}{
		{
			name: "reformatted and reordered",
			head: `{"_meta":{"com.speakeasy.ai/catalog":{"supportsDcr":true,"authSetup":"automatic"}},"server":{"remotes":[{"url":"https://mcp.example.com/mcp","type":"streamable-http"}],"description":"Example's hosted MCP server.","version":"1.0.0","name":"com.example/mcp"}}`,
		},
		{
			name: "inconsequential field changed",
			head: `{"server":{"name":"com.example/mcp","version":"1.0.0","description":"New words.","title":"Example","remotes":[{"type":"streamable-http","url":"https://mcp.example.com/mcp"}]},"_meta":{"com.speakeasy.ai/catalog":{"authSetup":"automatic","supportsDcr":true},"com.speakeasy.ai/okta":{"oinNames":["example"]}}}`,
		},
		{
			name: "endpoint changed",
			head: `{"server":{"name":"com.example/mcp","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.com/v2"}]},"_meta":{"com.speakeasy.ai/catalog":{"authSetup":"automatic","supportsDcr":true}}}`,
			want: []string{"com.example/mcp/versions/1.0.0.json: server.remotes changed in place"},
		},
		{
			name: "auth fields added and removed",
			head: `{"server":{"name":"com.example/mcp","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.com/mcp"}]},"_meta":{"com.speakeasy.ai/catalog":{"authSetup":"automatic","supportsCimd":true}}}`,
			want: []string{"com.example/mcp/versions/1.0.0.json: supportsDcr, supportsCimd changed in place"},
		},
		{
			name: "catalog metadata removed",
			head: `{"server":{"name":"com.example/mcp","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.com/mcp"}]}}`,
			want: []string{"com.example/mcp/versions/1.0.0.json: supportsDcr, authSetup changed in place"},
		},
		{
			name: "malformed head",
			head: `[]`,
			want: []string{"com.example/mcp/versions/1.0.0.json: decode record"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			problems, err := CheckEdits(editsFS(editsBaseRecord), editsFS(tt.head))
			require.NoError(t, err)
			require.Len(t, problems, len(tt.want))
			for i, want := range tt.want {
				require.ErrorContains(t, problems[i], want)
			}
		})
	}
}

func TestCheckEditsIgnoresFilesInOneTree(t *testing.T) {
	t.Parallel()
	head := editsFS(editsBaseRecord)
	head["com.example/mcp/versions/2.0.0.json"] = &fstest.MapFile{Data: []byte(`{"server":{"remotes":[{"url":"https://mcp.example.com/v2"}]}}`)}
	base := editsFS(editsBaseRecord)
	base["com.example/old/versions/1.0.0.json"] = &fstest.MapFile{Data: []byte(editsBaseRecord)}

	problems, err := CheckEdits(base, head)
	require.NoError(t, err)
	require.Empty(t, problems)

	problems, err = CheckEdits(fstest.MapFS{}, head)
	require.NoError(t, err)
	require.Empty(t, problems)
}

func TestEmbeddedCatalogueHasNoEditsAgainstItself(t *testing.T) {
	t.Parallel()
	sub, err := fs.Sub(embedded, entriesDir)
	require.NoError(t, err)
	problems, err := CheckEdits(sub, sub)
	require.NoError(t, err)
	require.Empty(t, problems)
}
