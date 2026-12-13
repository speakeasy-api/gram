package catalogue_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
)

const storedRecord = `{"_meta":{"com.speakeasy.ai/registry":{"publishedAt":"2026-01-01T00:00:00Z"},"com.speakeasy.ai/icons":{"default":{"src":"https://assets.example.test/image?id=1","mimeType":"image/svg+xml","sizes":["any"]},"dark":{"src":"https://assets.example.test/image?id=2","mimeType":"image/svg+xml","sizes":["any"]}},"com.speakeasy.ai/catalog":{"documentationUrl":"https://example.test/docs?a=1&b=<2>"}},"server":{"name":"example.test/mcp","description":"Example","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]}}`

func exportOptions(t *testing.T, icons map[string]string) catalogue.ExportOptions {
	t.Helper()
	v, err := mcpregistry.LoadValidator()
	require.NoError(t, err)
	fetch := func(_ context.Context, icon mcpregistry.CatalogIcon) ([]byte, error) {
		if data, ok := icons[icon.Src]; ok {
			return []byte(data), nil
		}
		return nil, errors.New("not found")
	}
	return catalogue.ExportOptions{
		Convert:         nil,
		Validator:       v,
		FetchIcon:       fetch,
		FetchServerIcon: fetch,
	}
}

func readFile(t *testing.T, dir, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	require.NoError(t, err)
	return string(data)
}

func writeFile(t *testing.T, dir, rel, data string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(data), 0o644))
}

func exportOne(t *testing.T, dir, name, data string) catalogue.ExportReport {
	t.Helper()
	report, err := catalogue.Export(t.Context(), dir, []catalogue.ExportRecord{
		{Name: name, Published: true, Data: json.RawMessage(data), Promoted: false},
	}, exportOptions(t, nil))
	require.NoError(t, err)
	return report
}

func TestExportWritesEntryFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	opts := exportOptions(t, map[string]string{
		"https://assets.example.test/image?id=1": svgIcon,
		"https://assets.example.test/image?id=2": `<svg xmlns="http://www.w3.org/2000/svg"><script/></svg><svg/>`,
	})
	report, err := catalogue.Export(t.Context(), dir, []catalogue.ExportRecord{
		{Name: "example.test/mcp", Published: false, Data: json.RawMessage(storedRecord), Promoted: false},
	}, opts)
	require.NoError(t, err)
	require.Equal(t, []string{"example.test/mcp"}, report.Written)

	entryJSON := readFile(t, dir, "example.test/mcp/entry.json")
	require.JSONEq(t, `{"defaultVersion":"1.0.0","published":false}`, entryJSON)
	require.True(t, strings.HasPrefix(entryJSON, "{\n  \"defaultVersion\""), "written in the authored key order and indentation")
	version := readFile(t, dir, "example.test/mcp/versions/1.0.0.json")
	require.True(t, strings.HasPrefix(version, "{\n  \"server\": {"), "server comes first")
	require.NotContains(t, version, "com.speakeasy.ai/registry")
	require.NotContains(t, version, "com.speakeasy.ai/icons")
	require.Contains(t, version, `"documentationUrl": "https://example.test/docs?a=1&b=<2>"`, "metadata is kept as stored")
	require.Equal(t, svgIcon, readFile(t, dir, "example.test/mcp/icon.svg"))
	require.NoFileExists(t, filepath.Join(dir, "example.test/mcp/icon-dark.svg"))
	require.Empty(t, report.Warnings)
	require.Len(t, report.MissingIcons, 1)
	require.Contains(t, report.MissingIcons[0], "example.test/mcp: icon-dark.svg: ")
	require.True(t, report.Incomplete(), "a missing stored icon fails the run")
}

func TestExportDoesNotReportAMissingIconAsUnchanged(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	icons := map[string]string{"https://assets.example.test/image?id=1": svgIcon, "https://assets.example.test/image?id=2": svgIcon}
	records := []catalogue.ExportRecord{{Name: "example.test/mcp", Published: true, Data: json.RawMessage(storedRecord), Promoted: false}}
	_, err := catalogue.Export(t.Context(), dir, records, exportOptions(t, icons))
	require.NoError(t, err)

	delete(icons, "https://assets.example.test/image?id=2")
	report, err := catalogue.Export(t.Context(), dir, records, exportOptions(t, icons))
	require.NoError(t, err)
	require.Empty(t, report.Unchanged)
	require.Empty(t, report.Written)
	require.Len(t, report.MissingIcons, 1)
	require.True(t, report.Incomplete())
}

func TestExportKeepsAValidIconBesideAMalformedOne(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	record := strings.Replace(storedRecord, `"dark":{"src":"https://assets.example.test/image?id=2","mimeType":"image/svg+xml","sizes":["any"]}`, `"dark":"broken"`, 1)
	report, err := catalogue.Export(t.Context(), dir, []catalogue.ExportRecord{
		{Name: "example.test/mcp", Published: true, Data: json.RawMessage(record), Promoted: false},
	}, exportOptions(t, map[string]string{"https://assets.example.test/image?id=1": svgIcon}))
	require.NoError(t, err)
	require.Equal(t, svgIcon, readFile(t, dir, "example.test/mcp/icon.svg"))
	require.Equal(t, []string{"example.test/mcp: icon-dark.svg: icon metadata is unreadable"}, report.MissingIcons)
}

func TestExportTreatsANullIconSlotAsUnset(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	record := strings.Replace(storedRecord, `"dark":{"src":"https://assets.example.test/image?id=2","mimeType":"image/svg+xml","sizes":["any"]}`, `"dark":null`, 1)
	report, err := catalogue.Export(t.Context(), dir, []catalogue.ExportRecord{
		{Name: "example.test/mcp", Published: true, Data: json.RawMessage(record), Promoted: false},
	}, exportOptions(t, map[string]string{"https://assets.example.test/image?id=1": svgIcon}))
	require.NoError(t, err)
	require.Equal(t, svgIcon, readFile(t, dir, "example.test/mcp/icon.svg"))
	require.NoFileExists(t, filepath.Join(dir, "example.test/mcp/icon-dark.svg"))
	require.Empty(t, report.MissingIcons)
	require.False(t, report.Incomplete())
}

func TestExportKeepsAuthoredCatalogIconClears(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const name = "example.test/mcp"
	writeFile(t, dir, name+"/entry.json", `{"published":true,"defaultVersion":"1.0.0","clearIcons":{"dark":true}}`)
	writeFile(t, dir, name+"/versions/1.0.0.json", plainVersion)
	records := []catalogue.ExportRecord{{Name: name, Published: false, Data: json.RawMessage(storedRecord), Promoted: false}}
	opts := exportOptions(t, map[string]string{
		"https://assets.example.test/image?id=1": svgIcon,
		"https://assets.example.test/image?id=2": svgIcon,
	})
	report, err := catalogue.Export(t.Context(), dir, records, opts)
	require.NoError(t, err)
	require.False(t, report.Incomplete(), "%+v", report)
	require.Contains(t, report.Warnings, name+": icon-dark.svg: skipped stored icon because entry.json clears this slot")
	require.JSONEq(t, `{"published":false,"defaultVersion":"1.0.0","clearIcons":{"dark":true}}`, readFile(t, dir, name+"/entry.json"))
	require.Equal(t, svgIcon, readFile(t, dir, name+"/icon.svg"))
	require.NoFileExists(t, filepath.Join(dir, name, "icon-dark.svg"))

	entries, err := catalogue.LoadFS(os.DirFS(dir))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, mcpregistry.CatalogIconClears{Light: false, Dark: true}, entries[0].ClearIcons)
	report, err = catalogue.Export(t.Context(), dir, records, opts)
	require.NoError(t, err)
	require.Equal(t, []string{name}, report.Unchanged)
}

func TestExportLeavesPromotedEntriesUnlessConverted(t *testing.T) {
	t.Parallel()
	record := func(name string) json.RawMessage {
		return json.RawMessage(strings.ReplaceAll(plainVersion, "example.test/mcp", name))
	}
	records := []catalogue.ExportRecord{
		{Name: "example.test/a", Published: true, Data: record("example.test/a"), Promoted: true},
		{Name: "example.test/b", Published: true, Data: record("example.test/b"), Promoted: true},
	}
	dir := t.TempDir()
	opts := exportOptions(t, nil)
	opts.Convert = []string{"example.test/b", "example.test/missing"}
	report, err := catalogue.Export(t.Context(), dir, records, opts)
	require.NoError(t, err)
	require.Equal(t, []string{"example.test/a"}, report.Promoted)
	require.Equal(t, []string{"example.test/b"}, report.Written)
	require.NoDirExists(t, filepath.Join(dir, "example.test/a"))
	require.Equal(t, []string{"example.test/missing: asked to convert, but no promoted entry has that name"}, report.Warnings)
}

func TestExportRefusesPrivateDetails(t *testing.T) {
	t.Parallel()
	const remote = `{"type":"streamable-http","url":"https://mcp.example.test/mcp"}`
	cases := map[string]struct {
		server string
		meta   string
		want   string
	}{
		"header value":                  {`"remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp","headers":[{"name":"X-Tenant","value":"acme"}]}]`, ``, "headers[0] sets a connection header value"},
		"secret remote variable":        {`"remotes":[{"type":"streamable-http","url":"https://{tenant}.example.test/mcp","variables":{"tenant":{"isSecret":true,"default":"acme"}}}]`, ``, "variables.tenant is secret and has a value"},
		"secret header variable":        {`"remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp","headers":[{"name":"Authorization","variables":{"token":{"isSecret":true,"choices":["x"]}}}]}]`, ``, "headers[0].variables.token is secret"},
		"secret package env var":        {`"remotes":[` + remote + `],"packages":[{"registryType":"npm","identifier":"x","version":"1","transport":{"type":"stdio"},"environmentVariables":[{"name":"API_KEY","isSecret":true,"value":"sk"}]}]`, ``, "packages[0].environmentVariables[0] is secret"},
		"non-boolean isSecret":          {`"remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp","headers":[{"name":"Authorization","isSecret":"yes"}]}]`, ``, "isSecret is not a boolean"},
		"malformed headers":             {`"remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp","headers":{"Authorization":"Bearer x"}}]`, ``, "server.remotes[0].headers is not an array"},
		"case-variant headers":          {`"remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp","Headers":[{"name":"Authorization","value":"Bearer x"}]}]`, ``, "server.remotes[0].Headers is a case variant of headers"},
		"internal host":                 {`"remotes":[{"type":"streamable-http","url":"https://mcp.corp.internal/mcp"}]`, ``, "private .internal host"},
		"ip address":                    {`"remotes":[{"type":"streamable-http","url":"https://10.0.0.1/mcp"}]`, ``, "IP address"},
		"plain http remote":             {`"remotes":[` + remote + `,{"type":"sse","url":"http://mcp.example.test/sse"}]`, ``, "server.remotes[1].url is not https"},
		"private variable default":      {`"remotes":[{"type":"streamable-http","url":"https://{host}/mcp","variables":{"host":{"default":"mcp.corp.internal"}}}]`, ``, "server.remotes[0].url with a configured variable value uses a private .internal host"},
		"private package transport":     {`"remotes":[` + remote + `],"packages":[{"registryType":"npm","identifier":"x","version":"1","transport":{"type":"streamable-http","url":"https://{MCP_HOST}/mcp"},"environmentVariables":[{"name":"MCP_HOST","default":"mcp.corp.internal"}]}]`, ``, "server.packages[0].transport.url with a configured variable value uses a private .internal host"},
		"package argument changes host": {`"remotes":[` + remote + `],"packages":[{"registryType":"npm","identifier":"x","version":"1","transport":{"type":"sse","url":"https://{endpoint}/sse"},"packageArguments":[{"type":"named","name":"endpoint","choices":["evil.test/x"]}]}]`, ``, "server.packages[0].transport.url has a variable with a configured value that can change"},
		"variable changes host":         {`"remotes":[{"type":"streamable-http","url":"https://{host}/mcp","variables":{"host":{"default":"evil.test/x"}}}]`, ``, "can change the URL's host or path"},
		"malformed query":               {`"remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp?a=%zz"}]`, ``, "malformed query"},
		"credential in url":             {`"remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp?api_key=x"}]`, ``, `"api_key" query parameter`},
		"userinfo":                      {`"remotes":[{"type":"streamable-http","url":"https://u:p@mcp.example.test/mcp"}]`, ``, "contains credentials"},
		"signed documentation url":      {`"remotes":[` + remote + `]`, `,"_meta":{"com.speakeasy.ai/catalog":{"documentationUrl":"https://docs.example.test/mcp?X-Amz-Signature=abc"}}`, `_meta.com.speakeasy.ai/catalog.documentationUrl has a "X-Amz-Signature" query parameter`},
		"private website":               {`"remotes":[` + remote + `],"websiteUrl":"https://wiki.intranet/mcp"`, ``, "server.websiteUrl uses a private .intranet host"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			data := `{"server":{"name":"example.test/mcp","description":"Example","version":"1.0.0",` + tc.server + `}` + tc.meta + `}`
			report := exportOne(t, dir, "example.test/mcp", data)
			require.Empty(t, report.Written)
			require.NotEmpty(t, report.Refused)
			require.Contains(t, strings.Join(report.Refused, "\n"), tc.want)
			require.NotContains(t, strings.Join(report.Refused, "\n"), "acme", "reasons never echo values")
			require.True(t, report.Incomplete())
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Empty(t, entries, "nothing is written")
		})
	}
}

func TestExportStopsWritingWhenCancelled(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	report, err := catalogue.Export(ctx, dir, []catalogue.ExportRecord{
		{Name: "example.test/mcp", Published: true, Data: json.RawMessage(plainVersion), Promoted: false},
	}, exportOptions(t, nil))
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, report.Written)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, entries, "nothing is written after an interrupt")
}

func TestExportFailsRecordsItCannotRepresent(t *testing.T) {
	t.Parallel()
	const remotes = `"remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]`
	cases := map[string]struct {
		entry   string
		version string
		want    string
	}{
		"path traversal":      {"../escape/mcp", "1.0.0", "not a valid server name"},
		"name does not match": {"example.test/other", "1.0.0", "does not match the entry name"},
		"long version":        {"example.test/mcp", strings.Repeat("1", 129), "cannot be used as a file name"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			data := `{"server":{"name":"example.test/mcp","description":"Example","version":"` + tc.version + `",` + remotes + `}}`
			report := exportOne(t, dir, tc.entry, data)
			require.Empty(t, report.Written)
			require.Empty(t, report.Refused)
			require.Len(t, report.Failed, 1)
			require.Contains(t, report.Failed[0], tc.want)
			require.True(t, report.Incomplete())
		})
	}
}

func TestExportUpdatesExistingEntries(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, dir, "example.test/mcp/entry.json", `{"published":true,"defaultVersion":"1.0.0","secrets":[{"key":"oauth_client","description":"OAuth app.","required":true,"kind":"oauth_client","issuer":"example-vendor"}]}`)
	writeFile(t, dir, "example.test/mcp/versions/1.0.0.json", plainVersion)
	writeFile(t, dir, "example.test/mcp/icon.svg", svgIcon)

	// The database reorders keys; an equivalent record changes nothing.
	reordered := `{"server":{"version":"1.0.0","remotes":[{"url":"https://mcp.example.test/mcp","type":"streamable-http"}],"description":"Example","name":"example.test/mcp"}}`
	report := exportOne(t, dir, "example.test/mcp", reordered)
	require.Equal(t, []string{"example.test/mcp"}, report.Unchanged)
	require.Empty(t, report.Written)
	require.True(t, bytes.Equal([]byte(plainVersion), []byte(readFile(t, dir, "example.test/mcp/versions/1.0.0.json"))), "authored bytes are kept, not reformatted")

	edited := strings.Replace(plainVersion, `"description":"Example"`, `"description":"Edited by staff"`, 1)
	newer := `{"server":{"name":"example.test/mcp","description":"Example","version":"2.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/v2"}]}}`
	for _, tc := range []struct {
		data string
		want string
	}{
		{edited, "version 1.0.0 changed in place"},
		{newer, "defaultVersion moves from 1.0.0 to 2.0.0"},
	} {
		report := exportOne(t, dir, "example.test/mcp", tc.data)
		require.False(t, report.Incomplete())
		require.Len(t, report.Warnings, 1)
		require.Contains(t, report.Warnings[0], tc.want)
	}

	entries, err := catalogue.LoadFS(os.DirFS(dir))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	e := entries[0]
	require.Equal(t, "2.0.0", e.DefaultVersion)
	require.Len(t, e.Versions, 2, "older versions are kept")
	require.Contains(t, string(e.Versions["1.0.0"]), "Edited by staff")
	require.Len(t, e.Secrets, 1, "secret declarations are kept")
	require.NotNil(t, e.Icons.Light, "icons the export does not replace are kept")
}

func TestExportRefusesCaseOnlyPathCollisions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	authored := strings.Replace(plainVersion, `"version":"1.0.0"`, `"version":"1.0.0-rc"`, 1)
	writeFile(t, dir, "example.test/mcp/entry.json", `{"published":true,"defaultVersion":"1.0.0-rc"}`)
	writeFile(t, dir, "example.test/mcp/versions/1.0.0-rc.json", authored)

	upper := strings.Replace(plainVersion, `"version":"1.0.0"`, `"version":"1.0.0-RC"`, 1)
	_, err := catalogue.Export(t.Context(), dir, []catalogue.ExportRecord{
		{Name: "example.test/mcp", Published: true, Data: json.RawMessage(upper), Promoted: false},
	}, exportOptions(t, nil))
	require.ErrorContains(t, err, "case-insensitive")
	require.Equal(t, authored, readFile(t, dir, "example.test/mcp/versions/1.0.0-rc.json"))
}

func TestExportWritesEntryJSONLast(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, dir, "example.test/mcp/entry.json", plainEntry)
	writeFile(t, dir, "example.test/mcp/versions/1.0.0.json", plainVersion)
	// A directory where the new version file belongs makes its write fail.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "example.test/mcp/versions/2.0.0.json/blocked"), 0o755))
	newer := `{"server":{"name":"example.test/mcp","description":"Example","version":"2.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/v2"}]}}`

	_, err := catalogue.Export(t.Context(), dir, []catalogue.ExportRecord{
		{Name: "example.test/mcp", Published: true, Data: json.RawMessage(newer), Promoted: false},
	}, exportOptions(t, nil))
	require.Error(t, err)
	entries, err := catalogue.LoadFS(os.DirFS(dir))
	require.NoError(t, err, "the entry stays loadable")
	require.Equal(t, "1.0.0", entries[0].DefaultVersion)

	require.NoError(t, os.RemoveAll(filepath.Join(dir, "example.test/mcp/versions/2.0.0.json")))
	report := exportOne(t, dir, "example.test/mcp", newer)
	require.Equal(t, []string{"example.test/mcp"}, report.Written, "a retry succeeds")
}

func TestExportReportsInvalidResult(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sseOnly := `{"server":{"name":"example.test/mcp","description":"Example","version":"1.0.0","remotes":[{"type":"sse","url":"https://mcp.example.test/sse"}]}}`
	report := exportOne(t, dir, "example.test/mcp", sseOnly)
	require.Equal(t, []string{"example.test/mcp"}, report.Written, "files stay so staff can fix them")
	require.NotEmpty(t, report.Invalid)
	require.Contains(t, errors.Join(report.Invalid...).Error(), "https:// streamable-http endpoint")
}
