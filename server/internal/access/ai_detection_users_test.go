package access

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	accessserver "github.com/speakeasy-api/gram/server/gen/http/access/server"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestService_ListAIDetectionUsers_ExpandsTargetIntoUsers(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	ctx, orgID, _ := withUniqueDetectionOrg(t, ctx, ti)

	now := time.Now().UTC().Truncate(time.Second)
	// Alex: one device with a serial, one without, no version.
	seedAIDetection(t, ctx, ti, orgID, "cursor", "serial-1", "alex@example.com", "installed", "harness", "", now.Add(-2*time.Hour))
	seedAIDetection(t, ctx, ti, orgID, "cursor", "", "alex@example.com", "running", "harness", "", now.Add(-90*time.Minute))
	// Sam: two devices, both signals, two versions, the most recent sighting.
	seedAIDetection(t, ctx, ti, orgID, "cursor", "serial-2", "sam@example.com", "installed", "harness", "1.7.49", now.Add(-24*time.Hour))
	seedAIDetection(t, ctx, ti, orgID, "cursor", "serial-3", "sam@example.com", "installed", "harness", "1.7.52", now.Add(-time.Hour))
	seedAIDetection(t, ctx, ti, orgID, "cursor", "serial-3", "sam@example.com", "running", "harness", "", now)
	// Repeated reports on the same device/signal do not create another device.
	seedAIDetection(t, ctx, ti, orgID, "cursor", "serial-3", "sam@example.com", "installed", "harness", "1.7.52", now.Add(-30*time.Minute))
	// Another target in this org, and this target in another org, stay out.
	seedAIDetection(t, ctx, ti, "detections-test-org-"+uuid.NewString(), "cursor", "serial-3", "sam@example.com", "running", "harness", "foreign-version", now.Add(time.Hour))
	seedAIDetection(t, ctx, ti, orgID, "ollama", "serial-1", "alex@example.com", "running", "local_model", "0.6.2", now)
	seedAIDetection(t, ctx, ti, "detections-test-org-"+uuid.NewString(), "cursor", "serial-9", "eve@example.com", "running", "harness", "", now)

	result, err := ti.service.ListAIDetectionUsers(ctx, &gen.ListAIDetectionUsersPayload{TargetID: "cursor", SessionToken: nil})
	require.NoError(t, err)

	require.Equal(t, "cursor", result.Detection.TargetID)
	require.Equal(t, "Cursor", result.Detection.DisplayName, "the target row is decorated like the inventory's")
	require.EqualValues(t, 2, result.Detection.UserCount)
	require.EqualValues(t, 3, result.Detection.DeviceCount)

	require.Len(t, result.Users, 2)
	sam := result.Users[1]
	require.Equal(t, "sam@example.com", sam.UserEmail, "stable canonical email order")
	require.EqualValues(t, 2, sam.DeviceCount)
	require.Equal(t, []string{"installed", "running"}, sam.Signals)
	require.Equal(t, []string{"1.7.49", "1.7.52"}, sam.Versions)
	require.Equal(t, now.Add(-24*time.Hour).Format(time.RFC3339), sam.FirstSeen)
	require.Equal(t, now.Format(time.RFC3339), sam.LastSeen)
	require.Len(t, sam.Devices, 2)
	require.Equal(t, "serial-3", sam.Devices[0].DeviceSerial)
	require.Equal(t, []string{"installed", "running"}, sam.Devices[0].Signals)
	require.Equal(t, []string{"1.7.52"}, sam.Devices[0].Versions)
	require.Equal(t, now.Add(-time.Hour).Format(time.RFC3339), sam.Devices[0].FirstSeen)
	require.Equal(t, now.Format(time.RFC3339), sam.Devices[0].LastSeen)
	require.Equal(t, "serial-2", sam.Devices[1].DeviceSerial)
	require.Equal(t, []string{"installed"}, sam.Devices[1].Signals)
	require.Equal(t, []string{"1.7.49"}, sam.Devices[1].Versions)
	require.Equal(t, now.Add(-24*time.Hour).Format(time.RFC3339), sam.Devices[1].FirstSeen)
	require.Equal(t, sam.Devices[1].FirstSeen, sam.Devices[1].LastSeen)

	alex := result.Users[0]
	require.Equal(t, "alex@example.com", alex.UserEmail)
	require.Len(t, alex.Devices, 1, "reports without serials stay in user evidence only")
	require.Equal(t, "serial-1", alex.Devices[0].DeviceSerial)
	require.Equal(t, []string{"installed"}, alex.Devices[0].Signals)
	require.EqualValues(t, 1, alex.DeviceCount, "a device that reports no serial is attributed but not counted")
	require.Equal(t, []string{"installed", "running"}, alex.Signals)
	require.Empty(t, alex.Versions)
	require.Equal(t, now.Add(-2*time.Hour).Format(time.RFC3339), alex.FirstSeen)
	require.Equal(t, now.Add(-90*time.Minute).Format(time.RFC3339), alex.LastSeen)
}

func TestService_ListAIDetectionUsers_UnknownTargetIsNotFound(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	ctx, orgID, _ := withUniqueDetectionOrg(t, ctx, ti)
	seedAIDetection(t, ctx, ti, orgID, "cursor", "serial-1", "alex@example.com", "installed", "harness", "", time.Now().UTC())

	_, err := ti.service.ListAIDetectionUsers(ctx, &gen.ListAIDetectionUsersPayload{TargetID: "ollama", SessionToken: nil})
	var shareableErr *oops.ShareableError
	require.ErrorAs(t, err, &shareableErr)
	require.Equal(t, oops.CodeNotFound, shareableErr.Code)
}

// The ingest lowercases an id before storing it, so the read derives its key
// the same way: a link typed in another case still opens the tool.
func TestService_ListAIDetectionUsers_FoldsCaseLikeTheIngest(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	ctx, orgID, _ := withUniqueDetectionOrg(t, ctx, ti)
	seedAIDetection(t, ctx, ti, orgID, "cursor", "serial-1", "alex@example.com", "installed", "harness", "", time.Now().UTC())

	result, err := ti.service.ListAIDetectionUsers(ctx, &gen.ListAIDetectionUsersPayload{TargetID: " Cursor ", SessionToken: nil})
	require.NoError(t, err)
	require.Equal(t, "cursor", result.Detection.TargetID)
	require.Len(t, result.Users, 1)
}

func TestService_ListAIDetectionUsers_RejectsInsufficientScope(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	ctx = withRBACGrants(t, ctx, authz.Grant{
		Scope:    authz.ScopeProjectRead,
		Selector: authz.NewSelector(authz.ScopeProjectRead, "unrelated-project"),
	})

	_, err := ti.service.ListAIDetectionUsers(ctx, &gen.ListAIDetectionUsersPayload{TargetID: "cursor", SessionToken: nil})
	var shareableErr *oops.ShareableError
	require.ErrorAs(t, err, &shareableErr)
	require.Equal(t, oops.CodeForbidden, shareableErr.Code)
}

func TestService_ListAIDetectionUsers_RejectsUnauthenticatedCaller(t *testing.T) {
	t.Parallel()

	_, ti := newTestAccessService(t)

	_, err := ti.service.ListAIDetectionUsers(t.Context(), &gen.ListAIDetectionUsersPayload{TargetID: "cursor", SessionToken: nil})
	var shareableErr *oops.ShareableError
	require.ErrorAs(t, err, &shareableErr)
	require.Equal(t, oops.CodeUnauthorized, shareableErr.Code)
}

// The target id is bounded at the HTTP boundary by the same length the
// scan-report ingest enforces, and by nothing narrower: ids are stored exactly
// as agents report them, so any id the inventory lists must be accepted here,
// while one the ingest would never have stored is refused before it reaches
// the service.
func TestListAIDetectionUsers_HTTPRejectsTargetIDLongerThanIngestStores(t *testing.T) {
	t.Parallel()

	status, payload := serveListAIDetectionUsers(t, "?target_id="+strings.Repeat("a", 65))
	require.Equal(t, http.StatusBadRequest, status)
	require.Nil(t, payload, "a target id the ingest could not have stored must not reach the service")
}

func TestListAIDetectionUsers_HTTPRejectsMissingTargetID(t *testing.T) {
	t.Parallel()

	status, payload := serveListAIDetectionUsers(t, "")
	require.Equal(t, http.StatusBadRequest, status)
	require.Nil(t, payload, "a missing target id must not reach the service")
}

// An id outside the catalog's slug shape, mixed case and delimiters included,
// is what an agent may report and the ingest stores verbatim; the boundary
// passes it to the service as reported.
func TestListAIDetectionUsers_HTTPAcceptsTargetIDAsReported(t *testing.T) {
	t.Parallel()

	status, payload := serveListAIDetectionUsers(t, "?target_id=Acme%2FAgent_1")
	require.Equal(t, http.StatusOK, status)
	require.NotNil(t, payload)
	require.Equal(t, "Acme/Agent_1", payload.TargetID)
}

// serveListAIDetectionUsers drives the generated handler with only its
// request decoder wired, so what is under test is the boundary validation and
// nothing behind it. It returns the response status and the payload the
// service saw, nil when the request never reached it.
func serveListAIDetectionUsers(t *testing.T, query string) (int, *gen.ListAIDetectionUsersPayload) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/rpc/access.listAIDetectionUsers"+query, nil)
	require.NoError(t, err)
	req.Header.Set("Gram-Session", "test-session")

	var seen *gen.ListAIDetectionUsersPayload
	handler := accessserver.NewListAIDetectionUsersHandler(
		func(_ context.Context, payload any) (any, error) {
			p, ok := payload.(*gen.ListAIDetectionUsersPayload)
			require.True(t, ok, "payload of type %T", payload)
			seen = p
			return &gen.ListAIDetectionUsersResult{Detection: nil, Users: nil}, nil
		},
		nil,
		goahttp.RequestDecoder,
		goahttp.ResponseEncoder,
		nil,
		nil,
	)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)

	return response.Code, seen
}

// One person's linked alias emails fold into one row, as the inventory's user
// count folds them into one user. Without the fold the same person would be
// listed once per email.
func TestService_ListAIDetectionUsers_FoldsAliasEmailsIntoOnePerson(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	ctx, orgID, _ := withUniqueDetectionOrg(t, ctx, ti)

	emailSuffix := uuid.NewString()
	workEmail := "employee-" + emailSuffix + "@example.com"
	aliasEmail := "employee-personal-" + emailSuffix + "@example.com"
	seedAIDetectionIdentity(t, ctx, ti, orgID, workEmail, "user-employee", workEmail)
	seedAIDetectionIdentity(t, ctx, ti, orgID, aliasEmail, "user-employee", workEmail)

	now := time.Now().UTC().Truncate(time.Second)
	seedAIDetection(t, ctx, ti, orgID, "cursor", "serial-1", workEmail, "installed", "harness", "1.7.49", now.Add(-48*time.Hour))
	seedAIDetection(t, ctx, ti, orgID, "cursor", "serial-2", aliasEmail, "running", "harness", "1.7.52", now)
	seedAIDetection(t, ctx, ti, orgID, "cursor", "serial-2", workEmail, "installed", "harness", "1.7.52", now.Add(-time.Hour))
	seedAIDetection(t, ctx, ti, orgID, "cursor", "serial-3", "outsider@example.com", "installed", "harness", "", now.Add(-time.Hour))

	result, err := ti.service.ListAIDetectionUsers(ctx, &gen.ListAIDetectionUsersPayload{TargetID: "cursor", SessionToken: nil})
	require.NoError(t, err)
	require.EqualValues(t, 2, result.Detection.UserCount)
	require.Len(t, result.Users, 2)

	employee := result.Users[0]
	require.Equal(t, workEmail, employee.UserEmail, "the alias reads under the canonical email")
	require.EqualValues(t, 2, employee.DeviceCount)
	require.Equal(t, []string{"installed", "running"}, employee.Signals)
	require.Equal(t, []string{"1.7.49", "1.7.52"}, employee.Versions)
	require.Equal(t, now.Add(-48*time.Hour).Format(time.RFC3339), employee.FirstSeen)
	require.Equal(t, now.Format(time.RFC3339), employee.LastSeen)
	require.Len(t, employee.Devices, 2)
	require.Equal(t, "serial-2", employee.Devices[0].DeviceSerial)
	require.Equal(t, []string{"installed", "running"}, employee.Devices[0].Signals, "one device's evidence folds across aliases")
	require.Equal(t, []string{"1.7.52"}, employee.Devices[0].Versions)
	require.Equal(t, now.Add(-time.Hour).Format(time.RFC3339), employee.Devices[0].FirstSeen)
	require.Equal(t, now.Format(time.RFC3339), employee.Devices[0].LastSeen)
	require.Equal(t, "serial-1", employee.Devices[1].DeviceSerial)
	require.Equal(t, "outsider@example.com", result.Users[1].UserEmail)
}

func TestService_ListAIDetectionUsers_MissingSerialHasNoDeviceIdentity(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAccessService(t)
	ctx, orgID, _ := withUniqueDetectionOrg(t, ctx, ti)
	now := time.Now().UTC().Truncate(time.Second)
	seedAIDetection(t, ctx, ti, orgID, "cursor", "", "alex@example.com", "running", "harness", "1.0", now)
	result, err := ti.service.ListAIDetectionUsers(ctx, &gen.ListAIDetectionUsersPayload{TargetID: "cursor", SessionToken: nil})
	require.NoError(t, err)
	require.Len(t, result.Users, 1)
	require.Zero(t, result.Users[0].DeviceCount)
	require.Empty(t, result.Users[0].Devices)
	require.Equal(t, []string{"running"}, result.Users[0].Signals)
	require.Equal(t, []string{"1.0"}, result.Users[0].Versions)
}

func TestService_ListAIDetectionUsers_BoundedStablePages(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAccessService(t)
	ctx, orgID, _ := withUniqueDetectionOrg(t, ctx, ti)
	now := time.Now().UTC().Truncate(time.Second)
	for user := range 24 {
		for device := range 15 {
			seedAIDetection(t, ctx, ti, orgID, "cursor", fmt.Sprintf("serial-%02d-%02d", user, device), fmt.Sprintf("user-%02d@example.com", user), "installed", "harness", "1.0", now)
		}
	}
	page, err := ti.service.ListAIDetectionUsers(ctx, &gen.ListAIDetectionUsersPayload{TargetID: "cursor"})
	require.NoError(t, err)
	require.Len(t, page.Users, 10)
	require.NotNil(t, page.NextCursor)
	emails := []string{}
	for _, user := range page.Users {
		emails = append(emails, user.UserEmail)
		require.Len(t, user.Devices, 10)
		require.EqualValues(t, 15, user.DeviceCount)
		require.True(t, user.DevicesTruncated)
	}
	// A new sighting for an unseen user must not move it before the cursor.
	seedAIDetection(t, ctx, ti, orgID, "cursor", "serial-10-00", "user-10@example.com", "running", "harness", "1.1", now.Add(time.Hour))
	for page.NextCursor != nil {
		page, err = ti.service.ListAIDetectionUsers(ctx, &gen.ListAIDetectionUsersPayload{TargetID: "cursor", AfterEmail: page.NextCursor})
		require.NoError(t, err)
		for _, user := range page.Users {
			emails = append(emails, user.UserEmail)
		}
	}
	expected := []string{}
	for user := range 24 {
		expected = append(expected, fmt.Sprintf("user-%02d@example.com", user))
	}
	require.Equal(t, expected, emails)
}
