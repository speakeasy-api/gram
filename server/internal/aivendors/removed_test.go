package aivendors_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/aivendors/catalogseed"
	seedrepo "github.com/speakeasy-api/gram/server/internal/aivendors/catalogseed/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
)

const (
	removedZedURL       = "https://zed.dev/oauth/client-metadata.json"
	removedPiPattern    = "https://pi.dev/oauth/*/client.json"
	removedPiConnection = "https://pi.dev/oauth/fixture-server/client.json"
)

var removedAt = pgtype.Timestamptz{Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Valid: true, InfinityModifier: pgtype.Finite}

func seededCatalog(t *testing.T) *pgxpool.Pool {
	t.Helper()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	require.NoError(t, catalogseed.EnsureCatalog(t.Context(), db))
	return db
}

func editDocument(t *testing.T, db *pgxpool.Pool, url string, enabled bool, deleted pgtype.Timestamptz) {
	t.Helper()
	docs, err := seedrepo.New(db).ListDocuments(t.Context())
	require.NoError(t, err)
	edited := false
	for _, d := range docs {
		if d.Url == url && !d.Deleted {
			require.NoError(t, testrepo.New(db).EditDocumentFixture(t.Context(), testrepo.EditDocumentFixtureParams{ID: d.ID, Url: d.Url, DisplayName: d.DisplayName, Enabled: enabled, DeletedAt: deleted}))
			edited = true
		}
	}
	require.True(t, edited, url)
}

func setProductDeleted(t *testing.T, db *pgxpool.Pool, id string, name string, deleted pgtype.Timestamptz) {
	t.Helper()
	require.NoError(t, testrepo.New(db).EditProductFixture(t.Context(), testrepo.EditProductFixtureParams{ID: id, DisplayName: name, DeletedAt: deleted}))
}

// requireRemovedOnlyKeepsBlocks checks a removed client ID is read only to keep blocks applying.
func requireRemovedOnlyKeepsBlocks(t *testing.T, snapshot *aivendors.Snapshot, clientID string, url string) {
	t.Helper()
	require.NotEqual(t, admission.OutcomeAdmit, admission.Evaluate(snapshot, admission.ModePresets, clientID).Outcome, "a removed document never admits on a presets issuer")
	_, known := snapshot.CatalogPreset(clientID)
	require.False(t, known, "a removed document does not attribute the client")
	for _, preset := range snapshot.Catalog() {
		if preset.URL == url {
			require.False(t, preset.Enabled, "a removed document is never listed as a preset")
		}
	}
	for _, target := range aitargets.NewOrganizationList(snapshot, nil).Snapshot.Targets() {
		require.NotContains(t, target.GatewayClient.OAuthClientIDs, url, "a removed document never reaches device payloads")
	}
}

func TestLastKnownKeepsTheProductOfARemovedDocument(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		remove   func(t *testing.T, db *pgxpool.Pool)
		clientID string
		url      string
		product  string
		display  string
	}{
		{name: "soft-deleted product", remove: func(t *testing.T, db *pgxpool.Pool) {
			t.Helper()
			setProductDeleted(t, db, "zed", "Zed", removedAt)
		}, clientID: removedZedURL, url: removedZedURL, product: "zed", display: "Zed"},
		{name: "disabled document", remove: func(t *testing.T, db *pgxpool.Pool) {
			t.Helper()
			editDocument(t, db, removedZedURL, false, pgtype.Timestamptz{})
		}, clientID: removedZedURL, url: removedZedURL, product: "zed", display: "Zed"},
		{name: "soft-deleted document", remove: func(t *testing.T, db *pgxpool.Pool) {
			t.Helper()
			editDocument(t, db, removedZedURL, true, removedAt)
		}, clientID: removedZedURL, url: removedZedURL, product: "zed", display: "Zed"},
		{name: "soft-deleted pattern document", remove: func(t *testing.T, db *pgxpool.Pool) {
			t.Helper()
			editDocument(t, db, removedPiPattern, true, removedAt)
		}, clientID: removedPiConnection, url: removedPiPattern, product: "pi", display: "Pi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := seededCatalog(t)
			tc.remove(t, db)
			snapshot, err := aivendors.Load(t.Context(), db, testenv.NewLogger(t), aitargets.ValidateCatalog)
			require.NoError(t, err)
			require.False(t, snapshot.BuiltIn())

			last, ok := snapshot.LastKnown(tc.clientID)
			require.True(t, ok)
			require.Equal(t, tc.product, last.ProductID)
			require.Equal(t, tc.display, last.DisplayName)
			require.Equal(t, tc.url, last.URL, "the matching document is reported")
			require.Equal(t, tc.product, last.VendorKey)
			requireRemovedOnlyKeepsBlocks(t, snapshot, tc.clientID, tc.url)
		})
	}
}

func TestLastKnownNamesTheProductTheLiveCatalogAdmits(t *testing.T) {
	t.Parallel()
	db := seededCatalog(t)
	snapshot, err := aivendors.Load(t.Context(), db, testenv.NewLogger(t), aitargets.ValidateCatalog)
	require.NoError(t, err)
	for clientID, product := range map[string]string{removedZedURL: "zed", removedPiConnection: "pi", "https://claude.ai/oauth/mcp-oauth-client-metadata": "claude"} {
		last, ok := snapshot.LastKnown(clientID)
		require.True(t, ok, clientID)
		require.Equal(t, product, last.ProductID, "an enabled live match decides, scanned for or not")
	}
	_, ok := snapshot.LastKnown("https://unknown.example.com/client.json")
	require.False(t, ok)
	require.Equal(t, aivendors.CompiledSnapshot().Fingerprint(), snapshot.Fingerprint(), "nothing removed leaves the fingerprint as it was")
}

func TestLastKnownFollowsAURLReaddedUnderAnotherProduct(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{name: "enabled", enabled: true},
		{name: "disabled", enabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := seededCatalog(t)
			editDocument(t, db, removedZedURL, true, removedAt)
			require.NoError(t, testrepo.New(db).InsertDocumentFixture(t.Context(), testrepo.InsertDocumentFixtureParams{ID: uuid.New(), AiProductID: "goose", Url: removedZedURL, DisplayName: "Goose", Enabled: tc.enabled, IsPattern: false}))
			snapshot, err := aivendors.Load(t.Context(), db, testenv.NewLogger(t), aitargets.ValidateCatalog)
			require.NoError(t, err)
			require.False(t, snapshot.BuiltIn())

			last, ok := snapshot.LastKnown(removedZedURL)
			require.True(t, ok)
			require.Equal(t, "goose", last.ProductID, "the live document, enabled or not, wins over the removed one")
			_, known := snapshot.CatalogPreset(removedZedURL)
			require.Equal(t, tc.enabled, known)
		})
	}
}

func TestRemovedDocumentsDoNotCountInValidation(t *testing.T) {
	t.Parallel()
	db := seededCatalog(t)
	// Enabled, this would overlap the ChatGPT pattern and reject the catalog.
	id := uuid.New()
	_, err := seedrepo.New(db).InsertDocument(t.Context(), seedrepo.InsertDocumentParams{
		ID: id, AiProductID: "zed", Url: "https://chatgpt.com/*/fixture/client.json", DisplayName: "Overlapping pattern", Enabled: true, IsPattern: true,
	})
	require.NoError(t, err)
	require.NoError(t, testrepo.New(db).EditDocumentFixture(t.Context(), testrepo.EditDocumentFixtureParams{ID: id, Url: "https://chatgpt.com/*/fixture/client.json", DisplayName: "Overlapping pattern", Enabled: true, DeletedAt: removedAt}))
	// A malformed removed pattern is dropped and reported once, like a malformed live row.
	malformed := uuid.New()
	require.NoError(t, testrepo.New(db).InsertDocumentFixture(t.Context(), testrepo.InsertDocumentFixtureParams{ID: malformed, AiProductID: "zed", Url: "https://*.example.com/client.json", DisplayName: "Malformed", Enabled: true, IsPattern: true}))
	require.NoError(t, testrepo.New(db).EditDocumentFixture(t.Context(), testrepo.EditDocumentFixtureParams{ID: malformed, Url: "https://*.example.com/client.json", DisplayName: "Malformed", Enabled: true, DeletedAt: removedAt}))

	var logs bytes.Buffer
	snapshot, err := aivendors.Load(t.Context(), db, slog.New(slog.NewTextHandler(&logs, nil)), aitargets.ValidateCatalog)
	require.NoError(t, err)
	require.False(t, snapshot.BuiltIn(), "removed documents never reject the catalog")
	require.Equal(t, 1, strings.Count(logs.String(), "skip AI catalog row"))
	require.Contains(t, logs.String(), "https://*.example.com/client.json")
	last, ok := snapshot.LastKnown("https://chatgpt.com/other/fixture/client.json")
	require.True(t, ok)
	require.Equal(t, "zed", last.ProductID)
	preset, known := snapshot.CatalogPreset("https://chatgpt.com/oauth/fixture/client.json")
	require.True(t, known)
	require.Equal(t, "chatgpt", preset.ProductID, "a removed pattern never changes live attribution")
}

func TestRefreshPicksUpARemovalAndARestore(t *testing.T) {
	t.Parallel()
	db := seededCatalog(t)
	logger := testenv.NewLogger(t)
	initial, err := aivendors.Load(t.Context(), db, logger, aitargets.ValidateCatalog)
	require.NoError(t, err)
	store := aivendors.NewStore(initial)

	setProductDeleted(t, db, "zed", "Zed", removedAt)
	require.NoError(t, store.Refresh(t.Context(), db, logger, aitargets.ValidateCatalog))
	last, ok := store.Snapshot().LastKnown(removedZedURL)
	require.True(t, ok)
	require.Equal(t, "zed", last.ProductID)

	setProductDeleted(t, db, "zed", "Zed", pgtype.Timestamptz{})
	require.NoError(t, store.Refresh(t.Context(), db, logger, aitargets.ValidateCatalog))
	_, removed := store.Snapshot().RemovedProduct("zed")
	require.False(t, removed)
	preset, known := store.Snapshot().CatalogPreset(removedZedURL)
	require.True(t, known)
	require.Equal(t, "zed", preset.ProductID)
}

func TestRefreshPublishesAChangeOnlyRemovedDocumentsSee(t *testing.T) {
	t.Parallel()
	db := seededCatalog(t)
	logger := testenv.NewLogger(t)
	setProductDeleted(t, db, "zed", "Zed", removedAt)
	initial, err := aivendors.Load(t.Context(), db, logger, aitargets.ValidateCatalog)
	require.NoError(t, err)
	store := aivendors.NewStore(initial)
	// The product is already gone, so only the removed documents change.
	setProductDeleted(t, db, "zed", "Zed Renamed", removedAt)
	require.NoError(t, store.Refresh(t.Context(), db, logger, aitargets.ValidateCatalog))
	require.NotEqual(t, initial.Fingerprint(), store.Snapshot().Fingerprint())
	last, ok := store.Snapshot().LastKnown(removedZedURL)
	require.True(t, ok)
	require.Equal(t, "Zed Renamed", last.DisplayName)
}

func TestBuiltInFallbackKeepsRemovedDocumentsForBlocks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		remove func(t *testing.T, db *pgxpool.Pool)
	}{
		{name: "soft-deleted product", remove: func(t *testing.T, db *pgxpool.Pool) {
			t.Helper()
			setProductDeleted(t, db, "zed", "Zed", removedAt)
		}},
		{name: "disabled document", remove: func(t *testing.T, db *pgxpool.Pool) {
			t.Helper()
			editDocument(t, db, removedZedURL, false, pgtype.Timestamptz{})
		}},
		{name: "soft-deleted document", remove: func(t *testing.T, db *pgxpool.Pool) {
			t.Helper()
			editDocument(t, db, removedZedURL, true, removedAt)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := seededCatalog(t)
			tc.remove(t, db)
			insertInvalidProduct(t, db)
			loaded, err := aivendors.Load(t.Context(), db, testenv.NewLogger(t), aitargets.ValidateCatalog)
			require.NoError(t, err)
			require.True(t, loaded.BuiltIn())
			last, ok := loaded.LastKnown(removedZedURL)
			require.True(t, ok)
			require.Equal(t, "zed", last.ProductID)
			requireRemovedOnlyKeepsBlocks(t, loaded, removedZedURL, removedZedURL)
		})
	}
}

func TestLastKnownFollowsTheMostRecentRemoval(t *testing.T) {
	t.Parallel()
	db := seededCatalog(t)
	editDocument(t, db, removedZedURL, true, removedAt)
	goose := uuid.New()
	require.NoError(t, testrepo.New(db).InsertDocumentFixture(t.Context(), testrepo.InsertDocumentFixtureParams{ID: goose, AiProductID: "goose", Url: removedZedURL, DisplayName: "Goose", Enabled: true, IsPattern: false}))
	later := pgtype.Timestamptz{Time: removedAt.Time.Add(24 * time.Hour), Valid: true, InfinityModifier: pgtype.Finite}
	require.NoError(t, testrepo.New(db).EditDocumentFixture(t.Context(), testrepo.EditDocumentFixtureParams{ID: goose, Url: removedZedURL, DisplayName: "Goose", Enabled: true, DeletedAt: later}))
	snapshot, err := aivendors.Load(t.Context(), db, testenv.NewLogger(t), aitargets.ValidateCatalog)
	require.NoError(t, err)
	last, ok := snapshot.LastKnown(removedZedURL)
	require.True(t, ok)
	require.Equal(t, "goose", last.ProductID, "the product that held the URL last decides")
	require.False(t, snapshot.DocumentsDisabled("zed"), "a superseded document no longer credits its former owner")

	blocked := aitargets.ZeroTarget()
	blocked.ID = "zed"
	list := aitargets.NewOrganizationList(snapshot, []aitargets.Entry{{Target: blocked, Source: aitargets.SourceOrganization, Decision: aitargets.DecisionRecord{TargetID: "zed", Decision: aitargets.DecisionBlocked, Rationale: ""}}})
	zed, ok := list.Entry("zed")
	require.True(t, ok)
	require.False(t, aitargets.SummarizeAccess(zed).Enforceable, "the gateway consults only the newer owner, so the former owner's block is not reported as enforced")
}

func TestBuiltInFallbackNeverCreditsAMovedURLToItsOldProduct(t *testing.T) {
	t.Parallel()
	db := seededCatalog(t)
	editDocument(t, db, removedZedURL, true, removedAt)
	setProductDeleted(t, db, "zed", "Zed", removedAt)
	require.NoError(t, testrepo.New(db).InsertDocumentFixture(t.Context(), testrepo.InsertDocumentFixtureParams{ID: uuid.New(), AiProductID: "goose", Url: removedZedURL, DisplayName: "Goose", Enabled: true, IsPattern: false}))
	insertInvalidProduct(t, db)
	loaded, err := aivendors.Load(t.Context(), db, testenv.NewLogger(t), aitargets.ValidateCatalog)
	require.NoError(t, err)
	require.True(t, loaded.BuiltIn())
	_, ok := loaded.LastKnown(removedZedURL)
	require.False(t, ok, "the built-in catalog does not know the URL moved, so the old product must not claim it")
	_, ok = loaded.RemovedProduct("zed")
	require.False(t, ok)
}

func TestRemovedProductAndDisabledDocumentsAreReported(t *testing.T) {
	t.Parallel()
	db := seededCatalog(t)
	setProductDeleted(t, db, "zed", "Zed", removedAt)
	editDocument(t, db, "https://goose-docs.ai/oauth/client-metadata.json", false, pgtype.Timestamptz{})
	snapshot, err := aivendors.Load(t.Context(), db, testenv.NewLogger(t), aitargets.ValidateCatalog)
	require.NoError(t, err)
	product, ok := snapshot.RemovedProduct("zed")
	require.True(t, ok)
	require.Equal(t, "Zed", product.DisplayName)
	require.Equal(t, aivendors.CategoryHarness, product.Category)
	_, ok = snapshot.RemovedProduct("goose")
	require.False(t, ok, "a live product is not removed")
	require.True(t, snapshot.DocumentsDisabled("goose"))
	require.False(t, snapshot.DocumentsDisabled("claude-code"))
	require.False(t, snapshot.DocumentsDisabled("cursor"), "a product that never published a document has nothing to keep a block applying")
}

func TestRemovedDocumentsStopAtTheCapAndWarn(t *testing.T) {
	t.Parallel()
	db := seededCatalog(t)
	editDocument(t, db, removedZedURL, true, removedAt)
	editDocument(t, db, "https://goose-docs.ai/oauth/client-metadata.json", true, pgtype.Timestamptz{Time: removedAt.Time.Add(time.Hour), Valid: true, InfinityModifier: pgtype.Finite})
	snapshot, skipped, err := aivendors.LoadWithRemovedCap(t.Context(), db, aitargets.ValidateCatalog, 1)
	require.NoError(t, err)
	_, ok := snapshot.LastKnown("https://goose-docs.ai/oauth/client-metadata.json")
	require.True(t, ok, "the most recent removal is kept")
	_, ok = snapshot.LastKnown(removedZedURL)
	require.False(t, ok, "the older removal is past the cap")
	require.Len(t, skipped, 1)
	require.ErrorContains(t, skipped[0], "exceed the cap of 1")

	snapshot, skipped, err = aivendors.LoadWithRemovedCap(t.Context(), db, aitargets.ValidateCatalog, 2)
	require.NoError(t, err)
	require.Empty(t, skipped, "exactly the cap is not truncation")
	_, ok = snapshot.LastKnown(removedZedURL)
	require.True(t, ok)
}

func TestRepeatedRemovalsOfOneURLCountOnceTowardTheCap(t *testing.T) {
	t.Parallel()
	db := seededCatalog(t)
	gooseURL := "https://goose-docs.ai/oauth/client-metadata.json"
	editDocument(t, db, gooseURL, true, pgtype.Timestamptz{Time: removedAt.Time.Add(-time.Hour), Valid: true, InfinityModifier: pgtype.Finite})
	editDocument(t, db, removedZedURL, true, removedAt)
	for i := 1; i <= 2; i++ {
		id := uuid.New()
		require.NoError(t, testrepo.New(db).InsertDocumentFixture(t.Context(), testrepo.InsertDocumentFixtureParams{ID: id, AiProductID: "zed", Url: removedZedURL, DisplayName: "Zed", Enabled: true, IsPattern: false}))
		at := pgtype.Timestamptz{Time: removedAt.Time.Add(time.Duration(i) * time.Hour), Valid: true, InfinityModifier: pgtype.Finite}
		require.NoError(t, testrepo.New(db).EditDocumentFixture(t.Context(), testrepo.EditDocumentFixtureParams{ID: id, Url: removedZedURL, DisplayName: "Zed", Enabled: true, DeletedAt: at}))
	}

	snapshot, skipped, err := aivendors.LoadWithRemovedCap(t.Context(), db, aitargets.ValidateCatalog, 2)
	require.NoError(t, err)
	require.Empty(t, skipped, "three removals of one URL count once")
	last, ok := snapshot.LastKnown(removedZedURL)
	require.True(t, ok)
	require.Equal(t, "zed", last.ProductID)
	_, ok = snapshot.LastKnown(gooseURL)
	require.True(t, ok, "an older removal of another URL stays within the cap")

	snapshot, skipped, err = aivendors.LoadWithRemovedCap(t.Context(), db, aitargets.ValidateCatalog, 1)
	require.NoError(t, err)
	require.Len(t, skipped, 1)
	_, ok = snapshot.LastKnown(removedZedURL)
	require.True(t, ok, "the URL removed most recently is kept")
	_, ok = snapshot.LastKnown(gooseURL)
	require.False(t, ok)
}

func TestOrganizationListShowsARemovedProductOnlyForItsDecision(t *testing.T) {
	t.Parallel()
	db := seededCatalog(t)
	setProductDeleted(t, db, "zed", "Zed", removedAt)
	editDocument(t, db, "https://goose-docs.ai/oauth/client-metadata.json", false, pgtype.Timestamptz{})
	snapshot, err := aivendors.Load(t.Context(), db, testenv.NewLogger(t), aitargets.ValidateCatalog)
	require.NoError(t, err)
	decisionRow := func(id string, decision aitargets.Decision) aitargets.Entry {
		target := aitargets.ZeroTarget()
		target.ID = id
		return aitargets.Entry{Target: target, Source: aitargets.SourceOrganization, Decision: aitargets.DecisionRecord{TargetID: id, Decision: decision, Rationale: ""}}
	}
	withoutRows := aitargets.NewOrganizationList(snapshot, nil)
	list := aitargets.NewOrganizationList(snapshot, []aitargets.Entry{decisionRow("zed", aitargets.DecisionBlocked), decisionRow("goose", aitargets.DecisionBlocked)})

	zed, ok := list.Entry("zed")
	require.True(t, ok)
	require.Equal(t, aitargets.CatalogRemoved, zed.Catalog)
	require.Equal(t, "Zed", zed.DisplayName)
	access := aitargets.SummarizeAccess(zed)
	require.Equal(t, aitargets.AccessBlocked, access.State)
	require.True(t, access.Enforceable)
	require.Equal(t, aitargets.CatalogRemoved, access.Catalog)

	goose, ok := list.Entry("goose")
	require.True(t, ok)
	require.Equal(t, aitargets.CatalogDocumentsDisabled, goose.Catalog)
	require.Equal(t, aitargets.AccessBlocked, aitargets.SummarizeAccess(goose).State)

	_, served := list.Snapshot.ByID("zed")
	require.False(t, served, "a removed product is never served to device agents")
	require.Equal(t, withoutRows.Snapshot.ListVersion, list.Snapshot.ListVersion)

	cleared := aitargets.NewOrganizationList(snapshot, []aitargets.Entry{decisionRow("zed", aitargets.DecisionUnreviewed), decisionRow("goose", aitargets.DecisionUnreviewed)})
	_, ok = cleared.Entry("zed")
	require.False(t, ok, "a removed product with nothing decided is not listed")
	goose, ok = cleared.Entry("goose")
	require.True(t, ok)
	require.False(t, aitargets.SummarizeAccess(goose).Enforceable, "nothing decided means nothing to keep")
}

func insertDocument(t *testing.T, db *pgxpool.Pool, product string, url string, enabled bool, pattern bool, deleted pgtype.Timestamptz) {
	t.Helper()
	id := uuid.New()
	require.NoError(t, testrepo.New(db).InsertDocumentFixture(t.Context(), testrepo.InsertDocumentFixtureParams{ID: id, AiProductID: product, Url: url, DisplayName: product, Enabled: enabled, IsPattern: pattern}))
	if deleted.Valid {
		require.NoError(t, testrepo.New(db).EditDocumentFixture(t.Context(), testrepo.EditDocumentFixtureParams{ID: id, Url: url, DisplayName: product, Enabled: enabled, DeletedAt: deleted}))
	}
}

func TestLastKnownPicksOneCandidateByOneRule(t *testing.T) {
	t.Parallel()
	later := pgtype.Timestamptz{Time: removedAt.Time.Add(24 * time.Hour), Valid: true, InfinityModifier: pgtype.Finite}
	for _, tc := range []struct {
		name     string
		arrange  func(t *testing.T, db *pgxpool.Pool)
		clientID string
		want     string
	}{
		{
			// Case (a): the removed exact URL beats a broader disabled live pattern.
			name: "removed exact before disabled live pattern",
			arrange: func(t *testing.T, db *pgxpool.Pool) {
				t.Helper()
				editDocument(t, db, removedZedURL, true, removedAt)
				insertDocument(t, db, "goose", "https://zed.dev/oauth/*", false, true, pgtype.Timestamptz{})
			},
			clientID: removedZedURL, want: "zed",
		},
		{
			// Case (b): nothing records that the pattern covered the URL when it was removed, so exact still wins.
			name: "removed exact before a later removed pattern",
			arrange: func(t *testing.T, db *pgxpool.Pool) {
				t.Helper()
				editDocument(t, db, removedZedURL, true, removedAt)
				insertDocument(t, db, "goose", "https://zed.dev/oauth/*", true, true, later)
			},
			clientID: removedZedURL, want: "zed",
		},
		{
			name: "disabled live pattern before removed pattern",
			arrange: func(t *testing.T, db *pgxpool.Pool) {
				t.Helper()
				editDocument(t, db, removedPiPattern, true, removedAt)
				insertDocument(t, db, "goose", "https://pi.dev/*/fixture-server/client.json", false, true, pgtype.Timestamptz{})
			},
			clientID: removedPiConnection, want: "goose",
		},
		{
			name: "most recently removed pattern, whatever its specificity",
			arrange: func(t *testing.T, db *pgxpool.Pool) {
				t.Helper()
				editDocument(t, db, removedPiPattern, true, removedAt)
				insertDocument(t, db, "goose", "https://pi.dev/*/*/client.json", true, true, later)
			},
			clientID: removedPiConnection, want: "goose",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := seededCatalog(t)
			tc.arrange(t, db)
			snapshot, err := aivendors.Load(t.Context(), db, testenv.NewLogger(t), aitargets.ValidateCatalog)
			require.NoError(t, err)
			require.False(t, snapshot.BuiltIn())
			last, ok := snapshot.LastKnown(tc.clientID)
			require.True(t, ok)
			require.Equal(t, tc.want, last.ProductID)
		})
	}
}

func TestLastKnownDropsAVendorKeyALiveProductCarries(t *testing.T) {
	t.Parallel()
	db := seededCatalog(t)
	setProductDeleted(t, db, "claude-code", "Claude Code", removedAt)
	setProductDeleted(t, db, "zed", "Zed", removedAt)
	snapshot, err := aivendors.Load(t.Context(), db, testenv.NewLogger(t), aitargets.ValidateCatalog)
	require.NoError(t, err)
	last, ok := snapshot.LastKnown("https://claude.ai/oauth/claude-code-client-metadata")
	require.True(t, ok)
	require.Equal(t, "claude-code", last.ProductID)
	require.Empty(t, last.VendorKey, "anthropic still names live products")
	last, ok = snapshot.LastKnown(removedZedURL)
	require.True(t, ok)
	require.Equal(t, "zed", last.VendorKey, "no live product carries zed")

	restored := seededCatalog(t)
	editDocument(t, restored, "https://claude.ai/oauth/claude-code-client-metadata", false, pgtype.Timestamptz{})
	snapshot, err = aivendors.Load(t.Context(), restored, testenv.NewLogger(t), aitargets.ValidateCatalog)
	require.NoError(t, err)
	last, ok = snapshot.LastKnown("https://claude.ai/oauth/claude-code-client-metadata")
	require.True(t, ok)
	require.Equal(t, "claude-code", last.ProductID)
	require.Empty(t, last.VendorKey, "a disabled live document drops a shared vendor key too")
}

func TestOrganizationListKeepsADecisionOnAnAdmittedProductDevicesDoNotScanFor(t *testing.T) {
	t.Parallel()
	db := seededCatalog(t)
	snapshot, err := aivendors.Load(t.Context(), db, testenv.NewLogger(t), aitargets.ValidateCatalog)
	require.NoError(t, err)
	row := func(decision aitargets.Decision) []aitargets.Entry {
		target := aitargets.ZeroTarget()
		target.ID = "claude"
		return []aitargets.Entry{{Target: target, Source: aitargets.SourceOrganization, Decision: aitargets.DecisionRecord{TargetID: "claude", Decision: decision, Rationale: ""}}}
	}
	list := aitargets.NewOrganizationList(snapshot, row(aitargets.DecisionBlocked))
	claude, ok := list.Entry("claude")
	require.True(t, ok, "a decision on an admitted product stays visible")
	require.Equal(t, aitargets.CategoryOther, claude.Category)
	access := aitargets.SummarizeAccess(claude)
	require.Equal(t, aitargets.AccessBlocked, access.State)
	require.True(t, access.Enforceable)
	require.Equal(t, aitargets.CatalogListed, access.Catalog)
	_, served := list.Snapshot.ByID("claude")
	require.False(t, served, "devices still do not scan for it")

	_, ok = aitargets.NewOrganizationList(snapshot, row(aitargets.DecisionUnreviewed)).Entry("claude")
	require.False(t, ok, "cleared, it is not listed")
}

func TestALiveProductWithOnlyRemovedDocumentsReadsAsDocumentsDisabled(t *testing.T) {
	t.Parallel()
	db := seededCatalog(t)
	editDocument(t, db, removedZedURL, true, removedAt)
	snapshot, err := aivendors.Load(t.Context(), db, testenv.NewLogger(t), aitargets.ValidateCatalog)
	require.NoError(t, err)
	require.True(t, snapshot.DocumentsDisabled("zed"))
	_, removed := snapshot.RemovedProduct("zed")
	require.False(t, removed, "the product itself is live")
}

func TestARemovedURLAnotherProductsEnabledPatternCoversCreditsNothing(t *testing.T) {
	t.Parallel()
	db := seededCatalog(t)
	editDocument(t, db, removedZedURL, true, removedAt)
	insertDocument(t, db, "goose", "https://zed.dev/oauth/*", true, true, pgtype.Timestamptz{})
	snapshot, err := aivendors.Load(t.Context(), db, testenv.NewLogger(t), aitargets.ValidateCatalog)
	require.NoError(t, err)
	require.False(t, snapshot.BuiltIn())
	last, ok := snapshot.LastKnown(removedZedURL)
	require.True(t, ok)
	require.Equal(t, "goose", last.ProductID, "the gateway resolves the URL to the pattern's product")
	require.False(t, snapshot.DocumentsDisabled("zed"), "the covered URL no longer credits zed")

	blocked := aitargets.ZeroTarget()
	blocked.ID = "zed"
	list := aitargets.NewOrganizationList(snapshot, []aitargets.Entry{{Target: blocked, Source: aitargets.SourceOrganization, Decision: aitargets.DecisionRecord{TargetID: "zed", Decision: aitargets.DecisionBlocked, Rationale: ""}}})
	zed, ok := list.Entry("zed")
	require.True(t, ok)
	require.False(t, aitargets.SummarizeAccess(zed).Enforceable, "the former owner's block is not reported as enforced")
}

func TestARetiredPatternReusedAsAnExactURLKeepsItsOtherClientIDs(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("enabled=%t", enabled), func(t *testing.T) {
			t.Parallel()
			db := seededCatalog(t)
			editDocument(t, db, removedPiPattern, true, removedAt)
			insertDocument(t, db, "goose", removedPiPattern, enabled, false, pgtype.Timestamptz{})
			snapshot, err := aivendors.Load(t.Context(), db, testenv.NewLogger(t), aitargets.ValidateCatalog)
			require.NoError(t, err)
			require.False(t, snapshot.BuiltIn())

			last, ok := snapshot.LastKnown(removedPiConnection)
			require.True(t, ok)
			require.Equal(t, "pi", last.ProductID, "the exact URL does not cover the retired pattern's other client IDs")
			require.Equal(t, removedPiPattern, last.URL)

			last, ok = snapshot.LastKnown(removedPiPattern)
			require.True(t, ok)
			require.Equal(t, "goose", last.ProductID, "the exact URL itself resolves to its live product")
		})
	}
}

func TestARetiredExactURLReusedAsAPatternCreditsTheLiveProduct(t *testing.T) {
	t.Parallel()
	const literal = "https://zed.dev/oauth/*/client.json"
	for _, enabled := range []bool{true, false} {
		t.Run(fmt.Sprintf("enabled=%t", enabled), func(t *testing.T) {
			t.Parallel()
			db := seededCatalog(t)
			insertDocument(t, db, "zed", literal, true, false, removedAt)
			insertDocument(t, db, "goose", literal, enabled, true, pgtype.Timestamptz{})
			snapshot, err := aivendors.Load(t.Context(), db, testenv.NewLogger(t), aitargets.ValidateCatalog)
			require.NoError(t, err)
			require.False(t, snapshot.BuiltIn())

			last, ok := snapshot.LastKnown(literal)
			require.True(t, ok)
			require.Equal(t, "goose", last.ProductID, "the live pattern covers the retired exact URL")
		})
	}
}

func TestRemovedTruncatedGaugeFollowsTheServedSnapshot(t *testing.T) {
	t.Parallel()
	db := seededCatalog(t)
	logger := testenv.NewLogger(t)
	gauge := func(store *aivendors.Store) int64 {
		v, err := store.RemovedTruncatedGauge(logger)
		require.NoError(t, err)
		return v
	}
	gooseURL := "https://goose-docs.ai/oauth/client-metadata.json"
	editDocument(t, db, removedZedURL, true, removedAt)
	editDocument(t, db, gooseURL, true, pgtype.Timestamptz{Time: removedAt.Time.Add(time.Hour), Valid: true, InfinityModifier: pgtype.Finite})
	initial, err := aivendors.Load(t.Context(), db, logger, aitargets.ValidateCatalog)
	require.NoError(t, err)
	store := aivendors.NewStore(initial)
	require.Equal(t, int64(0), gauge(store))

	require.NoError(t, store.RefreshWithRemovedCap(t.Context(), db, logger, aitargets.ValidateCatalog, 1))
	truncated := store.Snapshot()
	require.NotSame(t, initial, truncated)
	require.Equal(t, int64(1), gauge(store))

	insertDocument(t, db, "goose", gooseURL, true, false, pgtype.Timestamptz{})
	overlap := "https://chatgpt.com/*/fixture/client.json"
	insertDocument(t, db, "zed", overlap, true, true, pgtype.Timestamptz{})
	require.ErrorContains(t, store.RefreshWithRemovedCap(t.Context(), db, logger, aitargets.ValidateCatalog, 1), "overlap")
	require.Same(t, truncated, store.Snapshot(), "a rejected read keeps the served snapshot")
	require.Equal(t, int64(1), gauge(store), "a rejected read within the cap does not clear the gauge while the truncated snapshot is served")

	editDocument(t, db, overlap, false, pgtype.Timestamptz{})
	require.NoError(t, store.RefreshWithRemovedCap(t.Context(), db, logger, aitargets.ValidateCatalog, 1))
	require.Equal(t, int64(0), gauge(store), "an accepted read within the cap clears it")
	_, ok := store.Snapshot().LastKnown(removedZedURL)
	require.True(t, ok)
}
