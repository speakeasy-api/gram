package assets_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/gen/assets"
	svc "github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assets/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestService_UploadFunctions_Success(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	fixturePath := filepath.Clean(filepath.Join("fixtures", "valid-js.zip"))
	functionsContent, err := os.ReadFile(fixturePath)
	require.NoError(t, err)

	sha := sha256.Sum256(functionsContent)
	expectedSha256 := hex.EncodeToString(sha[:])
	contentType := "application/zip"
	contentLength := int64(len(functionsContent))
	beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAssetCreate)
	require.NoError(t, err)

	result, err := ti.service.UploadFunctions(ctx, &assets.UploadFunctionsForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(bytes.NewBuffer(functionsContent)))

	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Asset)

	require.NotEqual(t, uuid.Nil.String(), result.Asset.ID)
	require.Equal(t, "functions", result.Asset.Kind)
	require.Equal(t, contentType, result.Asset.ContentType)
	require.Equal(t, contentLength, result.Asset.ContentLength)
	require.Equal(t, expectedSha256, result.Asset.Sha256)
	require.NotEmpty(t, result.Asset.CreatedAt)
	require.NotEmpty(t, result.Asset.UpdatedAt)

	afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAssetCreate)
	require.NoError(t, err)
	require.Equal(t, beforeCount+1, afterCount)
}

func TestService_UploadFunctions_Unauthorized(t *testing.T) {
	t.Parallel()

	_, ti := newTestAssetsService(t)
	ctx := t.Context()
	beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAssetCreate)
	require.NoError(t, err)

	// Create context without auth
	_, err = ti.service.UploadFunctions(ctx, &assets.UploadFunctionsForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/zip",
		ContentLength:    100,
	}, io.NopCloser(strings.NewReader("test")))

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnauthorized, oopsErr.Code)

	afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAssetCreate)
	require.NoError(t, err)
	require.Equal(t, beforeCount, afterCount)
}

func TestService_UploadFunctions_NoContent(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	_, err := ti.service.UploadFunctions(ctx, &assets.UploadFunctionsForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/zip",
		ContentLength:    0,
	}, io.NopCloser(strings.NewReader("")))

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
	require.Contains(t, oopsErr.Error(), "no content")
}

func TestService_UploadFunctions_ContentTooLarge(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	contentLength := int64(svc.MaxFileSizeFunctions + 100)

	_, err := ti.service.UploadFunctions(ctx, &assets.UploadFunctionsForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/zip",
		ContentLength:    contentLength,
	}, io.NopCloser(strings.NewReader("test")))

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestService_UploadFunctions_UnsupportedContentType(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	contentType := "image/png"
	contentLength := int64(100)

	_, err := ti.service.UploadFunctions(ctx, &assets.UploadFunctionsForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(strings.NewReader("fake png content")))

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnsupportedMedia, oopsErr.Code)
}

func TestService_UploadFunctions_DuplicateAsset(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	// Read valid fixture file
	fixturePath := filepath.Clean(filepath.Join("fixtures", "valid-py.zip"))
	functionsContent, err := os.ReadFile(fixturePath)
	require.NoError(t, err)

	contentType := "application/zip"
	contentLength := int64(len(functionsContent))
	beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAssetCreate)
	require.NoError(t, err)

	// Upload the first functions package
	result1, err := ti.service.UploadFunctions(ctx, &assets.UploadFunctionsForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(bytes.NewBuffer(functionsContent)))
	require.NoError(t, err)
	require.NotNil(t, result1)
	afterFirstCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAssetCreate)
	require.NoError(t, err)
	require.Equal(t, beforeCount+1, afterFirstCount)

	// Upload the same functions package again
	result2, err := ti.service.UploadFunctions(ctx, &assets.UploadFunctionsForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(bytes.NewBuffer(functionsContent)))
	require.NoError(t, err)
	require.NotNil(t, result2)

	// Should return the same asset
	require.Equal(t, result1.Asset.ID, result2.Asset.ID)
	require.Equal(t, result1.Asset.Sha256, result2.Asset.Sha256)

	afterSecondCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAssetCreate)
	require.NoError(t, err)
	require.Equal(t, afterFirstCount, afterSecondCount)
}

func TestService_UploadFunctions_InvalidContentType(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	_, err := ti.service.UploadFunctions(ctx, &assets.UploadFunctionsForm{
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

func TestService_UploadFunctions_SupportedContentTypes(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	fixturePath := filepath.Clean(filepath.Join("fixtures", "valid-ts.zip"))

	supportedTypes := []struct {
		contentType string
		extension   string
	}{
		{"application/zip", ".zip"},
		{"application/x-zip-compressed", ".zip"},
		{"application/x-zip", ".zip"},
	}

	for _, tt := range supportedTypes {
		t.Run(tt.contentType, func(t *testing.T) {
			t.Parallel()

			functionsContent := cacheBustZipFixture(t, fixturePath)
			contentLength := int64(len(functionsContent))

			result, err := ti.service.UploadFunctions(ctx, &assets.UploadFunctionsForm{
				ApikeyToken:      nil,
				SessionToken:     nil,
				ProjectSlugInput: nil,
				ContentType:      tt.contentType,
				ContentLength:    contentLength,
			}, io.NopCloser(bytes.NewBuffer(functionsContent)))

			require.NoError(t, err)
			require.NotNil(t, result)
			require.NotNil(t, result.Asset)
			require.Equal(t, "functions", result.Asset.Kind)
			require.Equal(t, tt.contentType, result.Asset.ContentType)
		})
	}
}

func TestService_UploadFunctions_InvalidArchive(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	fixturePath := filepath.Clean(filepath.Join("fixtures", "invalid.zip"))
	functionsContent, err := os.ReadFile(fixturePath)
	require.NoError(t, err)

	contentType := "application/zip"
	contentLength := int64(len(functionsContent))

	_, err = ti.service.UploadFunctions(ctx, &assets.UploadFunctionsForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(bytes.NewBuffer(functionsContent)))

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
	require.Contains(t, oopsErr.Error(), "not a valid zip file")
}

func TestService_UploadFunctions_NoEntryPoint(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)

	fixturePath := filepath.Clean(filepath.Join("fixtures", "no-entrypoint.zip"))
	functionsContent, err := os.ReadFile(fixturePath)
	require.NoError(t, err)

	contentType := "application/zip"
	contentLength := int64(len(functionsContent))

	_, err = ti.service.UploadFunctions(ctx, &assets.UploadFunctionsForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(bytes.NewBuffer(functionsContent)))

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
	require.Contains(t, oopsErr.Error(), "no entry point found")
}

func TestService_UploadFunctions_AuditLogMetadata(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)
	fixturePath := filepath.Clean(filepath.Join("fixtures", "valid-js.zip"))
	functionsContent, err := os.ReadFile(fixturePath)
	require.NoError(t, err)
	contentType := "application/zip"
	contentLength := int64(len(functionsContent))
	beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAssetCreate)
	require.NoError(t, err)

	result, err := ti.service.UploadFunctions(ctx, &assets.UploadFunctionsForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      contentType,
		ContentLength:    contentLength,
	}, io.NopCloser(bytes.NewBuffer(functionsContent)))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Asset)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)
	require.NotNil(t, authCtx.ProjectID)

	assetID, err := uuid.Parse(result.Asset.ID)
	require.NoError(t, err)

	storedAsset, err := ti.repo.GetProjectAsset(ctx, repo.GetProjectAssetParams{
		ProjectID: *authCtx.ProjectID,
		ID:        assetID,
	})
	require.NoError(t, err)

	record, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionAssetCreate)
	require.NoError(t, err)
	require.Equal(t, string(audit.ActionAssetCreate), record.Action)
	require.Equal(t, "asset", record.SubjectType)
	require.Equal(t, storedAsset.Name, record.SubjectDisplay)
	require.Empty(t, record.SubjectSlug)
	require.Nil(t, record.BeforeSnapshot)
	require.Nil(t, record.AfterSnapshot)

	metadata, err := audittest.DecodeAuditData(record.Metadata)
	require.NoError(t, err)
	require.Equal(t, urn.NewAsset(urn.AssetKindFunction, assetID).String(), metadata["asset_urn"])

	afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAssetCreate)
	require.NoError(t, err)
	require.Equal(t, beforeCount+1, afterCount)
}

// The assets service deduplicates uploads based on SHA256 hash of the content.
// This function subtly changes the zip file by injecting a random file which
// allows a single fixture to be reused multiple times in tests that do not want
// to hit the deduplication logic.
func cacheBustZipFixture(t *testing.T, fixturePath string) []byte {
	t.Helper()

	// Read the original zip file
	originalContent, err := os.ReadFile(filepath.Clean(fixturePath))
	require.NoError(t, err, "expect to read entire fixture file")

	// Create a buffer to write the modified zip
	buf := new(bytes.Buffer)
	writer := zip.NewWriter(buf)

	// Copy all files from the original zip
	reader, err := zip.NewReader(bytes.NewReader(originalContent), int64(len(originalContent)))
	require.NoError(t, err, "expected to create a zip reader in-memory")

	for _, file := range reader.File {
		rc, err := file.Open()
		require.NoError(t, err, "expected to open file in existing zip")

		w, err := writer.Create(file.Name)
		require.NoError(t, err, "expected to create file in new zip")

		// 10MB limit to avoid unintentional zip bombs
		_, err = io.Copy(w, io.LimitReader(rc, 10*1024*1024))
		require.NoError(t, err, "expected copy to succeed from existing zip to new zip")
		require.NoError(t, rc.Close())
	}

	// Add a new file with random content to bust the cache
	randomFile, err := writer.Create("__cache_bust_" + uuid.New().String() + ".txt")
	require.NoError(t, err)
	_, err = randomFile.Write([]byte(uuid.New().String()))
	require.NoError(t, err)

	err = writer.Close()
	require.NoError(t, err)

	return buf.Bytes()
}

// countingReader records whether the upload body was read.
type countingReader struct {
	reads int
}

func (r *countingReader) Read([]byte) (int, error) {
	r.reads++
	return 0, io.EOF
}

func TestService_UploadFunctions_RefusedWhenFunctionsDisabled(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	guardianPolicy, err := guardian.NewUnsafePolicy(tracerProvider, []string{})
	require.NoError(t, err)
	disabled := svc.NewService(logger, tracerProvider, guardianPolicy, ti.conn, ti.sessionManager, ti.chatSessionsManager, ti.storage, "test-jwt-secret",
		authz.NewEngine(logger, ti.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient()),
		audit.NewLogger(),
		false,
		nil,
	)
	beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAssetCreate)
	require.NoError(t, err)

	body := &countingReader{reads: 0}
	_, err = disabled.UploadFunctions(ctx, &assets.UploadFunctionsForm{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/zip",
		ContentLength:    100,
	}, io.NopCloser(body))

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotImplemented, oopsErr.Code)
	require.Equal(t, "functions are not available on this deployment", oopsErr.Error())
	require.Zero(t, body.reads, "the upload body must not be read on a deployment without Functions")

	afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionAssetCreate)
	require.NoError(t, err)
	require.Equal(t, beforeCount, afterCount)
}
