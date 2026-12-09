package adminmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
)

type recordingOrganizationReader struct {
	listInput *gen.ListOrganizationsPayload
	getInput  *gen.GetOrganizationPayload
	list      *gen.AdminListOrganizationsResult
	org       *gen.AdminOrganization
	err       error
}

func (r *recordingOrganizationReader) ListOrganizations(_ context.Context, input *gen.ListOrganizationsPayload) (*gen.AdminListOrganizationsResult, error) {
	r.listInput = input
	return r.list, r.err
}

func (r *recordingOrganizationReader) GetOrganization(_ context.Context, input *gen.GetOrganizationPayload) (*gen.AdminOrganization, error) {
	r.getInput = input
	return r.org, r.err
}

func callStaffReadTool(t *testing.T, reads OrganizationReader, name, args string) (int, string, json.RawMessage) {
	t.Helper()
	auth := &testAuthenticator{principal: staffPrincipal()}
	auth.principal.staff = &contextvalues.AdminAuthContext{SessionID: "test-staff-session", OIDCSubject: auth.principal.Subject, Email: auth.principal.Email}
	handler := NewRuntime(auth, "", reads).Handler()
	request := httptest.NewRequest(http.MethodPost, Path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`))
	request.Header.Set("Authorization", "Bearer test-token")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	require.Equal(t, 1, auth.calls)
	var message struct {
		Result struct {
			StructuredContent json.RawMessage `json:"structuredContent"`
			IsError           bool            `json:"isError"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &message))
	return response.Code, response.Body.String(), message.Result.StructuredContent
}

func TestFindOrganizationsBoundsAndSafeProjection(t *testing.T) {
	t.Parallel()
	secret := "private-provider-id"
	state := "ending_soon"
	cursor := "org-b"
	reads := &recordingOrganizationReader{list: &gen.AdminListOrganizationsResult{
		Organizations: []*gen.AdminOrganization{
			{ID: "org-a", Name: "Example One", Slug: "example-one", AccountType: "payg", TrialState: &state, WorkosID: &secret, StripeCustomerID: &secret},
			{ID: "org-b", Name: "Example Two", Slug: "example-two", AccountType: "free"},
		},
		NextCursor: &cursor,
		Total:      3,
	}}
	status, body, data := callStaffReadTool(t, reads, "find_organizations", `{"query":"  example  ","limit":5,"cursor":"org-previous"}`)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "example", *reads.listInput.Q)
	require.Equal(t, 5, *reads.listInput.Limit)
	require.Equal(t, "org-previous", *reads.listInput.Cursor)
	require.NotContains(t, body, secret)
	var output FindOrganizationsOutput
	require.NoError(t, json.Unmarshal(data, &output))
	require.Equal(t, []OrganizationMatch{
		{ID: "org-a", Name: "Example One", Slug: "example-one", AccountType: "payg", TrialState: state},
		{ID: "org-b", Name: "Example Two", Slug: "example-two", AccountType: "free", TrialState: "none"},
	}, output.Organizations)
	require.Equal(t, &cursor, output.NextCursor)
	require.EqualValues(t, 3, output.Total)

	defaultReads := &recordingOrganizationReader{list: &gen.AdminListOrganizationsResult{}}
	status, _, _ = callStaffReadTool(t, defaultReads, "find_organizations", `{"query":"example"}`)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, 10, *defaultReads.listInput.Limit)

	for _, args := range []string{`{"query":"ab"}`, `{"query":"example","limit":21}`, `{"query":"example","limit":-1}`} {
		other := &recordingOrganizationReader{}
		_, body, _ := callStaffReadTool(t, other, "find_organizations", args)
		require.Contains(t, body, `"isError":true`)
		require.Nil(t, other.listInput)
	}
}

func TestOrganizationSummaryAndTrialRequireExactID(t *testing.T) {
	t.Parallel()
	secret := "private-provider-id"
	state := "running"
	tier := "enterprise"
	endsAt := "2026-01-01T00:00:00Z"
	org := &gen.AdminOrganization{
		ID: "org-a", Name: "Example One", Slug: "example-one", AccountType: "payg", MemberCount: 3,
		TrialState: &state, TrialTier: &tier, TrialEndsAt: &endsAt,
		WorkosID: &secret, StripeCustomerID: &secret,
	}
	for _, tc := range []struct {
		name string
		key  string
	}{
		{name: "get_organization_summary", key: "member_count"},
		{name: "get_organization_trial", key: "ends_at"},
	} {
		reads := &recordingOrganizationReader{org: org}
		status, body, data := callStaffReadTool(t, reads, tc.name, `{"organization_id":"org-a"}`)
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, "org-a", reads.getInput.IDOrSlug)
		require.Contains(t, string(data), tc.key)
		require.NotContains(t, body, secret)
	}

	reads := &recordingOrganizationReader{org: org}
	_, body, _ := callStaffReadTool(t, reads, "get_organization_summary", `{"organization_id":"example-one"}`)
	require.Contains(t, body, `"isError":true`)
	require.NotContains(t, body, "Example One")

	reads = &recordingOrganizationReader{err: errors.New("private database failure")}
	_, body, _ = callStaffReadTool(t, reads, "get_organization_trial", `{"organization_id":"org-b"}`)
	require.NotContains(t, body, "private database failure")
}

func TestOrganizationSummaryAdoptionDashboardURL(t *testing.T) {
	t.Parallel()
	link := "https://example.com/adoption"
	summaryFields := func(url *string) map[string]json.RawMessage {
		reads := &recordingOrganizationReader{org: &gen.AdminOrganization{
			ID: "org-a", Name: "Example One", Slug: "example-one", AccountType: "payg",
			AdoptionDashboardURL: url,
		}}
		status, _, data := callStaffReadTool(t, reads, "get_organization_summary", `{"organization_id":"org-a"}`)
		require.Equal(t, http.StatusOK, status)
		var fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(data, &fields))
		return fields
	}

	require.JSONEq(t, `"`+link+`"`, string(summaryFields(&link)["adoption_dashboard_url"]))
	require.NotContains(t, summaryFields(nil), "adoption_dashboard_url")
}

func TestConfiguredOrganizationReadsAppearInContext(t *testing.T) {
	t.Parallel()
	auth := &testAuthenticator{principal: staffPrincipal()}
	handler := NewRuntime(auth, "", &recordingOrganizationReader{}).Handler()
	request := httptest.NewRequest(http.MethodPost, Path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_admin_context","arguments":{}}}`))
	request.Header.Set("Authorization", "Bearer test-token")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code)
	var message struct {
		Result struct {
			StructuredContent AdminContext `json:"structuredContent"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &message))
	require.Equal(t, []string{"inspect staff admin context", "find organizations", "inspect organization account and trial"}, message.Result.StructuredContent.Workflows)
}

func TestOrganizationReadsUnavailableWithoutService(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, args string }{
		{"find_organizations", `{"query":"example"}`},
		{"get_organization_summary", `{"organization_id":"org-a"}`},
		{"get_organization_trial", `{"organization_id":"org-a"}`},
	} {
		status, body, _ := callStaffReadTool(t, nil, tc.name, tc.args)
		require.Equal(t, http.StatusOK, status)
		require.Contains(t, body, `"isError":true`)
	}
}

func TestOrganizationTrialReportsCardSharing(t *testing.T) {
	t.Parallel()
	secret := "private-provider-id"
	state := "running"
	addedAt := "2026-02-01T00:00:00Z"
	used := "card_used"
	sharing := make([]*gen.AdminTrialCardSharingOrganization, 0, maxTrialCardSharingOrganizations+1)
	for i := range maxTrialCardSharingOrganizations + 1 {
		suffix := string(rune('a' + i))
		var rejection *string
		if i > 0 {
			rejection = &used
		}
		sharing = append(sharing, &gen.AdminTrialCardSharingOrganization{
			ID: "org-shared-" + suffix, Name: "Shared " + suffix, Slug: "shared-" + suffix, CardAddedAt: addedAt,
			RejectionReason: rejection,
		})
	}
	reads := &recordingOrganizationReader{org: &gen.AdminOrganization{
		ID: "org-a", Name: "Example One", Slug: "example-one", AccountType: "free",
		TrialState: &state, TrialCardAddedAt: &addedAt, TrialCardRejectionReason: &used,
		OrganizationsSharingTrialCard: sharing, StripeCustomerID: &secret,
	}}
	status, body, data := callStaffReadTool(t, reads, "get_organization_trial", `{"organization_id":"org-a"}`)
	require.Equal(t, http.StatusOK, status)
	require.NotContains(t, body, secret)
	var output OrganizationTrial
	require.NoError(t, json.Unmarshal(data, &output))
	require.Equal(t, &addedAt, output.CardAddedAt)
	require.Equal(t, &used, output.CardRejectionReason)
	require.Len(t, output.OrganizationsSharingCard, maxTrialCardSharingOrganizations)
	require.Equal(t, TrialCardSharingOrganization{ID: "org-shared-a", Name: "Shared a", Slug: "shared-a", CardAddedAt: addedAt, RejectionReason: nil}, output.OrganizationsSharingCard[0])
	require.Equal(t, TrialCardSharingOrganization{ID: "org-shared-b", Name: "Shared b", Slug: "shared-b", CardAddedAt: addedAt, RejectionReason: &used}, output.OrganizationsSharingCard[1])
	require.True(t, output.MoreOrganizationsSharingCard)
}

func TestOrganizationTrialOmitsCardWithoutOne(t *testing.T) {
	t.Parallel()
	reads := &recordingOrganizationReader{org: &gen.AdminOrganization{ID: "org-a", Name: "Example One", Slug: "example-one", AccountType: "free"}}
	status, _, data := callStaffReadTool(t, reads, "get_organization_trial", `{"organization_id":"org-a"}`)
	require.Equal(t, http.StatusOK, status)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &fields))
	require.NotContains(t, fields, "card_added_at")
	require.NotContains(t, fields, "card_rejection_reason")
	require.NotContains(t, fields, "organizations_sharing_card")
	require.NotContains(t, fields, "more_organizations_sharing_card")
}

func TestFindOrganizationsInternalStatus(t *testing.T) {
	t.Parallel()
	reads := &recordingOrganizationReader{list: &gen.AdminListOrganizationsResult{
		Organizations: []*gen.AdminOrganization{
			{ID: "org-a", Name: "Example One", Slug: "example-one", AccountType: "payg", Internal: true},
			{ID: "org-b", Name: "Example Two", Slug: "example-two", AccountType: "free"},
		},
		Total: 2,
	}}

	// The internal filter alone is enough to browse: it needs no search term
	// and is passed through to the list. Results are still paged, so this
	// says nothing about one call returning every match.
	status, body, data := callStaffReadTool(t, reads, "find_organizations", `{"internal_status":"internal"}`)
	require.Equal(t, http.StatusOK, status)
	require.NotContains(t, body, `"isError":true`)
	require.NotNil(t, reads.listInput)
	require.Equal(t, new("internal"), reads.listInput.InternalStatus)

	var output FindOrganizationsOutput
	require.NoError(t, json.Unmarshal(data, &output))
	require.Len(t, output.Organizations, 2)
	require.True(t, output.Organizations[0].Internal)
	require.False(t, output.Organizations[1].Internal)

	// Always present, so an agent never has to guess what an absent field means.
	var raw struct {
		Organizations []map[string]json.RawMessage `json:"organizations"`
	}
	require.NoError(t, json.Unmarshal(data, &raw))
	require.JSONEq(t, `false`, string(raw.Organizations[1]["internal"]))

	omitted := &recordingOrganizationReader{list: &gen.AdminListOrganizationsResult{}}
	status, _, _ = callStaffReadTool(t, omitted, "find_organizations", `{"query":"example"}`)
	require.Equal(t, http.StatusOK, status)
	require.Nil(t, omitted.listInput.InternalStatus, "an omitted filter is left to the API default")

	for _, args := range []string{`{"internal_status":"maybe"}`, `{"internal_status":""}`} {
		other := &recordingOrganizationReader{}
		_, body, _ := callStaffReadTool(t, other, "find_organizations", args)
		require.Contains(t, body, `"isError":true`)
		require.Contains(t, body, "internal_status must be all, internal or external")
		require.Nil(t, other.listInput)
	}
}

func TestOrganizationSummaryInternal(t *testing.T) {
	t.Parallel()
	for _, internal := range []bool{true, false} {
		reads := &recordingOrganizationReader{org: &gen.AdminOrganization{
			ID: "org-a", Name: "Example One", Slug: "example-one", AccountType: "payg", Internal: internal,
		}}
		status, _, data := callStaffReadTool(t, reads, "get_organization_summary", `{"organization_id":"org-a"}`)
		require.Equal(t, http.StatusOK, status)
		var fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(data, &fields))
		require.JSONEq(t, strconv.FormatBool(internal), string(fields["internal"]))
	}
}

func TestOrganizationToolsExplainInternal(t *testing.T) {
	t.Parallel()
	// An agent starting a data project learns what the label is for from the
	// tool descriptions, without a person having to say so.
	descriptions := staffToolDescriptions(t)
	require.Contains(t, descriptions["find_organizations"], "exclude internal organizations from customer analysis")
	require.Contains(t, descriptions["find_organizations"], "internal_status")
	// A page holds at most 20 results and there can be more internal
	// organizations than that, so the description has to say the list is not
	// complete until every page is read.
	require.Contains(t, descriptions["find_organizations"], "compare total with the number of results and keep paging")
	require.Contains(t, descriptions["get_organization_summary"], "marked internal")
}

// staffToolDescriptions maps each listed tool name to its description.
func staffToolDescriptions(t *testing.T) map[string]string {
	t.Helper()
	descriptions := map[string]string{}
	for _, raw := range listAllAdminTools(t) {
		var tool struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		require.NoError(t, json.Unmarshal(raw, &tool))
		descriptions[tool.Name] = tool.Description
	}
	return descriptions
}
