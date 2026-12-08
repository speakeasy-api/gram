package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agent/repo"
	catalogrepo "github.com/speakeasy-api/gram/server/internal/aivendors/catalogseed/repo"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func asStaff(ctx context.Context) context.Context {
	return contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{Email: "operator@example.test"})
}

func seedAIProduct(t *testing.T, db catalogrepo.DBTX, id, name string) {
	t.Helper()

	n, err := catalogrepo.New(db).InsertProduct(t.Context(), catalogrepo.InsertProductParams{
		ID:              id,
		VendorKey:       "vendor-" + id,
		DisplayName:     name,
		Category:        conv.ToPGText("harness"),
		BundleIds:       []string{"com.example." + id},
		Binaries:        []string{id},
		ConfigDirs:      []string{"~/." + id},
		ProcessNames:    []string{id + "-proc"},
		VersionPlistKey: pgtype.Text{String: "", Valid: false},
		ClientInfoNames: []string{name + " Client"},
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
}

func softDeleteAIProduct(t *testing.T, db testrepo.DBTX, id, name string) {
	t.Helper()

	require.NoError(t, testrepo.New(db).EditProductFixture(t.Context(), testrepo.EditProductFixtureParams{
		ID: id, DisplayName: name, DeletedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true, InfinityModifier: pgtype.Finite},
	}))
}

func seedAIDocument(t *testing.T, db testrepo.DBTX, productID, url string, enabled, pattern bool) uuid.UUID {
	t.Helper()

	id := uuid.New()
	require.NoError(t, testrepo.New(db).InsertDocumentFixture(t.Context(), testrepo.InsertDocumentFixtureParams{
		ID: id, AiProductID: productID, Url: url, DisplayName: "Doc " + url, Enabled: enabled, IsPattern: pattern,
	}))
	return id
}

func TestListAIProducts_RequiresStaff(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newTestAdminService(t)

	_, err := svc.ListAIProducts(ctx, &gen.ListAIProductsPayload{Query: nil, IncludeDeleted: false})
	requireOopsCode(t, err, oops.CodeUnauthorized)

	_, err = svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "anything"})
	requireOopsCode(t, err, oops.CodeUnauthorized)
}

func TestAIProductRoutes_RequireStaffSession(t *testing.T) {
	t.Parallel()
	_, svc, db := newTestAdminService(t)
	seedAIProduct(t, db, "zz-route-product", "Route Product")
	staffSession := makeAdminFeatureSession(t, t.Context(), svc, "operator@example.com")

	mux := goahttp.NewMuxer()
	Attach(mux, svc)
	handler := SessionMiddleware(mux)

	nonStaff := newTestSessionService(t, newTestOIDCClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sub":"sub-admin","email":"person@external.test","email_verified":true,"hd":"external.test"}`))
	}))
	nonStaffSession := makeAdminFeatureSession(t, t.Context(), nonStaff, "person@external.test")
	nonStaffMux := goahttp.NewMuxer()
	Attach(nonStaffMux, nonStaff)
	nonStaffHandler := SessionMiddleware(nonStaffMux)

	for _, route := range []string{"/admin/aiProducts.list", "/admin/aiProducts.get?id=zz-route-product"} {
		for name, tc := range map[string]struct {
			handler http.Handler
			cookie  string
			value   string
		}{
			"no cookie":        {handler: handler, cookie: "", value: ""},
			"customer session": {handler: handler, cookie: constants.SessionCookie, value: staffSession},
			"unknown session":  {handler: handler, cookie: constants.AdminSessionCookie, value: "invalid"},
			"non-staff":        {handler: nonStaffHandler, cookie: constants.AdminSessionCookie, value: nonStaffSession},
		} {
			req := httptest.NewRequest(http.MethodGet, route, nil)
			req.Header.Set("Authorization", "Bearer customer-key")
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: tc.cookie, Value: tc.value})
			}
			rec := httptest.NewRecorder()
			tc.handler.ServeHTTP(rec, req)
			require.Equal(t, http.StatusUnauthorized, rec.Code, "%s %s", route, name)
		}

		req := httptest.NewRequest(http.MethodGet, route, nil)
		req.AddCookie(&http.Cookie{Name: constants.AdminSessionCookie, Value: staffSession})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, "%s %s", route, rec.Body.String())
	}

	// The search travels as query, which the request logger redacts.
	for query, listed := range map[string]bool{"zz-route": true, "no-such-route-product": false} {
		req := httptest.NewRequest(http.MethodGet, "/admin/aiProducts.list?query="+query, nil)
		req.AddCookie(&http.Cookie{Name: constants.AdminSessionCookie, Value: staffSession})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Equal(t, listed, strings.Contains(rec.Body.String(), "zz-route-product"), query)
	}
}

func TestListAIProducts_SearchAndDeletedFilter(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaff(ctx)

	seedAIProduct(t, db, "zz-alpha-cli", "Zzlisted Alpha")
	seedAIProduct(t, db, "zz-beta-ide", "Zzlisted Beta")
	seedAIProduct(t, db, "zz-gone", "Zzlisted Gone")
	seedAIDocument(t, db, "zz-alpha-cli", "https://alpha.example.test/a.json", true, false)
	seedAIDocument(t, db, "zz-alpha-cli", "https://alpha.example.test/*/b.json", false, true)
	removed := seedAIDocument(t, db, "zz-alpha-cli", "https://alpha.example.test/old.json", true, false)
	require.NoError(t, testrepo.New(db).EditDocumentFixture(ctx, testrepo.EditDocumentFixtureParams{
		ID: removed, Url: "https://alpha.example.test/old.json", DisplayName: "Old", Enabled: true,
		DeletedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true, InfinityModifier: pgtype.Finite},
	}))
	softDeleteAIProduct(t, db, "zz-gone", "Zzlisted Gone")

	byName, err := svc.ListAIProducts(ctx, &gen.ListAIProductsPayload{Query: new("zzLISTED"), IncludeDeleted: false})
	require.NoError(t, err)
	require.False(t, byName.Truncated)
	require.Len(t, byName.Products, 2, "deleted products are hidden by default")
	alpha, beta := byName.Products[0], byName.Products[1]
	require.Equal(t, "zz-alpha-cli", alpha.ID)
	require.Equal(t, "Zzlisted Alpha", alpha.DisplayName)
	require.Equal(t, "vendor-zz-alpha-cli", alpha.VendorKey)
	require.Equal(t, "harness", *alpha.Category)
	require.Equal(t, 2, alpha.DocumentCount, "disabled documents count, deleted ones do not")
	require.False(t, alpha.Deleted)
	require.NotEmpty(t, alpha.UpdatedAt)
	require.Equal(t, "zz-beta-ide", beta.ID)
	require.Equal(t, 0, beta.DocumentCount)

	byID, err := svc.ListAIProducts(ctx, &gen.ListAIProductsPayload{Query: new(" BETA-ide "), IncludeDeleted: false})
	require.NoError(t, err)
	require.Len(t, byID.Products, 1)
	require.Equal(t, "zz-beta-ide", byID.Products[0].ID)

	withDeleted, err := svc.ListAIProducts(ctx, &gen.ListAIProductsPayload{Query: new("zzlisted"), IncludeDeleted: true})
	require.NoError(t, err)
	require.Len(t, withDeleted.Products, 3)
	require.Equal(t, "zz-gone", withDeleted.Products[2].ID, "deleted products sort after live ones")
	require.True(t, withDeleted.Products[2].Deleted)

	none, err := svc.ListAIProducts(ctx, &gen.ListAIProductsPayload{Query: new("no-such-product-%"), IncludeDeleted: true})
	require.NoError(t, err)
	require.Empty(t, none.Products)
}

func TestGetAIProduct_DetailDocumentsAndBlockCount(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaff(ctx)

	const productID = "zz-detail"
	seedAIProduct(t, db, productID, "Detail Product")
	seedAIProduct(t, db, "zz-other", "Other Product")
	seedAIDocument(t, db, productID, "https://detail.example.test/client.json", true, false)
	seedAIDocument(t, db, productID, "https://detail.example.test/*/client.json", false, true)
	removed := seedAIDocument(t, db, productID, "https://detail.example.test/removed.json", true, false)
	require.NoError(t, testrepo.New(db).EditDocumentFixture(ctx, testrepo.EditDocumentFixtureParams{
		ID: removed, Url: "https://detail.example.test/removed.json", DisplayName: "Removed", Enabled: true,
		DeletedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true, InfinityModifier: pgtype.Finite},
	}))
	seedAIDocument(t, db, "zz-other", "https://other.example.test/client.json", true, false)

	agent := agentrepo.New(db)
	for _, org := range []struct{ id, status string }{
		{"org_aicat_block_a", "blocked"},
		{"org_aicat_block_b", "blocked"},
		{"org_aicat_allow", "approved"},
	} {
		seedOrg(t, ctx, db, orgFixture{id: org.id, name: org.id, slug: org.id})
		_, err := agent.SetAIScanTargetStatus(ctx, agentrepo.SetAIScanTargetStatusParams{
			OrganizationID: org.id, ID: productID, AiProductID: conv.ToPGText(productID), Status: org.status, Rationale: pgtype.Text{String: "", Valid: false},
		})
		require.NoError(t, err)
	}
	// A second blocked row in the same organization must not count it twice.
	_, err := agent.SetAIScanTargetStatus(ctx, agentrepo.SetAIScanTargetStatusParams{
		OrganizationID: "org_aicat_block_a", ID: "zz-detail-alias", AiProductID: conv.ToPGText(productID), Status: "blocked", Rationale: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	_, err = agent.SetAIScanTargetStatus(ctx, agentrepo.SetAIScanTargetStatusParams{
		OrganizationID: "org_aicat_allow", ID: "zz-other", AiProductID: conv.ToPGText("zz-other"), Status: "blocked", Rationale: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	// A legacy unlinked decision-only row counts by id; an organization's own
	// target that reuses the id does not.
	seedOrg(t, ctx, db, orgFixture{id: "org_aicat_legacy", name: "org_aicat_legacy", slug: "org_aicat_legacy"})
	_, err = agent.SetAIScanTargetStatus(ctx, agentrepo.SetAIScanTargetStatusParams{
		OrganizationID: "org_aicat_legacy", ID: productID, AiProductID: pgtype.Text{String: "", Valid: false}, Status: "blocked", Rationale: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	seedOrg(t, ctx, db, orgFixture{id: "org_aicat_custom", name: "org_aicat_custom", slug: "org_aicat_custom"})
	_, err = agent.UpsertAIScanTarget(ctx, agentrepo.UpsertAIScanTargetParams{
		OrganizationID: "org_aicat_custom", ID: productID, DisplayName: conv.ToPGText("Our own tool"), Category: conv.ToPGText("harness"),
		BundleIds: []string{}, Binaries: []string{"own-tool"}, ConfigDirs: []string{}, ProcessNames: []string{},
		VersionPlistKey: pgtype.Text{String: "", Valid: false}, CimdVendorKeys: []string{}, OauthClientIds: []string{}, ClientInfoNames: []string{},
	})
	require.NoError(t, err)
	_, err = agent.SetAIScanTargetStatus(ctx, agentrepo.SetAIScanTargetStatusParams{
		OrganizationID: "org_aicat_custom", ID: productID, AiProductID: pgtype.Text{String: "", Valid: false}, Status: "blocked", Rationale: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	product, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: productID})
	require.NoError(t, err)
	require.Equal(t, productID, product.ID)
	require.Equal(t, "Detail Product", product.DisplayName)
	require.Equal(t, "vendor-zz-detail", product.VendorKey)
	require.Equal(t, "harness", *product.Category)
	require.Equal(t, []string{"com.example.zz-detail"}, product.BundleIds)
	require.Equal(t, []string{"zz-detail"}, product.Binaries)
	require.Equal(t, []string{"~/.zz-detail"}, product.ConfigDirs)
	require.Equal(t, []string{"zz-detail-proc"}, product.ProcessNames)
	require.Nil(t, product.VersionPlistKey)
	require.Equal(t, []string{"Detail Product Client"}, product.ClientInfoNames)
	require.Nil(t, product.CreatedBy, "seeded rows have no author")
	require.False(t, product.Deleted)
	require.Equal(t, 3, product.BlockedOrganizationCount, "counts organizations, not rows, and skips a custom target reusing the id")

	require.Len(t, product.Documents, 3, "deleted documents are listed")
	pattern, exact, gone := product.Documents[0], product.Documents[1], product.Documents[2]
	require.Equal(t, "https://detail.example.test/*/client.json", pattern.URL)
	require.True(t, pattern.IsPattern)
	require.False(t, pattern.Enabled)
	require.False(t, pattern.Deleted)
	require.Equal(t, "https://detail.example.test/client.json", exact.URL)
	require.True(t, exact.Enabled)
	require.False(t, exact.IsPattern)
	require.Nil(t, exact.VerifiedAt)
	require.Nil(t, exact.VerificationError)
	require.Equal(t, removed.String(), gone.ID)
	require.True(t, gone.Deleted, "deleted documents sort last")

	softDeleteAIProduct(t, db, productID, "Detail Product")
	deleted, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: productID})
	require.NoError(t, err)
	require.True(t, deleted.Deleted, "deleted products stay readable")
	require.Equal(t, 3, deleted.BlockedOrganizationCount)
}

func TestGetAIProduct_NotFound(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newTestAdminService(t)

	_, err := svc.GetAIProduct(asStaff(ctx), &gen.GetAIProductPayload{ID: "zz-missing"})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestAIProducts_RejectInvalidText(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newTestAdminService(t)
	ctx = asStaff(ctx)

	for _, text := range []string{"\x00", "a\x00b", "\xff"} {
		_, err := svc.ListAIProducts(ctx, &gen.ListAIProductsPayload{Query: new(text), IncludeDeleted: true})
		requireOopsCode(t, err, oops.CodeBadRequest)

		_, err = svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: text})
		requireOopsCode(t, err, oops.CodeBadRequest)
	}
}

func TestListAIProducts_Truncated(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaff(ctx)
	svc.aiProductListLimit = 2

	for _, id := range []string{"zz-trunc-a", "zz-trunc-b", "zz-trunc-c"} {
		seedAIProduct(t, db, id, "Zztrunc "+id)
	}

	page, err := svc.ListAIProducts(ctx, &gen.ListAIProductsPayload{Query: new("zztrunc"), IncludeDeleted: false})
	require.NoError(t, err)
	require.True(t, page.Truncated)
	require.Len(t, page.Products, 2)
	require.Equal(t, "zz-trunc-a", page.Products[0].ID)
	require.Equal(t, "zz-trunc-b", page.Products[1].ID)

	exact, err := svc.ListAIProducts(ctx, &gen.ListAIProductsPayload{Query: new("zz-trunc-c"), IncludeDeleted: false})
	require.NoError(t, err)
	require.False(t, exact.Truncated)
	require.Len(t, exact.Products, 1)
}

func TestListAIProducts_ExactIDLeadsBeforeTheLimit(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaff(ctx)
	svc.aiProductListLimit = 2

	for _, id := range []string{"a1-zz-exact", "a2-zz-exact", "zz-exact"} {
		seedAIProduct(t, db, id, "Zzexact Same")
	}

	page, err := svc.ListAIProducts(ctx, &gen.ListAIProductsPayload{Query: new(" ZZ-Exact "), IncludeDeleted: false})
	require.NoError(t, err)
	require.True(t, page.Truncated)
	require.Len(t, page.Products, 2)
	require.Equal(t, "zz-exact", page.Products[0].ID)
	require.Equal(t, "a1-zz-exact", page.Products[1].ID)

	// A deleted exact match never displaces a live one.
	seedAIProduct(t, db, "zz-gone", "Zzgone Same")
	softDeleteAIProduct(t, db, "zz-gone", "Zzgone Same")
	seedAIProduct(t, db, "a1-zz-gone", "Zzgone Same")
	svc.aiProductListLimit = 1
	withDeleted, err := svc.ListAIProducts(ctx, &gen.ListAIProductsPayload{Query: new("zz-gone"), IncludeDeleted: true})
	require.NoError(t, err)
	require.True(t, withDeleted.Truncated)
	require.Len(t, withDeleted.Products, 1)
	require.Equal(t, "a1-zz-gone", withDeleted.Products[0].ID)
}

func TestGetAIProduct_CheckResultsAuthorsAndArrayCleanup(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaff(ctx)

	const productID = "zz-checked"
	seedAIProduct(t, db, productID, "Checked Product")
	fixtures := testrepo.New(db)
	require.NoError(t, fixtures.AddNullArrayElementsToProductFixture(ctx, productID))
	require.NoError(t, fixtures.NestProductBinariesFixture(ctx, productID))

	checkedAt := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	passed := seedAIDocument(t, db, productID, "https://checked.example.test/a.json", true, false)
	require.NoError(t, fixtures.SetDocumentCheckFixture(ctx, testrepo.SetDocumentCheckFixtureParams{
		ID:                passed,
		VerifiedAt:        pgtype.Timestamptz{Time: checkedAt, Valid: true, InfinityModifier: pgtype.Finite},
		VerificationError: pgtype.Text{String: "", Valid: false},
		CreatedBy:         conv.ToPGText("user:staff-a"),
		UpdatedBy:         conv.ToPGText("user:staff-b"),
	}))
	failed := seedAIDocument(t, db, productID, "https://checked.example.test/b.json", true, false)
	require.NoError(t, fixtures.SetDocumentCheckFixture(ctx, testrepo.SetDocumentCheckFixtureParams{
		ID:                failed,
		VerifiedAt:        pgtype.Timestamptz{Time: checkedAt, Valid: true, InfinityModifier: pgtype.Finite},
		VerificationError: conv.ToPGText("jwks_invalid"),
		CreatedBy:         pgtype.Text{String: "", Valid: false},
		UpdatedBy:         pgtype.Text{String: "", Valid: false},
	}))

	product, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: productID})
	require.NoError(t, err)
	require.Equal(t, []string{"com.example.zz-checked"}, product.BundleIds, "NULL elements are dropped")
	require.Equal(t, []string{"nested-a", "nested-b"}, product.Binaries, "nested arrays are flattened")
	require.Equal(t, []string{"~/.zz-checked"}, product.ConfigDirs)
	require.Equal(t, []string{"zz-checked-proc"}, product.ProcessNames)
	require.Equal(t, []string{"Checked Product Client"}, product.ClientInfoNames)

	require.Len(t, product.Documents, 2)
	ok, bad := product.Documents[0], product.Documents[1]
	require.Equal(t, passed.String(), ok.ID)
	require.Equal(t, "2026-03-01T12:00:00Z", *ok.VerifiedAt)
	require.Nil(t, ok.VerificationError)
	require.Equal(t, "user:staff-a", *ok.CreatedBy)
	require.Equal(t, "user:staff-b", *ok.UpdatedBy)
	require.Equal(t, failed.String(), bad.ID)
	require.Equal(t, "jwks_invalid", *bad.VerificationError)
	require.Nil(t, bad.CreatedBy)
	require.Nil(t, bad.UpdatedBy)
}
