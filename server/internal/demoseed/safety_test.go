//go:build demoseed_safety

package demoseed

import (
	"regexp"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/demoseed/repo"
	"github.com/stretchr/testify/require"

	agentrepo "github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/aivendors/catalogseed"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/demoseed/demoseedtest"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	orgrepo "github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
	platformtoolscore "github.com/speakeasy-api/gram/server/internal/platformtools/core"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// otherTenantSpec retargets the seed at a second, unrelated tenant. Running the
// seed "against itself" plants adversarial fixture data in exactly the tables
// the seed touches — including tables added in the future — so any unscoped
// DELETE/UPDATE someone introduces will, by construction, hit fixture rows.
//
// It is an ordinary Spec, the same mechanism production uses to seed the local
// development org, so the two cannot drift.
var otherTenantSpec = Spec{
	CustomDomain: "mcp.other.example.com",
	OrgID:        "org_gram_othr_workspace",
	OrgSlug:      "acme-othr",
	OrgName:      "Acme Othr Org",
	UUIDPrefix:   "0ddba110",
	UserPrefix:   "user_othr_",
	EmailDomain:  "@othr.getgram.ai",
	NameSeed:     "gram-othr-",
	GroupPrefix:  "othr_grp_",
	WorkOSOrgID:  "workos_gram_othr_unlinked",
	Marker:       "othr-seed",
}

// TestDemoSeedSafety is the generic cross-table guard for the demo seed. With
// a second tenant provisioned from a transformed copy of the seed itself, it
// verifies that running the real seed:
//
//  1. never modifies or deletes a single pre-existing row outside the demo
//     scope (full-database row fingerprints in Postgres, per-table
//     count+hash of non-demo rows in ClickHouse);
//  2. cleans up stray demo-scope data left behind between runs (tampered
//     rows are planted after the first run);
//  3. is idempotent — per-table row counts are identical after every run.
func TestDemoSeedSafety(t *testing.T) {
	t.Parallel()
	// No other test writes another tenant's rows while this one compares them.
	otherTenantWrites.Lock()
	defer otherTenantWrites.Unlock()

	ctx := t.Context()
	logger := testenv.NewLogger(t)

	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	ch, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	blob := assetstest.NewTestBlobStore(t)

	require.NoError(t, otherTenantSpec.Validate())

	// Organization encryption as the server runs it, so the seed starts each
	// tenant's OAuth use cases in org_kms. Its platform credential is shared
	// by every tenant, so it belongs to the baseline.
	keys := orgencryptiontest.New(t, db)
	enc, _ := orgKeyEncryption(t, db, keys)

	// Baseline BEFORE the fixture: everything the fixture adds on top of it is
	// "another tenant's data", and its ids feed the leak check below.
	require.NoError(t, catalogseed.EnsureCatalog(ctx, db))
	pgBaseline, err := demoseedtest.SnapshotPostgres(ctx, db)
	require.NoError(t, err)

	// Provision the other tenant with the seed itself, including realistic MCP
	// server dependents that the demo cleanup must not touch.
	otherSeed, err := seedPostgres(ctx, logger, db, blob, enc, testAssistantIssuerURL, testServerURL, otherTenantSpec, aivendors.CompiledSnapshot(), time.Time{})
	require.NoError(t, err)
	require.NoError(t, upstreamAuthReadiness(ctx, logger, db, otherTenantSpec.OrgID))
	planted, err := repo.New(db).OrgPlantCustomDomainDependents(ctx, repo.OrgPlantCustomDomainDependentsParams{
		OrgID: otherTenantSpec.OrgID, ProjectID: uuid.MustParse(otherTenantSpec.ProjectID()),
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, planted, "fixture must include a root endpoint")

	require.NoError(t, demoseedtest.PlantMCPServerDependents(
		ctx, db, otherTenantSpec.OrgID, otherTenantSpec.ProjectID(),
	))
	require.NoError(t, demoseedtest.PlantPrivateNetworkState(
		ctx, db, otherTenantSpec.OrgID,
	))
	// The cross-organization decision backfill would link this row.
	_, err = agentrepo.New(db).SetAIScanTargetStatus(ctx, agentrepo.SetAIScanTargetStatusParams{
		OrganizationID: otherTenantSpec.OrgID, ID: "cursor", Status: "approved",
	})
	require.NoError(t, err)
	organizationMismatches, err := demoseedtest.ProjectOrganizationMismatchCounts(
		ctx, db, []string{otherTenantSpec.ProjectID()},
	)
	require.NoError(t, err)
	require.Empty(t, organizationMismatches,
		"seeded project rows must carry the organization_id of their owning project")
	milestoneCount, err := demoseedtest.CountReseedSafetyProjectMilestones(
		ctx, db, otherTenantSpec.OrgID, otherTenantSpec.ProjectID(),
	)
	require.NoError(t, err)
	require.Equal(t, 1, milestoneCount,
		"MCP dependent fixture must plant one project-scoped onboarding milestone")

	// A missing target server must not leave the fixture's assistant or plugin
	// parents behind. Snapshot every table so the regression covers all orphans,
	// not only the two parent classes that exposed the bug.
	const noServerProjectID = "0ddba110-0000-4000-8000-0000000000ff"
	require.NoError(t, demoseedtest.CreateProjectWithoutMCPServer(
		ctx, db, otherTenantSpec.OrgID, noServerProjectID,
	))
	pgBeforeNoServer, err := demoseedtest.SnapshotPostgres(ctx, db)
	require.NoError(t, err)
	err = demoseedtest.PlantMCPServerDependents(ctx, db, otherTenantSpec.OrgID, noServerProjectID)
	require.ErrorContains(t, err, "expected 1 complete dependent set, got 0")
	pgAfterNoServer, snapshotErr := demoseedtest.SnapshotPostgres(ctx, db)
	require.NoError(t, snapshotErr)
	require.Equal(t, pgBeforeNoServer, pgAfterNoServer,
		"MCP dependent fixture created orphan rows without a target server")

	require.NoError(t, otherSeed.runClickHouse(ctx, ch))

	demoProjects := []string{DefaultSpec().ProjectID()}

	pgBefore, err := demoseedtest.SnapshotPostgres(ctx, db)
	require.NoError(t, err)
	fixtureUUIDs := collectUUIDs(addedRows(pgBaseline, pgBefore))
	// Built-in platform toolset IDs are deterministic, code-owned global
	// constants shared across every tenant rather than tenant-owned row IDs.
	for _, slug := range platformtoolscore.AssistantBuiltinToolsetSlugs(true) {
		delete(fixtureUUIDs, platformtoolscore.PlatformToolsetID(slug).String())
	}
	// Every tenant's managed key names the one platform credential.
	delete(fixtureUUIDs, keys.Keys.PlatformCredentialID.String())
	chBefore, err := demoseedtest.SnapshotClickHouse(ctx, ch, constants.DemoOrganizationID, demoProjects)
	require.NoError(t, err)

	// Nothing is in the demo scope yet: the fixture must be fully outside it,
	// otherwise the isolation assertions below would be vacuous.
	fixtureOutside := false
	for table, state := range chBefore {
		require.Zero(t, state.DemoCount, "clickhouse table %s: fixture rows landed inside the demo scope", table)
		fixtureOutside = fixtureOutside || state.OutsideCount > 0
	}
	require.True(t, fixtureOutside, "fixture produced no clickhouse rows; the isolation check would be vacuous")

	// Both real runs share one clock. The seed generates rows relative to its
	// clock (events in the last few minutes, story beats earlier today), so
	// runs seconds apart can legitimately differ in row count; pinning the
	// clock makes the count comparison below a pure idempotency check.
	seedNow := time.Now()

	// First real seed run.
	require.NoError(t, runAt(ctx, logger, db, ch, blob, enc, testAssistantIssuerURL, testServerURL, DefaultSpec(), seedNow))
	demoKeys := orgrepo.New(db)
	demoConfig, err := demoKeys.GetOrganizationEncryptionConfig(ctx, constants.DemoOrganizationID)
	require.NoError(t, err, "the first run provisions the demo organization's key")
	wrapsAfter1 := listDataKeyWraps(ctx, t, db, constants.DemoOrganizationID, demoConfig.KekExternalKeyID)
	require.NotEmpty(t, wrapsAfter1)
	for _, useCase := range oauthUseCases {
		transition, err := demoKeys.GetEncryptionTransition(ctx, orgrepo.GetEncryptionTransitionParams{OrganizationID: constants.DemoOrganizationID, UseCase: string(useCase)})
		require.NoError(t, err, useCase)
		require.Equal(t, string(orgencryption.TransitionStateOrgKMS), transition.State, useCase)
	}

	pgAfter1, err := demoseedtest.SnapshotPostgres(ctx, db)
	require.NoError(t, err)
	chAfter1, err := demoseedtest.SnapshotClickHouse(ctx, ch, constants.DemoOrganizationID, demoProjects)
	require.NoError(t, err)

	requirePostgresRowsPreserved(t, pgBefore, pgAfter1)
	milestoneCount, err = demoseedtest.CountReseedSafetyProjectMilestones(
		ctx, db, otherTenantSpec.OrgID, otherTenantSpec.ProjectID(),
	)
	require.NoError(t, err)
	require.Equal(t, 1, milestoneCount,
		"demo seed modified or deleted another tenant's onboarding milestone")
	requireNoLeakIntoOtherTenants(t, addedRows(pgBefore, pgAfter1), fixtureUUIDs)
	requireClickHouseOutsideUnchanged(t, chBefore, chAfter1)

	// Plant stray demo-scope rows: the next run must clean them up, restoring
	// the exact per-table counts of the first run.
	require.NoError(t, demoseedtest.TamperDemoRows(ctx, db, ch, constants.DemoOrganizationID, DefaultSpec().ProjectID()))
	planted, err = repo.New(db).OrgPlantCustomDomainDependents(ctx, repo.OrgPlantCustomDomainDependentsParams{
		OrgID: constants.DemoOrganizationID, ProjectID: uuid.MustParse(DefaultSpec().ProjectID()),
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, planted, "reseed must remove custom-domain dependents")

	milestoneCount, err = demoseedtest.CountReseedSafetyProjectMilestones(
		ctx, db, constants.DemoOrganizationID, DefaultSpec().ProjectID(),
	)
	require.NoError(t, err)
	require.Equal(t, 1, milestoneCount,
		"demo tamper fixture must plant one project-scoped onboarding milestone")

	// Second real seed run, as the deployed CronJob runs it: fresh stores with
	// empty caches that open the existing key as their own identity and can
	// create nothing.
	require.NoError(t, runAt(ctx, logger, db, ch, blob, existingKeyEncryption(t, db, keys), testAssistantIssuerURL, testServerURL, DefaultSpec(), seedNow))
	requireSeededValuesOpen(ctx, t, db, existingKeyEncryption(t, db, keys))
	require.Equal(t, wrapsAfter1, listDataKeyWraps(ctx, t, db, constants.DemoOrganizationID, demoConfig.KekExternalKeyID),
		"the reseed rewrapped or replaced the demo organization's data keys")

	pgAfter2, err := demoseedtest.SnapshotPostgres(ctx, db)
	require.NoError(t, err)
	chAfter2, err := demoseedtest.SnapshotClickHouse(ctx, ch, constants.DemoOrganizationID, demoProjects)
	require.NoError(t, err)

	requirePostgresRowsPreserved(t, pgBefore, pgAfter2)
	otherTargets, err := agentrepo.New(db).ListAIScanTargets(ctx, otherTenantSpec.OrgID)
	require.NoError(t, err)
	var unlinked bool
	for _, target := range otherTargets {
		if target.ID == "cursor" {
			unlinked = !target.AiProductID.Valid
		}
	}
	require.True(t, unlinked, "demo seeding linked another tenant's built-in decision")
	milestoneCount, err = demoseedtest.CountReseedSafetyProjectMilestones(
		ctx, db, otherTenantSpec.OrgID, otherTenantSpec.ProjectID(),
	)
	require.NoError(t, err)
	require.Equal(t, 1, milestoneCount,
		"demo reseed modified or deleted another tenant's onboarding milestone")
	milestoneCount, err = demoseedtest.CountReseedSafetyProjectMilestones(
		ctx, db, constants.DemoOrganizationID, DefaultSpec().ProjectID(),
	)
	require.NoError(t, err)
	require.Zero(t, milestoneCount,
		"demo reseed did not clean up the project-scoped onboarding milestone")
	requireNoLeakIntoOtherTenants(t, addedRows(pgBefore, pgAfter2), fixtureUUIDs)
	requireClickHouseOutsideUnchanged(t, chBefore, chAfter2)

	// A reseed reuses the tenant's organization key, data keys and
	// transitions: the daily rerun must never mint another KMS key.
	for _, table := range []string{"organization_encryption_configs", "data_encryption_keys", "managed_encryption_keys", "external_keys", "gcp_kms_keys", "organization_encryption_transitions"} {
		require.Equal(t, pgAfter1[table], pgAfter2[table],
			"postgres table %s: the reseed created or changed organization keys or transitions", table)
	}

	// Idempotence + cleanup: every Postgres table holds exactly as many rows
	// as after the first run (the tampered chat included would be +1).
	for table, hashes := range pgAfter1 {
		require.Equal(t, totalRows(hashes), totalRows(pgAfter2[table]),
			"postgres table %s: row count changed between seed runs — reseed is not cleaning up or not idempotent", table)
	}
	for table := range pgAfter2 {
		_, ok := pgAfter1[table]
		require.True(t, ok, "postgres table %s appeared between seed runs", table)
	}

	// Plain MergeTree targets have stable counts. Summary row counts can
	// change when now()-relative timestamps cross UTC day boundaries.
	// Meter cleanup is checked by the seed's delivery-total postflight;
	// all tables retain the tenant-isolation checks above.
	for table, s1 := range chAfter1 {
		s2 := chAfter2[table]
		if isPlainMergeTree(s1.Engine) {
			require.Equal(t, s1.DemoCount, s2.DemoCount,
				"clickhouse table %s: demo row count changed between seed runs — reseed is not cleaning up or not idempotent", table)
		}
	}
}

// isPlainMergeTree reports whether the engine stores rows verbatim (including
// the Replicated variant), as opposed to the Summing/Aggregating/Replacing/
// Collapsing family members that merge same-key rows and so cannot promise
// stable row counts.
func isPlainMergeTree(engine string) bool {
	return engine == "MergeTree" || engine == "ReplicatedMergeTree"
}

func requirePostgresRowsPreserved(t *testing.T, before, after demoseedtest.PostgresSnapshot) {
	t.Helper()

	for table, hashes := range before {
		for hash, n := range hashes {
			require.GreaterOrEqual(t, after[table][hash], n,
				"postgres table %s: a pre-existing row of another tenant was modified or deleted by the demo seed", table)
		}
	}
}

func requireClickHouseOutsideUnchanged(t *testing.T, before, after map[string]demoseedtest.ClickHouseTableState) {
	t.Helper()

	for table, b := range before {
		a := after[table]
		require.Equal(t, b.OutsideCount, a.OutsideCount,
			"clickhouse table %s: non-demo row count changed — the demo seed touched another tenant's rows", table)
		require.Equal(t, b.OutsideHash, a.OutsideHash,
			"clickhouse table %s: non-demo row content changed — the demo seed touched another tenant's rows", table)
	}
}

// addedRows returns, per table, the rows present in after beyond their
// occurrence count in before.
func addedRows(before, after demoseedtest.PostgresSnapshot) map[string][]string {
	added := map[string][]string{}
	for table, rows := range after {
		for row, n := range rows {
			if extra := n - before[table][row]; extra > 0 {
				added[table] = append(added[table], row)
			}
		}
	}
	return added
}

var uuidRe = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func collectUUIDs(rowsByTable map[string][]string) map[string]bool {
	uuids := map[string]bool{}
	for _, rows := range rowsByTable {
		for _, row := range rows {
			for _, u := range uuidRe.FindAllString(row, -1) {
				uuids[u] = true
			}
		}
	}
	return uuids
}

// requireNoLeakIntoOtherTenants asserts that no row the seed run added
// references the fixture tenant — neither by its marker identifiers (org id,
// user ids, emails, ...) nor by any uuid that appears in the fixture's rows
// (project ids, chat ids, foreign keys). Together with the preserved-rows
// check this proves the seed neither rewrites other tenants' rows nor attaches
// new rows to them.
func requireNoLeakIntoOtherTenants(t *testing.T, added map[string][]string, fixtureUUIDs map[string]bool) {
	t.Helper()

	for table, rows := range added {
		for _, row := range rows {
			for _, id := range otherTenantSpec.Identifiers() {
				require.NotContains(t, row, id,
					"postgres table %s: a row added by the demo seed references the other tenant's identifier %q: %s", table, id, row)
			}
			for _, u := range uuidRe.FindAllString(row, -1) {
				require.False(t, fixtureUUIDs[u],
					"postgres table %s: a row added by the demo seed references the other tenant's id %s: %s", table, u, row)
			}
		}
	}
}

func totalRows(hashes map[string]int) int {
	n := 0
	for _, c := range hashes {
		n += c
	}
	return n
}
