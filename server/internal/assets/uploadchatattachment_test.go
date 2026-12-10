package assets_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/gen/assets"
	srv "github.com/speakeasy-api/gram/server/gen/http/assets/server"
	"github.com/speakeasy-api/gram/server/internal/assets/repo"
	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestService_UploadChatAttachment_Success_AudioMp3(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID

	content := "fake mp3 audio content"
	contentType := "audio/mpeg"
	contentLength := int64(len(content))

	result, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(strings.NewReader(content)))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Asset)

	require.NotEqual(t, uuid.Nil.String(), result.Asset.ID)
	require.Equal(t, "chat_attachment", result.Asset.Kind)
	require.Equal(t, contentType, result.Asset.ContentType)
	require.Equal(t, contentLength, result.Asset.ContentLength)
	require.Empty(t, result.Asset.Sha256, "chat attachments store no unkeyed digest")
	require.NotEmpty(t, result.Asset.CreatedAt)
	require.NotEmpty(t, result.Asset.UpdatedAt)

	// Verify the URL is correctly formatted
	expectedURL := fmt.Sprintf("%s?id=%s&project_id=%s", srv.ServeChatAttachmentAssetsPath(), result.Asset.ID, projectID.String())
	require.Equal(t, expectedURL, result.URL)
}

func TestService_UploadChatAttachment_Success_AudioWav(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	content := "fake wav audio content"
	contentType := "audio/wav"
	contentLength := int64(len(content))

	result, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(strings.NewReader(content)))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Asset)

	require.NotEqual(t, uuid.Nil.String(), result.Asset.ID)
	require.Equal(t, "chat_attachment", result.Asset.Kind)
	require.Equal(t, contentType, result.Asset.ContentType)
	require.Equal(t, contentLength, result.Asset.ContentLength)
	require.Empty(t, result.Asset.Sha256, "chat attachments store no unkeyed digest")
}

func TestService_UploadChatAttachment_Success_ImagePng(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	content := "fake png image content for chat"
	contentType := "image/png"
	contentLength := int64(len(content))

	result, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(strings.NewReader(content)))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Asset)

	require.NotEqual(t, uuid.Nil.String(), result.Asset.ID)
	require.Equal(t, "chat_attachment", result.Asset.Kind)
	require.Equal(t, contentType, result.Asset.ContentType)
	require.Equal(t, contentLength, result.Asset.ContentLength)
	require.Empty(t, result.Asset.Sha256, "chat attachments store no unkeyed digest")
}

func TestService_UploadChatAttachment_Success_ImageJpeg(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	content := "fake jpeg image content for chat"
	contentType := "image/jpeg"
	contentLength := int64(len(content))

	result, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(strings.NewReader(content)))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Asset)

	require.NotEqual(t, uuid.Nil.String(), result.Asset.ID)
	require.Equal(t, "chat_attachment", result.Asset.Kind)
	require.Equal(t, contentType, result.Asset.ContentType)
	require.Equal(t, contentLength, result.Asset.ContentLength)
	require.Empty(t, result.Asset.Sha256, "chat attachments store no unkeyed digest")
}

func TestService_UploadChatAttachment_Success_TextPlain(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	content := "This is plain text content for chat"
	contentType := "text/plain"
	contentLength := int64(len(content))

	result, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(strings.NewReader(content)))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Asset)

	require.NotEqual(t, uuid.Nil.String(), result.Asset.ID)
	require.Equal(t, "chat_attachment", result.Asset.Kind)
	require.Equal(t, contentType, result.Asset.ContentType)
	require.Equal(t, contentLength, result.Asset.ContentLength)
	require.Empty(t, result.Asset.Sha256, "chat attachments store no unkeyed digest")
}

func TestService_UploadChatAttachment_Success_TextCsv(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	content := "name,value\nfoo,bar\nbaz,qux"
	contentType := "text/csv"
	contentLength := int64(len(content))

	result, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(strings.NewReader(content)))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Asset)

	require.NotEqual(t, uuid.Nil.String(), result.Asset.ID)
	require.Equal(t, "chat_attachment", result.Asset.Kind)
	require.Equal(t, contentType, result.Asset.ContentType)
	require.Equal(t, contentLength, result.Asset.ContentLength)
	require.Empty(t, result.Asset.Sha256, "chat attachments store no unkeyed digest")
}

func TestService_UploadChatAttachment_Success_ApplicationJson(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	content := `{"key": "value", "number": 42}`
	contentType := "application/json"
	contentLength := int64(len(content))

	result, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(strings.NewReader(content)))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Asset)

	require.NotEqual(t, uuid.Nil.String(), result.Asset.ID)
	require.Equal(t, "chat_attachment", result.Asset.Kind)
	require.Equal(t, contentType, result.Asset.ContentType)
	require.Equal(t, contentLength, result.Asset.ContentLength)
	require.Empty(t, result.Asset.Sha256, "chat attachments store no unkeyed digest")
}

func TestService_UploadChatAttachment_Success_ApplicationYaml(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	content := "key: value\nnumber: 42"
	contentType := "application/yaml"
	contentLength := int64(len(content))

	result, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(strings.NewReader(content)))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Asset)

	require.NotEqual(t, uuid.Nil.String(), result.Asset.ID)
	require.Equal(t, "chat_attachment", result.Asset.Kind)
	require.Equal(t, contentType, result.Asset.ContentType)
	require.Equal(t, contentLength, result.Asset.ContentLength)
	require.Empty(t, result.Asset.Sha256, "chat attachments store no unkeyed digest")
}

func TestService_UploadChatAttachment_Unauthorized(t *testing.T) {
	t.Parallel()

	_, ti := newTestAssetsService(t)

	// Create context without auth
	ctx := t.Context()

	_, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "text/plain",
		ContentLength:    100,
	}, io.NopCloser(strings.NewReader("test")))

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnauthorized, oopsErr.Code)
}

func TestService_UploadChatAttachment_NoContent(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	_, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "text/plain",
		ContentLength:    0,
	}, io.NopCloser(strings.NewReader("")))

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
	require.Contains(t, oopsErr.Error(), "no content")
}

func TestService_UploadChatAttachment_ContentTooLarge(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	contentLength := int64(11 * 1024 * 1024) // 11MB, exceeds 10MB limit

	_, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "text/plain",
		ContentLength:    contentLength,
	}, io.NopCloser(strings.NewReader("test")))

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestService_UploadChatAttachment_UnsupportedContentType(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	contentType := "application/octet-stream"
	contentLength := int64(100)

	_, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(strings.NewReader("fake binary content")))

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnsupportedMedia, oopsErr.Code)
}

func TestService_UploadChatAttachment_DuplicateAsset(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID

	content := "duplicate chat attachment content"
	contentType := "text/plain"
	contentLength := int64(len(content))

	// Upload the first attachment
	result1, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(strings.NewReader(content)))
	require.NoError(t, err)
	require.NotNil(t, result1)

	// Upload the same attachment again
	result2, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(strings.NewReader(content)))
	require.NoError(t, err)
	require.NotNil(t, result2)

	// Should return the same asset
	require.Equal(t, result1.Asset.ID, result2.Asset.ID)
	require.Equal(t, result1.Asset.Sha256, result2.Asset.Sha256)

	// Both should have the same URL
	expectedURL := fmt.Sprintf("%s?id=%s&project_id=%s", srv.ServeChatAttachmentAssetsPath(), result1.Asset.ID, projectID.String())
	require.Equal(t, expectedURL, result1.URL)
	require.Equal(t, expectedURL, result2.URL)
}

func TestService_UploadChatAttachment_InvalidContentType(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	_, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "invalid-content-type",
		ContentLength:    100,
	}, io.NopCloser(strings.NewReader("test")))

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnsupportedMedia, oopsErr.Code)
}

func TestService_UploadChatAttachment_WithChatSessionToken_Success(t *testing.T) {
	t.Parallel()

	// Get the base context (with auth context containing real org/project) and test instance
	baseCtx, ti := newTestAssetsService(t)

	// Get the auth context that was set up with real org/project
	authCtx, ok := contextvalues.GetAuthContext(baseCtx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	require.NotNil(t, authCtx.ProjectSlug)

	projectID := *authCtx.ProjectID
	orgID := authCtx.ActiveOrganizationID
	orgSlug := authCtx.OrganizationSlug
	projectSlug := *authCtx.ProjectSlug

	// Generate a chat session token using the real org/project IDs
	token, _, err := ti.chatSessionsManager.GenerateToken(t.Context(), chatsessions.ChatSessionClaims{
		OrgID:            orgID,
		ProjectID:        projectID.String(),
		OrganizationSlug: orgSlug,
		ProjectSlug:      projectSlug,
	}, "http://localhost", 3600)
	require.NoError(t, err)

	// Authorize with the token to get context with auth
	ctx, err := ti.chatSessionsManager.Authorize(t.Context(), token)
	require.NoError(t, err)

	content := "chat session uploaded content"
	contentType := "text/plain"
	contentLength := int64(len(content))

	result, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:       nil,
		SessionToken:      nil,
		ProjectSlugInput:  nil,
		ChatSessionsToken: &token,
		ContentType:       contentType,
		ContentLength:     contentLength,
	}, io.NopCloser(strings.NewReader(content)))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Asset)

	require.NotEqual(t, uuid.Nil.String(), result.Asset.ID)
	require.Equal(t, "chat_attachment", result.Asset.Kind)
	require.Equal(t, contentType, result.Asset.ContentType)
	require.Equal(t, contentLength, result.Asset.ContentLength)
	require.Empty(t, result.Asset.Sha256, "chat attachments store no unkeyed digest")
	require.NotEmpty(t, result.Asset.CreatedAt)
	require.NotEmpty(t, result.Asset.UpdatedAt)

	// Verify the URL is correctly formatted with the project ID from the token
	expectedURL := fmt.Sprintf("%s?id=%s&project_id=%s", srv.ServeChatAttachmentAssetsPath(), result.Asset.ID, projectID.String())
	require.Equal(t, expectedURL, result.URL)
}

func TestService_UploadChatAttachment_WithChatSessionToken_ImagePng(t *testing.T) {
	t.Parallel()

	baseCtx, ti := newTestAssetsService(t)

	authCtx, ok := contextvalues.GetAuthContext(baseCtx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	require.NotNil(t, authCtx.ProjectSlug)

	token, _, err := ti.chatSessionsManager.GenerateToken(t.Context(), chatsessions.ChatSessionClaims{
		OrgID:            authCtx.ActiveOrganizationID,
		ProjectID:        authCtx.ProjectID.String(),
		OrganizationSlug: authCtx.OrganizationSlug,
		ProjectSlug:      *authCtx.ProjectSlug,
	}, "http://localhost", 3600)
	require.NoError(t, err)

	ctx, err := ti.chatSessionsManager.Authorize(t.Context(), token)
	require.NoError(t, err)

	content := "fake png image content uploaded via chat session"
	contentType := "image/png"
	contentLength := int64(len(content))

	result, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:       nil,
		SessionToken:      nil,
		ProjectSlugInput:  nil,
		ChatSessionsToken: &token,
		ContentType:       contentType,
		ContentLength:     contentLength,
	}, io.NopCloser(strings.NewReader(content)))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Asset)

	require.NotEqual(t, uuid.Nil.String(), result.Asset.ID)
	require.Equal(t, "chat_attachment", result.Asset.Kind)
	require.Equal(t, contentType, result.Asset.ContentType)
	require.Equal(t, contentLength, result.Asset.ContentLength)
	require.Empty(t, result.Asset.Sha256, "chat attachments store no unkeyed digest")
}

func TestService_UploadChatAttachment_WithChatSessionToken_AudioMp3(t *testing.T) {
	t.Parallel()

	baseCtx, ti := newTestAssetsService(t)

	authCtx, ok := contextvalues.GetAuthContext(baseCtx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	require.NotNil(t, authCtx.ProjectSlug)

	token, _, err := ti.chatSessionsManager.GenerateToken(t.Context(), chatsessions.ChatSessionClaims{
		OrgID:            authCtx.ActiveOrganizationID,
		ProjectID:        authCtx.ProjectID.String(),
		OrganizationSlug: authCtx.OrganizationSlug,
		ProjectSlug:      *authCtx.ProjectSlug,
	}, "http://localhost", 3600)
	require.NoError(t, err)

	ctx, err := ti.chatSessionsManager.Authorize(t.Context(), token)
	require.NoError(t, err)

	content := "fake mp3 audio content uploaded via chat session"
	contentType := "audio/mpeg"
	contentLength := int64(len(content))

	result, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:       nil,
		SessionToken:      nil,
		ProjectSlugInput:  nil,
		ChatSessionsToken: &token,
		ContentType:       contentType,
		ContentLength:     contentLength,
	}, io.NopCloser(strings.NewReader(content)))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Asset)

	require.NotEqual(t, uuid.Nil.String(), result.Asset.ID)
	require.Equal(t, "chat_attachment", result.Asset.Kind)
	require.Equal(t, contentType, result.Asset.ContentType)
	require.Equal(t, contentLength, result.Asset.ContentLength)
	require.Empty(t, result.Asset.Sha256, "chat attachments store no unkeyed digest")
}

func TestService_UploadChatAttachment_WithChatSessionToken_DuplicateAsset(t *testing.T) {
	t.Parallel()

	baseCtx, ti := newTestAssetsService(t)

	authCtx, ok := contextvalues.GetAuthContext(baseCtx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	require.NotNil(t, authCtx.ProjectSlug)

	projectID := *authCtx.ProjectID

	token, _, err := ti.chatSessionsManager.GenerateToken(t.Context(), chatsessions.ChatSessionClaims{
		OrgID:            authCtx.ActiveOrganizationID,
		ProjectID:        projectID.String(),
		OrganizationSlug: authCtx.OrganizationSlug,
		ProjectSlug:      *authCtx.ProjectSlug,
	}, "http://localhost", 3600)
	require.NoError(t, err)

	ctx, err := ti.chatSessionsManager.Authorize(t.Context(), token)
	require.NoError(t, err)

	content := "duplicate chat attachment content via chat session"
	contentType := "text/plain"
	contentLength := int64(len(content))

	// Upload the first attachment
	result1, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:       nil,
		SessionToken:      nil,
		ProjectSlugInput:  nil,
		ChatSessionsToken: &token,
		ContentType:       contentType,
		ContentLength:     contentLength,
	}, io.NopCloser(strings.NewReader(content)))
	require.NoError(t, err)
	require.NotNil(t, result1)

	// Upload the same attachment again
	result2, err := ti.service.UploadChatAttachment(ctx, &assets.UploadChatAttachmentForm{
		ApikeyToken:       nil,
		SessionToken:      nil,
		ProjectSlugInput:  nil,
		ChatSessionsToken: &token,
		ContentType:       contentType,
		ContentLength:     contentLength,
	}, io.NopCloser(strings.NewReader(content)))
	require.NoError(t, err)
	require.NotNil(t, result2)

	// Should return the same asset
	require.Equal(t, result1.Asset.ID, result2.Asset.ID)
	require.Equal(t, result1.Asset.Sha256, result2.Asset.Sha256)

	// Both should have the same URL
	expectedURL := fmt.Sprintf("%s?id=%s&project_id=%s", srv.ServeChatAttachmentAssetsPath(), result1.Asset.ID, projectID.String())
	require.Equal(t, expectedURL, result1.URL)
	require.Equal(t, expectedURL, result2.URL)
}

// A stored chat attachment row must not let anyone with the database confirm
// guessed content: no unkeyed digest in sha256, the name, or the storage path.
func TestService_UploadChatAttachment_StoresKeyedHashNotDigest(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	content := "guessable chat attachment"
	digest := sha256.Sum256([]byte(content))
	digestHex := hex.EncodeToString(digest[:])

	result, err := ti.service.UploadChatAttachment(ctx, textAttachmentForm(content), io.NopCloser(strings.NewReader(content)))
	require.NoError(t, err)

	row, err := ti.repo.GetProjectAsset(ctx, repo.GetProjectAssetParams{
		ProjectID: *authCtx.ProjectID,
		ID:        uuid.MustParse(result.Asset.ID),
	})
	require.NoError(t, err)

	require.False(t, row.Sha256.Valid, "sha256 stays null for chat attachments")
	require.True(t, row.ContentMac.Valid)
	require.True(t, strings.HasPrefix(row.ContentMac.String, "v1:"), "content_mac records its pepper version")
	require.NotContains(t, row.ContentMac.String, digestHex)
	require.NotContains(t, row.Name, digestHex)
	require.NotContains(t, row.Url, digestHex)
}

// Without a pepper there is no keyed hash to deduplicate on, so each upload
// stores its own row instead of falling back to an unkeyed digest.
func TestService_UploadChatAttachment_WithoutPepperDoesNotDeduplicate(t *testing.T) {
	t.Parallel()

	tracerProvider := testenv.NewTracerProvider(t)
	guardianPolicy, err := guardian.NewUnsafePolicy(tracerProvider, []string{})
	require.NoError(t, err)
	ctx, ti := newTestAssetsServiceWithKeys(t, guardianPolicy, nil)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	content := "attachment uploaded without a pepper"

	first, err := ti.service.UploadChatAttachment(ctx, textAttachmentForm(content), io.NopCloser(strings.NewReader(content)))
	require.NoError(t, err)
	second, err := ti.service.UploadChatAttachment(ctx, textAttachmentForm(content), io.NopCloser(strings.NewReader(content)))
	require.NoError(t, err)
	require.NotEqual(t, first.Asset.ID, second.Asset.ID)

	row, err := ti.repo.GetProjectAsset(ctx, repo.GetProjectAssetParams{
		ProjectID: *authCtx.ProjectID,
		ID:        uuid.MustParse(first.Asset.ID),
	})
	require.NoError(t, err)
	require.False(t, row.Sha256.Valid)
	require.False(t, row.ContentMac.Valid)
}

// Re-uploading an attachment whose stored object went missing repairs the
// existing row, so the serve URL already shared in chats works again.
func TestService_UploadChatAttachment_RepairsMissingObjectKeepingID(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	content := "attachment whose object goes missing"

	first, err := ti.service.UploadChatAttachment(ctx, textAttachmentForm(content), io.NopCloser(strings.NewReader(content)))
	require.NoError(t, err)

	before, err := ti.repo.GetProjectAsset(ctx, repo.GetProjectAssetParams{ProjectID: *authCtx.ProjectID, ID: uuid.MustParse(first.Asset.ID)})
	require.NoError(t, err)
	beforeURL, err := url.Parse(before.Url)
	require.NoError(t, err)
	require.NoError(t, ti.storage.Delete(ctx, beforeURL))

	second, err := ti.service.UploadChatAttachment(ctx, textAttachmentForm(content), io.NopCloser(strings.NewReader(content)))
	require.NoError(t, err)
	require.Equal(t, first.Asset.ID, second.Asset.ID)
	require.Equal(t, first.URL, second.URL)

	after, err := ti.repo.GetProjectAsset(ctx, repo.GetProjectAssetParams{ProjectID: *authCtx.ProjectID, ID: before.ID})
	require.NoError(t, err)
	require.NotEqual(t, before.Url, after.Url)
	afterURL, err := url.Parse(after.Url)
	require.NoError(t, err)
	exists, err := ti.storage.Exists(ctx, afterURL)
	require.NoError(t, err)
	require.True(t, exists)
}

// When a concurrent upload of the same bytes inserts first, the live row keeps
// the object it references; the later writer's URL is not adopted.
func TestCreateChatAttachmentAsset_ConflictKeepsLiveURL(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	params := repo.CreateChatAttachmentAssetParams{
		Name:           "attachment-first.txt",
		Url:            "file:///first.txt",
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		ContentMac:     conv.ToPGText("v1:shared"),
		Kind:           "chat_attachment",
		ContentType:    "text/plain",
		ContentLength:  4,
	}
	first, err := ti.repo.CreateChatAttachmentAsset(ctx, params)
	require.NoError(t, err)

	params.Name = "attachment-second.txt"
	params.Url = "file:///second.txt"
	second, err := ti.repo.CreateChatAttachmentAsset(ctx, params)
	require.NoError(t, err)

	require.Equal(t, first.ID, second.ID)
	require.Equal(t, "file:///first.txt", second.Url)
}

func textAttachmentForm(content string) *assets.UploadChatAttachmentForm {
	return &assets.UploadChatAttachmentForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "text/plain",
		ContentLength:    int64(len(content)),
	}
}
