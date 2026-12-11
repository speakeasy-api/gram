package auth_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/lifecycleactivity"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/stretchr/testify/require"
)

func TestLifecycleActivityAfterAPIKeyAdmission(t *testing.T) {
	t.Parallel()
	testLifecycleAPIKeyRequest(t, true)
}

func TestLifecycleActivityExcludesInvalidAPIKey(t *testing.T) {
	t.Parallel()
	testLifecycleAPIKeyRequest(t, false)
}

// Exercise the existing auth writer and HTTP logger, rather than manufacturing
// normalized request evidence. This does not implement or test a historical-log
// backend: the report reads persisted key last-use, while logs are captured locally.
func testLifecycleAPIKeyRequest(t *testing.T, admitted bool) {
	t.Helper()

	ctx, instance, projects := newProjectAccessTest(t, "lifecycle-request-project")
	project := projects[0]
	key := createTestAPIKey(t, ctx, instance, &project.ID)
	window := lifecycleactivity.Window{
		OrganizationID: project.OrganizationID,
		From:           time.Now().Add(-time.Hour),
		To:             time.Now().Add(time.Hour),
	}
	var keySource lifecycleactivity.Source
	for _, source := range lifecycleactivity.NewPostgresSources(instance.conn) {
		if source.Name() == "api_key_last_access" {
			keySource = source
		}
	}
	require.NotNil(t, keySource)
	before, err := lifecycleactivity.Read(ctx, window, keySource)
	require.NoError(t, err)
	require.Equal(t, lifecycleactivity.SuccessfulEmpty, before.Sources[0].State)

	var logs bytes.Buffer
	// testenv.NewLogger does not expose captured output; use a JSON buffer only
	// for assertions on the existing HTTP response event.
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	handlerCalled := false
	var admittedAuth *contextvalues.AuthContext
	downstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlerCalled = true
		admittedAuth, _ = contextvalues.GetAuthContext(r.Context())
		http.Error(w, "downstream failure", http.StatusInternalServerError)
	})
	handler := middleware.NewHTTPLoggingMiddleware(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorized, err := instance.authorizer.Authorize(r.Context(), r.Header.Get("Gram-Key"), apiKeyScheme)
		if err != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		authorized, err = instance.authorizer.Authorize(authorized, project.Slug, projectSlugScheme)
		if err != nil {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		downstream.ServeHTTP(w, r.WithContext(authorized))
	}))
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/test/lifecycle-read", nil)
	presentedKey := key
	if !admitted {
		presentedKey += "-invalid"
	}
	request.Header.Set("Gram-Key", presentedKey)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	require.Equal(t, admitted, handlerCalled)

	var event map[string]any
	decoder := json.NewDecoder(&logs)
	decoder.UseNumber()
	logOutput := logs.String()
	require.NoError(t, decoder.Decode(&event))
	require.Equal(t, "response", event["msg"])
	require.NotContains(t, logOutput, key)
	report, err := lifecycleactivity.Read(ctx, window, keySource, lifecycleactivity.AuthenticatedRequests{})
	require.NoError(t, err)
	require.Len(t, report.Sources, 2)
	require.Equal(t, "api_key_last_access", report.Sources[0].Source)
	// Local emission proves neither retention nor historical-query access.
	require.Equal(t, lifecycleactivity.Unavailable, report.Sources[1].State)
	if admitted {
		require.Equal(t, http.StatusInternalServerError, response.Code)
		require.Equal(t, json.Number("500"), event[string(attr.HTTPResponseStatusCodeKey)])
		require.Equal(t, true, event[string(attr.RequestAuthSchemeAPIKeyKey)])
		require.Equal(t, true, event[string(attr.RequestAuthSchemeProjectKey)])
		require.Equal(t, project.OrganizationID, event[string(attr.RequestAuthOrganizationIDKey)])
		require.Equal(t, project.ID.String(), event[string(attr.RequestAuthProjectIDKey)])
		require.NotNil(t, admittedAuth)
		require.Equal(t, project.OrganizationID, admittedAuth.ActiveOrganizationID)
		require.NotNil(t, admittedAuth.ProjectID)
		require.Equal(t, project.ID, *admittedAuth.ProjectID)
		require.NotEmpty(t, admittedAuth.APIKeyID)
		require.Equal(t, admittedAuth.APIKeyID, event[string(attr.RequestAuthAPIKeyIDKey)])
		require.Equal(t, lifecycleactivity.Unavailable, report.Sources[0].State)
		require.True(t, report.Sources[0].Latest.IsZero())
		require.False(t, report.Sources[0].UnclassifiedLatest.IsZero())
		require.False(t, report.Sources[0].Complete)
	} else {
		require.Equal(t, http.StatusUnauthorized, response.Code)
		require.NotEqual(t, true, event[string(attr.RequestAuthSchemeAPIKeyKey)])
		require.NotEqual(t, true, event[string(attr.RequestAuthSchemeProjectKey)])
		require.Equal(t, lifecycleactivity.SuccessfulEmpty, report.Sources[0].State)
		require.True(t, report.Sources[0].Latest.IsZero())
	}
}

func TestLifecycleAPIKeyProjectDenialIsUnclassified(t *testing.T) {
	t.Parallel()
	ctx, instance, projects := newProjectAccessTest(t, "key-owner-fixture", "wrong-project-fixture")
	key := createTestAPIKey(t, ctx, instance, &projects[0].ID)
	authorized, err := instance.authorizer.Authorize(ctx, key, apiKeyScheme)
	require.NoError(t, err)
	_, err = instance.authorizer.Authorize(authorized, projects[1].Slug, projectSlugScheme)
	require.Error(t, err)
	window := lifecycleactivity.Window{OrganizationID: projects[0].OrganizationID, From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}
	for _, source := range lifecycleactivity.NewPostgresSources(instance.conn) {
		if source.Name() != "api_key_last_access" {
			continue
		}
		report, err := lifecycleactivity.Read(ctx, window, source)
		require.NoError(t, err)
		require.Equal(t, lifecycleactivity.Unavailable, report.Sources[0].State)
		require.True(t, report.Sources[0].Latest.IsZero())
		require.False(t, report.Sources[0].UnclassifiedLatest.IsZero())
		require.False(t, report.Sources[0].Complete)
		return
	}
	t.Fatal("API-key evidence source missing")
}
