package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	accessgen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/stretchr/testify/require"
)

type stubDetectionUsersReader struct {
	stubDetectionReader
	result     *accessgen.ListAIDetectionUsersResult
	err        error
	afterEmail string
	targetID   string
	principal  Principal
	calls      int
}

func (s *stubDetectionUsersReader) ListAIDetectionUsers(ctx context.Context, input *accessgen.ListAIDetectionUsersPayload) (*accessgen.ListAIDetectionUsersResult, error) {
	s.calls++
	s.targetID = input.TargetID
	s.afterEmail = derefInspectionCursor(input.AfterEmail)
	s.principal, _ = PrincipalFromContext(ctx)
	return s.result, s.err
}

func TestShadowAIInspectDetectionEvidenceAndPagination(t *testing.T) {
	t.Parallel()
	user := &accessgen.AIDetectionUser{
		UserEmail: "person@example.com", DeviceCount: 1, Signals: []string{"installed", "running"}, Versions: []string{"1.2"},
		FirstSeen: "2026-01-01T00:00:00Z", LastSeen: "2026-01-02T00:00:00Z",
		Devices: []*accessgen.AIDetectionDevice{{DeviceSerial: "serial-1", Signals: []string{"installed"}, Versions: []string{"1.2"}, FirstSeen: "2026-01-01T00:00:00Z", LastSeen: "2026-01-02T00:00:00Z"}},
	}
	reader := &stubDetectionUsersReader{result: &accessgen.ListAIDetectionUsersResult{Users: []*accessgen.AIDetectionUser{}}}
	for range shadowAIInspectionPageSize {
		reader.result.Users = append(reader.result.Users, user)
	}
	nextCursor := user.UserEmail
	reader.result.NextCursor = &nextCursor
	service := NewShadowAIService(reader, &stubLibraryReader{}, stubAuthorizer{}, allowingBudget())
	out, err := service.InspectDetection(t.Context(), shadowAIPrincipal(), InspectShadowAIDetectionInput{TargetID: " Cursor "})
	require.NoError(t, err)
	require.Equal(t, "cursor", reader.targetID)
	require.Equal(t, shadowAIPrincipal(), reader.principal)
	require.Len(t, out.Users, shadowAIInspectionPageSize)
	require.Equal(t, user.UserEmail, *out.NextCursor)
	require.Equal(t, user.UserEmail, out.Users[0].UserEmail)
	require.Equal(t, "serial-1", out.Users[0].Devices[0].DeviceSerial)
	require.Equal(t, user.Devices[0].Signals, out.Users[0].Devices[0].Signals)
	require.Equal(t, user.Devices[0].Versions, out.Users[0].Devices[0].Versions)
	require.Equal(t, user.FirstSeen, out.Users[0].Devices[0].FirstSeen)
	require.Equal(t, user.LastSeen, out.Users[0].Devices[0].LastSeen)
	require.False(t, out.Users[0].DevicesTruncated)
	reader.result = &accessgen.ListAIDetectionUsersResult{Users: []*accessgen.AIDetectionUser{user}}
	out, err = service.InspectDetection(t.Context(), shadowAIPrincipal(), InspectShadowAIDetectionInput{TargetID: "cursor", AfterEmail: *out.NextCursor})
	require.Equal(t, user.UserEmail, reader.afterEmail)
	require.NoError(t, err)
	require.Len(t, out.Users, 1)
	require.Nil(t, out.NextCursor)
}

func TestShadowAIInspectDetectionRefusals(t *testing.T) {
	t.Parallel()
	reader := &stubDetectionUsersReader{}
	denied := errors.New("live grant removed")
	service := NewShadowAIService(reader, &stubLibraryReader{}, stubAuthorizer{err: denied}, allowingBudget())
	_, err := service.InspectDetection(t.Context(), shadowAIPrincipal(), InspectShadowAIDetectionInput{TargetID: "cursor"})
	require.ErrorIs(t, err, denied)
	require.Zero(t, reader.calls)
	service.authorizer = stubAuthorizer{}
	for _, input := range []InspectShadowAIDetectionInput{{}, {TargetID: strings.Repeat("x", 65)}} {
		_, err = service.InspectDetection(t.Context(), shadowAIPrincipal(), input)
		require.ErrorIs(t, err, ErrShadowAIInvalid)
	}
	require.Zero(t, reader.calls)
	reader.err = oops.E(oops.CodeNotFound, nil, "missing target")
	_, err = service.InspectDetection(t.Context(), shadowAIPrincipal(), InspectShadowAIDetectionInput{TargetID: "unknown"})
	require.ErrorIs(t, err, ErrShadowAINotFound)
	result, handled := shadowAIToolResult(err)
	require.True(t, handled)
	require.True(t, result.IsError)
	service.detections = &stubDetectionReader{}
	_, err = service.InspectDetection(t.Context(), shadowAIPrincipal(), InspectShadowAIDetectionInput{TargetID: "cursor"})
	require.ErrorIs(t, err, ErrShadowAIUnavailable)
}

func TestShadowAIInspectDetectionBounds(t *testing.T) {
	t.Parallel()
	user := &accessgen.AIDetectionUser{UserEmail: "person@example.com", Versions: []string{strings.Repeat("x", 300)}}
	for range shadowAIInspectionDeviceLimit + 1 {
		device := &accessgen.AIDetectionDevice{DeviceSerial: "serial-1"}
		for range shadowAIInspectionEvidenceLimit + 1 {
			device.Versions = append(device.Versions, strings.Repeat("x", 300))
		}
		user.Devices = append(user.Devices, device)
	}
	reader := &stubDetectionUsersReader{result: &accessgen.ListAIDetectionUsersResult{Users: []*accessgen.AIDetectionUser{}}}
	for range shadowAIInspectionPageSize + 1 {
		reader.result.Users = append(reader.result.Users, user)
	}
	service := NewShadowAIService(reader, &stubLibraryReader{}, stubAuthorizer{}, allowingBudget())
	out, err := service.InspectDetection(t.Context(), shadowAIPrincipal(), InspectShadowAIDetectionInput{TargetID: "cursor"})
	require.NoError(t, err)
	require.NotEmpty(t, out.Users)
	require.NotNil(t, out.NextCursor)
	require.NotEmpty(t, *out.NextCursor)
	require.True(t, out.Users[0].DevicesTruncated)
	require.True(t, out.Users[0].EvidenceTruncated)
	require.Len(t, out.Users[0].Devices, shadowAIInspectionDeviceLimit)
	require.True(t, out.Users[0].Devices[0].EvidenceTruncated)
	require.Len(t, out.Users[0].Devices[0].Versions, shadowAIInspectionEvidenceLimit)
	encoded, err := json.Marshal(out)
	require.NoError(t, err)
	require.LessOrEqual(t, len(encoded), shadowAIInspectionResultBytes)
}

func TestShadowAIInspectionAudienceAndUnavailableRegistration(t *testing.T) {
	t.Parallel()
	var inspectionSchema json.RawMessage
	for _, service := range []*ShadowAIService{nil, NewShadowAIService(&stubDetectionUsersReader{}, &stubLibraryReader{}, stubAuthorizer{}, allowingBudget())} {
		reg := newRegistrar(mcp.NewServer(&mcp.Implementation{Name: "shadow-ai-test", Version: "test"}, nil))
		registerShadowAITools(reg, service)
		found := false
		for _, descriptor := range reg.Descriptors() {
			if descriptor.Name != operationInspectShadowAIDetection {
				continue
			}
			found = true
			if inspectionSchema == nil {
				inspectionSchema = descriptor.InputSchema
			} else {
				require.JSONEq(t, string(inspectionSchema), string(descriptor.InputSchema))
			}
			require.Equal(t, ExternalAuthorizationOrgAdmin, descriptor.Meta.Authorization)
			require.Equal(t, ProjectScopeNone, descriptor.Meta.ProjectScope)
			require.True(t, descriptor.Meta.servesAudience(AudienceExternal))
			require.False(t, descriptor.Meta.servesAudience(AudienceAssistant))
		}
		require.True(t, found)
		if service != nil {
			for _, descriptor := range reg.Descriptors() {
				if descriptor.Name != operationInspectShadowAIDetection {
					continue
				}
				var schema map[string]any
				require.NoError(t, json.Unmarshal(descriptor.InputSchema, &schema))
				require.Contains(t, schema["required"], "target_id")
				properties, ok := schema["properties"].(map[string]any)
				require.True(t, ok)
				require.Contains(t, properties, "after_email")
				require.NotContains(t, properties, "organization_id")
				require.NotContains(t, properties, "project_slug")
			}
		}
	}
}

func TestShadowAIInspectionBudgetRefusesBeforeReading(t *testing.T) {
	t.Parallel()
	reader := &stubDetectionUsersReader{}
	budget := allowingBudget()
	budget.Organization = &recordingOperationLimiter{result: ratelimit.Result{Allowed: false}}
	service := NewShadowAIService(reader, &stubLibraryReader{}, stubAuthorizer{}, budget)
	_, err := service.InspectDetection(t.Context(), shadowAIPrincipal(), InspectShadowAIDetectionInput{TargetID: "cursor"})
	require.Error(t, err)
	result, handled := shadowAIToolResult(err)
	require.True(t, handled)
	require.True(t, result.IsError)
	require.Zero(t, reader.calls)
}

func TestShadowAIInspectionEscapeHeavyEvidenceMakesProgress(t *testing.T) {
	t.Parallel()
	device := &accessgen.AIDetectionDevice{DeviceSerial: "serial-1"}
	for range shadowAIInspectionEvidenceLimit {
		device.Versions = append(device.Versions, strings.Repeat("\x00", 128))
		device.Signals = append(device.Signals, strings.Repeat("\x00", 128))
	}
	user := &accessgen.AIDetectionUser{UserEmail: "person@example.com"}
	for range shadowAIInspectionDeviceLimit {
		user.Devices = append(user.Devices, device)
	}
	reader := &stubDetectionUsersReader{result: &accessgen.ListAIDetectionUsersResult{Users: []*accessgen.AIDetectionUser{user, user}}}
	service := NewShadowAIService(reader, &stubLibraryReader{}, stubAuthorizer{}, allowingBudget())
	out, err := service.InspectDetection(t.Context(), shadowAIPrincipal(), InspectShadowAIDetectionInput{TargetID: "cursor"})
	require.NoError(t, err)
	require.Len(t, out.Users, 1)
	require.True(t, out.Users[0].DevicesTruncated)
	require.Equal(t, user.UserEmail, *out.NextCursor)
	encoded, err := json.Marshal(out)
	require.NoError(t, err)
	require.LessOrEqual(t, len(encoded), shadowAIInspectionResultBytes)
}

func derefInspectionCursor(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func TestShadowAIInspectionUnicodeTargetLimit(t *testing.T) {
	t.Parallel()
	reader := &stubDetectionUsersReader{result: &accessgen.ListAIDetectionUsersResult{}}
	service := NewShadowAIService(reader, &stubLibraryReader{}, stubAuthorizer{}, allowingBudget())
	for _, count := range []int{33, 64} {
		id := strings.Repeat("é", count)
		_, err := service.InspectDetection(t.Context(), shadowAIPrincipal(), InspectShadowAIDetectionInput{TargetID: id})
		require.NoError(t, err)
		require.Equal(t, id, reader.targetID)
	}
	_, err := service.InspectDetection(t.Context(), shadowAIPrincipal(), InspectShadowAIDetectionInput{TargetID: strings.Repeat("é", 65)})
	require.ErrorIs(t, err, ErrShadowAIInvalid)
}

func TestShadowAIInspectionFinalMultiUserPage(t *testing.T) {
	t.Parallel()
	reader := &stubDetectionUsersReader{result: &accessgen.ListAIDetectionUsersResult{Users: []*accessgen.AIDetectionUser{{UserEmail: "a@example.com"}, {UserEmail: "b@example.com"}}}}
	service := NewShadowAIService(reader, &stubLibraryReader{}, stubAuthorizer{}, allowingBudget())
	out, err := service.InspectDetection(t.Context(), shadowAIPrincipal(), InspectShadowAIDetectionInput{TargetID: "cursor"})
	require.NoError(t, err)
	require.Len(t, out.Users, 2)
	require.Nil(t, out.NextCursor)
}
