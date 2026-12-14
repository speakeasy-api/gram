package telemetry

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	telem_gen "github.com/speakeasy-api/gram/server/gen/telemetry"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/demoprivacy"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/telemetry/repo"
)

// hiddenIdentityFilter replaces an identity filter value that names a person
// the demo caller may not see. No telemetry row carries it, so the read
// returns what a filter on an unknown identity returns.
const hiddenIdentityFilter = "@@hidden-demo-identity@@"

// identityAttributeKeys are the log attributes whose value names a person.
// SearchLogs and the attribute filters check these against the demo rule.
var identityAttributeKeys = map[string]struct{}{
	string(attr.UserIDKey):                          {},
	string(attr.UserEmailKey):                       {},
	"user.account_uuid":                             {},
	"user.account_id":                               {},
	"enduser.id":                                    {},
	string(attr.ExternalUserIDKey):                  {},
	string(attr.AuthUserIDKey):                      {},
	string(attr.AuthUserEmailKey):                   {},
	string(attr.AuthUserExternalIDKey):              {},
	string(attr.AuthImpersonatorEmailKey):           {},
	string(attr.RequestAuthUserIDKey):               {},
	string(attr.RequestAuthUserEmailKey):            {},
	string(attr.RequestAuthUserExternalIDKey):       {},
	string(attr.AccountEmailKey):                    {},
	string(attr.AuthorizationAuthorizerUserIDKey):   {},
	string(attr.AuthorizationOwnerUserIDKey):        {},
	string(attr.AuthClientConnectionOwnerUserIDKey): {},
	string(attr.McpSessionSubjectKey):               {},
	string(attr.ExtMcpFeedbackUserIDKey):            {},
	string(attr.WorkOSUserIDKey):                    {},
	string(attr.WorkOSLinkedUserIDKey):              {},
	"enduser.email":                                 {},
	"gram.litellm.user_id":                          {},
	"gram.litellm.end_user_id":                      {},
	"gram.litellm.user_email":                       {},
	"gram.workos.directory_user_id":                 {},
	"gram.github.username":                          {},
	"gram.access.member.id":                         {},
	"gram.org.invite.email":                         {},
	"gram.workload.subject":                         {},
	"speakeasy.agent.external_user_id":              {},
	"speakeasy.agent.user_email":                    {},
	"speakeasy.mcp_connection.member_id":            {},
}

// identityAttributeNames catch identity attributes a producer adds later: an
// attribute whose last name segment is one of these, or ends in "_email" or
// "_user_id", names a person.
var identityAttributeNames = map[string]struct{}{
	"user_id":          {},
	"user_email":       {},
	"email":            {},
	"external_user_id": {},
	"end_user_id":      {},
	"username":         {},
	"account_uuid":     {},
	"account_id":       {},
}

// isIdentityAttributeKey reports whether the attribute at path names a person.
func isIdentityAttributeKey(path string) bool {
	if _, ok := identityAttributeKeys[path]; ok {
		return true
	}
	name := path[strings.LastIndex(path, ".")+1:]
	if _, ok := identityAttributeNames[name]; ok {
		return true
	}
	return strings.HasSuffix(name, "_email") || strings.HasSuffix(name, "_user_id")
}

// identityProfileKeys are the log attributes that describe the person a log
// names. They go with the identity when it is hidden.
var identityProfileKeys = map[string]struct{}{
	string(attr.UserAttributesKey): {},
	string(attr.UserGroupsKey):     {},
	"user.name":                    {},
	"user.full_name":               {},
}

// deviceAttributeKeys are the log attributes that name or identify a
// person's device. Device names and ids have no recorded owner, so in the demo organization they are
// removed from every log and a filter on them matches nothing.
var deviceAttributeKeys = map[string]struct{}{
	string(attr.HookHostnameKey):        {},
	string(attr.HostNameKey):            {},
	string(attr.DeviceIDKey):            {},
	string(attr.AgentDeviceSerialKey):   {},
	string(attr.AgentDeviceHostnameKey): {},
	"host.id":                           {},
	"device.id":                         {},
}

// identityNameKeys are the profile attributes that name a person. A log that
// carries a name but no visible identity has no established owner, so the
// name is removed with the rest of the identity.
var identityNameKeys = map[string]struct{}{
	"user.name":      {},
	"user.full_name": {},
}

// demoVisibility loads the demo identity rule for the caller. It is nil, and
// hides nothing, outside the demo organization.
func (s *Service) demoVisibility(ctx context.Context) (*demoprivacy.Visibility, error) {
	v, err := demoprivacy.Load(ctx, s.db)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error loading demo identity rule").LogError(ctx, s.logger)
	}
	return v, nil
}

// isIdentityAttributePath reports whether a filter on path tests a person's
// identity. Names count: a name predicate on a hidden person would tie them to
// the activity a filter returns.
func isIdentityAttributePath(path string) bool {
	if isIdentityAttributeKey(path) {
		return true
	}
	if _, ok := identityNameKeys[path]; ok {
		return true
	}
	if _, ok := deviceAttributeKeys[path]; ok {
		return true
	}
	return repo.IsIdentityAttributePath(path)
}

// maskIdentityFilter returns the value to filter on: the value itself, or
// hiddenIdentityFilter when it names a hidden person.
func maskIdentityFilter(v *demoprivacy.Visibility, value string) string {
	if v.Hides(value) {
		return hiddenIdentityFilter
	}
	return value
}

// visibleIdentityFilter lists the identities a search may match in the demo
// organization. It is never empty, since an empty filter matches everyone.
func visibleIdentityFilter(v *demoprivacy.Visibility) []string {
	if visible := v.Visible(); len(visible) > 0 {
		return visible
	}
	return []string{hiddenIdentityFilter}
}

// maskAttributeFilters rewrites hidden values in filters. Every value of a
// filter on an identity attribute is checked. A filter on any other attribute
// is checked for email-shaped values too: a list or object attribute can hold
// identities under keys a filter path does not name, and filters test the
// stored value before any redaction. For the same reason a substring filter
// on any other attribute matches nothing.
func maskAttributeFilters(v *demoprivacy.Visibility, filters []repo.AttributeFilter) []repo.AttributeFilter {
	if !v.Active() {
		return filters
	}
	masked := make([]repo.AttributeFilter, 0, len(filters))
	for _, f := range filters {
		identity := isIdentityAttributePath(f.Path)
		values := make([]string, 0, len(f.Values))
		for _, value := range f.Values {
			switch {
			case f.Op == "contains" && !identity:
				// A substring test reads the stored value before redaction,
				// so a fragment of a hidden email in free text would match.
				// In the demo organization substring filters on free-text
				// attributes match nothing.
				value = hiddenIdentityFilter
			case identity || strings.Contains(value, "@"):
				value = maskIdentityFilter(v, value)
			}
			values = append(values, value)
		}
		f.Values = values
		masked = append(masked, f)
	}
	return masked
}

// isIdentityUserKind reports whether a tool usage user kind keys rows by a
// person's identity.
func isIdentityUserKind(kind string) bool {
	switch kind {
	case "email", "external_user_id", "user_id":
		return true
	default:
		return false
	}
}

// maskToolUsageUserFilters rewrites hidden keys in tool usage user filters.
func maskToolUsageUserFilters(v *demoprivacy.Visibility, filters []repo.ToolUsageUserFilter) []repo.ToolUsageUserFilter {
	if !v.Active() {
		return filters
	}
	for i, f := range filters {
		if isIdentityUserKind(f.Kind) {
			filters[i].Key = maskIdentityFilter(v, f.Key)
		}
	}
	return filters
}

func hidesToolUsageUser(v *demoprivacy.Visibility, kind telem_gen.ToolUsageUserKind, key string) bool {
	return isIdentityUserKind(string(kind)) && v.Hides(key)
}

// scrubLogAttributes removes the identity of a hidden person from a log's
// attributes and resource attributes. When any identity attribute names a
// hidden person, every identity and profile attribute goes, since they all
// describe the same person.
func scrubLogAttributes(v *demoprivacy.Visibility, record *telem_gen.TelemetryLogRecord) {
	if !v.Active() || record == nil {
		return
	}
	removeAttributes(record.Attributes, "", deviceAttributeKeys)
	removeAttributes(record.ResourceAttributes, "", deviceAttributeKeys)
	// Free-text attributes can quote an email under any key.
	redactHiddenEmails(v, record.Attributes)
	redactHiddenEmails(v, record.ResourceAttributes)
	hidden, named, owned := false, false, false
	visit := func(attrs any) {
		walkAttributes(attrs, "", func(path string, value any) {
			_, isName := identityNameKeys[path]
			if !isName && !isIdentityAttributeKey(path) {
				return
			}
			// A structured value at an identity key has no owner the rule can
			// check, so it is hidden.
			if hasStructuredValue(value) {
				hidden = true
				return
			}
			// Values are classified by key, whatever their type: a producer
			// can record an id as a number or a list.
			values := attributeValueStrings(value)
			if len(values) == 0 {
				return
			}
			if isName {
				named = true
				return
			}
			for _, str := range values {
				if v.Hides(str) {
					hidden = true
				} else {
					owned = true
				}
			}
		})
	}
	visit(record.Attributes)
	visit(record.ResourceAttributes)
	if !hidden && (!named || owned) {
		return
	}
	removeIdentityAttributes(record.Attributes, "")
	removeIdentityAttributes(record.ResourceAttributes, "")
}

// emailPattern matches an email address inside free text.
var emailPattern = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)

// hiddenEmailText replaces a hidden email inside a free-text attribute.
const hiddenEmailText = "[hidden]"

// redactHiddenEmails replaces every hidden email in the string values of
// attrs, at any depth, in place.
func redactHiddenEmails(v *demoprivacy.Visibility, attrs any) {
	redact := func(value any) (any, bool) {
		str, ok := value.(string)
		if !ok || !strings.Contains(str, "@") {
			return value, false
		}
		return emailPattern.ReplaceAllStringFunc(str, func(email string) string {
			if v.Hides(email) {
				return hiddenEmailText
			}
			return email
		}), true
	}
	switch val := attrs.(type) {
	case map[string]any:
		for k, item := range val {
			if replaced, ok := redact(item); ok {
				val[k] = replaced
				continue
			}
			redactHiddenEmails(v, item)
		}
	case []any:
		for i, item := range val {
			if replaced, ok := redact(item); ok {
				val[i] = replaced
				continue
			}
			redactHiddenEmails(v, item)
		}
	}
}

// hasStructuredValue reports whether value is, or a list holds, a non-empty
// object.
func hasStructuredValue(value any) bool {
	switch val := value.(type) {
	case map[string]any:
		return len(val) > 0
	case []any:
		return slices.ContainsFunc(val, hasStructuredValue)
	default:
		return false
	}
}

// attributeValueStrings returns the non-empty scalar values of an attribute
// as strings. A nested object yields nothing: its own attributes are visited
// under their own paths.
func attributeValueStrings(value any) []string {
	switch val := value.(type) {
	case nil, map[string]any:
		return nil
	case string:
		if strings.TrimSpace(val) == "" {
			return nil
		}
		return []string{val}
	case []any:
		var out []string
		for _, item := range val {
			out = append(out, attributeValueStrings(item)...)
		}
		return out
	default:
		return []string{fmt.Sprint(val)}
	}
}

// walkAttributes calls fn for every value under attrs, with its dotted path.
// Attributes are stored flat ("user.email") or nested ({"user":{"email"}}),
// and both shapes produce the same path.
func walkAttributes(attrs any, prefix string, fn func(path string, value any)) {
	if items, ok := attrs.([]any); ok {
		// An object inside a list keeps the list's path.
		for _, item := range items {
			walkAttributes(item, prefix, fn)
		}
		return
	}
	m, ok := attrs.(map[string]any)
	if !ok {
		return
	}
	for k, value := range m {
		path := joinAttributePath(prefix, k)
		fn(path, value)
		walkAttributes(value, path, fn)
	}
}

// removeAttributes deletes every attribute whose dotted path is in keys.
func removeAttributes(attrs any, prefix string, keys map[string]struct{}) {
	if items, ok := attrs.([]any); ok {
		for _, item := range items {
			removeAttributes(item, prefix, keys)
		}
		return
	}
	m, ok := attrs.(map[string]any)
	if !ok {
		return
	}
	for k, value := range m {
		path := joinAttributePath(prefix, k)
		if _, ok := keys[path]; ok {
			delete(m, k)
			continue
		}
		removeAttributes(value, path, keys)
	}
}

func removeIdentityAttributes(attrs any, prefix string) {
	if items, ok := attrs.([]any); ok {
		for _, item := range items {
			removeIdentityAttributes(item, prefix)
		}
		return
	}
	m, ok := attrs.(map[string]any)
	if !ok {
		return
	}
	for k, value := range m {
		path := joinAttributePath(prefix, k)
		identity := isIdentityAttributeKey(path)
		_, profile := identityProfileKeys[path]
		if identity || profile || isUnderProfileKey(path) {
			delete(m, k)
			continue
		}
		removeIdentityAttributes(value, path)
	}
}

func isUnderProfileKey(path string) bool {
	for key := range identityProfileKeys {
		if strings.HasPrefix(path, key+".") {
			return true
		}
	}
	return false
}

func joinAttributePath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

func blankHiddenPtr(v *demoprivacy.Visibility, value *string) *string {
	if v.HidesPtr(value) {
		return nil
	}
	return value
}

func blankHidden(v *demoprivacy.Visibility, value string) string {
	if v.Hides(value) {
		return ""
	}
	return value
}

// redactUserSummaries drops the summaries of hidden people and blanks hidden
// identities in the accounts of the rest.
func redactUserSummaries(v *demoprivacy.Visibility, users []*telem_gen.UserSummary) []*telem_gen.UserSummary {
	if !v.Active() {
		return users
	}
	users = slices.DeleteFunc(users, func(u *telem_gen.UserSummary) bool {
		return u == nil || v.HidesAny(u.UserID, u.UserEmail)
	})
	for _, u := range users {
		u.Accounts = slices.DeleteFunc(u.Accounts, func(a *telem_gen.UserAccount) bool {
			return a == nil || v.HidesPtr(a.UserID) || v.HidesPtr(a.Email)
		})
	}
	return users
}

// redactToolUsageSummary drops the rows of hidden people from a tool usage
// summary.
func redactToolUsageSummary(v *demoprivacy.Visibility, res *telem_gen.GetToolUsageSummaryResult) {
	if !v.Active() || res == nil {
		return
	}
	res.Users = redactToolUsageUsers(v, res.Users)
	res.UserTimeSeries = redactToolUsageUserTimeSeries(v, res.UserTimeSeries)
	res.UsersByTarget = redactToolUsageUsersByTarget(v, res.UsersByTarget)
}

func redactToolUsageUsers(v *demoprivacy.Visibility, rows []*telem_gen.ToolUsageUserSummary) []*telem_gen.ToolUsageUserSummary {
	if !v.Active() {
		return rows
	}
	return slices.DeleteFunc(rows, func(r *telem_gen.ToolUsageUserSummary) bool {
		return r == nil || hidesToolUsageUser(v, r.UserKind, r.UserKey)
	})
}

func redactToolUsageUserTimeSeries(v *demoprivacy.Visibility, rows []*telem_gen.ToolUsageUserTimeSeriesPoint) []*telem_gen.ToolUsageUserTimeSeriesPoint {
	if !v.Active() {
		return rows
	}
	return slices.DeleteFunc(rows, func(r *telem_gen.ToolUsageUserTimeSeriesPoint) bool {
		return r == nil || hidesToolUsageUser(v, r.UserKind, r.UserKey)
	})
}

func redactToolUsageUsersByTarget(v *demoprivacy.Visibility, rows []*telem_gen.ToolUsageUsersByTargetRow) []*telem_gen.ToolUsageUsersByTargetRow {
	if !v.Active() {
		return rows
	}
	return slices.DeleteFunc(rows, func(r *telem_gen.ToolUsageUsersByTargetRow) bool {
		return r == nil || hidesToolUsageUser(v, r.UserKind, r.UserKey)
	})
}

func redactToolUsageUserOptions(v *demoprivacy.Visibility, rows []*telem_gen.ToolUsageUserFilterOption) []*telem_gen.ToolUsageUserFilterOption {
	if !v.Active() {
		return rows
	}
	return slices.DeleteFunc(rows, func(r *telem_gen.ToolUsageUserFilterOption) bool {
		return r == nil || hidesToolUsageUser(v, r.UserKind, r.UserKey)
	})
}

// redactToolUsageTraces blanks hidden people on tool call rows. The calls
// stay: only who made or authorized them is hidden.
func redactToolUsageTraces(v *demoprivacy.Visibility, traces []*telem_gen.ToolUsageTraceSummary) {
	if !v.Active() {
		return
	}
	for _, t := range traces {
		if t == nil {
			continue
		}
		if hidesToolUsageUser(v, t.UserKind, t.UserKey) {
			t.UserKey = ""
			t.UserLabel = demoprivacy.HiddenLabel
			t.UserKind = "unknown"
		}
		if v.HidesPtr(t.AuthorizerUserID) {
			t.AuthorizerUserID = nil
			t.AuthorizerLabel = nil
		}
		if v.HidesPtr(t.ConnectionOwnerUserID) {
			t.ConnectionOwnerUserID = nil
			t.ConnectionOwnerLabel = nil
		}
	}
}

// hooksUnattributedUser is the label the hooks summary gives activity with no
// recorded email. It names nobody, so it stays.
const hooksUnattributedUser = "Unknown"

// redactHooksSummary drops hidden people from the hooks summary's per-user
// rows and blanks them on the breakdowns.
func redactHooksSummary(v *demoprivacy.Visibility, res *telem_gen.GetHooksSummaryResult) {
	if !v.Active() || res == nil {
		return
	}
	res.Users = slices.DeleteFunc(res.Users, func(u *telem_gen.HooksUserSummary) bool {
		return u == nil || (u.UserEmail != hooksUnattributedUser && v.Hides(u.UserEmail))
	})
	for _, r := range res.SkillBreakdown {
		r.UserEmail = blankHidden(v, r.UserEmail)
	}
	for _, r := range res.Breakdown {
		r.UserEmail = blankHidden(v, r.UserEmail)
	}
	for _, r := range res.TimeSeries {
		r.UserEmail = blankHidden(v, r.UserEmail)
	}
}

// redactFilterOptions drops the options of hidden people. Only the identity
// filter types list people; the others list API keys and hook sources.
func redactFilterOptions(v *demoprivacy.Visibility, filterType string, options []*telem_gen.FilterOption) []*telem_gen.FilterOption {
	if !v.Active() || (filterType != "user" && filterType != "internal_user") {
		return options
	}
	return slices.DeleteFunc(options, func(o *telem_gen.FilterOption) bool {
		return o == nil || v.HidesAny(o.ID, o.Label)
	})
}

// queryIdentityDimensions are the analytics dimensions whose values identify
// a person or their device. The email dimension falls back to the device
// hostname when a session has no email.
var queryIdentityDimensions = map[string]struct{}{
	"email":    {},
	"hostname": {},
}

// hidesQueryValue reports whether a value of an analytics dimension identifies
// someone the demo caller may not see. Hostnames have no recorded owner, so in
// the demo organization every hostname is hidden. The empty bucket names
// nobody and stays.
func hidesQueryValue(v *demoprivacy.Visibility, dimension, value string) bool {
	if _, ok := queryIdentityDimensions[dimension]; !ok || !v.Active() || value == "" {
		return false
	}
	if dimension == "hostname" {
		return true
	}
	return v.Hides(value)
}

// maskQueryFilters rewrites hidden values in filters on identity dimensions.
func maskQueryFilters(v *demoprivacy.Visibility, filters []repo.AttributeMetricsFilter) []repo.AttributeMetricsFilter {
	if !v.Active() {
		return filters
	}
	for i, f := range filters {
		if _, ok := queryIdentityDimensions[f.Dimension]; !ok {
			continue
		}
		values := slices.Clone(f.Values)
		for j, value := range values {
			if hidesQueryValue(v, f.Dimension, value) {
				values[j] = hiddenIdentityFilter
			}
		}
		filters[i].Values = values
	}
	return filters
}

// redactQueryRows removes hidden people's groups from the raw analytics rows,
// before the top groups are chosen, so the result is the same whatever top_n
// the caller asks for. Their usage is left out of every group, including the
// rolled-up remainder. Hidden values are also removed from the dimension
// values listed under the remaining groups.
func redactQueryRows(v *demoprivacy.Visibility, groupBy string, table []repo.AttributeMetricsRow, series []repo.AttributeMetricsTimePoint) ([]repo.AttributeMetricsRow, []repo.AttributeMetricsTimePoint) {
	if !v.Active() {
		return table, series
	}
	table = slices.DeleteFunc(table, func(r repo.AttributeMetricsRow) bool {
		return hidesQueryValue(v, groupBy, r.GroupValue)
	})
	series = slices.DeleteFunc(series, func(p repo.AttributeMetricsTimePoint) bool {
		return hidesQueryValue(v, groupBy, p.GroupValue)
	})
	for i := range table {
		for dimension, values := range table[i].DimensionValues {
			if _, ok := queryIdentityDimensions[dimension]; !ok {
				continue
			}
			table[i].DimensionValues[dimension] = slices.DeleteFunc(slices.Clone(values), func(value string) bool {
				return hidesQueryValue(v, dimension, value)
			})
		}
	}
	return table, series
}

// redactProjectMcpUsage drops hidden people from the project's top MCP end
// users.
func redactProjectMcpUsage(v *demoprivacy.Visibility, usage *telem_gen.ProjectMcpUsage) {
	if !v.Active() || usage == nil {
		return
	}
	usage.TopEndUsers = slices.DeleteFunc(usage.TopEndUsers, func(u *telem_gen.ProjectMcpEndUser) bool {
		return u == nil || v.Hides(u.UserID)
	})
}
