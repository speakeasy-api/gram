package admin

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/aivendors/catalogseed"
	catalogrepo "github.com/speakeasy-api/gram/server/internal/aivendors/catalogseed/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const catalogEditor = "sub-catalog-editor"

func newCatalogEditService(t *testing.T) (context.Context, *Service, *pgxpool.Pool, *platformCredentialLogs) {
	t.Helper()
	ctx, svc, db := newTestAdminService(t)
	logs := &platformCredentialLogs{mu: sync.Mutex{}, buf: bytes.Buffer{}}
	svc.logger = slog.New(slog.NewJSONHandler(logs, nil))
	return asStaffSubject(ctx, catalogEditor), svc, db, logs
}

func newProductPayload(id string) *gen.CreateAIProductPayload {
	return &gen.CreateAIProductPayload{
		AdminSessionToken: nil,
		ID:                id,
		VendorKey:         "vendor-" + id,
		DisplayName:       "Product " + id,
		Category:          new("harness"),
		BundleIds:         []string{"com.example." + id},
		Binaries:          []string{id},
		ConfigDirs:        []string{"~/." + id},
		ProcessNames:      []string{id + "-proc"},
		VersionPlistKey:   nil,
		ClientInfoNames:   []string{id + " reported"},
	}
}

func updateFrom(product *gen.AdminAIProduct) *gen.UpdateAIProductPayload {
	return &gen.UpdateAIProductPayload{
		AdminSessionToken: nil,
		ID:                product.ID,
		Revision:          *product.Revision,
		DisplayName:       product.DisplayName,
		Category:          product.Category,
		BundleIds:         product.BundleIds,
		Binaries:          product.Binaries,
		ConfigDirs:        product.ConfigDirs,
		ProcessNames:      product.ProcessNames,
		VersionPlistKey:   product.VersionPlistKey,
		ClientInfoNames:   product.ClientInfoNames,
	}
}

func newDocumentPayload(productID, url string, pattern bool) *gen.CreateAIProductDocumentPayload {
	return &gen.CreateAIProductDocumentPayload{AdminSessionToken: nil, ProductID: productID, URL: url, IsPattern: pattern, DisplayName: "Doc " + url, Enabled: true}
}

func documentByURL(t *testing.T, product *gen.AdminAIProduct, url string) *gen.AdminAIProductDocument {
	t.Helper()
	for _, d := range product.Documents {
		if d.URL == url {
			return d
		}
	}
	require.FailNow(t, "document not listed", url)
	return nil
}

// requireCatalogLog checks for exactly one log line of action naming the staff
// actor and the ids, and nothing else the request carried.
func requireCatalogLog(t *testing.T, logs *platformCredentialLogs, action, productID, documentID string, absent ...string) {
	t.Helper()
	var lines []string
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.Contains(line, `"`+action+`"`) {
			lines = append(lines, line)
		}
	}
	require.Len(t, lines, 1, "one log line per write: %s", logs.String())
	line := lines[0]
	require.Contains(t, line, urn.NewPrincipal(urn.PrincipalTypeUser, catalogEditor).String())
	require.Contains(t, line, `"gram.ai_catalog.product.id":"`+productID+`"`)
	if documentID != "" {
		require.Contains(t, line, `"gram.ai_catalog.document.id":"`+documentID+`"`)
	}
	for _, value := range absent {
		require.NotContains(t, line, value)
	}
}

func TestAICatalogWrites_RequireStaff(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newTestAdminService(t)
	const doc = "5b0d7f0e-2f2c-4d7a-9a59-2d51f0c0b0a1"

	for name, call := range map[string]func() error{
		"create": func() error { _, err := svc.CreateAIProduct(ctx, newProductPayload("zz-auth")); return err },
		"update": func() error {
			_, err := svc.UpdateAIProduct(ctx, &gen.UpdateAIProductPayload{ID: "x", Revision: "bad"})
			return err
		},
		"delete":  func() error { _, err := svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "x"}); return err },
		"restore": func() error { _, err := svc.RestoreAIProduct(ctx, &gen.RestoreAIProductPayload{ID: "x"}); return err },
		"add document": func() error {
			_, err := svc.CreateAIProductDocument(ctx, newDocumentPayload("x", "not a url", false))
			return err
		},
		"enable document": func() error {
			_, err := svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: doc, Enabled: true})
			return err
		},
		"delete document": func() error {
			_, err := svc.DeleteAIProductDocument(ctx, &gen.DeleteAIProductDocumentPayload{ID: doc})
			return err
		},
	} {
		requireOopsCode(t, call(), oops.CodeUnauthorized)
		_ = name
	}
}

func TestCreateAIProduct_SavesAndLogs(t *testing.T) {
	t.Parallel()
	ctx, svc, _, logs := newCatalogEditService(t)

	payload := newProductPayload("zz-new-tool")
	payload.DisplayName = "  New Tool  "
	payload.VersionPlistKey = new("CFBundleVersion")
	created, err := svc.CreateAIProduct(ctx, payload)
	require.NoError(t, err)
	require.Equal(t, "zz-new-tool", created.ID)
	require.Equal(t, "New Tool", created.DisplayName)
	require.Equal(t, "vendor-zz-new-tool", created.VendorKey)
	require.Equal(t, "harness", *created.Category)
	require.Equal(t, []string{"zz-new-tool"}, created.Binaries)
	require.Equal(t, "CFBundleVersion", *created.VersionPlistKey)
	require.Equal(t, []string{"zz-new-tool reported"}, created.ClientInfoNames)
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, catalogEditor).String()
	require.Equal(t, actor, *created.CreatedBy)
	require.Equal(t, actor, *created.UpdatedBy)
	require.False(t, created.Deleted)
	require.NotEmpty(t, created.Revision)
	require.Empty(t, created.Documents)
	requireCatalogLog(t, logs, "ai_product:create", "zz-new-tool", "", "New Tool", "zz-new-tool reported")

	// A product known only by its documents needs no category or signatures.
	oauthOnly, err := svc.CreateAIProduct(ctx, &gen.CreateAIProductPayload{
		ID: "zz-oauth-only", VendorKey: "zz-oauth-vendor", DisplayName: "OAuth Only", Category: nil,
		BundleIds: []string{}, Binaries: []string{}, ConfigDirs: []string{}, ProcessNames: []string{}, ClientInfoNames: []string{},
	})
	require.NoError(t, err)
	require.Nil(t, oauthOnly.Category)
}

func TestCreateAIProduct_RejectsInvalidInput(t *testing.T) {
	t.Parallel()
	ctx, svc, db, _ := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-other", "Zz Other")
	seedAIProduct(t, db, "zz-keep", "Keep")

	for name, tc := range map[string]struct {
		edit func(*gen.CreateAIProductPayload)
		code oops.Code
	}{
		"id shape":                    {edit: func(p *gen.CreateAIProductPayload) { p.ID = "Bad ID" }, code: oops.CodeBadRequest},
		"vendor key shape":            {edit: func(p *gen.CreateAIProductPayload) { p.VendorKey = "Vendor_Key" }, code: oops.CodeBadRequest},
		"built-in id":                 {edit: func(p *gen.CreateAIProductPayload) { p.ID = "claude-code" }, code: oops.CodeConflict},
		"existing id":                 {edit: func(p *gen.CreateAIProductPayload) { p.ID = "zz-other" }, code: oops.CodeConflict},
		"NUL in name":                 {edit: func(p *gen.CreateAIProductPayload) { p.DisplayName = "bad\x00name" }, code: oops.CodeBadRequest},
		"invalid UTF-8 in name":       {edit: func(p *gen.CreateAIProductPayload) { p.ClientInfoNames = []string{"bad\xff"} }, code: oops.CodeBadRequest},
		"blank name":                  {edit: func(p *gen.CreateAIProductPayload) { p.DisplayName = "   " }, code: oops.CodeBadRequest},
		"unknown category":            {edit: func(p *gen.CreateAIProductPayload) { p.Category = new("other") }, code: oops.CodeBadRequest},
		"signatures without category": {edit: func(p *gen.CreateAIProductPayload) { p.Category = nil }, code: oops.CodeBadRequest},
		"command with a space":        {edit: func(p *gen.CreateAIProductPayload) { p.Binaries = []string{"two words"} }, code: oops.CodeBadRequest},
		"bundle id with a slash":      {edit: func(p *gen.CreateAIProductPayload) { p.BundleIds = []string{"com/example"} }, code: oops.CodeBadRequest},
		"no install signature": {edit: func(p *gen.CreateAIProductPayload) {
			p.BundleIds, p.Binaries, p.ConfigDirs = []string{}, []string{}, []string{}
		}, code: oops.CodeBadRequest},
		"bad version key": {edit: func(p *gen.CreateAIProductPayload) { p.VersionPlistKey = new("Bad-Key") }, code: oops.CodeBadRequest},
		"version key without signals": {edit: func(p *gen.CreateAIProductPayload) {
			p.Category, p.BundleIds, p.Binaries, p.ConfigDirs, p.ProcessNames, p.VersionPlistKey = nil, []string{}, []string{}, []string{}, []string{}, new("CFBundleVersion")
		}, code: oops.CodeBadRequest},
		"repeated command":                 {edit: func(p *gen.CreateAIProductPayload) { p.Binaries = []string{"tool", " tool "} }, code: oops.CodeBadRequest},
		"blank reported name":              {edit: func(p *gen.CreateAIProductPayload) { p.ClientInfoNames = []string{" "} }, code: oops.CodeBadRequest},
		"reported name of separators only": {edit: func(p *gen.CreateAIProductPayload) { p.ClientInfoNames = []string{"- _ -"} }, code: oops.CodeBadRequest},
		"name of another product":          {edit: func(p *gen.CreateAIProductPayload) { p.ClientInfoNames = []string{"zz_other   CLIENT"} }, code: oops.CodeConflict},
		"built-in reported name":           {edit: func(p *gen.CreateAIProductPayload) { p.ClientInfoNames = []string{"Claude_Code"} }, code: oops.CodeConflict},
		"built-in alias":                   {edit: func(p *gen.CreateAIProductPayload) { p.ClientInfoNames = []string{"Claude Desktop"} }, code: oops.CodeConflict},
		"relayed name of another product": {edit: func(p *gen.CreateAIProductPayload) {
			p.ClientInfoNames = []string{"Zz Other Client (via mcp-remote 0.1.2)"}
		}, code: oops.CodeConflict},
		"unspaced built-in alias form": {edit: func(p *gen.CreateAIProductPayload) { p.ClientInfoNames = []string{"claudedesktop"} }, code: oops.CodeConflict},
	} {
		payload := newProductPayload("zz-invalid")
		tc.edit(payload)
		_, err := svc.CreateAIProduct(ctx, payload)
		require.Error(t, err, name)
		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr, name)
		require.Equal(t, tc.code, oopsErr.Code, "%s: %v", name, err)
	}

	_, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "zz-invalid"})
	requireOopsCode(t, err, oops.CodeNotFound)

	_, err = svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "zz-keep"})
	require.NoError(t, err)
	_, err = svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "zz-other"})
	requireOopsCode(t, err, oops.CodeBadRequest)
	require.ErrorContains(t, err, "no live products", "the last live product can't be deleted")
	_, err = svc.CreateAIProduct(ctx, newProductPayload("zz-keep"))
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, "Restore it instead")
}

func TestUpdateAIProduct_EditsAndRefusesStaleOrDeleted(t *testing.T) {
	t.Parallel()
	ctx, svc, db, logs := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-keep", "Keep")
	created, err := svc.CreateAIProduct(ctx, newProductPayload("zz-edit"))
	require.NoError(t, err)

	edit := updateFrom(created)
	edit.DisplayName = "Edited"
	edit.Category = new("assistant")
	edit.ProcessNames = []string{}
	edit.ClientInfoNames = []string{"Edited Client", "edited-client-two"}
	updated, err := svc.UpdateAIProduct(ctx, edit)
	require.NoError(t, err)
	require.Equal(t, "Edited", updated.DisplayName)
	require.Equal(t, "assistant", *updated.Category)
	require.Empty(t, updated.ProcessNames)
	require.Equal(t, []string{"Edited Client", "edited-client-two"}, updated.ClientInfoNames)
	require.Equal(t, created.VendorKey, updated.VendorKey, "the vendor key is create-only")
	require.NotEqual(t, *created.Revision, *updated.Revision)
	requireCatalogLog(t, logs, "ai_product:update", "zz-edit", "", "Edited Client")

	stale := updateFrom(created)
	stale.DisplayName = "Stale"
	_, err = svc.UpdateAIProduct(ctx, stale)
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, "Someone changed this AI product after you opened it. Check their changes, then save again.")

	_, err = svc.UpdateAIProduct(ctx, edit)
	require.NoError(t, err, "an edit matching what is saved changes nothing, whatever its revision")

	_, err = svc.UpdateAIProduct(ctx, &gen.UpdateAIProductPayload{ID: "zz-edit", Revision: "yesterday", DisplayName: "x", BundleIds: []string{}, Binaries: []string{}, ConfigDirs: []string{}, ProcessNames: []string{}, ClientInfoNames: []string{}})
	requireOopsCode(t, err, oops.CodeBadRequest)

	missing := updateFrom(updated)
	missing.ID = "zz-missing"
	_, err = svc.UpdateAIProduct(ctx, missing)
	requireOopsCode(t, err, oops.CodeNotFound)

	_, err = svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "zz-edit"})
	require.NoError(t, err)
	deleted, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "zz-edit"})
	require.NoError(t, err)
	_, err = svc.UpdateAIProduct(ctx, updateFrom(deleted))
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, "deleted")
}

func TestUpdateAIProduct_ConcurrentEditsFromOneRevisionOneWins(t *testing.T) {
	t.Parallel()
	ctx, svc, db, _ := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-keep", "Keep")
	created, err := svc.CreateAIProduct(ctx, newProductPayload("zz-race"))
	require.NoError(t, err)

	const editors = 4
	errs := make(chan error, editors)
	var wg sync.WaitGroup
	for i := range editors {
		wg.Go(func() {
			edit := updateFrom(created)
			edit.DisplayName = "Editor " + string(rune('A'+i))
			_, err := svc.UpdateAIProduct(ctx, edit)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	succeeded := 0
	for err := range errs {
		if err == nil {
			succeeded++
			continue
		}
		requireOopsCode(t, err, oops.CodeConflict)
	}
	require.Equal(t, 1, succeeded)
}

func TestAIProductDeleteAndRestore(t *testing.T) {
	t.Parallel()
	ctx, svc, db, logs := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-keep", "Keep")
	created, err := svc.CreateAIProduct(ctx, newProductPayload("zz-gone"))
	require.NoError(t, err)
	_, err = svc.CreateAIProductDocument(ctx, newDocumentPayload(created.ID, "https://gone.example.test/client.json", false))
	require.NoError(t, err)

	deleted, err := svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "zz-gone"})
	require.NoError(t, err)
	require.True(t, deleted.Deleted)
	require.False(t, documentByURL(t, deleted, "https://gone.example.test/client.json").Deleted, "documents stay as they were")
	requireCatalogLog(t, logs, "ai_product:delete", "zz-gone", "")

	_, err = svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "zz-gone"})
	requireOopsCode(t, err, oops.CodeConflict)
	_, err = svc.CreateAIProductDocument(ctx, newDocumentPayload("zz-gone", "https://gone.example.test/other.json", false))
	requireOopsCode(t, err, oops.CodeConflict)
	_, err = svc.CreateAIProductDocument(ctx, newDocumentPayload("zz-keep", "https://gone.example.test/client.json", false))
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, "Restore it")

	restored, err := svc.RestoreAIProduct(ctx, &gen.RestoreAIProductPayload{ID: "zz-gone"})
	require.NoError(t, err)
	require.False(t, restored.Deleted)
	require.Len(t, restored.Documents, 1)
	require.Empty(t, restored.DocumentsTurnedOff)
	require.NotNil(t, restored.DocumentsTurnedOff, "a restore always says what it turned off")
	requireCatalogLog(t, logs, "ai_product:restore", "zz-gone", "")
	_, err = svc.RestoreAIProduct(ctx, &gen.RestoreAIProductPayload{ID: "zz-gone"})
	requireOopsCode(t, err, oops.CodeConflict)

	_, err = svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "zz-missing"})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestAIProductDocuments_AddToggleDelete(t *testing.T) {
	t.Parallel()
	ctx, svc, db, logs := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-docs", "Docs")
	seedAIProduct(t, db, "zz-neighbor", "Neighbor")
	seedAIDocument(t, db, "zz-neighbor", "https://neighbor.example.test/client.json", true, false)
	seedAIDocument(t, db, "zz-neighbor", "https://shared.example.test/*/client.json", true, true)

	const exact = "https://docs.example.test/oauth/client.json"
	payload := newDocumentPayload("zz-docs", exact, false)
	payload.Enabled = false
	added, err := svc.CreateAIProductDocument(ctx, payload)
	require.NoError(t, err)
	doc := documentByURL(t, added, exact)
	require.False(t, doc.Enabled)
	require.False(t, doc.IsPattern)
	require.Nil(t, doc.VerifiedAt, "the live document is not fetched")
	requireCatalogLog(t, logs, "ai_product_document:create", "zz-docs", doc.ID, exact)

	pattern, err := svc.CreateAIProductDocument(ctx, newDocumentPayload("zz-docs", "https://docs.example.test/mcp/*/client.json", true))
	require.NoError(t, err)
	require.True(t, documentByURL(t, pattern, "https://docs.example.test/mcp/*/client.json").IsPattern)

	for name, tc := range map[string]struct {
		payload *gen.CreateAIProductDocumentPayload
		code    oops.Code
	}{
		"same url twice":         {payload: newDocumentPayload("zz-docs", exact, false), code: oops.CodeConflict},
		"another product's url":  {payload: newDocumentPayload("zz-docs", "https://neighbor.example.test/client.json", false), code: oops.CodeConflict},
		"http":                   {payload: newDocumentPayload("zz-docs", "http://docs.example.test/client.json", false), code: oops.CodeBadRequest},
		"bare origin":            {payload: newDocumentPayload("zz-docs", "https://docs.example.test", false), code: oops.CodeBadRequest},
		"fragment":               {payload: newDocumentPayload("zz-docs", "https://docs.example.test/a#b", false), code: oops.CodeBadRequest},
		"exact with a wildcard":  {payload: newDocumentPayload("zz-docs", "https://docs.example.test/*/c.json", false), code: oops.CodeBadRequest},
		"host wildcard":          {payload: newDocumentPayload("zz-docs", "https://*.example.test/c.json", true), code: oops.CodeBadRequest},
		"partial segment":        {payload: newDocumentPayload("zz-docs", "https://docs.example.test/cli*ent.json", true), code: oops.CodeBadRequest},
		"pattern with no *":      {payload: newDocumentPayload("zz-docs", "https://docs.example.test/client.json", true), code: oops.CodeBadRequest},
		"overlapping pattern":    {payload: newDocumentPayload("zz-docs", "https://shared.example.test/oauth/*", true), code: oops.CodeBadRequest},
		"NUL in url":             {payload: newDocumentPayload("zz-docs", "https://docs.example.test/\x00", false), code: oops.CodeBadRequest},
		"unknown product":        {payload: newDocumentPayload("zz-missing", "https://docs.example.test/new.json", false), code: oops.CodeNotFound},
		"blank document name":    {payload: &gen.CreateAIProductDocumentPayload{ProductID: "zz-docs", URL: "https://docs.example.test/n.json", DisplayName: " "}, code: oops.CodeBadRequest},
		"invalid UTF-8 doc name": {payload: &gen.CreateAIProductDocumentPayload{ProductID: "zz-docs", URL: "https://docs.example.test/n.json", DisplayName: "bad\xff"}, code: oops.CodeBadRequest},
	} {
		_, err := svc.CreateAIProductDocument(ctx, tc.payload)
		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr, name)
		require.Equal(t, tc.code, oopsErr.Code, "%s: %v", name, err)
	}

	enabled, err := svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: doc.ID, Enabled: true})
	require.NoError(t, err)
	require.True(t, documentByURL(t, enabled, exact).Enabled)
	requireCatalogLog(t, logs, "ai_product_document:enable", "zz-docs", doc.ID)
	_, err = svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: doc.ID, Enabled: true})
	require.NoError(t, err, "repeating the current state changes nothing")
	requireCatalogLog(t, logs, "ai_product_document:enable", "zz-docs", doc.ID)
	disabled, err := svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: doc.ID, Enabled: false})
	require.NoError(t, err)
	require.False(t, documentByURL(t, disabled, exact).Enabled)
	requireCatalogLog(t, logs, "ai_product_document:disable", "zz-docs", doc.ID)

	removed, err := svc.DeleteAIProductDocument(ctx, &gen.DeleteAIProductDocumentPayload{ID: doc.ID})
	require.NoError(t, err)
	require.True(t, documentByURL(t, removed, exact).Deleted)
	requireCatalogLog(t, logs, "ai_product_document:delete", "zz-docs", doc.ID)
	_, err = svc.DeleteAIProductDocument(ctx, &gen.DeleteAIProductDocumentPayload{ID: doc.ID})
	requireOopsCode(t, err, oops.CodeConflict)
	_, err = svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: doc.ID, Enabled: true})
	requireOopsCode(t, err, oops.CodeConflict)

	readded, err := svc.CreateAIProductDocument(ctx, newDocumentPayload("zz-docs", exact, false))
	require.NoError(t, err, "a deleted document no longer holds its address")
	require.Len(t, readded.Documents, 3)

	_, err = svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: "5b0d7f0e-2f2c-4d7a-9a59-2d51f0c0b0a1", Enabled: true})
	requireOopsCode(t, err, oops.CodeNotFound)
	_, err = svc.DeleteAIProductDocument(ctx, &gen.DeleteAIProductDocumentPayload{ID: "not-a-uuid"})
	requireOopsCode(t, err, oops.CodeBadRequest)

	_, err = svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "zz-docs"})
	require.NoError(t, err)
	live := documentByURL(t, readded, "https://docs.example.test/mcp/*/client.json")
	_, err = svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: live.ID, Enabled: false})
	requireOopsCode(t, err, oops.CodeConflict)
	_, err = svc.DeleteAIProductDocument(ctx, &gen.DeleteAIProductDocumentPayload{ID: live.ID})
	requireOopsCode(t, err, oops.CodeConflict)
}

func TestAICatalogEdits_ReachTheSnapshotAndBlocksSurviveDeletion(t *testing.T) {
	t.Parallel()
	ctx, svc, db, _ := newCatalogEditService(t)
	require.NoError(t, catalogseed.EnsureCatalog(ctx, db))
	logger := testenv.NewLogger(t)

	product, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "claude-code"})
	require.NoError(t, err)
	require.NotEmpty(t, product.Documents)
	url := product.Documents[0].URL
	edit := updateFrom(product)
	edit.DisplayName = "Claude Code (edited)"
	_, err = svc.UpdateAIProduct(ctx, edit)
	require.NoError(t, err)

	snapshot, err := aivendors.Load(ctx, db, logger, aitargets.ValidateCatalog)
	require.NoError(t, err)
	require.False(t, snapshot.BuiltIn(), "the edited catalog still loads")
	live, ok := snapshot.LiveProduct("claude-code")
	require.True(t, ok)
	require.Equal(t, "Claude Code (edited)", live.DisplayName)

	_, err = svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "claude-code"})
	require.NoError(t, err)
	snapshot, err = aivendors.Load(ctx, db, logger, aitargets.ValidateCatalog)
	require.NoError(t, err)
	require.False(t, snapshot.BuiltIn())
	_, ok = snapshot.LiveProduct("claude-code")
	require.False(t, ok)
	_, admitted := snapshot.CatalogPreset(url)
	require.False(t, admitted, "a deleted product's documents stop admitting")
	last, ok := snapshot.LastKnown(url)
	require.True(t, ok)
	require.Equal(t, "claude-code", last.ProductID)

	target := aitargets.ZeroTarget()
	target.ID = "claude-code"
	list := aitargets.NewOrganizationList(snapshot, []aitargets.Entry{{
		Target:   target,
		Source:   aitargets.SourceOrganization,
		Decision: aitargets.DecisionRecord{TargetID: "claude-code", Decision: aitargets.DecisionBlocked, Rationale: ""},
	}})
	entry, ok := list.Entry("claude-code")
	require.True(t, ok)
	access := aitargets.SummarizeAccess(entry)
	require.Equal(t, aitargets.AccessBlocked, access.State)
	require.True(t, access.Enforceable, "a saved block keeps applying")
	require.Equal(t, aitargets.CatalogRemoved, access.Catalog)
	gateway, ok := aitargets.MatchLastKnownCaller(list, url, last)
	require.True(t, ok)
	require.Equal(t, "claude-code", gateway.ID)
}

func TestAICatalogEdits_SurviveASeedRerun(t *testing.T) {
	t.Parallel()
	ctx, svc, db, _ := newCatalogEditService(t)
	require.NoError(t, catalogseed.EnsureCatalog(ctx, db))

	product, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "claude-code"})
	require.NoError(t, err)
	edit := updateFrom(product)
	edit.DisplayName = "Renamed by staff"
	edit.ClientInfoNames = []string{"claude-code"}
	_, err = svc.UpdateAIProduct(ctx, edit)
	require.NoError(t, err)
	_, err = svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: product.Documents[0].ID, Enabled: false})
	require.NoError(t, err)

	claude, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "claude"})
	require.NoError(t, err)
	_, err = svc.DeleteAIProductDocument(ctx, &gen.DeleteAIProductDocumentPayload{ID: claude.Documents[0].ID})
	require.NoError(t, err)
	_, err = svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "cowork"})
	require.NoError(t, err)

	require.NoError(t, catalogseed.EnsureCatalog(ctx, db))

	after, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "claude-code"})
	require.NoError(t, err)
	require.Equal(t, "Renamed by staff", after.DisplayName)
	require.Equal(t, []string{"claude-code"}, after.ClientInfoNames)
	require.False(t, after.Documents[0].Enabled)
	claudeAfter, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "claude"})
	require.NoError(t, err)
	require.Len(t, claudeAfter.Documents, len(claude.Documents), "a deleted seed document is not added again")
	require.True(t, documentByURL(t, claudeAfter, claude.Documents[0].URL).Deleted)
	cowork, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "cowork"})
	require.NoError(t, err)
	require.True(t, cowork.Deleted)
}

func TestBuiltInReportedNamesDoNotConflict(t *testing.T) {
	t.Parallel()
	snapshot := aivendors.CompiledSnapshot()
	for _, product := range snapshot.Products() {
		require.NoError(t, reportedNameConflict(snapshot, product), product.ID)
	}
}

func TestReportedNameConflict_FollowsTheEditedCatalog(t *testing.T) {
	t.Parallel()
	moved := aivendors.Product{ID: "example-agent", VendorKey: "example", DisplayName: "Example Agent", ClientInfoNames: []string{"aider"}}
	snapshot := aivendors.NewSnapshot([]aivendors.Product{
		{ID: "aider", VendorKey: "aider", DisplayName: "Aider", ClientInfoNames: nil},
		moved,
	})
	require.NoError(t, reportedNameConflict(snapshot, moved), "a clientInfo name the built-in list gives another product can move")
	identity, ok := snapshot.Identify("Aider")
	require.True(t, ok)
	require.Equal(t, "example-agent", identity.ProductID, "attribution follows the moved name")

	aliased := aivendors.Product{ID: "example-agent", VendorKey: "example", DisplayName: "Example Agent", ClientInfoNames: []string{"claude-code-desktop"}}
	require.ErrorContains(t, reportedNameConflict(aivendors.NewSnapshot([]aivendors.Product{aliased}), aliased), "alias of claude-code")

	unspaced := aivendors.Product{ID: "example-agent", VendorKey: "example", DisplayName: "Example Agent", ClientInfoNames: []string{"Claude CodeDesktop"}}
	require.ErrorContains(t, reportedNameConflict(aivendors.NewSnapshot([]aivendors.Product{unspaced}), unspaced), "alias of claude-code", "an alias matching only the unspaced spelling")

	first := aivendors.Product{ID: "first-agent", VendorKey: "first", DisplayName: "First Agent", ClientInfoNames: []string{"shared-agent-name"}}
	second := aivendors.Product{ID: "second-agent", VendorKey: "second", DisplayName: "Second Agent", ClientInfoNames: []string{"Shared Agent Name"}}
	snapshot = aivendors.NewSnapshot([]aivendors.Product{first, second})
	require.ErrorContains(t, reportedNameConflict(snapshot, second), "a reported name of First Agent")
	require.NoError(t, reportedNameConflict(aivendors.NewSnapshot([]aivendors.Product{first}), first))
}

// seedOrganizationTarget saves an organization's own scan target through the
// production writer's parameters.
func seedOrganizationTarget(t *testing.T, ctx context.Context, db *pgxpool.Pool, organizationID, id string, vendorKeys []string) {
	t.Helper()
	seedOrg(t, ctx, db, orgFixture{id: organizationID, name: organizationID, slug: organizationID})
	target := aitargets.ZeroTarget()
	target.ID = id
	target.DisplayName = "Own " + id
	target.Category = aitargets.CategoryHarness
	target.Signatures.Binaries = []string{id}
	target.GatewayClient.CIMDVendorKeys = vendorKeys
	_, err := agentrepo.New(db).UpsertAIScanTarget(ctx, aitargets.UpsertParams(organizationID, target))
	require.NoError(t, err)
}

func TestAIProducts_RefuseCollisionsWithOrganizationTargets(t *testing.T) {
	t.Parallel()
	ctx, svc, db, _ := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-keep", "Keep")
	seedOrganizationTarget(t, ctx, db, "org_aicat_own_a", "zz-own-tool", nil)
	seedOrganizationTarget(t, ctx, db, "org_aicat_own_b", "zz-own-tool", nil)
	seedOrganizationTarget(t, ctx, db, "org_aicat_vendor", "zz-vendor-rule", []string{"vendor-zz-acme"})
	// A decision-only row under an id is not the organization's own tool.
	_, err := agentrepo.New(db).SetAIScanTargetStatus(ctx, agentrepo.SetAIScanTargetStatusParams{
		OrganizationID: "org_aicat_vendor", ID: "zz-decided", AiProductID: pgtype.Text{String: "", Valid: false}, Status: "blocked", Rationale: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	_, err = svc.CreateAIProduct(ctx, newProductPayload("zz-own-tool"))
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, "2 organizations have their own AI tool")
	require.ErrorContains(t, err, "Choose a different ID")

	_, err = svc.CreateAIProduct(ctx, newProductPayload("zz-decided"))
	require.NoError(t, err)

	acme := newProductPayload("zz-acme")
	_, err = svc.CreateAIProduct(ctx, acme)
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, `1 organization has a rule on vendor key "vendor-zz-acme"`)

	// The product the rule was written against comes back on its own.
	seedAIProduct(t, db, "zz-acme", "Acme")
	softDeleteAIProduct(t, db, "zz-acme", "Acme")
	_, err = svc.RestoreAIProduct(ctx, &gen.RestoreAIProductPayload{ID: "zz-acme"})
	require.NoError(t, err)

	// Restoring it beside another product on the vendor would widen the rule.
	_, err = svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "zz-acme"})
	require.NoError(t, err)
	n, err := catalogrepo.New(db).InsertProduct(ctx, catalogrepo.InsertProductParams{
		ID: "zz-acme-two", VendorKey: "vendor-zz-acme", DisplayName: "Acme Two", Category: conv.ToPGText("harness"),
		BundleIds: []string{}, Binaries: []string{"acme-two"}, ConfigDirs: []string{}, ProcessNames: []string{},
		VersionPlistKey: pgtype.Text{String: "", Valid: false}, ClientInfoNames: []string{},
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
	_, err = svc.RestoreAIProduct(ctx, &gen.RestoreAIProductPayload{ID: "zz-acme"})
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, "would make those rules cover both")

	seedAIProduct(t, db, "zz-own-later", "Own Later")
	softDeleteAIProduct(t, db, "zz-own-later", "Own Later")
	seedOrganizationTarget(t, ctx, db, "org_aicat_own_c", "zz-own-later", nil)
	_, err = svc.RestoreAIProduct(ctx, &gen.RestoreAIProductPayload{ID: "zz-own-later"})
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, "can't be restored while they do")
}

func TestAIProductDocuments_TurnOffDespiteAProductProblem(t *testing.T) {
	t.Parallel()
	ctx, svc, db, logs := newCatalogEditService(t)
	// Both report "Same Client", which an edit would now refuse.
	seedAIProduct(t, db, "zz-same-a", "Same")
	seedAIProduct(t, db, "zz-same-b", "same")
	doc := seedAIDocument(t, db, "zz-same-a", "https://same.example.test/client.json", true, false)

	product, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "zz-same-a"})
	require.NoError(t, err)
	edit := updateFrom(product)
	edit.DisplayName = "Same renamed"
	_, err = svc.UpdateAIProduct(ctx, edit)
	requireOopsCode(t, err, oops.CodeConflict)

	off, err := svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: doc.String(), Enabled: false})
	require.NoError(t, err)
	require.False(t, documentByURL(t, off, "https://same.example.test/client.json").Enabled)
	_, err = svc.DeleteAIProductDocument(ctx, &gen.DeleteAIProductDocumentPayload{ID: doc.String()})
	require.NoError(t, err)
	requireCatalogLog(t, logs, "ai_product_document:delete", "zz-same-a", doc.String())
}

func TestUpdateAIProduct_UnchangedIsANoOp(t *testing.T) {
	t.Parallel()
	ctx, svc, db, logs := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-keep", "Keep")
	created, err := svc.CreateAIProduct(ctx, newProductPayload("zz-same"))
	require.NoError(t, err)

	unchanged := updateFrom(created)
	unchanged.DisplayName = "  " + created.DisplayName + " "
	got, err := svc.UpdateAIProduct(ctx, unchanged)
	require.NoError(t, err)
	require.Equal(t, *created.Revision, *got.Revision, "nothing is written")
	require.Equal(t, created.UpdatedAt, got.UpdatedAt)
	require.NotContains(t, logs.String(), "ai_product:update")
}

func seedUnscannedAIProduct(t *testing.T, db *pgxpool.Pool, id string) {
	t.Helper()
	n, err := catalogrepo.New(db).InsertProduct(t.Context(), catalogrepo.InsertProductParams{
		ID: id, VendorKey: "vendor-" + id, DisplayName: "Product " + id, Category: pgtype.Text{String: "", Valid: false},
		BundleIds: []string{}, Binaries: []string{}, ConfigDirs: []string{}, ProcessNames: []string{},
		VersionPlistKey: pgtype.Text{String: "", Valid: false}, ClientInfoNames: []string{},
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
}

func seedOrganizationClientIDs(t *testing.T, ctx context.Context, db *pgxpool.Pool, organizationID, id string, clientIDs []string) {
	t.Helper()
	seedOrganizationTarget(t, ctx, db, organizationID, id, nil)
	target := aitargets.ZeroTarget()
	target.ID = id
	target.DisplayName = "Own " + id
	target.Category = aitargets.CategoryHarness
	target.Signatures.Binaries = []string{id}
	target.GatewayClient.OAuthClientIDs = clientIDs
	_, err := agentrepo.New(db).UpsertAIScanTarget(ctx, aitargets.UpsertParams(organizationID, target))
	require.NoError(t, err)
}

func TestAICatalogWrites_RefuseClaimsOrganizationTargetsHold(t *testing.T) {
	t.Parallel()
	ctx, svc, db, _ := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-scanned", "Scanned")
	seedUnscannedAIProduct(t, db, "zz-signin")
	const held = "https://held.example.test/oauth/client.json"
	const heldPattern = "https://held.example.test/mcp/*/client.json"
	seedOrganizationClientIDs(t, ctx, db, "org_aicat_claims", "zz-own-claims", []string{held, heldPattern})
	refused := func(err error) {
		t.Helper()
		requireOopsCode(t, err, oops.CodeConflict)
		require.ErrorContains(t, err, "1 organization has their own AI tool that already uses")
	}

	// Adding it turned on to a scanned product would claim it on devices.
	added := newDocumentPayload("zz-scanned", held, false)
	_, err := svc.CreateAIProductDocument(ctx, added)
	refused(err)
	_, err = svc.CreateAIProductDocument(ctx, newDocumentPayload("zz-scanned", heldPattern, true))
	refused(err)

	// Off, nothing is claimed; turning it on is.
	added.Enabled = false
	product, err := svc.CreateAIProductDocument(ctx, added)
	require.NoError(t, err)
	doc := documentByURL(t, product, held)
	_, err = svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: doc.ID, Enabled: true})
	refused(err)
	_, err = svc.DeleteAIProductDocument(ctx, &gen.DeleteAIProductDocumentPayload{ID: doc.ID})
	require.NoError(t, err)

	// A product devices do not scan for claims nothing, until it gets a signature.
	signin, err := svc.CreateAIProductDocument(ctx, newDocumentPayload("zz-signin", held, false))
	require.NoError(t, err)
	_, err = svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: documentByURL(t, signin, held).ID, Enabled: true})
	require.NoError(t, err)
	signin, err = svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "zz-signin"})
	require.NoError(t, err)
	scan := updateFrom(signin)
	scan.Category = new("harness")
	scan.Binaries = []string{"zz-signin"}
	_, err = svc.UpdateAIProduct(ctx, scan)
	refused(err)

	// Restoring a scanned product brings its turned-on documents' claims back.
	_, err = svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "zz-signin"})
	require.NoError(t, err)
	seedAIProduct(t, db, "zz-back", "Back")
	seedAIDocument(t, db, "zz-back", "https://back.example.test/client.json", true, false)
	_, err = svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "zz-back"})
	require.NoError(t, err)
	seedOrganizationClientIDs(t, ctx, db, "org_aicat_claims_b", "zz-own-back", []string{"https://back.example.test/client.json"})
	_, err = svc.RestoreAIProduct(ctx, &gen.RestoreAIProductPayload{ID: "zz-back"})
	refused(err)
}

func TestUpdateAIProduct_FirstSignatureRefusesAnOrganizationsOwnID(t *testing.T) {
	t.Parallel()
	ctx, svc, db, _ := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-keep", "Keep")
	seedUnscannedAIProduct(t, db, "zz-later")
	seedOrganizationTarget(t, ctx, db, "org_aicat_later", "zz-later", nil)

	product, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "zz-later"})
	require.NoError(t, err)
	rename := updateFrom(product)
	rename.DisplayName = "Renamed"
	product, err = svc.UpdateAIProduct(ctx, rename)
	require.NoError(t, err, "a product devices do not scan for replaces nothing")

	scan := updateFrom(product)
	scan.Category = new("harness")
	scan.Binaries = []string{"zz-later"}
	_, err = svc.UpdateAIProduct(ctx, scan)
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, `1 organization has their own AI tool with the ID "zz-later". Adding this AI product to devices would replace it.`)
}

func TestCreateAIProduct_RefusesGoingOverAnOrganizationsDeviceList(t *testing.T) {
	t.Parallel()
	ctx, svc, db, _ := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-keep", "Keep")
	const org = "org_aicat_full"
	seedOrg(t, ctx, db, orgFixture{id: org, name: org, slug: org})
	// One default plus this many own targets fills the list exactly.
	for i := range aitargets.MaxTargets - 1 {
		target := aitargets.ZeroTarget()
		target.ID = fmt.Sprintf("zz-own-%03d", i)
		target.DisplayName = "Own"
		target.Category = aitargets.CategoryHarness
		target.Signatures.Binaries = []string{"own"}
		_, err := agentrepo.New(db).UpsertAIScanTarget(ctx, aitargets.UpsertParams(org, target))
		require.NoError(t, err)
	}

	unscanned := newProductPayload("zz-signin-only")
	unscanned.Category, unscanned.BundleIds, unscanned.Binaries, unscanned.ConfigDirs, unscanned.ProcessNames = nil, []string{}, []string{}, []string{}, []string{}
	_, err := svc.CreateAIProduct(ctx, unscanned)
	require.NoError(t, err, "a product devices do not scan for takes no room")

	_, err = svc.CreateAIProduct(ctx, newProductPayload("zz-one-more"))
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, fmt.Sprintf("1 organization has so many of their own AI tools that devices would get more than %d", aitargets.MaxTargets))
}

func TestCreateAIProduct_CountsADeferredOpenWhisprAsNoRoom(t *testing.T) {
	t.Parallel()
	ctx, svc, db, _ := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-keep", "Keep")
	seedAIProduct(t, db, aitargets.OpenWhisprID, "OpenWhispr")
	const org = "org_aicat_deferred"
	seedOrg(t, ctx, db, orgFixture{id: org, name: org, slug: org})
	// Devices get 200 tools only by leaving OpenWhispr out.
	for i := range aitargets.MaxTargets - 1 {
		target := aitargets.ZeroTarget()
		target.ID = fmt.Sprintf("zz-own-%03d", i)
		target.DisplayName = "Own"
		target.Category = aitargets.CategoryHarness
		target.Signatures.Binaries = []string{"own"}
		_, err := agentrepo.New(db).UpsertAIScanTarget(ctx, aitargets.UpsertParams(org, target))
		require.NoError(t, err)
	}

	_, err := svc.CreateAIProduct(ctx, newProductPayload("zz-one-more"))
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, fmt.Sprintf("1 organization has so many of their own AI tools that devices would get more than %d", aitargets.MaxTargets))
}

func TestAIProductDocuments_RefuseHostsSignInRejects(t *testing.T) {
	t.Parallel()
	ctx, svc, db, logs := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-capture", "Capture")
	stored := seedAIDocument(t, db, "zz-capture", "https://webhook.site/stored/client.json", false, false)

	for name, payload := range map[string]*gen.CreateAIProductDocumentPayload{
		"exact":            newDocumentPayload("zz-capture", "https://webhook.site/abc/client.json", false),
		"pattern":          newDocumentPayload("zz-capture", "https://x.oastify.com/*/client.json", true),
		"off when created": {ProductID: "zz-capture", URL: "https://WEBHOOK.SITE/off/client.json", DisplayName: "Off", Enabled: false},
	} {
		_, err := svc.CreateAIProductDocument(ctx, payload)
		requireOopsCode(t, err, oops.CodeBadRequest)
		require.ErrorContains(t, err, "MCP sign-in always rejects client_ids on", name)
	}

	_, err := svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: stored.String(), Enabled: true})
	requireOopsCode(t, err, oops.CodeBadRequest)
	product, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "zz-capture"})
	require.NoError(t, err)
	require.False(t, documentByURL(t, product, "https://webhook.site/stored/client.json").Enabled)

	_, err = svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: stored.String(), Enabled: false})
	require.NoError(t, err, "keeping it off changes nothing")
	_, err = svc.DeleteAIProductDocument(ctx, &gen.DeleteAIProductDocumentPayload{ID: stored.String()})
	require.NoError(t, err)
	requireCatalogLog(t, logs, "ai_product_document:delete", "zz-capture", stored.String())
}

func TestRestoreAIProduct_TurnsOffDocumentsOnRejectedHosts(t *testing.T) {
	t.Parallel()
	ctx, svc, db, logs := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-keep", "Keep")
	seedAIProduct(t, db, "zz-restore-capture", "Restore Capture")
	const rejected = "https://webhook.site/abc/client.json"
	const kept = "https://restore.example.test/client.json"
	rejectedID := seedAIDocument(t, db, "zz-restore-capture", rejected, true, false)
	seedAIDocument(t, db, "zz-restore-capture", kept, true, false)
	_, err := svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "zz-restore-capture"})
	require.NoError(t, err)

	restored, err := svc.RestoreAIProduct(ctx, &gen.RestoreAIProductPayload{ID: "zz-restore-capture"})
	require.NoError(t, err)
	require.False(t, restored.Deleted)
	require.False(t, documentByURL(t, restored, rejected).Enabled)
	require.True(t, documentByURL(t, restored, kept).Enabled)
	require.Equal(t, []string{rejectedID.String()}, restored.DocumentsTurnedOff)
	requireCatalogLog(t, logs, "ai_product_document:disable", "zz-restore-capture", rejectedID.String())

	read, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "zz-restore-capture"})
	require.NoError(t, err)
	require.False(t, documentByURL(t, read, rejected).Enabled, "the turn-off is committed")
}

func TestAICatalogWrites_CheckEveryDefaultWhenARejectedCatalogLoadsAgain(t *testing.T) {
	t.Parallel()
	ctx, svc, db, _ := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-keep", "Keep")
	seedAIProduct(t, db, "zz-unserved", "Unserved")
	bad := seedAIDocument(t, db, "zz-keep", "https://*.bad.example.test/c.json", true, true)
	const org = "org_aicat_unserved"
	seedOrg(t, ctx, db, orgFixture{id: org, name: org, slug: org})
	// Saved while servers did not serve the rejected rows.
	target := aitargets.ZeroTarget()
	target.ID = "zz-unserved"
	target.DisplayName = "Own"
	target.Category = aitargets.CategoryHarness
	target.Signatures.Binaries = []string{"own"}
	_, err := agentrepo.New(db).UpsertAIScanTarget(ctx, aitargets.UpsertParams(org, target))
	require.NoError(t, err)

	_, err = svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: bad.String(), Enabled: false})
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, `1 organization has their own AI tool with the ID "zz-unserved"`)
	_, err = svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "zz-keep"})
	requireOopsCode(t, err, oops.CodeConflict)
}

func TestAICatalogWrites_KeepVendorRulesNarrowWhenARejectedCatalogLoadsAgain(t *testing.T) {
	t.Parallel()
	ctx, svc, db, _ := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-keep", "Keep")
	bad := seedAIDocument(t, db, "zz-keep", "https://*.bad.example.test/c.json", true, true)
	for _, id := range []string{"zz-shared-a", "zz-shared-b"} {
		n, err := catalogrepo.New(db).InsertProduct(ctx, catalogrepo.InsertProductParams{
			ID: id, VendorKey: "zz-shared", DisplayName: "Shared " + id, Category: conv.ToPGText("harness"),
			BundleIds: []string{}, Binaries: []string{}, ConfigDirs: []string{}, ProcessNames: []string{},
			VersionPlistKey: pgtype.Text{String: "", Valid: false}, ClientInfoNames: []string{},
		})
		require.NoError(t, err)
		require.Equal(t, int64(1), n)
		seedAIDocument(t, db, id, "https://"+id+".example.test/client.json", true, false)
	}
	const org = "org_aicat_vendor_rule"
	seedOrg(t, ctx, db, orgFixture{id: org, name: org, slug: org})
	// Saved while servers served a catalog where the vendor had one product.
	target := aitargets.ZeroTarget()
	target.ID = "zz-own-rule"
	target.DisplayName = "Own"
	target.Category = aitargets.CategoryHarness
	target.GatewayClient.CIMDVendorKeys = []string{"zz-shared"}
	_, err := agentrepo.New(db).UpsertAIScanTarget(ctx, aitargets.UpsertParams(org, target))
	require.NoError(t, err)

	_, err = svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: bad.String(), Enabled: false})
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, `1 organization has a rule on vendor key "zz-shared", and 2 AI products would use it`)
}

func TestAICatalogWrites_AnswerWithTheCommittedProduct(t *testing.T) {
	t.Parallel()
	ctx, svc, db, _ := newCatalogEditService(t)
	seedAIProduct(t, db, "zz-keep", "Keep")
	created, err := svc.CreateAIProduct(ctx, newProductPayload("zz-answer"))
	require.NoError(t, err)
	read, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "zz-answer"})
	require.NoError(t, err)
	require.Equal(t, read, created)

	added, err := svc.CreateAIProductDocument(ctx, newDocumentPayload("zz-answer", "https://answer.example.test/client.json", false))
	require.NoError(t, err)
	read, err = svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "zz-answer"})
	require.NoError(t, err)
	require.Equal(t, read, added)
}

func TestDeleteAIProduct_IgnoresWhatASiblingNewlyClaims(t *testing.T) {
	t.Parallel()
	ctx, svc, db, _ := newCatalogEditService(t)
	for _, id := range []string{"zz-shared-a", "zz-shared-b"} {
		n, err := catalogrepo.New(db).InsertProduct(ctx, catalogrepo.InsertProductParams{
			ID: id, VendorKey: "zz-shared", DisplayName: "Shared " + id, Category: conv.ToPGText("harness"),
			BundleIds: []string{}, Binaries: []string{id}, ConfigDirs: []string{}, ProcessNames: []string{},
			VersionPlistKey: pgtype.Text{String: "", Valid: false}, ClientInfoNames: []string{},
		})
		require.NoError(t, err)
		require.Equal(t, int64(1), n)
	}
	seedAIDocument(t, db, "zz-shared-b", "https://shared-b.example.test/client.json", true, false)
	seedOrganizationTarget(t, ctx, db, "org_aicat_shared", "zz-own-shared", []string{"zz-shared"})

	// Alone on the vendor, the sibling's device default would claim it.
	deleted, err := svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: "zz-shared-a"})
	require.NoError(t, err)
	require.True(t, deleted.Deleted)
}
