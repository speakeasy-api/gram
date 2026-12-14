package assets_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	gen "github.com/speakeasy-api/gram/server/gen/assets"
	chatsessionsgen "github.com/speakeasy-api/gram/server/gen/chat_sessions"
	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assets/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	chatsessionssvc "github.com/speakeasy-api/gram/server/internal/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

type seededDownloadAssets struct {
	projectA       projectsrepo.Project
	projectB       projectsrepo.Project
	openAPI        repo.Asset
	openAPIContent string
	function       repo.Asset
	funcContent    string
	chatAttachment repo.Asset
	chatContent    string
}

func seedDownloadAssetsFixture(t *testing.T, ctx context.Context, ti *testInstance) seededDownloadAssets {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	require.NotNil(t, authCtx.ProjectSlug)

	projectA, err := projectsrepo.New(ti.conn).GetProjectByID(ctx, *authCtx.ProjectID)
	require.NoError(t, err)

	projectB, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		Name:           "Sibling Project",
		Slug:           "sibling-" + uuid.NewString()[:8],
	})
	require.NoError(t, err)

	writeAsset := func(name, kind, contentType, body string) repo.Asset {
		t.Helper()
		w, uri, err := ti.storage.Write(ctx, name, contentType, int64(len(body)))
		require.NoError(t, err)
		_, err = io.WriteString(w, body)
		require.NoError(t, err)
		require.NoError(t, w.Close())

		asset, err := ti.repo.CreateAsset(ctx, repo.CreateAssetParams{
			Name:           name,
			Url:            uri.String(),
			ProjectID:      projectA.ID,
			OrganizationID: authCtx.ActiveOrganizationID,
			Sha256:         conv.ToPGText("sha-" + kind + "-" + uuid.NewString()),
			Kind:           kind,
			ContentType:    contentType,
			ContentLength:  int64(len(body)),
		})
		require.NoError(t, err)
		return asset
	}

	openAPIContent := "openapi: 3.1.0\ninfo:\n  title: Project A\n  version: 1.0.0\n"
	funcContent := "function-bundle-bytes"
	chatContent := "private-chat-attachment-bytes"

	return seededDownloadAssets{
		projectA:       projectA,
		projectB:       projectB,
		openAPI:        writeAsset("spec.yaml", "openapiv3", "application/yaml", openAPIContent),
		openAPIContent: openAPIContent,
		function:       writeAsset("fn.zip", "functions", "application/zip", funcContent),
		funcContent:    funcContent,
		chatAttachment: writeAsset("note.txt", "chat_attachment", "text/plain", chatContent),
		chatContent:    chatContent,
	}
}

func seedAPIKey(t *testing.T, ctx context.Context, ti *testInstance, orgID, userID string, projectID *uuid.UUID, scopes []string) string {
	t.Helper()

	plaintext, _ := seedAPIKeyWithID(t, ctx, ti, orgID, userID, projectID, scopes)
	return plaintext
}

func seedAPIKeyWithID(t *testing.T, ctx context.Context, ti *testInstance, orgID, userID string, projectID *uuid.UUID, scopes []string) (string, uuid.UUID) {
	t.Helper()

	plaintext := "gram_local_" + uuid.NewString()
	keyHash, err := auth.GetAPIKeyHash(plaintext)
	require.NoError(t, err)

	var nullableProject uuid.NullUUID
	if projectID != nil {
		nullableProject = uuid.NullUUID{UUID: *projectID, Valid: true}
	}

	key, err := keysrepo.New(ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  orgID,
		ProjectID:       nullableProject,
		CreatedByUserID: userID,
		Name:            "key-" + uuid.NewString()[:8],
		KeyPrefix:       plaintext[:16],
		KeyHash:         keyHash,
		Scopes:          scopes,
	})
	require.NoError(t, err)
	return plaintext, key.ID
}

func seedPrincipalGrant(t *testing.T, ctx context.Context, ti *testInstance, orgID string, principal urn.Principal, scope authz.Scope, resourceID string) {
	t.Helper()

	selectors, err := authz.NewSelector(scope, resourceID).MarshalJSON()
	require.NoError(t, err)

	_, err = accessrepo.New(ti.conn).UpsertPrincipalGrant(ctx, accessrepo.UpsertPrincipalGrantParams{
		OrganizationID: orgID,
		PrincipalUrn:   principal,
		Scope:          string(scope),
		Selectors:      selectors,
	})
	require.NoError(t, err)
}

func newAssetsMux(svc *assets.Service) goahttp.Muxer {
	mux := goahttp.NewMuxer()
	assets.Attach(mux, svc)
	return mux
}

func doServeRequest(t *testing.T, mux goahttp.Muxer, path string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func doSignedChatAttachmentRequest(t *testing.T, mux goahttp.Muxer, assetID, projectID uuid.UUID, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()

	payload, err := json.Marshal(map[string]string{
		"id":         assetID.String(),
		"project_id": projectID.String(),
	})
	require.NoError(t, err)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/assets.createSignedChatAttachmentURL", strings.NewReader(string(payload)))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestAssetDownloadsHTTP_RefuseNonProducerAPIKeys(t *testing.T) {
	t.Parallel()

	for _, scope := range []string{"consumer", "chat", "hooks"} {
		t.Run(scope, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestAssetsService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			f := seedDownloadAssetsFixture(t, ctx, ti)
			mux := newAssetsMux(ti.service)

			key := seedAPIKey(t, ctx, ti, authCtx.ActiveOrganizationID, authCtx.UserID, &f.projectA.ID, []string{scope})
			headers := map[string]string{constants.APIKeyHeader: key}

			rec := doServeRequest(t, mux, "/rpc/assets.serveOpenAPIv3?id="+f.openAPI.ID.String()+"&project_id="+f.projectA.ID.String(), headers)
			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

			rec = doServeRequest(t, mux, "/rpc/assets.serveFunction?id="+f.function.ID.String()+"&project_id="+f.projectA.ID.String(), headers)
			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

			rec = doServeRequest(t, mux, "/rpc/assets.serveChatAttachment?id="+f.chatAttachment.ID.String()+"&project_id="+f.projectA.ID.String(), headers)
			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

			signedHeaders := map[string]string{
				constants.APIKeyHeader:  key,
				constants.ProjectHeader: f.projectA.Slug,
			}
			rec = doSignedChatAttachmentRequest(t, mux, f.chatAttachment.ID, f.projectA.ID, signedHeaders)
			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		})
	}
}

func TestAssetDownloadsHTTP_RefuseProducerKeyBoundToOtherProject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	f := seedDownloadAssetsFixture(t, ctx, ti)
	mux := newAssetsMux(ti.service)

	// Producer key bound to Project B must not download Project A assets.
	otherProjectKey := seedAPIKey(t, ctx, ti, authCtx.ActiveOrganizationID, authCtx.UserID, &f.projectB.ID, []string{"producer"})
	headers := map[string]string{constants.APIKeyHeader: otherProjectKey}

	rec := doServeRequest(t, mux, "/rpc/assets.serveOpenAPIv3?id="+f.openAPI.ID.String()+"&project_id="+f.projectA.ID.String(), headers)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	rec = doServeRequest(t, mux, "/rpc/assets.serveFunction?id="+f.function.ID.String()+"&project_id="+f.projectA.ID.String(), headers)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	rec = doServeRequest(t, mux, "/rpc/assets.serveChatAttachment?id="+f.chatAttachment.ID.String()+"&project_id="+f.projectA.ID.String(), headers)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	// Passing Project B in the header and Project A in the body must also be forbidden.
	signedHeaders := map[string]string{
		constants.APIKeyHeader:  otherProjectKey,
		constants.ProjectHeader: f.projectB.Slug,
	}
	rec = doSignedChatAttachmentRequest(t, mux, f.chatAttachment.ID, f.projectA.ID, signedHeaders)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
}

func TestAssetDownloadsHTTP_AllowProducerKeyForBoundAndOrgScope(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"bound to project", "organization wide"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestAssetsService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			f := seedDownloadAssetsFixture(t, ctx, ti)
			mux := newAssetsMux(ti.service)

			var boundProject *uuid.UUID
			if name == "bound to project" {
				boundProject = &f.projectA.ID
			}
			key := seedAPIKey(t, ctx, ti, authCtx.ActiveOrganizationID, authCtx.UserID, boundProject, []string{"producer"})
			headers := map[string]string{constants.APIKeyHeader: key}

			rec := doServeRequest(t, mux, "/rpc/assets.serveOpenAPIv3?id="+f.openAPI.ID.String()+"&project_id="+f.projectA.ID.String(), headers)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, f.openAPIContent, rec.Body.String())

			rec = doServeRequest(t, mux, "/rpc/assets.serveFunction?id="+f.function.ID.String()+"&project_id="+f.projectA.ID.String(), headers)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, f.funcContent, rec.Body.String())

			rec = doServeRequest(t, mux, "/rpc/assets.serveChatAttachment?id="+f.chatAttachment.ID.String()+"&project_id="+f.projectA.ID.String(), headers)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, f.chatContent, rec.Body.String())

			signedHeaders := map[string]string{
				constants.APIKeyHeader:  key,
				constants.ProjectHeader: f.projectA.Slug,
			}
			rec = doSignedChatAttachmentRequest(t, mux, f.chatAttachment.ID, f.projectA.ID, signedHeaders)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "token=")
		})
	}
}

func TestAssetDownloadsHTTP_ChatSessionTokenProjectBinding(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	f := seedDownloadAssetsFixture(t, ctx, ti)
	mux := newAssetsMux(ti.service)

	_, keyA := seedAPIKeyWithID(t, ctx, ti, authCtx.ActiveOrganizationID, authCtx.UserID, &f.projectA.ID, []string{"chat"})
	tokenA, _, err := ti.chatSessionsManager.GenerateToken(ctx, chatsessions.ChatSessionClaims{
		OrgID:            authCtx.ActiveOrganizationID,
		ProjectID:        f.projectA.ID.String(),
		OrganizationSlug: authCtx.OrganizationSlug,
		ProjectSlug:      f.projectA.Slug,
		APIKeyID:         keyA.String(),
	}, "https://example.com", 3600)
	require.NoError(t, err)

	_, keyB := seedAPIKeyWithID(t, ctx, ti, authCtx.ActiveOrganizationID, authCtx.UserID, &f.projectB.ID, []string{"chat"})
	tokenB, _, err := ti.chatSessionsManager.GenerateToken(ctx, chatsessions.ChatSessionClaims{
		OrgID:            authCtx.ActiveOrganizationID,
		ProjectID:        f.projectB.ID.String(),
		OrganizationSlug: authCtx.OrganizationSlug,
		ProjectSlug:      f.projectB.Slug,
		APIKeyID:         keyB.String(),
	}, "https://example.com", 3600)
	require.NoError(t, err)

	// Token bound to Project B cannot download Project A's chat attachment or mint a signed URL for it.
	rec := doServeRequest(t, mux, "/rpc/assets.serveChatAttachment?id="+f.chatAttachment.ID.String()+"&project_id="+f.projectA.ID.String(), map[string]string{
		constants.ChatSessionsTokenHeader: tokenB,
	})
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	rec = doSignedChatAttachmentRequest(t, mux, f.chatAttachment.ID, f.projectA.ID, map[string]string{
		constants.ChatSessionsTokenHeader: tokenB,
		constants.ProjectHeader:           f.projectB.Slug,
	})
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	// Token bound to Project A succeeds on Project A.
	rec = doServeRequest(t, mux, "/rpc/assets.serveChatAttachment?id="+f.chatAttachment.ID.String()+"&project_id="+f.projectA.ID.String(), map[string]string{
		constants.ChatSessionsTokenHeader: tokenA,
	})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, f.chatContent, rec.Body.String())

	rec = doSignedChatAttachmentRequest(t, mux, f.chatAttachment.ID, f.projectA.ID, map[string]string{
		constants.ChatSessionsTokenHeader: tokenA,
		constants.ProjectHeader:           f.projectA.Slug,
	})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

func TestAssetsHTTP_ForbiddenPreservedAcrossAbsentFallbackCredentials(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	f := seedDownloadAssetsFixture(t, ctx, ti)
	mux := newAssetsMux(ti.service)
	orgID, userID := authCtx.ActiveOrganizationID, authCtx.UserID

	storeSession := func(activeOrgID string) string {
		sessionID := "session-" + uuid.NewString()
		sess := sessions.Session{
			SessionID:            sessionID,
			ActiveOrganizationID: activeOrgID,
			UserID:               userID,
			WorkOSSessionID:      "workos-" + sessionID,
		}
		require.NoError(t, ti.sessionManager.StoreSession(ctx, sess))
		require.NoError(t, ti.sessionManager.StoreSessionIssuedAt(ctx, sess, time.Now().UTC()))
		return sessionID
	}

	keyB := seedAPIKey(t, ctx, ti, orgID, userID, &f.projectB.ID, []string{"producer"})
	session := storeSession(orgID)
	seedPrincipalGrant(t, ctx, ti, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, userID), authz.ScopeProjectRead, f.projectB.ID.String())

	_, chatKeyA := seedAPIKeyWithID(t, ctx, ti, orgID, userID, &f.projectA.ID, []string{"chat"})
	chatTokenA, _, err := ti.chatSessionsManager.GenerateToken(ctx, chatsessions.ChatSessionClaims{
		OrgID:            orgID,
		ProjectID:        f.projectA.ID.String(),
		OrganizationSlug: authCtx.OrganizationSlug,
		ProjectSlug:      f.projectA.Slug,
		APIKeyID:         chatKeyA.String(),
	}, "https://example.com", 3600)
	require.NoError(t, err)

	signedStatus := func(headers map[string]string) int {
		headers[constants.ProjectHeader] = f.projectA.Slug
		return doSignedChatAttachmentRequest(t, mux, f.chatAttachment.ID, f.projectA.ID, headers).Code
	}

	// A refusal with no further credential stays a 403: an API key bound to
	// another project, a session without project:read on the selected project,
	// and a session whose user is not a member of its organization.
	require.Equal(t, http.StatusForbidden, signedStatus(map[string]string{constants.APIKeyHeader: keyB}))
	require.Equal(t, http.StatusForbidden, signedStatus(map[string]string{constants.SessionHeader: session}))
	require.Equal(t, http.StatusForbidden, signedStatus(map[string]string{constants.SessionHeader: storeSession("org_" + uuid.NewString())}))
	require.Equal(t, http.StatusForbidden, doServeRequest(t, mux, "/rpc/assets.list", map[string]string{
		constants.APIKeyHeader:  keyB,
		constants.ProjectHeader: f.projectA.Slug,
	}).Code)

	// Absent credentials remain a 401.
	require.Equal(t, http.StatusUnauthorized, signedStatus(map[string]string{}))

	// A later credential that is present and fails reports its own error when
	// no further credential is supplied: an unknown session is a 401 and an
	// unreadable session store entry is a 503.
	require.Equal(t, http.StatusUnauthorized, signedStatus(map[string]string{
		constants.APIKeyHeader:  keyB,
		constants.SessionHeader: "session-" + uuid.NewString(),
	}))
	unreadableSession := storeSession(orgID)
	sessionKeys, err := ti.redisClient.Keys(ctx, sessions.SessionCacheKey(unreadableSession)+":*").Result()
	require.NoError(t, err)
	require.Len(t, sessionKeys, 1)
	require.NoError(t, ti.redisClient.Set(ctx, sessionKeys[0], "unreadable", time.Minute).Err())
	require.Equal(t, http.StatusServiceUnavailable, signedStatus(map[string]string{
		constants.APIKeyHeader:  keyB,
		constants.SessionHeader: unreadableSession,
	}))
	require.Equal(t, http.StatusServiceUnavailable, doServeRequest(t, mux, "/rpc/assets.serveChatAttachment?id="+f.chatAttachment.ID.String()+"&project_id="+f.projectA.ID.String(), map[string]string{
		constants.SessionHeader: unreadableSession,
	}).Code)

	// A valid later credential is admitted after an earlier one is refused.
	require.Equal(t, http.StatusOK, signedStatus(map[string]string{constants.APIKeyHeader: keyB, constants.ChatSessionsTokenHeader: chatTokenA}))
	require.Equal(t, http.StatusOK, signedStatus(map[string]string{constants.SessionHeader: session, constants.ChatSessionsTokenHeader: chatTokenA}))

	seedPrincipalGrant(t, ctx, ti, orgID, urn.NewPrincipal(urn.PrincipalTypeUser, userID), authz.ScopeProjectRead, f.projectA.ID.String())
	require.Equal(t, http.StatusOK, signedStatus(map[string]string{constants.APIKeyHeader: keyB, constants.SessionHeader: session}))
}

func TestAssetDownloadsHTTP_SessionRequiresProjectReadGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	f := seedDownloadAssetsFixture(t, ctx, ti)
	mux := newAssetsMux(ti.service)

	userID := authCtx.UserID
	sessionID := "session-" + uuid.NewString()
	sess := sessions.Session{
		SessionID:            sessionID,
		ActiveOrganizationID: authCtx.ActiveOrganizationID,
		UserID:               userID,
		WorkOSSessionID:      "workos-" + sessionID,
		ImpersonatorEmail:    "",
	}
	require.NoError(t, ti.sessionManager.StoreSession(ctx, sess))
	require.NoError(t, ti.sessionManager.StoreSessionIssuedAt(ctx, sess, time.Now().UTC()))

	// Grant project:read only on Project B, not Project A.
	seedPrincipalGrant(t, ctx, ti, authCtx.ActiveOrganizationID, urn.NewPrincipal(urn.PrincipalTypeUser, userID), authz.ScopeProjectRead, f.projectB.ID.String())

	sessionHeaders := map[string]string{constants.SessionHeader: sessionID}
	rec := doServeRequest(t, mux, "/rpc/assets.serveOpenAPIv3?id="+f.openAPI.ID.String()+"&project_id="+f.projectA.ID.String(), sessionHeaders)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	rec = doServeRequest(t, mux, "/rpc/assets.serveFunction?id="+f.function.ID.String()+"&project_id="+f.projectA.ID.String(), sessionHeaders)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	rec = doServeRequest(t, mux, "/rpc/assets.serveChatAttachment?id="+f.chatAttachment.ID.String()+"&project_id="+f.projectA.ID.String(), sessionHeaders)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	// Dashboard-minted chat session token for the same user without project:read on Project A is also refused.
	chatToken, _, err := ti.chatSessionsManager.GenerateToken(ctx, chatsessions.ChatSessionClaims{
		OrgID:             authCtx.ActiveOrganizationID,
		ProjectID:         f.projectA.ID.String(),
		OrganizationSlug:  authCtx.OrganizationSlug,
		ProjectSlug:       f.projectA.Slug,
		UserID:            userID,
		SessionID:         &sessionID,
		SessionProvenance: chatsessions.SessionProvenanceOrdinary,
	}, "https://example.com", 3600)
	require.NoError(t, err)

	rec = doServeRequest(t, mux, "/rpc/assets.serveChatAttachment?id="+f.chatAttachment.ID.String()+"&project_id="+f.projectA.ID.String(), map[string]string{
		constants.ChatSessionsTokenHeader: chatToken,
	})
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	// Grant project:read on Project A; both session and dashboard chat session token succeed.
	seedPrincipalGrant(t, ctx, ti, authCtx.ActiveOrganizationID, urn.NewPrincipal(urn.PrincipalTypeUser, userID), authz.ScopeProjectRead, f.projectA.ID.String())

	rec = doServeRequest(t, mux, "/rpc/assets.serveOpenAPIv3?id="+f.openAPI.ID.String()+"&project_id="+f.projectA.ID.String(), sessionHeaders)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, f.openAPIContent, rec.Body.String())

	rec = doServeRequest(t, mux, "/rpc/assets.serveFunction?id="+f.function.ID.String()+"&project_id="+f.projectA.ID.String(), sessionHeaders)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, f.funcContent, rec.Body.String())

	rec = doServeRequest(t, mux, "/rpc/assets.serveChatAttachment?id="+f.chatAttachment.ID.String()+"&project_id="+f.projectA.ID.String(), sessionHeaders)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, f.chatContent, rec.Body.String())

	rec = doServeRequest(t, mux, "/rpc/assets.serveChatAttachment?id="+f.chatAttachment.ID.String()+"&project_id="+f.projectA.ID.String(), map[string]string{
		constants.ChatSessionsTokenHeader: chatToken,
	})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, f.chatContent, rec.Body.String())
}

func TestAssetDownloads_SupportAndImpersonatedSessionsRefusedOnChatAttachments(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	f := seedDownloadAssetsFixture(t, ctx, ti)

	supportAuth := *authCtx
	supportAuth.IsAdmin = true
	supportAuth.SupportOrganizationID = authCtx.ActiveOrganizationID
	supportCtx := contextvalues.WithValidatedSupportSession(t.Context(), &supportAuth)
	supportCtx = authztest.WithAdminGrants(supportCtx, authz.NewGrant(authz.ScopeChatRead, authz.WildcardResource))
	require.True(t, contextvalues.IsSupportSession(supportCtx))

	_, _, err := ti.service.ServeChatAttachment(supportCtx, &gen.ServeChatAttachmentForm{
		ID:        f.chatAttachment.ID.String(),
		ProjectID: f.projectA.ID.String(),
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	_, err = ti.service.CreateSignedChatAttachmentURL(supportCtx, &gen.CreateSignedChatAttachmentURLForm{
		ID:        f.chatAttachment.ID.String(),
		ProjectID: f.projectA.ID.String(),
	})
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	impersonatedAuth := *authCtx
	impersonatedCtx := contextvalues.WithValidatedGramSession(t.Context(), &impersonatedAuth, true)
	impersonatedCtx = authztest.WithAdminGrants(impersonatedCtx, authz.NewGrant(authz.ScopeChatRead, authz.WildcardResource))
	require.True(t, contextvalues.IsLegacyImpersonatedSession(impersonatedCtx))

	_, _, err = ti.service.ServeChatAttachment(impersonatedCtx, &gen.ServeChatAttachmentForm{
		ID:        f.chatAttachment.ID.String(),
		ProjectID: f.projectA.ID.String(),
	})
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	_, err = ti.service.CreateSignedChatAttachmentURL(impersonatedCtx, &gen.CreateSignedChatAttachmentURLForm{
		ID:        f.chatAttachment.ID.String(),
		ProjectID: f.projectA.ID.String(),
	})
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestAssetDownloads_DemoOrgSupportSessionAllowedOnChatAttachments(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	err := testrepo.New(ti.conn).CreateOrganizationMetadataFixture(ctx, testrepo.CreateOrganizationMetadataFixtureParams{
		ID:                 constants.DemoOrganizationID,
		Name:               "Demo Workspace",
		Slug:               "demo-workspace",
		GramAccountType:    "demo",
		WorkosID:           pgtype.Text{String: "", Valid: false},
		Whitelisted:        true,
		FreeTrialStartedAt: conv.ToPGTimestamptz(time.Now().UTC()),
		FreeTrialEndsAt:    conv.ToPGTimestamptz(time.Now().UTC().Add(14 * 24 * time.Hour)),
		DisabledAt:         pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: 0, Valid: false},
	})
	require.NoError(t, err)

	demoProject, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Demo Project",
		Slug:           "demo-project",
		OrganizationID: constants.DemoOrganizationID,
	})
	require.NoError(t, err)

	bodyText := "demo-attachment"
	w, uri, err := ti.storage.Write(ctx, "demo.txt", "text/plain", int64(len(bodyText)))
	require.NoError(t, err)
	_, err = io.WriteString(w, bodyText)
	require.NoError(t, err)
	require.NoError(t, w.Close())

	asset, err := ti.repo.CreateAsset(ctx, repo.CreateAssetParams{
		Name:           "demo.txt",
		Url:            uri.String(),
		ProjectID:      demoProject.ID,
		OrganizationID: constants.DemoOrganizationID,
		Sha256:         conv.ToPGText("demo-sha-" + uuid.NewString()),
		Kind:           "chat_attachment",
		ContentType:    "text/plain",
		ContentLength:  int64(len(bodyText)),
	})
	require.NoError(t, err)

	demoSupportAuth := *authCtx
	demoSupportAuth.IsAdmin = true
	demoSupportAuth.ActiveOrganizationID = constants.DemoOrganizationID
	demoSupportAuth.ProjectID = nil
	demoSupportAuth.SupportOrganizationID = constants.DemoOrganizationID
	demoSupportCtx := contextvalues.WithValidatedSupportSession(t.Context(), &demoSupportAuth)
	demoSupportCtx = authz.GrantsToContext(demoSupportCtx, authz.DemoScopeGrants())
	require.True(t, contextvalues.IsSupportSession(demoSupportCtx))

	_, body, err := ti.service.ServeChatAttachment(demoSupportCtx, &gen.ServeChatAttachmentForm{
		ID:        asset.ID.String(),
		ProjectID: demoProject.ID.String(),
	})
	require.NoError(t, err)
	got, err := io.ReadAll(body)
	require.NoError(t, err)
	require.NoError(t, body.Close())
	require.Equal(t, bodyText, string(got))
}

func TestAssetDownloads_UnenforcedSessionlessCallerRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	f := seedDownloadAssetsFixture(t, ctx, ti)

	sessionlessAuth := *authCtx
	sessionlessAuth.SessionID = nil
	sessionlessAuth.APIKeyID = ""
	sessionlessAuth.APIKeyScopes = nil
	sessionlessAuth.ProjectID = nil
	sessionlessCtx := contextvalues.SetAuthContext(t.Context(), &sessionlessAuth)

	var oopsErr *oops.ShareableError

	_, _, err := ti.service.ServeOpenAPIv3(sessionlessCtx, &gen.ServeOpenAPIv3Form{
		ID:        f.openAPI.ID.String(),
		ProjectID: f.projectA.ID.String(),
	})
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	_, _, err = ti.service.ServeFunction(sessionlessCtx, &gen.ServeFunctionForm{
		ID:        f.function.ID.String(),
		ProjectID: f.projectA.ID.String(),
	})
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	_, _, err = ti.service.ServeChatAttachment(sessionlessCtx, &gen.ServeChatAttachmentForm{
		ID:        f.chatAttachment.ID.String(),
		ProjectID: f.projectA.ID.String(),
	})
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)

	_, err = ti.service.CreateSignedChatAttachmentURL(sessionlessCtx, &gen.CreateSignedChatAttachmentURLForm{
		ID:        f.chatAttachment.ID.String(),
		ProjectID: f.projectA.ID.String(),
	})
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestAssetDownloadsHTTP_PrincipalAgentKeyAuthorization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	f := seedDownloadAssetsFixture(t, ctx, ti)

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	guardianPolicy, err := guardian.NewUnsafePolicy(tracerProvider, []string{})
	require.NoError(t, err)

	authzEngine := authz.NewEngine(
		logger,
		ti.conn,
		authztest.ChallengeLoggingAlwaysDisabled,
		workos.NewStubClient(),
		authz.EngineOpts{
			AdmitPrincipalCredential: runtimepolicy.AdmitPrincipalCredential,
		},
	)
	svc := assets.NewService(
		logger,
		tracerProvider,
		guardianPolicy,
		ti.conn,
		ti.sessionManager,
		ti.chatSessionsManager,
		ti.storage,
		"test-jwt-secret",
		authzEngine,
		audit.NewLogger(),
		true,
		nil,
	)
	mux := newAssetsMux(svc)

	agent, err := agentsrepo.New(ti.conn).CreateAgent(ctx, agentsrepo.CreateAgentParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		OwnerUserID:    authCtx.UserID,
		Name:           "Asset Read Agent",
	})
	require.NoError(t, err)

	// Grant project:read on Project A to both owner and agent, and encode it in the agent key's delegated policy.
	seedPrincipalGrant(t, ctx, ti, authCtx.ActiveOrganizationID, urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID), authz.ScopeProjectRead, f.projectA.ID.String())
	seedPrincipalGrant(t, ctx, ti, authCtx.ActiveOrganizationID, urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()), authz.ScopeProjectRead, f.projectA.ID.String())

	policy, err := runtimepolicy.NewDelegatedPolicyV1([]authz.Grant{authz.NewGrant(authz.ScopeProjectRead, f.projectA.ID.String())})
	require.NoError(t, err)
	rawPolicy, err := runtimepolicy.EncodeDelegatedPolicy(runtimepolicy.CurrentDelegatedPolicyVersion, policy)
	require.NoError(t, err)

	agentKey := "gram_local_" + uuid.NewString()
	keyHash, err := auth.GetAPIKeyHash(agentKey)
	require.NoError(t, err)
	_, err = keysrepo.New(ti.conn).CreateAgentAPIKey(ctx, keysrepo.CreateAgentAPIKeyParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		CreatedByUserID:        authCtx.UserID,
		Name:                   "agent-asset-key",
		KeyPrefix:              agentKey[:16],
		KeyHash:                keyHash,
		SubjectUrn:             pgtype.Text{String: "agent:" + agent.ID.String(), Valid: true},
		DelegatedGrants:        rawPolicy,
		DelegatedGrantsVersion: pgtype.Int4{Int32: int32(runtimepolicy.CurrentDelegatedPolicyVersion), Valid: true},
		ExpiresAt:              pgtype.Timestamptz{Time: time.Now().Add(24 * time.Hour), Valid: true, InfinityModifier: pgtype.Finite},
	})
	require.NoError(t, err)

	headers := map[string]string{constants.APIKeyHeader: agentKey}

	// Agent key holding project:read on Project A can read OpenAPI and function assets for Project A.
	rec := doServeRequest(t, mux, "/rpc/assets.serveOpenAPIv3?id="+f.openAPI.ID.String()+"&project_id="+f.projectA.ID.String(), headers)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, f.openAPIContent, rec.Body.String())

	rec = doServeRequest(t, mux, "/rpc/assets.serveFunction?id="+f.function.ID.String()+"&project_id="+f.projectA.ID.String(), headers)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, f.funcContent, rec.Body.String())

	// Agent key holding only project:read on Project A cannot read Project B assets.
	rec = doServeRequest(t, mux, "/rpc/assets.serveOpenAPIv3?id="+f.openAPI.ID.String()+"&project_id="+f.projectB.ID.String(), headers)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	// Agent key cannot read chat attachments or mint signed chat attachment URLs.
	rec = doServeRequest(t, mux, "/rpc/assets.serveChatAttachment?id="+f.chatAttachment.ID.String()+"&project_id="+f.projectA.ID.String(), headers)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	rec = doSignedChatAttachmentRequest(t, mux, f.chatAttachment.ID, f.projectA.ID, map[string]string{
		constants.APIKeyHeader:  agentKey,
		constants.ProjectHeader: f.projectA.Slug,
	})
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
}

func TestAssetDownloadsHTTP_DerivedChatJWTProvenanceAndImpersonation(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	f := seedDownloadAssetsFixture(t, ctx, ti)
	mux := newAssetsMux(ti.service)

	userID := authCtx.UserID
	seedPrincipalGrant(t, ctx, ti, authCtx.ActiveOrganizationID, urn.NewPrincipal(urn.PrincipalTypeUser, userID), authz.ScopeProjectRead, f.projectA.ID.String())

	csSvc := chatsessionssvc.NewService(
		testenv.NewLogger(t),
		testenv.NewTracerProvider(t),
		ti.conn,
		ti.sessionManager,
		ti.chatSessionsManager,
		authz.NewEngine(testenv.NewLogger(t), ti.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient()),
	)

	assertChatTokenForbidden := func(t *testing.T, token string) {
		t.Helper()
		rec := doServeRequest(t, mux, "/rpc/assets.serveChatAttachment?id="+f.chatAttachment.ID.String()+"&project_id="+f.projectA.ID.String(), map[string]string{
			constants.ChatSessionsTokenHeader: token,
		})
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

		rec = doSignedChatAttachmentRequest(t, mux, f.chatAttachment.ID, f.projectA.ID, map[string]string{
			constants.ChatSessionsTokenHeader: token,
			constants.ProjectHeader:           f.projectA.Slug,
		})
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	}

	t.Run("ordinary session via chatSessions.create succeeds after switching active organization", func(t *testing.T) {
		t.Parallel()

		sessionID := "ord-sess-" + uuid.NewString()
		sess := sessions.Session{
			SessionID:            sessionID,
			ActiveOrganizationID: authCtx.ActiveOrganizationID,
			UserID:               userID,
		}
		require.NoError(t, ti.sessionManager.StoreSessionIssuedAt(ctx, sess, time.Now().UTC()))

		ordAuth := *authCtx
		ordAuth.SessionID = &sessionID
		ordAuth.ProjectID = &f.projectA.ID
		ordAuth.ProjectSlug = &f.projectA.Slug
		ordCtx := contextvalues.WithValidatedGramSession(t.Context(), &ordAuth, false)

		created, err := csSvc.Create(ordCtx, &chatsessionsgen.CreatePayload{
			EmbedOrigin:  "https://example.com",
			ExpiresAfter: 3600,
		})
		require.NoError(t, err)

		claims, invalid, err := ti.chatSessionsManager.ValidateToken(ctx, created.ClientToken)
		require.NoError(t, err)
		require.False(t, invalid)
		require.Equal(t, chatsessions.SessionProvenanceOrdinary, claims.SessionProvenance)

		// Switching the parent session's active organization keeps the JWT valid
		// for its signed project and organization.
		switched := sess
		switched.ActiveOrganizationID = "org_other_" + uuid.NewString()[:8]
		require.NoError(t, ti.sessionManager.StoreSession(ctx, switched))

		rec := doServeRequest(t, mux, "/rpc/assets.serveChatAttachment?id="+f.chatAttachment.ID.String()+"&project_id="+f.projectA.ID.String(), map[string]string{
			constants.ChatSessionsTokenHeader: created.ClientToken,
		})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, f.chatContent, rec.Body.String())

		rec = doSignedChatAttachmentRequest(t, mux, f.chatAttachment.ID, f.projectA.ID, map[string]string{
			constants.ChatSessionsTokenHeader: created.ClientToken,
			constants.ProjectHeader:           f.projectA.Slug,
		})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	})

	t.Run("legacy impersonated session: chatSessions.create refused and impersonated-provenance token forbidden", func(t *testing.T) {
		t.Parallel()

		sessionID := "imp-sess-" + uuid.NewString()
		sess := sessions.Session{
			SessionID:            sessionID,
			ActiveOrganizationID: authCtx.ActiveOrganizationID,
			UserID:               userID,
			ImpersonatorEmail:    "staff@example.com",
		}
		require.NoError(t, ti.sessionManager.StoreSessionIssuedAt(ctx, sess, time.Now().UTC()))

		impAuth := *authCtx
		impAuth.SessionID = &sessionID
		impAuth.ProjectID = &f.projectA.ID
		impAuth.ProjectSlug = &f.projectA.Slug
		impCtx := contextvalues.WithValidatedGramSession(t.Context(), &impAuth, true)

		_, err := csSvc.Create(impCtx, &chatsessionsgen.CreatePayload{
			EmbedOrigin:  "https://example.com",
			ExpiresAfter: 3600,
		})
		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeForbidden, oopsErr.Code)

		// A chat JWT signed with the impersonated provenance claim, such as one
		// issued from a legacy impersonated session while it was still live, is
		// refused on attachment downloads even once its parent session is gone.
		token, _, err := ti.chatSessionsManager.GenerateToken(ctx, chatsessions.ChatSessionClaims{
			OrgID:             authCtx.ActiveOrganizationID,
			ProjectID:         f.projectA.ID.String(),
			OrganizationSlug:  authCtx.OrganizationSlug,
			ProjectSlug:       f.projectA.Slug,
			UserID:            userID,
			SessionID:         &sessionID,
			SessionProvenance: chatsessions.SessionProvenanceImpersonated,
		}, "https://example.com", 3600)
		require.NoError(t, err)

		// Clear the parent session so the refusal depends solely on the signed claim.
		require.NoError(t, ti.sessionManager.ClearSession(ctx, sess))
		assertChatTokenForbidden(t, token)
	})

	t.Run("derived from support session via chatSessions.create", func(t *testing.T) {
		t.Parallel()

		sessionID := "sup-sess-" + uuid.NewString()
		sess := sessions.Session{
			SessionID:             sessionID,
			ActiveOrganizationID:  authCtx.ActiveOrganizationID,
			UserID:                userID,
			SupportOrganizationID: authCtx.ActiveOrganizationID,
		}
		require.NoError(t, ti.sessionManager.StoreSessionIssuedAt(ctx, sess, time.Now().UTC()))

		supAuth := *authCtx
		supAuth.SessionID = &sessionID
		supAuth.ProjectID = &f.projectA.ID
		supAuth.ProjectSlug = &f.projectA.Slug
		supAuth.IsAdmin = true
		supAuth.SupportOrganizationID = authCtx.ActiveOrganizationID
		supCtx := contextvalues.WithValidatedSupportSession(t.Context(), &supAuth)

		created, err := csSvc.Create(supCtx, &chatsessionsgen.CreatePayload{
			EmbedOrigin:  "https://example.com",
			ExpiresAfter: 3600,
		})
		require.NoError(t, err)

		claims, invalid, err := ti.chatSessionsManager.ValidateToken(ctx, created.ClientToken)
		require.NoError(t, err)
		require.False(t, invalid)
		require.Equal(t, chatsessions.SessionProvenanceImpersonated, claims.SessionProvenance)

		// Clearing the support marker on the parent session does not lift the signed claim.
		ended := sess
		ended.SupportOrganizationID = ""
		require.NoError(t, ti.sessionManager.StoreSession(ctx, ended))
		assertChatTokenForbidden(t, created.ClientToken)
	})

	t.Run("token without provenance claim fails closed on attachments and passes shared guard", func(t *testing.T) {
		t.Parallel()

		sessionID := "unmarked-sess-" + uuid.NewString()
		sess := sessions.Session{
			SessionID:            sessionID,
			ActiveOrganizationID: authCtx.ActiveOrganizationID,
			UserID:               userID,
		}
		require.NoError(t, ti.sessionManager.StoreSessionIssuedAt(ctx, sess, time.Now().UTC()))

		token, _, err := ti.chatSessionsManager.GenerateToken(ctx, chatsessions.ChatSessionClaims{
			OrgID:            authCtx.ActiveOrganizationID,
			ProjectID:        f.projectA.ID.String(),
			OrganizationSlug: authCtx.OrganizationSlug,
			ProjectSlug:      f.projectA.Slug,
			UserID:           userID,
			SessionID:        &sessionID,
		}, "https://example.com", 3600)
		require.NoError(t, err)

		authorizedCtx, err := ti.chatSessionsManager.Authorize(ctx, token)
		require.NoError(t, err)
		require.True(t, contextvalues.IsUnverifiedDashboardChatSession(authorizedCtx))
		require.NoError(t, authz.CheckSensitiveContentAccess(authorizedCtx))

		assertChatTokenForbidden(t, token)
	})

	t.Run("token without live parent session fails closed", func(t *testing.T) {
		t.Parallel()

		missingSessionID := "missing-sess-" + uuid.NewString()
		token, _, err := ti.chatSessionsManager.GenerateToken(ctx, chatsessions.ChatSessionClaims{
			OrgID:            authCtx.ActiveOrganizationID,
			ProjectID:        f.projectA.ID.String(),
			OrganizationSlug: authCtx.OrganizationSlug,
			ProjectSlug:      f.projectA.Slug,
			UserID:           userID,
			SessionID:        &missingSessionID,
		}, "https://example.com", 3600)
		require.NoError(t, err)
		assertChatTokenForbidden(t, token)
	})

	t.Run("token without session id fails closed", func(t *testing.T) {
		t.Parallel()

		token, _, err := ti.chatSessionsManager.GenerateToken(ctx, chatsessions.ChatSessionClaims{
			OrgID:             authCtx.ActiveOrganizationID,
			ProjectID:         f.projectA.ID.String(),
			OrganizationSlug:  authCtx.OrganizationSlug,
			ProjectSlug:       f.projectA.Slug,
			UserID:            userID,
			SessionProvenance: chatsessions.SessionProvenanceOrdinary,
		}, "https://example.com", 3600)
		require.NoError(t, err)
		assertChatTokenForbidden(t, token)
	})
}

func TestAssetDownloadsHTTP_DemoOrgDerivedSupportChatJWTAllowed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	err := testrepo.New(ti.conn).CreateOrganizationMetadataFixture(ctx, testrepo.CreateOrganizationMetadataFixtureParams{
		ID:                 constants.DemoOrganizationID,
		Name:               "Demo Workspace",
		Slug:               "demo-workspace",
		GramAccountType:    "demo",
		WorkosID:           pgtype.Text{String: "", Valid: false},
		Whitelisted:        true,
		FreeTrialStartedAt: conv.ToPGTimestamptz(time.Now().UTC()),
		FreeTrialEndsAt:    conv.ToPGTimestamptz(time.Now().UTC().Add(14 * 24 * time.Hour)),
		DisabledAt:         pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: 0, Valid: false},
	})
	require.NoError(t, err)

	demoProject, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Demo Project",
		Slug:           "demo-project",
		OrganizationID: constants.DemoOrganizationID,
	})
	require.NoError(t, err)

	bodyText := "demo-derived-attachment"
	w, uri, err := ti.storage.Write(ctx, "demo-derived.txt", "text/plain", int64(len(bodyText)))
	require.NoError(t, err)
	_, err = io.WriteString(w, bodyText)
	require.NoError(t, err)
	require.NoError(t, w.Close())

	asset, err := ti.repo.CreateAsset(ctx, repo.CreateAssetParams{
		Name:           "demo-derived.txt",
		Url:            uri.String(),
		ProjectID:      demoProject.ID,
		OrganizationID: constants.DemoOrganizationID,
		Sha256:         conv.ToPGText("demo-derived-sha-" + uuid.NewString()),
		Kind:           "chat_attachment",
		ContentType:    "text/plain",
		ContentLength:  int64(len(bodyText)),
	})
	require.NoError(t, err)

	sessionID := "demo-sup-sess-" + uuid.NewString()
	sess := sessions.Session{
		SessionID:             sessionID,
		ActiveOrganizationID:  constants.DemoOrganizationID,
		UserID:                authCtx.UserID,
		SupportOrganizationID: constants.DemoOrganizationID,
	}
	require.NoError(t, ti.sessionManager.StoreSessionIssuedAt(ctx, sess, time.Now().UTC()))

	csSvc := chatsessionssvc.NewService(
		testenv.NewLogger(t),
		testenv.NewTracerProvider(t),
		ti.conn,
		ti.sessionManager,
		ti.chatSessionsManager,
		authz.NewEngine(testenv.NewLogger(t), ti.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient()),
	)

	demoSupportAuth := *authCtx
	demoSupportAuth.SessionID = &sessionID
	demoSupportAuth.ActiveOrganizationID = constants.DemoOrganizationID
	demoSupportAuth.OrganizationSlug = "demo-workspace"
	demoSupportAuth.ProjectID = &demoProject.ID
	demoSupportAuth.ProjectSlug = &demoProject.Slug
	demoSupportAuth.IsAdmin = true
	demoSupportAuth.SupportOrganizationID = constants.DemoOrganizationID
	demoSupportCtx := contextvalues.WithValidatedSupportSession(t.Context(), &demoSupportAuth)

	created, err := csSvc.Create(demoSupportCtx, &chatsessionsgen.CreatePayload{
		EmbedOrigin:  "https://example.com",
		ExpiresAfter: 3600,
	})
	require.NoError(t, err)

	mux := newAssetsMux(ti.service)
	rec := doServeRequest(t, mux, "/rpc/assets.serveChatAttachment?id="+asset.ID.String()+"&project_id="+demoProject.ID.String(), map[string]string{
		constants.ChatSessionsTokenHeader: created.ClientToken,
	})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, bodyText, rec.Body.String())
}

func TestAssetDownloadsHTTP_SessionWithDifferentActiveProject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAssetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	f := seedDownloadAssetsFixture(t, ctx, ti)
	mux := newAssetsMux(ti.service)

	userID := authCtx.UserID
	sessionID := "multi-proj-session-" + uuid.NewString()
	sess := sessions.Session{
		SessionID:            sessionID,
		ActiveOrganizationID: authCtx.ActiveOrganizationID,
		UserID:               userID,
		WorkOSSessionID:      "workos-" + sessionID,
	}
	require.NoError(t, ti.sessionManager.StoreSessionIssuedAt(ctx, sess, time.Now().UTC()))

	// Grant project:read on Project B (active project) only; Project A must be
	// refused by RBAC even though CheckProjectAccess admits same-org sessions.
	seedPrincipalGrant(t, ctx, ti, authCtx.ActiveOrganizationID, urn.NewPrincipal(urn.PrincipalTypeUser, userID), authz.ScopeProjectRead, f.projectB.ID.String())

	headers := map[string]string{
		constants.SessionHeader: sessionID,
		constants.ProjectHeader: f.projectB.Slug,
	}
	rec := doSignedChatAttachmentRequest(t, mux, f.chatAttachment.ID, f.projectA.ID, headers)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())

	// Grant project:read on Project A; the session carrying Project B as its
	// active project (via Gram-Project or context) succeeds on Project A.
	seedPrincipalGrant(t, ctx, ti, authCtx.ActiveOrganizationID, urn.NewPrincipal(urn.PrincipalTypeUser, userID), authz.ScopeProjectRead, f.projectA.ID.String())

	rec = doSignedChatAttachmentRequest(t, mux, f.chatAttachment.ID, f.projectA.ID, headers)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "token=")

	activeBAuth := *authCtx
	activeBAuth.SessionID = &sessionID
	activeBAuth.ProjectID = &f.projectB.ID
	activeBAuth.ProjectSlug = &f.projectB.Slug
	activeBCtx := contextvalues.WithValidatedGramSession(t.Context(), &activeBAuth, false)
	activeBCtx = authztest.WithExactGrants(t, activeBCtx, authz.NewGrant(authz.ScopeProjectRead, f.projectA.ID.String()))

	_, openAPIBody, err := ti.service.ServeOpenAPIv3(activeBCtx, &gen.ServeOpenAPIv3Form{
		ID:        f.openAPI.ID.String(),
		ProjectID: f.projectA.ID.String(),
	})
	require.NoError(t, err)
	got, err := io.ReadAll(openAPIBody)
	require.NoError(t, err)
	require.NoError(t, openAPIBody.Close())
	require.Equal(t, f.openAPIContent, string(got))

	_, fnBody, err := ti.service.ServeFunction(activeBCtx, &gen.ServeFunctionForm{
		ID:        f.function.ID.String(),
		ProjectID: f.projectA.ID.String(),
	})
	require.NoError(t, err)
	got, err = io.ReadAll(fnBody)
	require.NoError(t, err)
	require.NoError(t, fnBody.Close())
	require.Equal(t, f.funcContent, string(got))

	_, chatBody, err := ti.service.ServeChatAttachment(activeBCtx, &gen.ServeChatAttachmentForm{
		ID:        f.chatAttachment.ID.String(),
		ProjectID: f.projectA.ID.String(),
	})
	require.NoError(t, err)
	got, err = io.ReadAll(chatBody)
	require.NoError(t, err)
	require.NoError(t, chatBody.Close())
	require.Equal(t, f.chatContent, string(got))
}
