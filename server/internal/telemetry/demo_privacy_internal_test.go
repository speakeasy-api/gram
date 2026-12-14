package telemetry

import (
	"testing"

	"github.com/stretchr/testify/require"

	telem_gen "github.com/speakeasy-api/gram/server/gen/telemetry"
	"github.com/speakeasy-api/gram/server/internal/demoprivacy"
	"github.com/speakeasy-api/gram/server/internal/telemetry/repo"
)

func TestScrubLogAttributes_RemovesHiddenIdentityInFlatAndNestedShapes(t *testing.T) {
	t.Parallel()

	v := demoprivacy.NewForTest("caller-id", "caller@example.com")

	record := &telem_gen.TelemetryLogRecord{
		Attributes: map[string]any{
			"user.email":      "visitor-b@example.com",
			"user.attributes": map[string]any{"department": "Sales"},
			"gram": map[string]any{
				"auth": map[string]any{"user_id": "visitor-b"},
				"tool": map[string]any{"name": "list_pets"},
			},
		},
		ResourceAttributes: map[string]any{"user": map[string]any{"id": "visitor-b"}},
	}
	scrubLogAttributes(v, record)

	attrs, ok := record.Attributes.(map[string]any)
	require.True(t, ok)
	require.NotContains(t, attrs, "user.email")
	require.NotContains(t, attrs, "user.attributes")
	gram, ok := attrs["gram"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, gram["auth"], "user_id")
	require.Equal(t, map[string]any{"name": "list_pets"}, gram["tool"])
	resource, ok := record.ResourceAttributes.(map[string]any)
	require.True(t, ok)
	require.NotContains(t, resource["user"], "id")
}

func TestScrubLogAttributes_KeepsCallerIdentity(t *testing.T) {
	t.Parallel()

	v := demoprivacy.NewForTest("caller-id", "caller@example.com")
	record := &telem_gen.TelemetryLogRecord{
		Attributes:         map[string]any{"user.email": "Caller@example.com", "user.id": "caller-id"},
		ResourceAttributes: map[string]any{},
	}
	scrubLogAttributes(v, record)
	require.Equal(t, map[string]any{"user.email": "Caller@example.com", "user.id": "caller-id"}, record.Attributes)
}

func TestMaskAttributeFilters_RewritesOnlyIdentityPaths(t *testing.T) {
	t.Parallel()

	v := demoprivacy.NewForTest("caller-id")
	filters := maskAttributeFilters(v, []repo.AttributeFilter{
		{Path: "user.email", Op: "eq", Values: []string{"visitor-b@example.com"}},
		{Path: "user.id", Op: "eq", Values: []string{"caller-id"}},
		{Path: "gram.tool.name", Op: "eq", Values: []string{"list_pets"}},
		{Path: "user.name", Op: "eq", Values: []string{"Demo Visitor"}},
		{Path: "participants", Op: "in", Values: []string{"visitor-b@example.com", "caller-id"}},
		{Path: "participants", Op: "contains", Values: []string{"visitor-b"}},
	})
	require.Equal(t, []string{hiddenIdentityFilter, "caller-id"}, filters[4].Values, "an email in a filter on a list attribute is checked")
	require.Equal(t, []string{hiddenIdentityFilter}, filters[5].Values, "a substring filter on free text matches nothing")
	require.Equal(t, []string{hiddenIdentityFilter}, filters[3].Values, "a name filter matches no person the caller may not see")
	require.Equal(t, []string{hiddenIdentityFilter}, filters[0].Values)
	require.Equal(t, []string{"caller-id"}, filters[1].Values)
	require.Equal(t, []string{"list_pets"}, filters[2].Values)
}

func TestScrubLogAttributes_TreatsNamesAsProfileOfTheRecordedIdentity(t *testing.T) {
	t.Parallel()

	v := demoprivacy.NewForTest("caller-id")

	owned := &telem_gen.TelemetryLogRecord{
		Attributes:         map[string]any{"user.id": "caller-id", "user.name": "Demo Caller"},
		ResourceAttributes: map[string]any{},
	}
	scrubLogAttributes(v, owned)
	require.Equal(t, map[string]any{"user.id": "caller-id", "user.name": "Demo Caller"}, owned.Attributes)

	nameOnly := &telem_gen.TelemetryLogRecord{
		Attributes:         map[string]any{"user.name": "Someone Else", "gram.tool.name": "list_pets"},
		ResourceAttributes: map[string]any{},
	}
	scrubLogAttributes(v, nameOnly)
	require.Equal(t, map[string]any{"gram.tool.name": "list_pets"}, nameOnly.Attributes)
}

func TestScrubLogAttributes_RemovesNativeAccountIdentifiers(t *testing.T) {
	t.Parallel()

	v := demoprivacy.NewForTest("caller-id")
	record := &telem_gen.TelemetryLogRecord{
		Attributes:         map[string]any{"user.account_uuid": "visitor-account"},
		ResourceAttributes: map[string]any{"user": map[string]any{"account_id": "visitor-account"}},
	}
	scrubLogAttributes(v, record)
	require.Empty(t, record.Attributes)
	require.Equal(t, map[string]any{"user": map[string]any{}}, record.ResourceAttributes)
}

func TestRedactQueryRows_RemovesHiddenGroupsBeforeTopGroupsAreChosen(t *testing.T) {
	t.Parallel()

	v := demoprivacy.NewForTest("member@demo.example")
	rows := []repo.AttributeMetricsRow{
		{GroupValue: "visitor-b@example.com"},
		{GroupValue: "visitor-laptop.local"},
		{GroupValue: "member@demo.example", DimensionValues: map[string][]string{
			"email":    {"member@demo.example", "visitor-b@example.com"},
			"hostname": {"member-laptop.local"},
			"model":    {"claude"},
		}},
		{GroupValue: ""},
	}
	series := []repo.AttributeMetricsTimePoint{{GroupValue: "visitor-b@example.com"}, {GroupValue: "member@demo.example"}}

	table, points := redactQueryRows(v, "email", rows, series)
	groups := make([]string, 0, len(table))
	for _, r := range table {
		groups = append(groups, r.GroupValue)
	}
	require.Equal(t, []string{"member@demo.example", ""}, groups)
	require.Len(t, points, 1)
	require.Equal(t, []string{"member@demo.example"}, table[0].DimensionValues["email"])
	require.Empty(t, table[0].DimensionValues["hostname"])
	require.Equal(t, []string{"claude"}, table[0].DimensionValues["model"])

	byHost, _ := redactQueryRows(v, "hostname", []repo.AttributeMetricsRow{{GroupValue: "member-laptop.local"}, {GroupValue: ""}}, nil)
	require.Len(t, byHost, 1)
}

func TestScrubLogAttributes_RemovesDeviceIdentifiers(t *testing.T) {
	t.Parallel()

	v := demoprivacy.NewForTest("caller-id")
	record := &telem_gen.TelemetryLogRecord{
		Attributes:         map[string]any{"gram.hook.hostname": "visitor-laptop", "gram.device_id": "claude-device", "user.id": "caller-id"},
		ResourceAttributes: map[string]any{"host": map[string]any{"name": "visitor-laptop"}},
	}
	scrubLogAttributes(v, record)
	require.Equal(t, map[string]any{"user.id": "caller-id"}, record.Attributes)
	require.Equal(t, map[string]any{"host": map[string]any{}}, record.ResourceAttributes)

	filters := maskAttributeFilters(v, []repo.AttributeFilter{
		{Path: "gram.hook.hostname", Op: "eq", Values: []string{"visitor-laptop"}},
		{Path: "gram.device_id", Op: "eq", Values: []string{"claude-device"}},
	})
	require.Equal(t, []string{hiddenIdentityFilter}, filters[0].Values)
	require.Equal(t, []string{hiddenIdentityFilter}, filters[1].Values)
}

func TestScrubLogAttributes_RemovesProviderIdentities(t *testing.T) {
	t.Parallel()

	v := demoprivacy.NewForTest("caller-id")
	record := &telem_gen.TelemetryLogRecord{
		Attributes: map[string]any{
			"user.email":               "visitor@example.test",
			"gram.litellm.user_email":  "visitor@example.test",
			"gram.litellm.user_id":     "provider-user",
			"gram.litellm.end_user_id": "provider-end-user",
			"gram.vendor.owner_email":  "visitor@example.test",
		},
		ResourceAttributes: map[string]any{},
	}
	scrubLogAttributes(v, record)
	require.Empty(t, record.Attributes)

	require.True(t, isIdentityAttributePath("gram.litellm.end_user_id"))
	require.False(t, isIdentityAttributePath("gram.tool.name"))
	require.False(t, isIdentityAttributePath("gram.org.creator_email_domain"))
}

func TestScrubLogAttributes_ClassifiesNonStringIdentityValues(t *testing.T) {
	t.Parallel()

	v := demoprivacy.NewForTest("caller-id")
	record := &telem_gen.TelemetryLogRecord{
		Attributes:         map[string]any{"gram.tool.name": "list_pets"},
		ResourceAttributes: map[string]any{"user.account_id": float64(12345), "gram.litellm.end_user_id": []any{"provider-end-user"}},
	}
	scrubLogAttributes(v, record)
	require.Empty(t, record.ResourceAttributes)
	require.Equal(t, map[string]any{"gram.tool.name": "list_pets"}, record.Attributes)
}

func TestScrubLogAttributes_HandlesStructuredValues(t *testing.T) {
	t.Parallel()

	v := demoprivacy.NewForTest("caller-id")
	record := &telem_gen.TelemetryLogRecord{
		Attributes: map[string]any{
			"participants": []any{map[string]any{"user_email": "visitor@example.test", "role": "user"}},
		},
		ResourceAttributes: map[string]any{"user.account_id": map[string]any{"value": "visitor-account"}},
	}
	scrubLogAttributes(v, record)
	require.Empty(t, record.ResourceAttributes)
	require.Equal(t, map[string]any{"participants": []any{map[string]any{"role": "user"}}}, record.Attributes)
}

func TestScrubLogAttributes_RedactsHiddenEmailsInFreeText(t *testing.T) {
	t.Parallel()

	v := demoprivacy.NewForTest("caller-id", "member@demo.example")
	record := &telem_gen.TelemetryLogRecord{
		Attributes: map[string]any{
			"gram.chat.participant_list": "visitor-b@example.com, member@demo.example",
			"notes":                      []any{"cc visitor-b@example.com"},
		},
		ResourceAttributes: map[string]any{},
	}
	scrubLogAttributes(v, record)
	require.Equal(t, map[string]any{
		"gram.chat.participant_list": "[hidden], member@demo.example",
		"notes":                      []any{"cc [hidden]"},
	}, record.Attributes)
}
