package platformmcp

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// hostileRouteValues are route values a tool's arguments or result can carry
// that are not a single dashboard path segment.
var hostileRouteValues = []string{
	"../admin",
	"..",
	".",
	"%2e%2e",
	"%2E%2E",
	"%2e%2e%2fadmin",
	"%252e%252e",
	".%2e",
	"a/b",
	"a\\b",
	"..\\admin",
	"/admin",
	"?x",
	"#y",
	"crm?x=1#y",
}

func decodeCardObject(t *testing.T, raw string) jsonObject {
	t.Helper()
	decoded, err := decodeOrderedJSON([]byte(raw))
	require.NoError(t, err)
	object, _ := decoded.(jsonObject)
	return object
}

// requireLinkUnder asserts the link stays on the dashboard origin, carries no
// query or fragment, has no segment a browser resolves as "." or "..", and
// keeps its path under prefix.
func requireLinkUnder(t *testing.T, action *cardAction, prefix string, msgAndArgs ...any) {
	t.Helper()
	if action == nil {
		return
	}
	parsed, err := url.Parse(action.URL)
	require.NoError(t, err, msgAndArgs...)
	require.Equal(t, "https", parsed.Scheme, msgAndArgs...)
	require.Equal(t, "app.example.test", parsed.Host, msgAndArgs...)
	require.Empty(t, parsed.RawQuery, msgAndArgs...)
	require.Empty(t, parsed.Fragment, msgAndArgs...)
	require.False(t, parsed.ForceQuery, msgAndArgs...)
	escaped := parsed.EscapedPath()
	for segment := range strings.SplitSeq(strings.TrimPrefix(escaped, "/"), "/") {
		decoded, err := url.PathUnescape(segment)
		require.NoError(t, err, msgAndArgs...)
		require.NotEqual(t, ".", decoded, msgAndArgs...)
		require.NotEqual(t, "..", decoded, msgAndArgs...)
		require.NotContains(t, decoded, "\\", msgAndArgs...)
	}
	require.True(t, escaped == prefix || strings.HasPrefix(escaped, prefix+"/"), "link %q is not under %q: %v", action.URL, prefix, msgAndArgs)
}

func TestCardLinksEscapeRouteValues(t *testing.T) {
	t.Parallel()

	dashboard, err := url.Parse("https://app.example.test")
	require.NoError(t, err)
	links := cardLinks{dashboardURL: dashboard, serverURL: nil, projectSlug: nil}
	ctx := linkContext("acme")

	for _, value := range []string{"../admin", "..", "%2e%2e", "%252e%252e", "a/b", "a\\b", "/admin"} {
		input := decodeCardObject(t, `{"project_slug":"support"}`)
		input = append(input, jsonField{Key: "mcp_id", Value: value})
		link := links.link(ctx, cardTools["get_mcp_readiness"], decodeCardObject(t, `{"state":"ready"}`), input)
		require.NotNil(t, link, value)
		require.Equal(t, "https://app.example.test/acme/projects/support/mcp", link.URL, "an invalid MCP server segment %q falls back to the section index", value)
		require.Equal(t, "Open MCP servers", link.Label, value)
	}

	for value, want := range map[string]string{
		"?x": "https://app.example.test/acme/projects/support/mcp/%3Fx",
		"#y": "https://app.example.test/acme/projects/support/mcp/%23y",
	} {
		input := decodeCardObject(t, `{"project_slug":"support"}`)
		input = append(input, jsonField{Key: "mcp_id", Value: value})
		link := links.link(ctx, cardTools["get_mcp_readiness"], decodeCardObject(t, `{"state":"ready"}`), input)
		require.NotNil(t, link, value)
		require.Equal(t, want, link.URL, "%q is escaped inside one path segment", value)
	}

	// A project slug that is not one segment leaves no link: the section
	// index also needs the project.
	for _, value := range []string{"../admin", "%2e%2e", "a/b"} {
		input := decodeCardObject(t, `{"mcp_id":"crm"}`)
		input = append(input, jsonField{Key: "project_slug", Value: value})
		require.Nil(t, links.link(ctx, cardTools["get_mcp_readiness"], decodeCardObject(t, `{"state":"ready"}`), input), value)
	}

	// The organization slug comes from the session, but is a segment too.
	require.Nil(t, links.link(linkContext(".."), cardTools["list_access_roles"], decodeCardObject(t, `{"roles":[]}`), nil))
	require.Nil(t, links.link(linkContext("a/b"), cardTools["list_access_roles"], decodeCardObject(t, `{"roles":[]}`), nil))
}

func TestCardLinksRejectDashboardPathsOutsideTheProject(t *testing.T) {
	t.Parallel()

	dashboard, err := url.Parse("https://app.example.test")
	require.NoError(t, err)
	links := cardLinks{dashboardURL: dashboard, serverURL: nil, projectSlug: nil}
	ctx := linkContext("acme")

	for _, path := range []string{
		"/acme/projects/support/dashboards/%2e%2e/%2e%2e/%2e%2e/admin",
		"/acme/projects/support/dashboards/%2E%2E",
		"/acme/projects/support/dashboards/%252e%252e",
		"/acme/projects/../../admin",
		"/acme/projects/support/dashboards/d-1\\..\\..\\admin",
		"/acme/projects/support/dashboards//d-1",
		"/acme/projects/",
		"/acme/projects",
		"/acme/projects/support/dashboards/d-1/",
		"acme/projects/support/dashboards/d-1",
		"//evil.example/acme/projects/support",
	} {
		object := decodeCardObject(t, `{"project_slug":"support"}`)
		object = append(object, jsonField{Key: "dashboard_path", Value: path})
		link := links.link(ctx, cardTools["get_dashboard"], object, nil)
		require.NotNil(t, link, path)
		require.Equal(t, "https://app.example.test/acme/projects/support/dashboards", link.URL, "dashboard path %q falls back to the dashboards index", path)
	}

	object := decodeCardObject(t, `{"project_slug":"support"}`)
	object = append(object, jsonField{Key: "dashboard_path", Value: "/acme/projects/support/dashboards/d-1?x#y"})
	link := links.link(ctx, cardTools["get_dashboard"], object, nil)
	require.NotNil(t, link)
	require.Equal(t, "https://app.example.test/acme/projects/support/dashboards/d-1%3Fx%23y", link.URL)

	nested := links.link(ctx, cardTools["save_dashboard"], decodeCardObject(t, `{"current":{"dashboard_path":"/acme/projects/support/dashboards/d-2"}}`), nil)
	require.NotNil(t, nested)
	require.Equal(t, "https://app.example.test/acme/projects/support/dashboards/d-2", nested.URL)

	builtIn := links.link(ctx, cardTools["get_dashboard"], decodeCardObject(t, `{"dashboard_path":"/acme/projects/support/insights"}`), nil)
	require.NotNil(t, builtIn)
	require.Equal(t, "https://app.example.test/acme/projects/support/insights", builtIn.URL)
}

// Every carded route keeps a hostile route value inside its own page or
// section index, whichever argument key carries it.
func TestEveryCardRouteKeepsHostileValuesUnderItsPrefix(t *testing.T) {
	t.Parallel()

	dashboard, err := url.Parse("https://app.example.test")
	require.NoError(t, err)
	links := cardLinks{dashboardURL: dashboard, serverURL: nil, projectSlug: nil}
	ctx := linkContext("acme")

	checked := 0
	for name, spec := range cardTools {
		head, _, hasParam := strings.Cut(spec.route, "/{")
		if !hasParam {
			continue
		}
		scope, rest, _ := strings.Cut(head, "/")
		prefix := "/acme"
		if scope == "P" {
			prefix += "/projects/support"
		}
		if rest != "" {
			prefix += "/" + rest
		}
		for segment := range strings.SplitSeq(spec.route, "/") {
			param, ok := strings.CutPrefix(segment, "{")
			if !ok {
				continue
			}
			for _, key := range cardRouteParams[strings.TrimSuffix(param, "}")].exact {
				for _, value := range hostileRouteValues {
					input := decodeCardObject(t, `{"project_slug":"support"}`)
					input = append(input, jsonField{Key: key, Value: value})
					link := links.link(ctx, spec, decodeCardObject(t, `{}`), input)
					requireLinkUnder(t, link, prefix, name, key, value)
					checked++
				}
			}
		}
	}
	require.Positive(t, checked)
}

func TestCardLinksKeepValidRouteValues(t *testing.T) {
	t.Parallel()

	dashboard, err := url.Parse("https://app.example.test/base/")
	require.NoError(t, err)
	links := cardLinks{dashboardURL: dashboard, serverURL: nil, projectSlug: nil}
	ctx := linkContext("acme")

	for _, tc := range []struct {
		tool, object, input, want string
	}{
		{tool: "get_mcp_readiness", object: `{"state":"ready"}`, input: `{"project_slug":"support","mcp_id":"00000000-0000-0000-0000-000000000001"}`, want: "https://app.example.test/base/acme/projects/support/mcp/00000000-0000-0000-0000-000000000001"},
		{tool: "attach_platform_mcp_identity_provider", object: `{}`, input: `{"project_slug":"support","mcp_slug":"crm-tools"}`, want: "https://app.example.test/base/acme/projects/support/mcp/crm-tools/settings"},
		{tool: "redeploy_deployment", object: `{"deployment_id":"d-1"}`, input: `{"project_slug":"support"}`, want: "https://app.example.test/base/acme/projects/support/deployments/d-1"},
		{tool: "create_gateway", object: `{"gateway":{"id":"g-1"}}`, input: `{"project_slug":"support"}`, want: "https://app.example.test/base/acme/projects/support/mcp/gateway/g-1"},
		{tool: operationGetDeviceProfile, object: `{"profile_id":"dp-1"}`, input: `{}`, want: "https://app.example.test/base/acme/device-profiles/dp-1"},
		{tool: "set_assistant_reasoning_effort", object: `{"assistant_id":"a-1"}`, input: `{"project_slug":"support"}`, want: "https://app.example.test/base/acme/projects/support/assistants/a-1"},
		{tool: "list_projects", object: `{"projects":[]}`, input: `{}`, want: "https://app.example.test/base/acme"},
		{tool: "get_dashboard", object: `{"dashboard_path":"/acme/projects/support/dashboards/d-1"}`, input: `{}`, want: "https://app.example.test/base/acme/projects/support/dashboards/d-1"},
	} {
		link := links.link(ctx, cardTools[tc.tool], decodeCardObject(t, tc.object), decodeCardObject(t, tc.input))
		require.NotNil(t, link, tc.tool)
		require.Equal(t, tc.want, link.URL, tc.tool)
	}
}
