package variations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	gen "github.com/speakeasy-api/gram/server/gen/variations"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/variations"
	variationsrepo "github.com/speakeasy-api/gram/server/internal/variations/repo"
)

func seedScopedAPIKey(t *testing.T, ctx context.Context, ti *testInstance, authCtx *contextvalues.AuthContext, name string, scopes ...string) string {
	t.Helper()

	plaintext := "gram_local_" + uuid.NewString()
	keyHash, err := auth.GetAPIKeyHash(plaintext)
	require.NoError(t, err)

	_, err = keysrepo.New(ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  authCtx.ActiveOrganizationID,
		ProjectID:       uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		CreatedByUserID: authCtx.UserID,
		Name:            name,
		KeyPrefix:       plaintext[:16],
		KeyHash:         keyHash,
		Scopes:          scopes,
	})
	require.NoError(t, err)

	return plaintext
}

func doVariationRequest(t *testing.T, mux goahttp.Muxer, method, path, apiKey, projectSlug string, body []byte) *httptest.ResponseRecorder {
	t.Helper()

	var bodyReader *bytes.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	} else {
		bodyReader = bytes.NewReader(nil)
	}

	req := httptest.NewRequestWithContext(t.Context(), method, path, bodyReader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set(constants.APIKeyHeader, apiKey)
	req.Header.Set(constants.ProjectHeader, projectSlug)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	return rec
}

func TestVariationsHTTP_RejectsNonProducerAPIKeyScopes(t *testing.T) {
	t.Parallel()

	for _, scope := range []string{"consumer", "chat", "hooks"} {
		t.Run(scope, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestVariationsService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			require.NotNil(t, authCtx.ProjectID)
			require.NotNil(t, authCtx.ProjectSlug)

			mux := goahttp.NewMuxer()
			variations.Attach(mux, ti.service)

			apiKey := seedScopedAPIKey(t, ctx, ti, authCtx, "variations-"+scope+"-key", scope)
			projectSlug := *authCtx.ProjectSlug
			vrepo := variationsrepo.New(ti.conn)

			// createGlobal must be rejected before any group row exists.
			rec := doVariationRequest(t, mux, http.MethodPost, "/rpc/variations.createGlobal", apiKey, projectSlug, nil)
			require.Equal(t, http.StatusForbidden, rec.Code)

			groups, err := vrepo.ListToolVariationsGroups(ctx, *authCtx.ProjectID)
			require.NoError(t, err)
			require.Empty(t, groups, "rejected createGlobal must not create a group row")

			// Seed one variation using the admin session context so we can verify
			// reads, overwrites, new inserts, and deletes are all refused without changing rows.
			initialName := "initial-tool-name"
			initialDesc := "initial description"
			seeded, err := ti.service.UpsertGlobal(ctx, &gen.UpsertGlobalPayload{
				ApikeyToken:      nil,
				SessionToken:     nil,
				ProjectSlugInput: nil,
				SrcToolUrn:       "tools:http:default:existing-tool",
				SrcToolName:      "existing-tool",
				Name:             &initialName,
				Description:      &initialDesc,
			})
			require.NoError(t, err)
			require.NotNil(t, seeded.Variation)

			// upsertGlobal (overwrite existing) must be rejected and leave the row intact.
			overwriteBody, err := json.Marshal(map[string]any{
				"src_tool_urn":  "tools:http:default:existing-tool",
				"src_tool_name": "existing-tool",
				"name":          "changed-name",
				"description":   "changed description",
			})
			require.NoError(t, err)
			rec = doVariationRequest(t, mux, http.MethodPost, "/rpc/variations.upsertGlobal", apiKey, projectSlug, overwriteBody)
			require.Equal(t, http.StatusForbidden, rec.Code)

			// upsertGlobal (new tool) must be rejected and not insert a row.
			insertBody, err := json.Marshal(map[string]any{
				"src_tool_urn":  "tools:http:default:other-tool",
				"src_tool_name": "other-tool",
				"name":          "other-name",
			})
			require.NoError(t, err)
			rec = doVariationRequest(t, mux, http.MethodPost, "/rpc/variations.upsertGlobal", apiKey, projectSlug, insertBody)
			require.Equal(t, http.StatusForbidden, rec.Code)

			// deleteGlobal must be rejected and leave the seeded row intact.
			deletePath := "/rpc/variations.deleteGlobal?variation_id=" + url.QueryEscape(seeded.Variation.ID)
			rec = doVariationRequest(t, mux, http.MethodDelete, deletePath, apiKey, projectSlug, nil)
			require.Equal(t, http.StatusForbidden, rec.Code)

			// listGlobal and listGroups must also require a producer key.
			rec = doVariationRequest(t, mux, http.MethodGet, "/rpc/variations.listGlobal", apiKey, projectSlug, nil)
			require.Equal(t, http.StatusForbidden, rec.Code)

			rec = doVariationRequest(t, mux, http.MethodGet, "/rpc/variations.listGroups", apiKey, projectSlug, nil)
			require.Equal(t, http.StatusForbidden, rec.Code)

			// Confirm the database state is unchanged.
			rows, err := vrepo.ListGlobalToolVariations(ctx, *authCtx.ProjectID)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, seeded.Variation.ID, rows[0].ToolVariation.ID.String())
			require.Equal(t, initialName, rows[0].ToolVariation.Name.String)
			require.Equal(t, initialDesc, rows[0].ToolVariation.Description.String)
		})
	}
}

func TestVariationsHTTP_AllowsProducerAPIKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestVariationsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	require.NotNil(t, authCtx.ProjectSlug)

	mux := goahttp.NewMuxer()
	variations.Attach(mux, ti.service)

	apiKey := seedScopedAPIKey(t, ctx, ti, authCtx, "variations-producer-key", "producer")
	projectSlug := *authCtx.ProjectSlug

	// createGlobal succeeds.
	rec := doVariationRequest(t, mux, http.MethodPost, "/rpc/variations.createGlobal", apiKey, projectSlug, nil)
	require.Equal(t, http.StatusOK, rec.Code)

	// listGroups returns the created group.
	rec = doVariationRequest(t, mux, http.MethodGet, "/rpc/variations.listGroups", apiKey, projectSlug, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var listGroupsResp struct {
		Groups []struct {
			ID string `json:"id"`
		} `json:"groups"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listGroupsResp))
	require.Len(t, listGroupsResp.Groups, 1)

	// upsertGlobal creates a variation.
	upsertBody, err := json.Marshal(map[string]any{
		"src_tool_urn":  "tools:http:default:producer-tool",
		"src_tool_name": "producer-tool",
		"name":          "producer-variation",
	})
	require.NoError(t, err)
	rec = doVariationRequest(t, mux, http.MethodPost, "/rpc/variations.upsertGlobal", apiKey, projectSlug, upsertBody)
	require.Equal(t, http.StatusOK, rec.Code)
	var upsertResp struct {
		Variation struct {
			ID string `json:"id"`
		} `json:"variation"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &upsertResp))
	require.NotEmpty(t, upsertResp.Variation.ID)

	// listGlobal returns the variation.
	rec = doVariationRequest(t, mux, http.MethodGet, "/rpc/variations.listGlobal", apiKey, projectSlug, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	var listGlobalResp struct {
		Variations []struct {
			ID string `json:"id"`
		} `json:"variations"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listGlobalResp))
	require.Len(t, listGlobalResp.Variations, 1)
	require.Equal(t, upsertResp.Variation.ID, listGlobalResp.Variations[0].ID)

	// deleteGlobal deletes the variation.
	deletePath := "/rpc/variations.deleteGlobal?variation_id=" + url.QueryEscape(upsertResp.Variation.ID)
	rec = doVariationRequest(t, mux, http.MethodDelete, deletePath, apiKey, projectSlug, nil)
	require.Equal(t, http.StatusOK, rec.Code)

	vrepo := variationsrepo.New(ti.conn)
	rows, err := vrepo.ListGlobalToolVariations(ctx, *authCtx.ProjectID)
	require.NoError(t, err)
	require.Empty(t, rows)
}
