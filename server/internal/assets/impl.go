package assets

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
	"goa.design/goa/v3/security"

	admingen "github.com/speakeasy-api/gram/server/gen/admin_assets"
	gen "github.com/speakeasy-api/gram/server/gen/assets"
	adminsrv "github.com/speakeasy-api/gram/server/gen/http/admin_assets/server"
	srv "github.com/speakeasy-api/gram/server/gen/http/assets/server"
	orgsrv "github.com/speakeasy-api/gram/server/gen/http/organization_assets/server"
	orggen "github.com/speakeasy-api/gram/server/gen/organization_assets"
	"github.com/speakeasy-api/gram/server/internal/assets/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contentmac"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/inv"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsRepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	mib                       = 1024 * 1024
	MaxFileSizeFunctions      = 15 * mib
	MaxFileSizeOpenAPI        = 10 * mib
	MaxFileSizeImage          = 4 * mib
	MaxFileSizeChatAttachment = 10 * mib
)

type Service struct {
	tracer         trace.Tracer
	logger         *slog.Logger
	guardianPolicy *guardian.Policy
	db             *pgxpool.Pool
	auth           *auth.Auth
	authz          *authz.Engine
	storage        BlobStore
	jwtSecret      string

	chatSessions *chatsessions.Manager
	projects     *projectsRepo.Queries
	repo         *repo.Queries
	audit        *audit.Logger

	// chatAttachmentMACs computes the keyed hash chat attachments deduplicate
	// on. Its zero value means no pepper is configured.
	chatAttachmentMACs contentmac.Hasher

	// functionsAvailable is whether this deployment can run Functions. It
	// comes from the Functions provider, so it is the same for every
	// organization.
	functionsAvailable bool
}

// discardChatAttachmentTimeout bounds the delete of an unreferenced chat
// attachment object once the request has ended. A single object delete takes
// well under a second; ten seconds allows for a slow storage backend without
// holding the goroutine indefinitely.
const discardChatAttachmentTimeout = 10 * time.Second

// chatAttachmentMACPurpose separates the keys chat attachments are hashed
// under from every other use of the content MAC pepper.
const chatAttachmentMACPurpose = "assets/chat-attachment"

var _ gen.Service = (*Service)(nil)
var _ gen.Auther = (*Service)(nil)
var _ orggen.Service = (*Service)(nil)
var _ orggen.Auther = (*Service)(nil)
var _ admingen.Service = (*Service)(nil)
var _ admingen.Auther = (*Service)(nil)

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	guardianPolicy *guardian.Policy,
	db *pgxpool.Pool,
	sessions *sessions.Manager,
	chatSessions *chatsessions.Manager,
	storage BlobStore,
	jwtSecret string,
	authzEngine *authz.Engine,
	auditLogger *audit.Logger,
	functionsAvailable bool,
	contentMACKeys contentmac.Keyring,
) *Service {
	logger = logger.With(attr.SlogComponent("assets"))

	return &Service{
		tracer:         tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/assets"),
		logger:         logger,
		guardianPolicy: guardianPolicy,
		db:             db,
		auth:           auth.New(logger, db, sessions, authzEngine),
		authz:          authzEngine,
		storage:        storage,
		jwtSecret:      jwtSecret,
		chatSessions:   chatSessions,
		projects:       projectsRepo.New(db),
		repo:           repo.New(db),
		audit:          auditLogger,

		chatAttachmentMACs: contentmac.New(contentMACKeys, chatAttachmentMACPurpose),
		functionsAvailable: functionsAvailable,
	}
}

func Attach(mux goahttp.Muxer, service *Service) {
	mw := []func(goa.Endpoint) goa.Endpoint{
		middleware.MapErrors(),
		middleware.TraceMethods(service.tracer),
	}

	endpoints := gen.NewEndpoints(service)
	for _, m := range mw {
		endpoints.Use(m)
	}
	srv.Mount(mux, srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))

	// The organization-tier (organizationAssets) and platform-admin
	// (adminAssets) surfaces share this Service struct; their handlers live in
	// organizationhandlers.go and adminhandlers.go and gate on org:admin and
	// the platform-admin flag respectively.
	orgEndpoints := orggen.NewEndpoints(service)
	for _, m := range mw {
		orgEndpoints.Use(m)
	}
	orgsrv.Mount(mux, orgsrv.New(orgEndpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))

	adminEndpoints := admingen.NewEndpoints(service)
	for _, m := range mw {
		adminEndpoints.Use(m)
	}
	adminsrv.Mount(mux, adminsrv.New(adminEndpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))
}

type priorAuthFailureKey struct{}

// withPriorAuthFailure records why a security scheme refused a credential that
// the request supplied. Goa tries a route's alternative schemes in order and
// returns the last error, so a later scheme whose credential is absent reports
// this error instead of its own 401. A later scheme whose credential is present
// is evaluated normally, and its own failure replaces the recorded error.
func withPriorAuthFailure(ctx context.Context, err error) context.Context {
	return context.WithValue(ctx, priorAuthFailureKey{}, err)
}

func priorAuthFailure(ctx context.Context) (error, bool) {
	err, ok := ctx.Value(priorAuthFailureKey{}).(error)
	return err, ok && err != nil
}

// hasAPIKeySchemeCredential reports whether the request supplied a credential
// for schema. Project slug resolution runs only after another scheme admitted
// the request, so its result always concerns a supplied credential.
func hasAPIKeySchemeCredential(ctx context.Context, key string, schema *security.APIKeyScheme) bool {
	if key != "" || schema == nil || schema.Name == constants.ProjectSlugSecuritySchema {
		return true
	}
	if schema.Name == constants.SessionSecurityScheme {
		cookieToken, ok := contextvalues.GetSessionTokenFromContext(ctx)
		return ok && cookieToken != ""
	}
	return false
}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	supplied := hasAPIKeySchemeCredential(ctx, key, schema)
	if !supplied {
		if priorErr, ok := priorAuthFailure(ctx); ok {
			return ctx, priorErr
		}
	}

	ctx, err := s.auth.Authorize(ctx, key, schema)
	if err != nil {
		if supplied {
			return withPriorAuthFailure(ctx, err), err
		}
		return ctx, err
	}
	return ctx, nil
}

func (s *Service) JWTAuth(ctx context.Context, token string, schema *security.JWTScheme) (context.Context, error) {
	if token == "" {
		if priorErr, ok := priorAuthFailure(ctx); ok {
			return ctx, priorErr
		}
	}

	ctx, err := s.chatSessions.Authorize(ctx, token)
	if err != nil {
		return ctx, err
	}

	ctx, err = s.authz.PrepareContext(ctx)
	if err != nil {
		var shareable *oops.ShareableError
		if errors.As(err, &shareable) && shareable.Code != oops.CodeUnexpected {
			return ctx, fmt.Errorf("chat session authorization: %w", err)
		}
		return ctx, oops.E(oops.CodeUnexpected, err, "load access grants").LogError(ctx, s.logger)
	}
	return ctx, nil
}

func isLegacyProducerAPIKey(ctx context.Context, authCtx *contextvalues.AuthContext) bool {
	mode, ok := contextvalues.APIKeyAuthorization(ctx)
	return ok &&
		mode == contextvalues.APIKeyAuthorizationModeLegacy &&
		authCtx.APIKeyID != "" &&
		slices.Contains(authCtx.APIKeyScopes, auth.APIKeyScopeProducer.String())
}

func isPrincipalCredentialCaller(ctx context.Context) bool {
	if _, ok := contextvalues.PrincipalCredentialAuthorization(ctx); ok {
		return true
	}
	if mode, ok := contextvalues.APIKeyAuthorization(ctx); ok && mode == contextvalues.APIKeyAuthorizationModePrincipal {
		return true
	}
	if actor, ok := contextvalues.AuthenticatedActor(ctx); ok && actor.Type == urn.PrincipalTypeWorkload {
		return true
	}
	return false
}

// authorizeProjectAssetRead enforces project:read for RBAC-enforced callers
// (browser sessions, principal-backed keys, and enforced acting surfaces) and
// admits only producer-scoped API keys when RBAC is not enforced.
func (s *Service) authorizeProjectAssetRead(ctx context.Context, authCtx *contextvalues.AuthContext, projectID uuid.UUID) error {
	enforced, err := s.authz.ShouldEnforce(ctx)
	if err != nil {
		if _, ok := errors.AsType[*oops.ShareableError](err); ok {
			return err
		}
		return oops.E(oops.CodeUnexpected, err, "check authorization enforcement").LogError(ctx, s.logger)
	}
	if enforced {
		return s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(projectID)).Read())
	}
	if isLegacyProducerAPIKey(ctx, authCtx) {
		return nil
	}
	return oops.C(oops.CodeForbidden)
}

// authorizeChatAttachmentRead applies sensitive-content session restrictions
// (including signed issuance provenance on dashboard-derived chat JWTs) and
// enforces project:read for human sessions (and chat:read for principal
// credentials, which cannot hold chat:read). When RBAC is not enforced, only
// producer-scoped API keys and non-dashboard chat-session tokens are admitted.
func (s *Service) authorizeChatAttachmentRead(ctx context.Context, authCtx *contextvalues.AuthContext, projectID uuid.UUID) error {
	if err := authz.CheckSensitiveContentAccess(ctx); err != nil {
		return fmt.Errorf("authorize chat attachment access: %w", err)
	}
	if contextvalues.IsUnverifiedDashboardChatSession(ctx) && authCtx.ActiveOrganizationID != constants.DemoOrganizationID {
		return oops.C(oops.CodeForbidden)
	}

	enforced, err := s.authz.ShouldEnforce(ctx)
	if err != nil {
		if _, ok := errors.AsType[*oops.ShareableError](err); ok {
			return err
		}
		return oops.E(oops.CodeUnexpected, err, "check authorization enforcement").LogError(ctx, s.logger)
	}
	if enforced {
		if isPrincipalCredentialCaller(ctx) {
			return s.authz.Require(ctx, authz.Chats(authz.ProjectIDOf(projectID)).Read())
		}
		return s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(projectID)).Read())
	}
	if isLegacyProducerAPIKey(ctx, authCtx) ||
		(contextvalues.HasChatSessionAuthorization(ctx) && (authCtx.APIKeyID != "" || authCtx.UserID == "")) {
		return nil
	}
	return oops.C(oops.CodeForbidden)
}

func (s *Service) ListAssets(ctx context.Context, payload *gen.ListAssetsPayload) (*gen.ListAssetsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	assets, err := s.repo.ListAssets(ctx, *authCtx.ProjectID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("list assets: %w", err), "error listing assets")
	}

	assetsResult := make([]*gen.Asset, len(assets))
	for i, asset := range assets {
		assetsResult[i] = &gen.Asset{
			ID:            asset.ID.String(),
			Kind:          asset.Kind,
			Sha256:        asset.Sha256.String,
			ContentType:   asset.ContentType,
			ContentLength: asset.ContentLength,
			CreatedAt:     asset.CreatedAt.Time.Format(time.RFC3339),
			UpdatedAt:     asset.UpdatedAt.Time.Format(time.RFC3339),
		}
	}

	return &gen.ListAssetsResult{
		Assets: assetsResult,
	}, nil
}

func (s *Service) ServeImage(ctx context.Context, payload *gen.ServeImageForm) (*gen.ServeImageResult, io.ReadCloser, error) {
	assetID, err := uuid.Parse(payload.ID)
	if err != nil || assetID == uuid.Nil {
		return nil, nil, oops.E(oops.CodeBadRequest, fmt.Errorf("parse asset id: %w", err), "invalid asset id")
	}

	row, err := s.repo.GetImageAssetURL(ctx, assetID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil, oops.C(oops.CodeNotFound)
	case err != nil:
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("get image asset url: %w", err), "error loading asset")
	}

	assetURL, err := url.Parse(row.Url)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("parse asset url: %w", err), "error loading asset")
	}

	exists, err := s.storage.Exists(ctx, assetURL)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("check if asset exists: %w", err), "error loading asset")
	}

	if !exists {
		return nil, nil, oops.C(oops.CodeNotFound)
	}

	body, err := s.storage.Read(ctx, assetURL)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("read asset: %w", err), "error fetching asset")
	}

	var csp *string
	if row.ContentType == "image/svg+xml" {
		csp = new("default-src 'none'; script-src 'none'; style-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; sandbox")
	}
	return &gen.ServeImageResult{
		ContentSecurityPolicy:     csp,
		XContentTypeOptions:       new("nosniff"),
		ContentType:               row.ContentType,
		ContentLength:             row.ContentLength,
		LastModified:              row.UpdatedAt.Time.Format(time.RFC1123),
		AccessControlAllowOrigin:  new("*"),
		CrossOriginResourcePolicy: "cross-origin",
	}, body, nil
}

func (s *Service) UploadImage(ctx context.Context, payload *gen.UploadImageForm, reader io.ReadCloser) (res *gen.UploadImageResult, err error) {
	defer o11y.LogDefer(ctx, s.logger, "failed to close image upload reader", func() error {
		return reader.Close()
	})

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := authz.RequireWritable(ctx); err != nil {
		return nil, err
	}

	result, err := s.downloadPendingAsset(ctx, reader, &downloadAuthorizedAssetParams{
		maxLength:     MaxFileSizeImage,
		contentLength: payload.ContentLength,
		contentType:   payload.ContentType,
	})
	if err != nil {
		return nil, err
	}
	defer o11y.LogDefer(ctx, s.logger, "failed to clean up image upload", func() error {
		return result.cleanup()
	})

	logger := s.logger

	existing, err := s.findExistingAsset(ctx, &findAssetParams{
		tier:           tierProject,
		projectID:      *authCtx.ProjectID,
		organizationID: authCtx.ActiveOrganizationID,
		hash:           result.hash,
	})
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return &gen.UploadImageResult{Asset: existing}, nil
	}

	inContentType, _, err := mime.ParseMediaType(payload.ContentType)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("parse content type: %w", err), "error parsing content type")
	}

	mimeType, ext, err := sniffMimeType(sniffMimeTypeParams{
		contentLength: payload.ContentLength,
		inputMimeType: inContentType,
		allowedTypes:  []string{"image/png", "image/jpeg", "image/gif", "image/webp"},
	})
	if err != nil {
		return nil, err
	}

	filename := fmt.Sprintf("image-%s%s", result.hash, ext)
	uri, err := s.uploadAsset(ctx, &uploadAssetParams{
		tier:           tierProject,
		projectID:      *authCtx.ProjectID,
		organizationID: authCtx.ActiveOrganizationID,
		filename:       filename,
		contentType:    mimeType,
		contentLength:  payload.ContentLength,
		file:           result.file,
	})
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing image assets").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	ar := s.repo.WithTx(dbtx)

	asset, err := ar.CreateAsset(ctx, repo.CreateAssetParams{
		Name:           filename,
		Url:            uri.String(),
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		Sha256:         conv.ToPGText(result.hash),
		Kind:           "image",
		ContentType:    inContentType,
		ContentLength:  payload.ContentLength,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("create asset in database: %w", err), "error saving document info").LogError(ctx, logger)
	}

	if err := s.audit.LogAssetCreate(ctx, dbtx, audit.LogAssetCreateEvent{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},

		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,

		AssetURN:  urn.NewAsset(urn.AssetKindImage, asset.ID),
		AssetName: asset.Name,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to save image asset creation audit log").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to save image asset").LogError(ctx, logger)
	}

	return &gen.UploadImageResult{
		Asset: &gen.Asset{
			ID:            asset.ID.String(),
			Kind:          asset.Kind,
			Sha256:        asset.Sha256.String,
			ContentType:   asset.ContentType,
			ContentLength: asset.ContentLength,
			CreatedAt:     asset.CreatedAt.Time.Format(time.RFC3339),
			UpdatedAt:     asset.UpdatedAt.Time.Format(time.RFC3339),
		},
	}, nil
}

func (s *Service) UploadFunctions(ctx context.Context, payload *gen.UploadFunctionsForm, reader io.ReadCloser) (*gen.UploadFunctionsResult, error) {
	defer o11y.LogDefer(ctx, s.logger, "failed to close functions upload reader", func() error {
		return reader.Close()
	})

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := authz.RequireWritable(ctx); err != nil {
		return nil, err
	}

	logger := s.logger

	// Refused before the body is read, so a disabled deployment never buffers
	// an archive it cannot run. The message matches functions.ErrFunctionsDisabled,
	// which this package cannot import because functions imports assets.
	if !s.functionsAvailable {
		return nil, oops.E(oops.CodeNotImplemented, nil, "functions are not available on this deployment").LogWarn(ctx, logger)
	}

	result, err := s.downloadPendingAsset(ctx, reader, &downloadAuthorizedAssetParams{
		maxLength:     MaxFileSizeFunctions,
		contentLength: payload.ContentLength,
		contentType:   payload.ContentType,
	})
	if err != nil {
		return nil, err
	}
	defer o11y.LogDefer(ctx, s.logger, "failed to clean up functions upload", func() error {
		return result.cleanup()
	})

	existing, err := s.findExistingAsset(ctx, &findAssetParams{
		tier:           tierProject,
		projectID:      *authCtx.ProjectID,
		organizationID: authCtx.ActiveOrganizationID,
		hash:           result.hash,
	})
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return &gen.UploadFunctionsResult{Asset: existing}, nil
	}

	contentType, _, err := mime.ParseMediaType(payload.ContentType)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("parse content type: %w", err), "error parsing content type")
	}

	mimeType, ext, err := sniffMimeType(sniffMimeTypeParams{
		contentLength: payload.ContentLength,
		inputMimeType: contentType,
		allowedTypes:  []string{"application/zip", "application/x-zip-compressed", "application/x-zip"},
	})
	if err != nil {
		return nil, err
	}

	if err := validateFunctionsArchive(ctx, s.logger, result.file.Name()); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid functions archive: %s", err.Error()).LogError(ctx, logger)
	}

	filename := fmt.Sprintf("functions-%s%s", result.hash, ext)
	uri, err := s.uploadAsset(ctx, &uploadAssetParams{
		tier:           tierProject,
		projectID:      *authCtx.ProjectID,
		organizationID: authCtx.ActiveOrganizationID,
		filename:       filename,
		contentType:    mimeType,
		contentLength:  payload.ContentLength,
		file:           result.file,
	})
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing function assets").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	ar := s.repo.WithTx(dbtx)

	asset, err := ar.CreateAsset(ctx, repo.CreateAssetParams{
		Name:           filename,
		Url:            uri.String(),
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		Sha256:         conv.ToPGText(result.hash),
		Kind:           "functions",
		ContentType:    contentType,
		ContentLength:  payload.ContentLength,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("create asset in database: %w", err), "error saving document info").LogError(ctx, logger)
	}

	if err := s.audit.LogAssetCreate(ctx, dbtx, audit.LogAssetCreateEvent{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},

		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,

		AssetURN:  urn.NewAsset(urn.AssetKindFunction, asset.ID),
		AssetName: asset.Name,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to save function asset creation audit log").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to save function asset").LogError(ctx, logger)
	}

	return &gen.UploadFunctionsResult{
		Asset: &gen.Asset{
			ID:            asset.ID.String(),
			Kind:          asset.Kind,
			Sha256:        asset.Sha256.String,
			ContentType:   asset.ContentType,
			ContentLength: asset.ContentLength,
			CreatedAt:     asset.CreatedAt.Time.Format(time.RFC3339),
			UpdatedAt:     asset.UpdatedAt.Time.Format(time.RFC3339),
		},
	}, nil
}

func (s *Service) UploadOpenAPIv3(ctx context.Context, payload *gen.UploadOpenAPIv3Form, reader io.ReadCloser) (*gen.UploadOpenAPIv3Result, error) {
	defer o11y.LogDefer(ctx, s.logger, "failed to close openapi v3 upload reader", func() error {
		return reader.Close()
	})

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := authz.RequireWritable(ctx); err != nil {
		return nil, err
	}

	logger := s.logger

	result, err := s.downloadPendingAsset(ctx, reader, &downloadAuthorizedAssetParams{
		maxLength:     MaxFileSizeOpenAPI,
		contentLength: payload.ContentLength,
		contentType:   payload.ContentType,
	})
	if err != nil {
		return nil, err
	}
	defer o11y.LogDefer(ctx, s.logger, "failed to clean up openapi v3 upload", func() error {
		return result.cleanup()
	})

	existing, err := s.findExistingAsset(ctx, &findAssetParams{
		tier:           tierProject,
		projectID:      *authCtx.ProjectID,
		organizationID: authCtx.ActiveOrganizationID,
		hash:           result.hash,
	})
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return &gen.UploadOpenAPIv3Result{Asset: existing}, nil
	}

	contentType, _, err := mime.ParseMediaType(payload.ContentType)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("parse content type: %w", err), "error parsing content type")
	}

	mimeType, ext, err := sniffMimeType(sniffMimeTypeParams{
		contentLength: payload.ContentLength,
		inputMimeType: contentType,
		allowedTypes:  []string{"application/yaml", "application/x-yaml", "text/yaml", "text/x-yaml", "application/json", "text/json"},
	})
	if err != nil {
		return nil, err
	}

	filename := fmt.Sprintf("openapi-%s%s", result.hash, ext)
	uri, err := s.uploadAsset(ctx, &uploadAssetParams{
		tier:           tierProject,
		projectID:      *authCtx.ProjectID,
		organizationID: authCtx.ActiveOrganizationID,
		filename:       filename,
		contentType:    mimeType,
		contentLength:  payload.ContentLength,
		file:           result.file,
	})
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing OpenAPI assets").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	ar := s.repo.WithTx(dbtx)

	asset, err := ar.CreateAsset(ctx, repo.CreateAssetParams{
		Name:           filename,
		Url:            uri.String(),
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		Sha256:         conv.ToPGText(result.hash),
		Kind:           "openapiv3",
		ContentType:    contentType,
		ContentLength:  payload.ContentLength,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("create asset in database: %w", err), "error saving document info").LogError(ctx, logger)
	}

	if err := s.audit.LogAssetCreate(ctx, dbtx, audit.LogAssetCreateEvent{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},

		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,

		AssetURN:  urn.NewAsset(urn.AssetKindOpenAPI, asset.ID),
		AssetName: asset.Name,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to save OpenAPI asset creation audit log").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to save OpenAPI asset").LogError(ctx, logger)
	}

	return &gen.UploadOpenAPIv3Result{
		Asset: &gen.Asset{
			ID:            asset.ID.String(),
			Kind:          asset.Kind,
			Sha256:        asset.Sha256.String,
			ContentType:   asset.ContentType,
			ContentLength: asset.ContentLength,
			CreatedAt:     asset.CreatedAt.Time.Format(time.RFC3339),
			UpdatedAt:     asset.UpdatedAt.Time.Format(time.RFC3339),
		},
	}, nil
}

type downloadAuthorizedAssetParams struct {
	maxLength     int64
	contentLength int64
	contentType   string
}
type downloadPendingAssetResult struct {
	file    *os.File
	hash    string
	cleanup func() error
}

func (s *Service) downloadPendingAsset(ctx context.Context, reader io.Reader, params *downloadAuthorizedAssetParams) (*downloadPendingAssetResult, error) {
	// Handlers authenticate and resolve their asset owner before calling this,
	// so the check here is tier-agnostic defense-in-depth: no anonymous path
	// may buffer request bytes to disk.
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	return s.downloadAuthorizedAsset(ctx, reader, params)
}

// downloadAuthorizedAsset is called only after the owning handler authenticates.
func (s *Service) downloadAuthorizedAsset(ctx context.Context, reader io.Reader, params *downloadAuthorizedAssetParams) (*downloadPendingAssetResult, error) {
	if params.contentLength == 0 {
		return nil, oops.E(oops.CodeBadRequest, nil, "no content")
	}

	if params.contentLength > params.maxLength {
		return nil, oops.E(oops.CodeBadRequest, nil, "content length exceeds 8 MiB limit")
	}

	f, err := os.CreateTemp("", "asset-*")
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("create temp file: %w", err), "error downloading document")
	}

	cleanup := func() error {
		return os.Remove(f.Name())
	}
	defer func() {
		if err == nil {
			// caller will clean up file after using it
			return
		}

		if cerr := cleanup(); cerr != nil {
			s.logger.ErrorContext(ctx, "failed to cleanup temp file", attr.SlogError(cerr))
		}
	}()

	h := sha256.New()
	writer := bufio.NewWriterSize(io.MultiWriter(f, h), 4096)
	_, err = io.Copy(writer, io.LimitReader(reader, params.contentLength))
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("copy to temp file: %w", err), "error downloading file")
	}
	if err := writer.Flush(); err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("flush writer: %w", err), "error downloading file")
	}

	// A response with no (or an unreliable) declared length is capped at
	// maxLength above via the LimitReader, which silently truncates rather
	// than erroring if the body is actually longer. Detect that by reading
	// one more byte: a real EOF here means the body was fully consumed
	// within the limit; any byte means it was cut off.
	var overflow [1]byte
	if n, peekErr := reader.Read(overflow[:]); n > 0 || (peekErr != nil && !errors.Is(peekErr, io.EOF)) {
		return nil, oops.E(oops.CodeBadRequest, nil, "content exceeds size limit")
	}

	off, err := f.Seek(0, io.SeekStart)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("seek to start: %w", err), "error reading file")
	}
	if off != 0 {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("seek to start: offset not 0: %d", off), "error reading file")
	}

	return &downloadPendingAssetResult{
		file:    f,
		hash:    hex.EncodeToString(h.Sum(nil)),
		cleanup: cleanup,
	}, nil
}

type findAssetParams struct {
	tier           assetTier
	projectID      uuid.UUID
	organizationID string
	hash           string
}

func (s *Service) findExistingAsset(ctx context.Context, params *findAssetParams) (*gen.Asset, error) {
	var asset repo.Asset
	var err error

	switch params.tier {
	case tierProject:
		asset, err = s.repo.GetProjectAssetBySHA256(ctx, repo.GetProjectAssetBySHA256Params{
			ProjectID: params.projectID,
			Sha256:    conv.ToPGText(params.hash),
		})
	case tierOrganization:
		asset, err = s.repo.GetOrganizationAssetBySHA256(ctx, repo.GetOrganizationAssetBySHA256Params{
			OrganizationID: params.organizationID,
			Sha256:         conv.ToPGText(params.hash),
		})
	case tierPlatform:
		asset, err = s.repo.GetPlatformAssetBySHA256(ctx, conv.ToPGText(params.hash))
	default:
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("find asset by hash: unknown asset tier %q", params.tier), "error loading document data")
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("find asset by hash: %w", err), "error loading document data")
	}
	if asset.ID != uuid.Nil {
		if assetURL, err := url.Parse(asset.Url); err == nil {
			exists, err := s.storage.Exists(ctx, assetURL)
			switch {
			case err != nil:
				s.logger.ErrorContext(ctx, "failed to check if asset exists", attr.SlogURLFull(asset.Url), attr.SlogError(err))
			case exists:
				return &gen.Asset{
					ID:            asset.ID.String(),
					Kind:          asset.Kind,
					Sha256:        asset.Sha256.String,
					ContentType:   asset.ContentType,
					ContentLength: asset.ContentLength,
					CreatedAt:     asset.CreatedAt.Time.Format(time.RFC3339),
					UpdatedAt:     asset.UpdatedAt.Time.Format(time.RFC3339),
				}, nil
			default:
				// it doesn't exist, carry on to create it
			}
		} else {
			s.logger.ErrorContext(ctx, "failed to parse asset url", attr.SlogURLFull(asset.Url), attr.SlogError(err))
		}
	}

	return nil, nil
}

type uploadAssetParams struct {
	tier           assetTier
	projectID      uuid.UUID
	organizationID string
	filename       string
	contentType    string
	contentLength  int64
	file           *os.File
}

func (s *Service) uploadAsset(ctx context.Context, params *uploadAssetParams) (*url.URL, error) {
	key, err := assetStorageKey(params.tier, params.projectID, params.organizationID, params.filename)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("resolve storage key: %w", err), "error writing document")
	}

	dst, uri, err := s.storage.Write(ctx, key, params.contentType, params.contentLength)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("write to blob storage: %w", err), "error writing document")
	}
	defer o11y.LogDefer(ctx, s.logger, "failed to close blob storage writer", func() error {
		if err := dst.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			return fmt.Errorf("close blob storage: %w", err)
		}
		return nil
	})

	n, err := io.CopyBuffer(dst, params.file, make([]byte, 4096))
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("copy to blob storage: %w", err), "error uploading document")
	}
	if n != params.contentLength {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("expected %d bytes, wrote %d", params.contentLength, n), "error uploading document")
	}

	if err := dst.Close(); err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("finalize blob storage: %w", err), "error uploading document")
	}

	return uri, nil
}

type sniffMimeTypeParams struct {
	contentLength int64
	inputMimeType string
	allowedTypes  []string
}

func sniffMimeType(params sniffMimeTypeParams) (mtype string, ext string, err error) {
	if err := inv.Check(
		"sniff mime type parameters",
		"contentLength is set", params.contentLength != 0,
		"inputMimeType is set", params.inputMimeType != "",
		"allowedTypes is set", len(params.allowedTypes) > 0,
	); err != nil {
		return "", "", oops.E(oops.CodeUnexpected, err, "error checking content type")
	}

	if !slices.Contains(params.allowedTypes, params.inputMimeType) {
		return "", "", oops.E(oops.CodeUnsupportedMedia, nil, "unsupported content type: %q with content_length=%d (allowed: %s)", params.inputMimeType, params.contentLength, strings.Join(params.allowedTypes, ", "))
	}

	var exts []string
	switch params.inputMimeType {
	case "image/jpeg":
		exts = []string{".jpg"}
	case "image/png":
		exts = []string{".png"}
	case "image/gif":
		exts = []string{".gif"}
	case "image/webp":
		exts = []string{".webp"}
	case "application/yaml", "application/x-yaml", "text/yaml", "text/x-yaml":
		exts = []string{".yaml"}
	case "application/json", "text/json":
		exts = []string{".json"}
	case "application/zip", "application/x-zip-compressed", "application/x-zip":
		exts = []string{".zip"}
	default:
		exts, err = mime.ExtensionsByType(params.inputMimeType)
		if err != nil {
			return "", "", oops.E(oops.CodeUnsupportedMedia, err, "unsupported content type: %s", params.inputMimeType)
		}
	}

	if len(exts) == 0 {
		exts = []string{""}
	}

	return params.inputMimeType, exts[0], nil
}

func (s *Service) ServeOpenAPIv3(ctx context.Context, payload *gen.ServeOpenAPIv3Form) (*gen.ServeOpenAPIv3Result, io.ReadCloser, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, nil, oops.C(oops.CodeUnauthorized)
	}

	assetID, err := uuid.Parse(payload.ID)
	switch {
	case err != nil:
		return nil, nil, oops.E(oops.CodeBadRequest, fmt.Errorf("parse asset id: %w", err), "invalid asset id")
	case assetID == uuid.Nil:
		return nil, nil, oops.E(oops.CodeBadRequest, nil, "asset id cannot be empty")
	}

	projectID, err := uuid.Parse(payload.ProjectID)
	if err != nil {
		return nil, nil, oops.E(oops.CodeBadRequest, err, "invalid project id").LogError(ctx, s.logger)
	}
	if projectID == uuid.Nil {
		return nil, nil, oops.E(oops.CodeBadRequest, nil, "project id cannot be empty")
	}

	// This check is important to ensure the client has access to the project they specified in the request.
	if err := s.auth.CheckProjectAccess(ctx, s.logger, projectID); err != nil {
		return nil, nil, err
	}
	if err := s.authorizeProjectAssetRead(ctx, authCtx, projectID); err != nil {
		return nil, nil, err
	}

	logger := s.logger.With(
		attr.SlogAssetID(assetID.String()),
		attr.SlogProjectID(projectID.String()),
	)

	row, err := s.repo.GetOpenAPIv3AssetURL(ctx, repo.GetOpenAPIv3AssetURLParams{
		ID:        assetID,
		ProjectID: projectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil, oops.C(oops.CodeNotFound)
	case err != nil:
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("get openapiv3 asset url: %w", err), "error loading asset").LogError(ctx, logger)
	}

	assetURL, err := url.Parse(row.Url)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("parse asset url: %w", err), "error loading asset").LogError(ctx, logger)
	}

	exists, err := s.storage.Exists(ctx, assetURL)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("check if asset exists: %w", err), "error loading asset").LogError(ctx, logger)
	}

	if !exists {
		return nil, nil, oops.C(oops.CodeNotFound)
	}

	body, err := s.storage.Read(ctx, assetURL)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("read asset: %w", err), "error fetching asset").LogError(ctx, logger)
	}

	return &gen.ServeOpenAPIv3Result{
		ContentType:   row.ContentType,
		ContentLength: row.ContentLength,
		LastModified:  row.UpdatedAt.Time.Format(time.RFC1123),
	}, body, nil
}

func (s *Service) FetchOpenAPIv3FromURL(ctx context.Context, payload *gen.FetchOpenAPIv3FromURLForm) (*gen.UploadOpenAPIv3Result, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := authz.RequireWritable(ctx); err != nil {
		return nil, err
	}

	logger := s.logger

	parsedURL, err := s.guardianPolicy.ValidateHTTPSURL(ctx, payload.URL)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid URL")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, payload.URL, nil)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("create request: %w", err), "error fetching URL")
	}

	resp, err := outboundFetchClient(s.guardianPolicy, 30*time.Second).Do(req)
	if err != nil {
		return nil, fetchURLRequestError(err)
	}
	defer o11y.LogDefer(ctx, s.logger, "failed to close openapi document fetch response body", func() error {
		return resp.Body.Close()
	})

	if resp.StatusCode != http.StatusOK {
		return nil, oops.E(oops.CodeBadRequest, nil, "failed to fetch URL: received status %d", resp.StatusCode)
	}

	// Determine content type from response or URL
	contentType := resp.Header.Get("Content-Type")
	if contentType == "" || strings.HasPrefix(contentType, "text/plain") {
		// Infer from URL extension
		ext := strings.ToLower(path.Ext(parsedURL.Path))
		switch ext {
		case ".yaml", ".yml":
			contentType = "application/yaml"
		case ".json":
			contentType = "application/json"
		default:
			contentType = "application/yaml"
		}
	}

	// Validate content type is an allowed OpenAPI format
	allowedContentTypes := []string{
		"application/yaml",
		"application/x-yaml",
		"text/yaml",
		"text/x-yaml",
		"application/json",
		"text/json",
	}
	// Check if any allowed content type appears in the contentType string
	// (handles malformed headers with multiple types like "application/octet-stream, application/json")
	hasAllowedType := slices.ContainsFunc(allowedContentTypes, func(allowed string) bool {
		return strings.Contains(contentType, allowed)
	})
	if !hasAllowedType {
		return nil, oops.E(oops.CodeBadRequest, nil, "unsupported content type: %s. Expected YAML or JSON", contentType)
	}

	// Parse media type to get just the mime type without parameters for logging/storage
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		// If parsing fails, try to extract the first valid content type we found
		for _, allowed := range allowedContentTypes {
			if strings.Contains(contentType, allowed) {
				mediaType = allowed
				break
			}
		}
		if mediaType == "" {
			mediaType = contentType
		}
	}

	contentLength := resp.ContentLength
	if contentLength <= 0 {
		contentLength = MaxFileSizeOpenAPI
	}
	if contentLength > MaxFileSizeOpenAPI {
		return nil, oops.E(oops.CodeBadRequest, nil, "content length exceeds 10 MiB limit")
	}

	result, err := s.downloadPendingAsset(ctx, resp.Body, &downloadAuthorizedAssetParams{
		maxLength:     MaxFileSizeOpenAPI,
		contentLength: contentLength,
		contentType:   mediaType,
	})
	if err != nil {
		return nil, err
	}
	defer o11y.LogDefer(ctx, s.logger, "failed to clean up fetched openapi document", func() error {
		return result.cleanup()
	})

	// Get actual file size
	fileInfo, err := result.file.Stat()
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("stat temp file: %w", err), "error reading file")
	}
	actualContentLength := fileInfo.Size()

	existing, err := s.findExistingAsset(ctx, &findAssetParams{
		tier:           tierProject,
		projectID:      *authCtx.ProjectID,
		organizationID: authCtx.ActiveOrganizationID,
		hash:           result.hash,
	})
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return &gen.UploadOpenAPIv3Result{Asset: existing}, nil
	}

	mimeType, ext, err := sniffMimeType(sniffMimeTypeParams{
		contentLength: actualContentLength,
		inputMimeType: mediaType,
		allowedTypes:  []string{"application/yaml", "application/x-yaml", "text/yaml", "text/x-yaml", "application/json", "text/json"},
	})
	if err != nil {
		return nil, err
	}

	filename := fmt.Sprintf("openapi-%s%s", result.hash, ext)
	uri, err := s.uploadAsset(ctx, &uploadAssetParams{
		tier:           tierProject,
		projectID:      *authCtx.ProjectID,
		organizationID: authCtx.ActiveOrganizationID,
		filename:       filename,
		contentType:    mimeType,
		contentLength:  actualContentLength,
		file:           result.file,
	})
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing OpenAPI assets").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	ar := s.repo.WithTx(dbtx)

	asset, err := ar.CreateAsset(ctx, repo.CreateAssetParams{
		Name:           filename,
		Url:            uri.String(),
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		Sha256:         conv.ToPGText(result.hash),
		Kind:           "openapiv3",
		ContentType:    mediaType,
		ContentLength:  actualContentLength,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("create asset in database: %w", err), "error saving document info").LogError(ctx, logger)
	}

	if err := s.audit.LogAssetCreate(ctx, dbtx, audit.LogAssetCreateEvent{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},

		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,

		AssetURN:  urn.NewAsset(urn.AssetKindOpenAPI, asset.ID),
		AssetName: asset.Name,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to save OpenAPI asset creation audit log").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to save OpenAPI asset").LogError(ctx, logger)
	}

	return &gen.UploadOpenAPIv3Result{
		Asset: &gen.Asset{
			ID:            asset.ID.String(),
			Kind:          asset.Kind,
			Sha256:        asset.Sha256.String,
			ContentType:   asset.ContentType,
			ContentLength: asset.ContentLength,
			CreatedAt:     asset.CreatedAt.Time.Format(time.RFC3339),
			UpdatedAt:     asset.UpdatedAt.Time.Format(time.RFC3339),
		},
	}, nil
}

// FetchImageFromURL is the endpoint wrapper over [Service.FetchImageAssetFromURL],
// letting the dashboard ingest third-party images that CORS blocks it from fetching.
func (s *Service) FetchImageFromURL(ctx context.Context, payload *gen.FetchImageFromURLForm) (*gen.UploadImageResult, error) {
	asset, err := s.FetchImageAssetFromURL(ctx, payload.URL)
	if err != nil {
		return nil, err
	}
	return &gen.UploadImageResult{Asset: asset}, nil
}

// FetchImageAssetFromURL downloads an image from a URL and stores it as an asset.
func (s *Service) FetchImageAssetFromURL(ctx context.Context, imageURL string) (*gen.Asset, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := authz.RequireWritable(ctx); err != nil {
		return nil, err
	}

	logger := s.logger

	if _, err := s.guardianPolicy.ValidateHTTPSURL(ctx, imageURL); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid URL")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("create request: %w", err), "error fetching URL")
	}

	resp, err := outboundFetchClient(s.guardianPolicy, 10*time.Second).Do(req)
	if err != nil {
		return nil, fetchURLRequestError(err)
	}
	defer o11y.LogDefer(ctx, s.logger, "failed to close image fetch response body", func() error {
		return resp.Body.Close()
	})

	if resp.StatusCode != http.StatusOK {
		return nil, oops.E(oops.CodeBadRequest, nil, "failed to fetch URL: received status %d", resp.StatusCode)
	}

	contentLength := resp.ContentLength
	if contentLength <= 0 {
		contentLength = MaxFileSizeImage
	}
	if contentLength > MaxFileSizeImage {
		return nil, oops.E(oops.CodeBadRequest, nil, "content length exceeds 4 MiB limit")
	}

	result, err := s.downloadPendingAsset(ctx, resp.Body, &downloadAuthorizedAssetParams{
		maxLength:     MaxFileSizeImage,
		contentLength: contentLength,
		contentType:   resp.Header.Get("Content-Type"),
	})
	if err != nil {
		return nil, err
	}
	defer o11y.LogDefer(ctx, s.logger, "failed to clean up fetched image", func() error {
		return result.cleanup()
	})

	fileInfo, err := result.file.Stat()
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("stat temp file: %w", err), "error reading file")
	}
	actualContentLength := fileInfo.Size()

	existing, err := s.findExistingAsset(ctx, &findAssetParams{
		tier:           tierProject,
		projectID:      *authCtx.ProjectID,
		organizationID: authCtx.ActiveOrganizationID,
		hash:           result.hash,
	})
	if err != nil {
		return nil, err
	}
	// findExistingAsset dedups on content hash alone, so a hash match against
	// a same-bytes asset stored under a different kind (e.g. a document) would
	// otherwise get reused here and fail to render as an image. Only accept
	// the match when it's actually an image.
	if existing != nil && existing.Kind == "image" {
		return existing, nil
	}

	// Hosts routinely mislabel images (application/octet-stream, or an HTML
	// error page served with a 200), so the stored type comes from the bytes
	// rather than the declared one.
	var head [512]byte
	n, err := result.file.ReadAt(head[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("read image header: %w", err), "error reading file")
	}
	inContentType, _, err := mime.ParseMediaType(http.DetectContentType(head[:n]))
	if err != nil {
		return nil, oops.E(oops.CodeUnsupportedMedia, fmt.Errorf("parse detected content type: %w", err), "unsupported content type")
	}

	mimeType, ext, err := sniffMimeType(sniffMimeTypeParams{
		contentLength: actualContentLength,
		inputMimeType: inContentType,
		allowedTypes:  []string{"image/png", "image/jpeg", "image/gif", "image/webp"},
	})
	if err != nil {
		return nil, err
	}

	filename := fmt.Sprintf("image-%s%s", result.hash, ext)
	uri, err := s.uploadAsset(ctx, &uploadAssetParams{
		tier:           tierProject,
		projectID:      *authCtx.ProjectID,
		organizationID: authCtx.ActiveOrganizationID,
		filename:       filename,
		contentType:    mimeType,
		contentLength:  actualContentLength,
		file:           result.file,
	})
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing image assets").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	ar := s.repo.WithTx(dbtx)

	asset, err := ar.CreateAsset(ctx, repo.CreateAssetParams{
		Name:           filename,
		Url:            uri.String(),
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		Sha256:         conv.ToPGText(result.hash),
		Kind:           "image",
		ContentType:    inContentType,
		ContentLength:  actualContentLength,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("create asset in database: %w", err), "error saving document info").LogError(ctx, logger)
	}

	if err := s.audit.LogAssetCreate(ctx, dbtx, audit.LogAssetCreateEvent{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},

		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,

		AssetURN:  urn.NewAsset(urn.AssetKindImage, asset.ID),
		AssetName: asset.Name,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to save image asset creation audit log").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to save image asset").LogError(ctx, logger)
	}

	return &gen.Asset{
		ID:            asset.ID.String(),
		Kind:          asset.Kind,
		Sha256:        asset.Sha256.String,
		ContentType:   asset.ContentType,
		ContentLength: asset.ContentLength,
		CreatedAt:     asset.CreatedAt.Time.Format(time.RFC3339),
		UpdatedAt:     asset.UpdatedAt.Time.Format(time.RFC3339),
	}, nil
}

func (s *Service) ServeFunction(ctx context.Context, payload *gen.ServeFunctionForm) (*gen.ServeFunctionResult, io.ReadCloser, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, nil, oops.C(oops.CodeUnauthorized)
	}

	assetID, err := uuid.Parse(payload.ID)
	switch {
	case err != nil:
		return nil, nil, oops.E(oops.CodeBadRequest, fmt.Errorf("parse asset id: %w", err), "invalid asset id")
	case assetID == uuid.Nil:
		return nil, nil, oops.E(oops.CodeBadRequest, nil, "asset id cannot be empty")
	}

	projectID, err := uuid.Parse(payload.ProjectID)
	if err != nil {
		return nil, nil, oops.E(oops.CodeBadRequest, err, "invalid project id").LogError(ctx, s.logger)
	}
	if projectID == uuid.Nil {
		return nil, nil, oops.E(oops.CodeBadRequest, nil, "project id cannot be empty")
	}

	// This check is important to ensure the client has access to the project they specified in the request.
	if err := s.auth.CheckProjectAccess(ctx, s.logger, projectID); err != nil {
		return nil, nil, err
	}
	if err := s.authorizeProjectAssetRead(ctx, authCtx, projectID); err != nil {
		return nil, nil, err
	}

	logger := s.logger.With(
		attr.SlogAssetID(assetID.String()),
		attr.SlogProjectID(projectID.String()),
	)

	row, err := s.repo.GetFunctionAssetURL(ctx, repo.GetFunctionAssetURLParams{
		ID:        assetID,
		ProjectID: projectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil, oops.C(oops.CodeNotFound)
	case err != nil:
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("get function asset url: %w", err), "error loading asset").LogError(ctx, logger)
	}

	assetURL, err := url.Parse(row.Url)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("parse asset url: %w", err), "error loading asset").LogError(ctx, logger)
	}

	exists, err := s.storage.Exists(ctx, assetURL)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("check if asset exists: %w", err), "error loading asset").LogError(ctx, logger)
	}

	if !exists {
		return nil, nil, oops.C(oops.CodeNotFound)
	}

	body, err := s.storage.Read(ctx, assetURL)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("read asset: %w", err), "error fetching asset").LogError(ctx, logger)
	}

	return &gen.ServeFunctionResult{
		ContentType:   row.ContentType,
		ContentLength: row.ContentLength,
		LastModified:  row.UpdatedAt.Time.Format(time.RFC1123),
	}, body, nil
}

func validateChatAttachmentContentType(contentType string) (mimeType, ext string, err error) {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return "", "", oops.E(oops.CodeBadRequest, err, "invalid content type")
	}

	// Check wildcard categories
	allowedPrefixes := []string{"audio/", "image/", "text/"}
	for _, prefix := range allowedPrefixes {
		if strings.HasPrefix(mediaType, prefix) {
			exts, _ := mime.ExtensionsByType(mediaType)
			if len(exts) > 0 {
				return mediaType, exts[0], nil
			}
			return mediaType, "", nil
		}
	}

	// Check explicit application types
	explicitTypeExtensions := map[string]string{
		"application/pdf":    ".pdf",
		"application/json":   ".json",
		"application/yaml":   ".yaml",
		"application/x-yaml": ".yaml",
	}
	extension, ok := explicitTypeExtensions[mediaType]
	if ok {
		return mediaType, extension, nil
	}

	return "", "", oops.E(oops.CodeUnsupportedMedia, nil,
		"unsupported content type: %s (allowed: audio/*, image/*, text/*, application/pdf, application/json, application/yaml)",
		mediaType)
}

const (
	// chatAttachmentCSP confines a chat attachment opened as a top-level
	// document. Uploaders choose both the bytes and the stored type, and the
	// serve routes share an origin with session-authenticated RPCs, so the
	// sandbox gives the document an opaque origin with script disabled and
	// default-src 'none' stops it loading anything. Browsers still display
	// passive images, audio and text under this policy; style-src
	// 'unsafe-inline' lets their built-in viewers lay those out. Fetching an
	// attachment or embedding it as an <img> or <audio> source is unaffected.
	chatAttachmentCSP = "default-src 'none'; style-src 'unsafe-inline'; sandbox"

	// chatAttachmentNoSniff stops browsers reinterpreting a stored type, for
	// example rendering text/plain bytes as HTML.
	chatAttachmentNoSniff = "nosniff"
)

// inlineChatAttachmentTypes are the non-audio media types a browser displays
// without interpreting markup or running script. Every other chat attachment
// type, including HTML, SVG, XML and PDF (which browsers refuse to render in a
// sandboxed document), is served as a download.
var inlineChatAttachmentTypes = []string{
	"image/png",
	"image/jpeg",
	"image/gif",
	"image/webp",
	"image/avif",
	"image/bmp",
	"text/plain",
	"text/csv",
	"text/markdown",
	"application/json",
}

// chatAttachmentDisposition returns the Content-Disposition for a stored chat
// attachment: inline for passive audio, image and text types, and a download
// for everything else.
func chatAttachmentDisposition(contentType, filename string) string {
	disposition := "attachment"
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err == nil && (strings.HasPrefix(mediaType, "audio/") || slices.Contains(inlineChatAttachmentTypes, mediaType)) {
		disposition = "inline"
	}

	if header := mime.FormatMediaType(disposition, map[string]string{"filename": filename}); header != "" {
		return header
	}
	return disposition
}

func (s *Service) UploadChatAttachment(ctx context.Context, payload *gen.UploadChatAttachmentForm, reader io.ReadCloser) (*gen.UploadChatAttachmentResult, error) {
	defer o11y.LogDefer(ctx, s.logger, "failed to close chat attachment upload reader", func() error {
		return reader.Close()
	})

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := authz.RequireWritable(ctx); err != nil {
		return nil, err
	}

	result, err := s.downloadPendingAsset(ctx, reader, &downloadAuthorizedAssetParams{
		maxLength:     MaxFileSizeChatAttachment,
		contentLength: payload.ContentLength,
		contentType:   payload.ContentType,
	})
	if err != nil {
		return nil, err
	}
	defer o11y.LogDefer(ctx, s.logger, "failed to clean up chat attachment upload", func() error {
		return result.cleanup()
	})

	projectID := *authCtx.ProjectID

	// Attachments deduplicate on a keyed hash of their digest, so the stored
	// row cannot confirm guessed content. Without a pepper there is no keyed
	// hash, and every upload gets its own row.
	contentMACs, err := s.chatAttachmentMACs.SumAll(authCtx.ActiveOrganizationID, result.hash)
	switch {
	case errors.Is(err, contentmac.ErrUnavailable):
		contentMACs = nil
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("hash chat attachment: %w", err), "error saving document info").LogError(ctx, s.logger)
	}

	// A matching row whose object is gone is repaired in place, so links
	// already shared in chats keep working.
	var missing *repo.Asset
	if len(contentMACs) > 0 {
		rows, err := s.repo.ListProjectAssetsByContentMAC(ctx, repo.ListProjectAssetsByContentMACParams{
			ProjectID:   projectID,
			ContentMacs: contentMACs,
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("find chat attachment by content mac: %w", err), "error loading document data").LogError(ctx, s.logger)
		}
		for _, row := range rows {
			stored, err := s.assetObjectExists(ctx, row.Url)
			if err != nil {
				return nil, oops.E(oops.CodeUnexpected, err, "error loading document data").LogError(ctx, s.logger)
			}
			if stored {
				return chatAttachmentResult(projectID, row), nil
			}
		}
		if len(rows) > 0 {
			missing = &rows[0]
		}
	}

	mimeType, ext, err := validateChatAttachmentContentType(payload.ContentType)
	if err != nil {
		return nil, err
	}

	filename := fmt.Sprintf("attachment-%s%s", uuid.NewString(), ext)
	uri, err := s.uploadAsset(ctx, &uploadAssetParams{
		tier:           tierProject,
		projectID:      projectID,
		organizationID: authCtx.ActiveOrganizationID,
		filename:       filename,
		contentType:    mimeType,
		contentLength:  payload.ContentLength,
		file:           result.file,
	})
	if err != nil {
		return nil, err
	}

	if missing != nil {
		asset, err := s.repo.RepairChatAttachmentAssetURL(ctx, repo.RepairChatAttachmentAssetURLParams{
			Url:         uri.String(),
			ProjectID:   projectID,
			ID:          missing.ID,
			PreviousUrl: missing.Url,
		})
		switch {
		case err == nil:
			return chatAttachmentResult(projectID, asset), nil
		case !errors.Is(err, pgx.ErrNoRows):
			// Only a guaranteed no-send proves the row does not reference this
			// object; any other failure may follow a commit, so keep it.
			if pgconn.SafeToRetry(err) {
				s.discardChatAttachmentObject(ctx, uri)
			}
			return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("repair chat attachment url: %w", err), "error saving document info").LogError(ctx, s.logger)
		}

		// A concurrent upload repaired the row first; keep its object.
		s.discardChatAttachmentObject(ctx, uri)
		asset, err = s.repo.GetProjectAsset(ctx, repo.GetProjectAssetParams{ProjectID: projectID, ID: missing.ID})
		if err != nil || asset.Deleted {
			return nil, oops.E(oops.CodeConflict, err, "attachment changed during upload, try again").LogWarn(ctx, s.logger)
		}
		return chatAttachmentResult(projectID, asset), nil
	}

	var contentMAC pgtype.Text
	if len(contentMACs) > 0 {
		contentMAC = conv.ToPGText(contentMACs[0])
	}

	asset, err := s.repo.CreateChatAttachmentAsset(ctx, repo.CreateChatAttachmentAssetParams{
		Name:           filename,
		Url:            uri.String(),
		ProjectID:      projectID,
		OrganizationID: authCtx.ActiveOrganizationID,
		ContentMac:     contentMAC,
		Kind:           "chat_attachment",
		ContentType:    mimeType,
		ContentLength:  payload.ContentLength,
	})
	if err != nil {
		if pgconn.SafeToRetry(err) {
			s.discardChatAttachmentObject(ctx, uri)
		}
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("create asset in database: %w", err), "error saving document info")
	}

	// A concurrent upload of the same bytes inserted the row first; it keeps
	// its object and this one is removed.
	if asset.Url != uri.String() {
		s.discardChatAttachmentObject(ctx, uri)
	}

	return chatAttachmentResult(projectID, asset), nil
}

// chatAttachmentResult describes a stored chat attachment and the URL that
// serves it.
func chatAttachmentResult(projectID uuid.UUID, asset repo.Asset) *gen.UploadChatAttachmentResult {
	serveURL := url.URL{
		Path: srv.ServeChatAttachmentAssetsPath(),
		RawQuery: url.Values{
			"project_id": {projectID.String()},
			"id":         {asset.ID.String()},
		}.Encode(),
	}

	return &gen.UploadChatAttachmentResult{
		Asset: &gen.Asset{
			ID:            asset.ID.String(),
			Kind:          asset.Kind,
			Sha256:        asset.Sha256.String,
			ContentType:   asset.ContentType,
			ContentLength: asset.ContentLength,
			CreatedAt:     asset.CreatedAt.Time.Format(time.RFC3339),
			UpdatedAt:     asset.UpdatedAt.Time.Format(time.RFC3339),
		},
		URL: serveURL.String(),
	}
}

// assetObjectExists reports whether the object at rawURL is in storage. A URL
// that does not parse counts as missing; a storage error is returned rather
// than read as absence.
func (s *Service) assetObjectExists(ctx context.Context, rawURL string) (bool, error) {
	assetURL, err := url.Parse(rawURL)
	if err != nil {
		s.logger.ErrorContext(ctx, "failed to parse asset url", attr.SlogURLFull(rawURL), attr.SlogError(err))
		return false, nil
	}

	exists, err := s.storage.Exists(ctx, assetURL)
	if err != nil {
		return false, fmt.Errorf("check asset object exists: %w", err)
	}
	return exists, nil
}

// discardChatAttachmentObject deletes an uploaded object that a row is known
// not to reference. It runs past request cancellation, because a retry uploads
// under a new name and would leave this object behind for good.
func (s *Service) discardChatAttachmentObject(ctx context.Context, uri *url.URL) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), discardChatAttachmentTimeout)
	defer cancel()

	if err := s.storage.Delete(ctx, uri); err != nil {
		s.logger.ErrorContext(ctx, "failed to delete unreferenced chat attachment object", attr.SlogURLFull(uri.String()), attr.SlogError(err))
	}
}

func (s *Service) ServeChatAttachment(ctx context.Context, payload *gen.ServeChatAttachmentForm) (*gen.ServeChatAttachmentResult, io.ReadCloser, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, nil, oops.C(oops.CodeUnauthorized)
	}

	assetID, err := uuid.Parse(payload.ID)
	switch {
	case err != nil:
		return nil, nil, oops.E(oops.CodeBadRequest, fmt.Errorf("parse asset id: %w", err), "invalid asset id")
	case assetID == uuid.Nil:
		return nil, nil, oops.E(oops.CodeBadRequest, nil, "asset id cannot be empty")
	}

	projectID, err := uuid.Parse(payload.ProjectID)
	if err != nil {
		return nil, nil, oops.E(oops.CodeBadRequest, err, "invalid project id").LogError(ctx, s.logger)
	}
	if projectID == uuid.Nil {
		return nil, nil, oops.E(oops.CodeBadRequest, nil, "project id cannot be empty")
	}

	if err := s.auth.CheckProjectAccess(ctx, s.logger, projectID); err != nil {
		return nil, nil, err
	}
	if err := s.authorizeChatAttachmentRead(ctx, authCtx, projectID); err != nil {
		return nil, nil, err
	}

	logger := s.logger.With(
		attr.SlogAssetID(assetID.String()),
		attr.SlogProjectID(projectID.String()),
	)

	row, err := s.repo.GetChatAttachmentAssetURL(ctx, repo.GetChatAttachmentAssetURLParams{
		ID:        assetID,
		ProjectID: projectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil, oops.C(oops.CodeNotFound)
	case err != nil:
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("get chat attachment asset url: %w", err), "error loading asset").LogError(ctx, logger)
	}

	assetURL, err := url.Parse(row.Url)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("parse asset url: %w", err), "error loading asset").LogError(ctx, logger)
	}

	exists, err := s.storage.Exists(ctx, assetURL)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("check if asset exists: %w", err), "error loading asset").LogError(ctx, logger)
	}

	if !exists {
		return nil, nil, oops.C(oops.CodeNotFound)
	}

	body, err := s.storage.Read(ctx, assetURL)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("read asset: %w", err), "error fetching asset").LogError(ctx, logger)
	}

	return &gen.ServeChatAttachmentResult{
		ContentType:           row.ContentType,
		ContentLength:         row.ContentLength,
		LastModified:          row.UpdatedAt.Time.Format(time.RFC1123),
		ContentDisposition:    chatAttachmentDisposition(row.ContentType, row.Name),
		ContentSecurityPolicy: chatAttachmentCSP,
		XContentTypeOptions:   chatAttachmentNoSniff,
	}, body, nil
}

const (
	defaultSignedURLTTL time.Duration = 10 * time.Minute
	maxSignedURLTTL     time.Duration = 1 * time.Hour
)

func (s *Service) CreateSignedChatAttachmentURL(ctx context.Context, payload *gen.CreateSignedChatAttachmentURLForm) (*gen.CreateSignedChatAttachmentURLResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	assetID, err := uuid.Parse(payload.ID)
	switch {
	case err != nil:
		return nil, oops.E(oops.CodeBadRequest, fmt.Errorf("parse asset id: %w", err), "invalid asset id")
	case assetID == uuid.Nil:
		return nil, oops.E(oops.CodeBadRequest, nil, "asset id cannot be empty")
	}

	projectID, err := uuid.Parse(payload.ProjectID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid project id").LogError(ctx, s.logger)
	}
	if projectID == uuid.Nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "project id cannot be empty")
	}

	if err := s.auth.CheckProjectAccess(ctx, s.logger, projectID); err != nil {
		return nil, err
	}
	if err := s.authorizeChatAttachmentRead(ctx, authCtx, projectID); err != nil {
		return nil, err
	}

	logger := s.logger.With(
		attr.SlogAssetID(assetID.String()),
		attr.SlogProjectID(projectID.String()),
	)

	// Verify asset exists and belongs to project
	_, err = s.repo.GetChatAttachmentAssetURL(ctx, repo.GetChatAttachmentAssetURLParams{
		ID:        assetID,
		ProjectID: projectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.C(oops.CodeNotFound)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("get chat attachment asset url: %w", err), "error loading asset").LogError(ctx, logger)
	}

	// Determine TTL
	ttl := defaultSignedURLTTL
	if payload.TTLSeconds != nil && *payload.TTLSeconds > 0 {
		sec := time.Duration(*payload.TTLSeconds) * time.Second
		ttl = min(sec, maxSignedURLTTL)
	}

	// Generate signed token
	token, expiresAt, err := GenerateSignedAssetToken(s.jwtSecret, assetID, projectID, ttl)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, fmt.Errorf("generate signed token: %w", err), "error creating signed url").LogError(ctx, logger)
	}

	// Build URL
	signedURL := url.URL{
		Path:     srv.ServeChatAttachmentSignedAssetsPath(),
		RawQuery: url.Values{"token": {token}}.Encode(),
	}

	return &gen.CreateSignedChatAttachmentURLResult{
		URL:       signedURL.String(),
		ExpiresAt: expiresAt.Format(time.RFC3339),
	}, nil
}

func (s *Service) ServeChatAttachmentSigned(ctx context.Context, payload *gen.ServeChatAttachmentSignedForm) (*gen.ServeChatAttachmentSignedResult, io.ReadCloser, error) {
	// Validate and parse the signed token
	claims, err := ValidateSignedAssetToken(s.jwtSecret, payload.Token)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnauthorized, err, "invalid or expired token")
	}

	assetID, err := uuid.Parse(claims.AssetID)
	switch {
	case err != nil:
		return nil, nil, oops.E(oops.CodeBadRequest, fmt.Errorf("parse asset id from token: %w", err), "invalid token")
	case assetID == uuid.Nil:
		return nil, nil, oops.E(oops.CodeBadRequest, nil, "invalid token")
	}

	projectID, err := uuid.Parse(claims.ProjectID)
	switch {
	case err != nil:
		return nil, nil, oops.E(oops.CodeBadRequest, fmt.Errorf("parse project id from token: %w", err), "invalid token")
	case projectID == uuid.Nil:
		return nil, nil, oops.E(oops.CodeBadRequest, nil, "invalid token")
	}

	logger := s.logger.With(
		attr.SlogAssetID(assetID.String()),
		attr.SlogProjectID(projectID.String()),
	)

	// Fetch asset metadata
	row, err := s.repo.GetChatAttachmentAssetURL(ctx, repo.GetChatAttachmentAssetURLParams{
		ID:        assetID,
		ProjectID: projectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, nil, oops.C(oops.CodeNotFound)
	case err != nil:
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("get chat attachment asset url: %w", err), "error loading asset").LogError(ctx, logger)
	}

	assetURL, err := url.Parse(row.Url)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("parse asset url: %w", err), "error loading asset").LogError(ctx, logger)
	}

	exists, err := s.storage.Exists(ctx, assetURL)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("check if asset exists: %w", err), "error loading asset").LogError(ctx, logger)
	}

	if !exists {
		return nil, nil, oops.C(oops.CodeNotFound)
	}

	body, err := s.storage.Read(ctx, assetURL)
	if err != nil {
		return nil, nil, oops.E(oops.CodeUnexpected, fmt.Errorf("read asset: %w", err), "error fetching asset").LogError(ctx, logger)
	}

	return &gen.ServeChatAttachmentSignedResult{
		ContentType:              row.ContentType,
		ContentLength:            row.ContentLength,
		LastModified:             row.UpdatedAt.Time.Format(time.RFC1123),
		AccessControlAllowOrigin: new("*"),
		ContentDisposition:       chatAttachmentDisposition(row.ContentType, row.Name),
		ContentSecurityPolicy:    chatAttachmentCSP,
		XContentTypeOptions:      chatAttachmentNoSniff,
	}, body, nil
}
