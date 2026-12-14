package adminmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

type recordingConnectionProblemsReader struct {
	*recordingOrganizationReader
	calls  int
	result *gen.AdminEnterpriseConnectionProblems
	err    error
}

func (r *recordingConnectionProblemsReader) ListEnterpriseConnectionProblems(context.Context, *gen.ListEnterpriseConnectionProblemsPayload) (*gen.AdminEnterpriseConnectionProblems, error) {
	r.calls++
	return r.result, r.err
}

func callConnectionProblemsTool(t *testing.T, reads OrganizationReader, verified bool) (string, json.RawMessage, bool) {
	t.Helper()
	principal := staffPrincipal()
	if verified {
		principal.staff = &contextvalues.AdminAuthContext{SessionID: "browser-session", OIDCSubject: "staff-subject", Email: principal.Email}
	}
	handler := NewRuntime(&testAuthenticator{principal: principal}, "", reads).Handler()
	request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_enterprise_connection_problems","arguments":{}}}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Authorization", "Bearer test-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code)
	var message struct {
		Result struct {
			StructuredContent json.RawMessage `json:"structuredContent"`
			IsError           bool            `json:"isError"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &message))
	return response.Body.String(), message.Result.StructuredContent, message.Result.IsError
}

func testConnectionProblems() *gen.AdminEnterpriseConnectionProblems {
	return &gen.AdminEnterpriseConnectionProblems{
		AsOf: "2026-12-14T10:00:00Z",
		Problems: []*gen.AdminEnterpriseConnectionProblem{
			{
				Key: "abc", OrganizationID: "org-a", OrganizationName: "Example One", OrganizationSlug: "example-one",
				ProjectID: "project-a", ProjectName: "Default", ProjectSlug: "default",
				Server:   &gen.AdminConnectionProblemServer{ID: "server-a", Name: "Linear"},
				Headline: "2 people can't connect to Linear", WhoFixes: "admin", PeopleCount: 2,
				Since: "2026-12-14T08:00:00Z", LastFailedAt: "2026-12-14T09:00:00Z",
			},
			{
				Key: "one_person", OrganizationID: "org-a", OrganizationName: "Example One", OrganizationSlug: "example-one",
				ProjectID: "project-a", ProjectName: "Default", ProjectSlug: "default",
				Headline: "One person can't connect", WhoFixes: "person", PeopleCount: 1,
				Since: "2026-12-13T08:00:00Z", LastFailedAt: "2026-12-14T09:00:00Z",
			},
		},
		ProblemsNotShown: 0, ProjectsRead: 3, ProjectsNotRead: 1, CutShort: true,
	}
}

func TestListEnterpriseConnectionProblems_ReturnsTheList(t *testing.T) {
	t.Parallel()
	reads := &recordingConnectionProblemsReader{recordingOrganizationReader: &recordingOrganizationReader{}, result: testConnectionProblems()}
	_, data, isError := callConnectionProblemsTool(t, reads, true)
	require.False(t, isError)
	var got EnterpriseConnectionProblems
	require.NoError(t, json.Unmarshal(data, &got))
	require.Equal(t, 1, reads.calls)
	require.True(t, got.CutShort)
	require.Equal(t, int64(1), got.ProjectsNotRead)
	require.Len(t, got.Problems, 2)
	require.Equal(t, &ConnectionProblemServer{ID: "server-a", Name: "Linear"}, got.Problems[0].Server)
	require.Equal(t, "2 people can't connect to Linear", got.Problems[0].Headline)
	require.Nil(t, got.Problems[1].Server)
	require.Equal(t, "one_person", got.Problems[1].Key)
}

func TestListEnterpriseConnectionProblems_RefusesUnverifiedStaff(t *testing.T) {
	t.Parallel()
	reads := &recordingConnectionProblemsReader{recordingOrganizationReader: &recordingOrganizationReader{}, result: testConnectionProblems()}
	_, _, isError := callConnectionProblemsTool(t, reads, false)
	require.True(t, isError)
	require.Zero(t, reads.calls)
}

func TestListEnterpriseConnectionProblems_UnavailableWithoutAReaderOrOnFailure(t *testing.T) {
	t.Parallel()
	body, _, isError := callConnectionProblemsTool(t, &recordingOrganizationReader{}, true)
	require.True(t, isError)
	require.Contains(t, body, errConnectionProblemsUnavailable.Error())

	failing := &recordingConnectionProblemsReader{recordingOrganizationReader: &recordingOrganizationReader{}, err: errors.New("clickhouse: secret detail")}
	body, _, isError = callConnectionProblemsTool(t, failing, true)
	require.True(t, isError)
	require.NotContains(t, body, "secret detail")
}

func TestListEnterpriseConnectionProblems_SaysToTryAgainWhenTooSlow(t *testing.T) {
	t.Parallel()
	slow := &recordingConnectionProblemsReader{recordingOrganizationReader: &recordingOrganizationReader{}, err: oops.E(oops.CodeUnavailable, errors.New("deadline detail"), "connection problems took too long to read, try again in a minute")}
	body, _, isError := callConnectionProblemsTool(t, slow, true)
	require.True(t, isError)
	require.Contains(t, body, "try again in a minute")
	require.NotContains(t, body, "deadline detail")
}

func TestListEnterpriseConnectionProblems_ReturnsTheNewest100AndCountsTheRest(t *testing.T) {
	t.Parallel()
	list := testConnectionProblems()
	list.CutShort, list.ProjectsNotRead, list.ProblemsNotShown = false, 0, 5
	row := *list.Problems[0]
	list.Problems = nil
	for range 130 {
		list.Problems = append(list.Problems, &row)
	}
	list.Problems[0] = &gen.AdminEnterpriseConnectionProblem{Key: "newest", OrganizationID: "org-a", OrganizationName: "Example One", OrganizationSlug: "example-one", ProjectID: "project-a", ProjectName: "Default", ProjectSlug: "default", OpensInOverview: true, Server: nil,
		SignInProvider: &gen.AdminConnectionProblemSignInProvider{ID: "issuer-a", Slug: "example"}, Headline: "2 people can't sign in", WhoFixes: "provider", PeopleCount: 2, Since: "2026-12-14T09:00:00Z", SinceAtLeast: false, LastFailedAt: "2026-12-14T09:30:00Z"}
	reads := &recordingConnectionProblemsReader{recordingOrganizationReader: &recordingOrganizationReader{}, result: list}
	_, data, isError := callConnectionProblemsTool(t, reads, true)
	require.False(t, isError)
	var got EnterpriseConnectionProblems
	require.NoError(t, json.Unmarshal(data, &got))
	require.Len(t, got.Problems, 100)
	require.Equal(t, int64(35), got.ProblemsNotShown)
	require.True(t, got.CutShort)
	require.Equal(t, "newest", got.Problems[0].Key)
	require.Equal(t, &ConnectionProblemSignInProvider{ID: "issuer-a", Slug: "example"}, got.Problems[0].SignInProvider)
	require.True(t, got.Problems[0].OpensInOverview)
	require.False(t, got.Problems[1].OpensInOverview)
}
