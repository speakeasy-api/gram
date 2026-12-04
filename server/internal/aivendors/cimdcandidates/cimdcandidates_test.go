package cimdcandidates_test

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/aivendors/cimdcandidates"
	"github.com/speakeasy-api/gram/server/internal/aivendors/cimdcandidates/repo"
	"github.com/speakeasy-api/gram/server/internal/assistants"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

const (
	uncoveredURL       = "https://new-client.example.test/oauth/client.json"
	exactURL           = "https://known.example.test/oauth/client.json"
	patternURL         = "https://connectors.example.test/oauth/tenant-a/client.json"
	disabledExactURL   = "https://retired.example.test/oauth/client.json"
	disabledPatternURL = "https://paused.example.test/oauth/tenant-b/client.json"
)

func testCatalog() *aivendors.Snapshot {
	return aivendors.NewSnapshot([]aivendors.Product{
		{ID: "known", VendorKey: "known", Documents: []aivendors.Document{{URL: exactURL, Enabled: true}}},
		{ID: "connectors", VendorKey: "connectors", Documents: []aivendors.Document{{URL: "https://connectors.example.test/oauth/*/client.json", Enabled: true, Pattern: true}}},
		{ID: "retired", VendorKey: "retired", Documents: []aivendors.Document{{URL: disabledExactURL, Enabled: false}}},
		{ID: "paused", VendorKey: "paused", Documents: []aivendors.Document{{URL: "https://paused.example.test/oauth/*/client.json", Enabled: false, Pattern: true}}},
	})
}

func testOrigin(t *testing.T) *url.URL {
	t.Helper()
	origin, err := url.Parse("https://app.example.test")
	require.NoError(t, err)
	return origin
}

// compiledURL is an exact, enabled document of the built-in catalog.
func compiledURL(t *testing.T) string {
	t.Helper()
	for _, p := range aivendors.CompiledSnapshot().Catalog() {
		if p.Enabled && !p.IsPattern() {
			return p.URL
		}
	}
	t.Fatal("built-in catalog has no exact document")
	return ""
}

// newRecorder returns a recorder over conn and a reader for its write counter.
func newRecorder(t *testing.T, conn *pgxpool.Pool) (*cimdcandidates.Recorder, *sdkmetric.ManualReader) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	return cimdcandidates.NewRecorder(conn, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), nil), reader
}

// writeOutcomes reads cimd.candidates.writes back by outcome.
func writeOutcomes(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "cimd.candidates.writes" {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, dp := range sum.DataPoints {
				v, _ := dp.Attributes.Value(attr.CIMDCandidateOutcomeKey)
				out[v.AsString()] += dp.Value
			}
		}
	}
	return out
}

func TestRecordable(t *testing.T) {
	t.Parallel()

	catalog := testCatalog()
	origin := testOrigin(t)
	assistantDoc := assistants.AssistantClientMetadataDocumentURL(origin, uuid.New())
	foreignAssistantPath := "https://elsewhere.example.test/.well-known/oauth-client/assistants/" + uuid.NewString()
	cases := []struct {
		name     string
		mode     admission.Mode
		origin   *url.URL
		clientID string
		want     bool
	}{
		{name: "open uncovered", mode: admission.ModeOpen, origin: origin, clientID: uncoveredURL, want: true},
		{name: "reporting uncovered", mode: admission.ModeReporting, origin: origin, clientID: uncoveredURL, want: true},
		{name: "presets uncovered", mode: admission.ModePresets, origin: origin, clientID: uncoveredURL, want: false},
		{name: "disabled uncovered", mode: admission.ModeDisabled, origin: origin, clientID: uncoveredURL, want: false},
		{name: "open exact", mode: admission.ModeOpen, origin: origin, clientID: exactURL, want: false},
		{name: "open pattern", mode: admission.ModeOpen, origin: origin, clientID: patternURL, want: false},
		{name: "open disabled exact", mode: admission.ModeOpen, origin: origin, clientID: disabledExactURL, want: false},
		{name: "open disabled pattern", mode: admission.ModeOpen, origin: origin, clientID: disabledPatternURL, want: false},
		{name: "reporting exact", mode: admission.ModeReporting, origin: origin, clientID: exactURL, want: false},
		{name: "assistant document on the deployment origin", mode: admission.ModeOpen, origin: origin, clientID: assistantDoc, want: false},
		{name: "assistant path on another origin", mode: admission.ModeOpen, origin: origin, clientID: foreignAssistantPath, want: true},
		{name: "assistant path on any origin without one", mode: admission.ModeOpen, origin: nil, clientID: foreignAssistantPath, want: false},
		{name: "assistant path with extra segment", mode: admission.ModeOpen, origin: origin, clientID: assistantDoc + "/x", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, cimdcandidates.Recordable(catalog, tc.mode, tc.origin, tc.clientID))
		})
	}
}

func TestRecorder_NewClientOnceWithSightingPerIssuer(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_record")
	first := seedIssuer(t, conn, "first", admission.ModeOpen)
	second := seedIssuer(t, conn, "second", admission.ModeOpen)
	recorder, reader := newRecorder(t, conn)
	logger := testenv.NewLogger(t)

	recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "New Client", UserSessionIssuerID: first.id})
	recorder.Wait()
	recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "New Client", UserSessionIssuerID: first.id})
	recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "New Client", UserSessionIssuerID: second.id})
	recorder.Wait()

	candidates, err := testrepo.New(conn).ListCimdClientCandidatesFixture(ctx)
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.Equal(t, uncoveredURL, candidates[0].Url)
	require.Equal(t, "New Client", candidates[0].ClientName.String)
	require.Equal(t, string(cimdcandidates.StatusPending), candidates[0].Status)

	sightings, err := testrepo.New(conn).ListCimdClientCandidateSightingsFixture(ctx)
	require.NoError(t, err)
	require.Len(t, sightings, 2)
	issuers := []uuid.UUID{sightings[0].UserSessionIssuerID, sightings[1].UserSessionIssuerID}
	require.ElementsMatch(t, []uuid.UUID{first.id, second.id}, issuers)
	for _, s := range sightings {
		require.Equal(t, testOrgID, s.OrganizationID.String, "the sighting carries the issuer's organization")
	}
	require.Equal(t, map[string]int64{"recorded": 2}, writeOutcomes(t, reader), "the repeat in one process is skipped")
}

func TestRecorder_DecidedCandidateOnlyBumps(t *testing.T) {
	t.Parallel()

	for _, status := range []cimdcandidates.Status{cimdcandidates.StatusDismissed, cimdcandidates.StatusCustomerSpecific, cimdcandidates.StatusApproved} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			conn := newTestDB(t, "cimd_candidates_decided_"+string(status))
			first := seedIssuer(t, conn, "first", admission.ModeOpen)
			second := seedIssuer(t, conn, "second", admission.ModeOpen)
			logger := testenv.NewLogger(t)

			original, _ := newRecorder(t, conn)
			original.Record(ctx, logger, cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "Original", UserSessionIssuerID: first.id})
			original.Wait()
			require.NoError(t, testrepo.New(conn).SetCimdClientCandidateStatusFixture(ctx, testrepo.SetCimdClientCandidateStatusFixtureParams{Status: string(status), Url: uncoveredURL}))
			before, err := testrepo.New(conn).ListCimdClientCandidatesFixture(ctx)
			require.NoError(t, err)

			// A fresh recorder stands in for another process.
			other, _ := newRecorder(t, conn)
			other.Record(ctx, logger, cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "Renamed", UserSessionIssuerID: first.id})
			other.Record(ctx, logger, cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "Renamed", UserSessionIssuerID: second.id})
			other.Wait()

			after, err := testrepo.New(conn).ListCimdClientCandidatesFixture(ctx)
			require.NoError(t, err)
			require.Len(t, after, 1)
			require.Equal(t, string(status), after[0].Status, "a decision never returns to pending")
			require.Equal(t, "Original", after[0].ClientName.String)
			require.Equal(t, before[0].FirstSeenAt, after[0].FirstSeenAt)
			require.True(t, after[0].LastSeenAt.Time.After(before[0].LastSeenAt.Time), "last_seen_at is bumped")

			sightings, err := testrepo.New(conn).ListCimdClientCandidateSightingsFixture(ctx)
			require.NoError(t, err)
			require.Len(t, sightings, 2, "a decided candidate still gains sightings")
		})
	}
}

// fillPendingCap gives issuer MaxPendingPerIssuer pending candidates.
func fillPendingCap(t *testing.T, conn *pgxpool.Pool, issuer testIssuer) {
	t.Helper()
	recorder, _ := newRecorder(t, conn)
	for i := range cimdcandidates.MaxPendingPerIssuer {
		recorder.Record(t.Context(), testenv.NewLogger(t), cimdcandidates.Sighting{URL: fmt.Sprintf("https://flood-%d.example.test/client.json", i), ClientName: "", UserSessionIssuerID: issuer.id})
		// Sequential, so the cap is exact rather than soft.
		recorder.Wait()
	}
}

func TestRecorder_PendingCapSkipsOnlyNewCandidates(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_cap")
	flooded := seedIssuer(t, conn, "flooded", admission.ModeOpen)
	other := seedIssuer(t, conn, "other", admission.ModeOpen)
	recorder, reader := newRecorder(t, conn)
	logger := testenv.NewLogger(t)

	recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "", UserSessionIssuerID: other.id})
	recorder.Wait()
	fillPendingCap(t, conn, flooded)
	recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: "https://flood-over.example.test/client.json", ClientName: "", UserSessionIssuerID: flooded.id})
	recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "", UserSessionIssuerID: flooded.id})
	recorder.Wait()

	candidates, err := testrepo.New(conn).ListCimdClientCandidatesFixture(ctx)
	require.NoError(t, err)
	require.Len(t, candidates, cimdcandidates.MaxPendingPerIssuer+1, "the URL past the cap is not created")
	for _, c := range candidates {
		require.NotEqual(t, "https://flood-over.example.test/client.json", c.Url)
	}

	sightings, err := testrepo.New(conn).ListCimdClientCandidateSightingsFixture(ctx)
	require.NoError(t, err)
	var flooderSawExisting bool
	for _, s := range sightings {
		if s.Url == uncoveredURL && s.UserSessionIssuerID == flooded.id {
			flooderSawExisting = true
		}
	}
	require.True(t, flooderSawExisting, "an existing candidate is still sighted past the cap")
	require.Equal(t, map[string]int64{"recorded": 2, "capped": 1}, writeOutcomes(t, reader))

	// The capped write was forgotten, so once another issuer creates the URL
	// the same recorder attaches the flooded issuer's sighting.
	overURL := "https://flood-over.example.test/client.json"
	recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: overURL, ClientName: "", UserSessionIssuerID: other.id})
	recorder.Wait()
	recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: overURL, ClientName: "", UserSessionIssuerID: flooded.id})
	recorder.Wait()
	sightings, err = testrepo.New(conn).ListCimdClientCandidateSightingsFixture(ctx)
	require.NoError(t, err)
	var reach []uuid.UUID
	for _, s := range sightings {
		if s.Url == overURL {
			reach = append(reach, s.UserSessionIssuerID)
		}
	}
	require.ElementsMatch(t, []uuid.UUID{other.id, flooded.id}, reach)
}

func TestRecordSighting_GoneIssuerWritesNothing(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_gone_issuer")
	issuer := seedIssuer(t, conn, "issuer", admission.ModeOpen)
	_, err := usersessionsrepo.New(conn).DeleteUserSessionIssuer(ctx, usersessionsrepo.DeleteUserSessionIssuerParams{ID: issuer.id, ProjectID: issuer.projectID})
	require.NoError(t, err)

	recorder, reader := newRecorder(t, conn)
	recorder.Record(ctx, testenv.NewLogger(t), cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "", UserSessionIssuerID: issuer.id})
	recorder.Wait()
	require.Equal(t, map[string]int64{"capped": 1}, writeOutcomes(t, reader))

	now := conv.ToPGTimestamptz(time.Now())
	n, err := repo.New(conn).BackfillSightings(ctx, repo.BackfillSightingsParams{
		Urls:                 []string{uncoveredURL},
		ClientNames:          []string{""},
		FirstSeenAts:         []pgtype.Timestamptz{now},
		LastSeenAts:          []pgtype.Timestamptz{now},
		UserSessionIssuerIds: []uuid.UUID{issuer.id},
	})
	require.NoError(t, err)
	require.Zero(t, n)

	candidates, err := testrepo.New(conn).ListCimdClientCandidatesFixture(ctx)
	require.NoError(t, err)
	require.Empty(t, candidates, "no candidate without a live issuer to sight it")
}

func TestRecordSighting_NameFollowsTheNewestObservation(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_name")
	issuer := seedIssuer(t, conn, "issuer", admission.ModeOpen)
	older := conv.ToPGTimestamptz(time.Now().Add(-time.Hour))
	newer := conv.ToPGTimestamptz(time.Now())
	record := func(clientURL, name string, seen pgtype.Timestamptz) {
		_, err := repo.New(conn).RecordSighting(ctx, repo.RecordSightingParams{
			Url:                 clientURL,
			ClientName:          conv.ToPGTextEmpty(name),
			FirstSeenAt:         seen,
			LastSeenAt:          seen,
			UserSessionIssuerID: issuer.id,
			MaxPendingPerIssuer: cimdcandidates.MaxPendingPerIssuer,
		})
		require.NoError(t, err)
	}
	backfill := func(clientURL, name string, seen pgtype.Timestamptz) {
		_, err := repo.New(conn).BackfillSightings(ctx, repo.BackfillSightingsParams{
			Urls:                 []string{clientURL},
			ClientNames:          []string{name},
			FirstSeenAts:         []pgtype.Timestamptz{seen},
			LastSeenAts:          []pgtype.Timestamptz{seen},
			UserSessionIssuerIds: []uuid.UUID{issuer.id},
		})
		require.NoError(t, err)
	}
	names := func() map[string]string {
		candidates, err := testrepo.New(conn).ListCimdClientCandidatesFixture(ctx)
		require.NoError(t, err)
		out := map[string]string{}
		for _, c := range candidates {
			out[c.Url] = c.ClientName.String
		}
		return out
	}

	const liveURL = "https://live.example.test/client.json"
	const backfillURL = "https://backfill.example.test/client.json"

	record(liveURL, "", newer)
	backfill(backfillURL, "", newer)
	record(liveURL, "Filled", older)
	backfill(backfillURL, "Filled", older)
	require.Equal(t, map[string]string{liveURL: "Filled", backfillURL: "Filled"}, names(), "a missing name is filled from any observation")

	record(liveURL, "Stale", older)
	backfill(backfillURL, "Stale", older)
	require.Equal(t, map[string]string{liveURL: "Filled", backfillURL: "Filled"}, names(), "an older observation does not replace a name")

	record(liveURL, "Current", newer)
	backfill(backfillURL, "Current", newer)
	require.Equal(t, map[string]string{liveURL: "Current", backfillURL: "Current"}, names(), "an observation as recent as the last sighting does")
}

// holdCandidateInsert inserts url in an open transaction, so any other insert
// of url blocks until the returned release rolls it back.
func holdCandidateInsert(t *testing.T, conn *pgxpool.Pool, candidateURL string) (release func()) {
	t.Helper()
	tx := testenv.BeginTx(t, t.Context(), conn)
	require.NoError(t, testrepo.New(tx).InsertCimdClientCandidateFixture(t.Context(), candidateURL))
	return func() { require.NoError(t, tx.Rollback(context.Background())) }
}

func TestRecorder_FailedWriteReleasesItsKey(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_failure")
	issuer := seedIssuer(t, conn, "issuer", admission.ModeOpen)
	recorder, reader := newRecorder(t, conn)
	logger := testenv.NewLogger(t)
	sighting := cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "", UserSessionIssuerID: issuer.id}

	release := holdCandidateInsert(t, conn, uncoveredURL)
	recorder.Record(ctx, logger, sighting)
	recorder.Wait()
	release()
	require.Equal(t, map[string]int64{"failed": 1}, writeOutcomes(t, reader), "the blocked write times out")

	recorder.Record(ctx, logger, sighting)
	recorder.Wait()
	require.Equal(t, map[string]int64{"failed": 1, "recorded": 1}, writeOutcomes(t, reader), "the same recorder retries")
	sightings, err := testrepo.New(conn).ListCimdClientCandidateSightingsFixture(ctx)
	require.NoError(t, err)
	require.Len(t, sightings, 1)
}

func TestRecorder_CloseWaitsForAdmittedWritesAndRejectsLaterOnes(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_close")
	issuer := seedIssuer(t, conn, "issuer", admission.ModeOpen)
	recorder, reader := newRecorder(t, conn)
	recorder.SetWriteTimeout(time.Minute)
	logger := testenv.NewLogger(t)

	hold := testenv.BeginTx(t, ctx, conn)
	require.NoError(t, testrepo.New(hold).InsertCimdClientCandidateFixture(ctx, uncoveredURL))
	recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "", UserSessionIssuerID: issuer.id})
	testenv.WaitForBackendsBlockedBy(t, ctx, conn, testenv.BackendPID(hold), 1)

	closed := make(chan struct{})
	go func() {
		recorder.Close()
		close(closed)
	}()
	require.Eventually(t, recorder.Closed, 10*time.Second, time.Millisecond)
	select {
	case <-closed:
		require.FailNow(t, "Close returned before the admitted write finished")
	default:
	}

	recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: "https://late.example.test/client.json", ClientName: "", UserSessionIssuerID: issuer.id})
	require.NoError(t, hold.Rollback(ctx))
	<-closed
	recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: "https://after.example.test/client.json", ClientName: "", UserSessionIssuerID: issuer.id})
	recorder.Wait()

	require.Equal(t, map[string]int64{"recorded": 1}, writeOutcomes(t, reader))
	candidates, err := testrepo.New(conn).ListCimdClientCandidatesFixture(ctx)
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.Equal(t, uncoveredURL, candidates[0].Url)
}

func TestRecorder_DropsWhenEverySlotIsBusy(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_dropped")
	issuer := seedIssuer(t, conn, "issuer", admission.ModeOpen)
	// The default pool holds max(4, NumCPU) connections, so on a small runner
	// writers would queue for a connection instead of blocking on the held
	// insert. A pool of its own gives every slot a connection, and a long write
	// timeout keeps blocked writes from expiring before they are observed.
	cfg := conn.Config()
	cfg.MaxConns = 12
	writers, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(writers.Close)
	recorder, reader := newRecorder(t, writers)
	recorder.SetWriteTimeout(time.Minute)
	logger := testenv.NewLogger(t)

	var blocked []testIssuer
	for i := range 8 {
		blocked = append(blocked, seedIssuer(t, conn, fmt.Sprintf("blocked-%d", i), admission.ModeOpen))
	}

	hold := testenv.BeginTx(t, ctx, conn)
	require.NoError(t, testrepo.New(hold).InsertCimdClientCandidateFixture(ctx, uncoveredURL))
	// Each write of a live issuer blocks on the held insert and keeps its slot.
	for _, b := range blocked {
		recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "", UserSessionIssuerID: b.id})
	}
	testenv.WaitForBackendsBlockedBy(t, ctx, conn, testenv.BackendPID(hold), 8)
	recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "", UserSessionIssuerID: issuer.id})
	require.Equal(t, int64(1), writeOutcomes(t, reader)["dropped"])
	require.NoError(t, hold.Rollback(ctx))
	recorder.Wait()

	recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "", UserSessionIssuerID: issuer.id})
	recorder.Wait()
	require.Equal(t, map[string]int64{"dropped": 1, "recorded": 9}, writeOutcomes(t, reader), "the eight blocked writes land, and the dropped key was released")
}

func TestBackfill(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_backfill")
	origin := testOrigin(t)
	open := seedIssuer(t, conn, "open", admission.ModeOpen)
	reporting := seedIssuer(t, conn, "reporting", admission.ModeReporting)
	presets := seedIssuer(t, conn, "presets", admission.ModePresets)
	retired := seedIssuer(t, conn, "retired", admission.ModeOpen)
	capped := seedIssuer(t, conn, "capped", admission.ModeOpen)
	logger := testenv.NewLogger(t)

	seed := func(issuer testIssuer, clientID string) usersessionsrepo.UserSessionClient {
		return seedClient(t, conn, issuer, clientID)
	}
	seed(open, uncoveredURL)
	seed(reporting, uncoveredURL)
	seed(open, exactURL)
	seed(open, patternURL)
	seed(open, disabledExactURL)
	seed(open, compiledURL(t))
	seed(open, assistants.AssistantClientMetadataDocumentURL(origin, uuid.New()))
	seed(presets, "https://presets-only.example.test/client.json")

	revoked := seed(open, "https://revoked.example.test/client.json")
	_, err := usersessionsrepo.New(conn).RevokeUserSessionClient(ctx, usersessionsrepo.RevokeUserSessionClientParams{ID: revoked.ID, ProjectID: open.projectID, OrganizationID: testOrgID})
	require.NoError(t, err)
	seed(retired, "https://retired-issuer.example.test/client.json")
	_, err = usersessionsrepo.New(conn).DeleteUserSessionIssuer(ctx, usersessionsrepo.DeleteUserSessionIssuerParams{ID: retired.id, ProjectID: retired.projectID})
	require.NoError(t, err)

	fillPendingCap(t, conn, capped)
	seed(capped, "https://over-cap.example.test/client.json")
	seed(capped, uncoveredURL)

	// Fetched by an /authorize that never reached a token exchange.
	seedClientWithoutSession(t, conn, open, "https://authorize-only.example.test/client.json")
	ended := seedClientWithoutSession(t, conn, reporting, "https://session-ended.example.test/client.json")
	seedSession(t, conn, ended.ID, sessionAt{created: time.Time{}, expires: time.Time{}, refreshExpires: time.Time{}, deleted: time.Now(), credential: uuid.Nil})

	counts, err := cimdcandidates.Backfill(ctx, logger, conn, testCatalog(), origin)
	require.NoError(t, err)
	// open: 6 live rows; reporting: 1; capped: 2. Presets, revoked, retired and
	// sessionless rows are not read.
	require.Equal(t, cimdcandidates.BackfillCounts{Scanned: 9, Recorded: 3, Skipped: 1}, counts)

	again, err := cimdcandidates.Backfill(ctx, logger, conn, testCatalog(), origin)
	require.NoError(t, err)
	require.Equal(t, counts, again)

	candidates, err := testrepo.New(conn).ListCimdClientCandidatesFixture(ctx)
	require.NoError(t, err)
	urls := make([]string, 0, len(candidates))
	for _, c := range candidates {
		urls = append(urls, c.Url)
	}
	require.Contains(t, urls, uncoveredURL)
	require.Len(t, urls, cimdcandidates.MaxPendingPerIssuer+1, "only the uncovered URL joins the cap filler")
	for _, c := range candidates {
		if c.Url == uncoveredURL {
			require.Equal(t, "Seeded", c.ClientName.String)
		}
	}

	sightings, err := testrepo.New(conn).ListCimdClientCandidateSightingsFixture(ctx)
	require.NoError(t, err)
	var reach []uuid.UUID
	for _, s := range sightings {
		if s.Url == uncoveredURL {
			reach = append(reach, s.UserSessionIssuerID)
		}
	}
	require.ElementsMatch(t, []uuid.UUID{open.id, reporting.id, capped.id}, reach, "an issuer at the cap still sights an existing candidate")
	for _, c := range candidates {
		require.NotContains(t, []string{"https://authorize-only.example.test/client.json", "https://session-ended.example.test/client.json"}, c.Url, "a client with no live session is not a candidate")
	}
}

// seedClient writes a live CIMD client row for issuer, with a live session as
// a completed token exchange leaves.
func seedClient(t *testing.T, conn *pgxpool.Pool, issuer testIssuer, clientID string) usersessionsrepo.UserSessionClient {
	t.Helper()
	row := seedClientWithoutSession(t, conn, issuer, clientID)
	seedSession(t, conn, row.ID, sessionAt{created: time.Time{}, expires: time.Time{}, refreshExpires: time.Time{}, deleted: time.Time{}, credential: uuid.Nil})
	return row
}

// sessionAt shapes a fixture session; zero values take the fixture defaults:
// created now, access live for an hour, refresh for a day, not deleted, and
// its own credential.
type sessionAt struct {
	created        time.Time
	expires        time.Time
	refreshExpires time.Time
	deleted        time.Time
	credential     uuid.UUID
}

func seedSession(t *testing.T, conn *pgxpool.Pool, clientRowID uuid.UUID, at sessionAt) uuid.UUID {
	t.Helper()
	ts := func(v time.Time) pgtype.Timestamptz {
		if v.IsZero() {
			return pgtype.Timestamptz{}
		}
		return conv.ToPGTimestamptz(v)
	}
	id, err := testrepo.New(conn).InsertUserSessionForClientFixture(t.Context(), testrepo.InsertUserSessionForClientFixtureParams{
		RefreshExpiresAt:    ts(at.refreshExpires),
		ExpiresAt:           ts(at.expires),
		CredentialID:        uuid.NullUUID{UUID: at.credential, Valid: at.credential != uuid.Nil},
		CreatedAt:           ts(at.created),
		DeletedAt:           ts(at.deleted),
		UserSessionClientID: clientRowID,
	})
	require.NoError(t, err)
	return id
}

// seedClientWithoutSession writes a live CIMD client row for issuer, as an
// /authorize fetch leaves before any token exchange.
func seedClientWithoutSession(t *testing.T, conn *pgxpool.Pool, issuer testIssuer, clientID string) usersessionsrepo.UserSessionClient {
	t.Helper()
	row, err := usersessionsrepo.New(conn).UpsertUserSessionClientFromCIMD(t.Context(), usersessionsrepo.UpsertUserSessionClientFromCIMDParams{
		UserSessionIssuerID:     issuer.id,
		ClientID:                clientID,
		ClientName:              "Seeded",
		RedirectUris:            []string{"http://127.0.0.1:33418/callback"},
		CacheTtlSeconds:         time.Hour.Seconds(),
		ClientIDMetadataEtag:    pgtype.Text{},
		TokenEndpointAuthMethod: "none",
		ClientJwks:              nil,
		ClientJwksUri:           pgtype.Text{},
	})
	require.NoError(t, err)
	return row
}

// candidateState is the candidates and sightings without their write times.
func candidateState(t *testing.T, conn *pgxpool.Pool) []string {
	t.Helper()
	candidates, err := testrepo.New(conn).ListCimdClientCandidatesFixture(t.Context())
	require.NoError(t, err)
	sightings, err := testrepo.New(conn).ListCimdClientCandidateSightingsFixture(t.Context())
	require.NoError(t, err)
	var out []string
	for _, c := range candidates {
		out = append(out, fmt.Sprintf("candidate %s %s %q %s %s", c.Url, c.Status, c.ClientName.String, c.FirstSeenAt.Time, c.LastSeenAt.Time))
	}
	for _, s := range sightings {
		out = append(out, fmt.Sprintf("sighting %s %s %s", s.Url, s.UserSessionIssuerID, s.LastSeenAt.Time))
	}
	return out
}

func TestBackfill_ConvergesAcrossPages(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_backfill_pages")
	logger := testenv.NewLogger(t)
	first := seedIssuer(t, conn, "first", admission.ModeOpen)
	second := seedIssuer(t, conn, "second", admission.ModeOpen)
	// Issuers page by id; the earlier one is at its cap.
	capped, creator := first, second
	if creator.id.String() < capped.id.String() {
		capped, creator = creator, capped
	}
	fillPendingCap(t, conn, capped)
	seedClient(t, conn, capped, uncoveredURL)
	seedClient(t, conn, creator, uncoveredURL)

	counts, err := cimdcandidates.BackfillWithLimits(ctx, logger, conn, testCatalog(), testOrigin(t), 1, 1, 10)
	require.NoError(t, err)
	require.Equal(t, cimdcandidates.BackfillCounts{Scanned: 2, Recorded: 2, Skipped: 0}, counts)
	after := candidateState(t, conn)
	require.Contains(t, after, fmt.Sprintf("sighting %s %s %s", uncoveredURL, capped.id, sightingTime(t, conn, uncoveredURL, capped.id)), "the capped issuer joins the URL a later page created")

	_, err = cimdcandidates.BackfillWithLimits(ctx, logger, conn, testCatalog(), testOrigin(t), 1, 1, 10)
	require.NoError(t, err)
	require.Equal(t, after, candidateState(t, conn), "a second run changes nothing")
}

// sightingTime is the last_seen_at of one sighting; it fails when absent.
func sightingTime(t *testing.T, conn *pgxpool.Pool, clientURL string, issuerID uuid.UUID) time.Time {
	t.Helper()
	sightings, err := testrepo.New(conn).ListCimdClientCandidateSightingsFixture(t.Context())
	require.NoError(t, err)
	for _, s := range sightings {
		if s.Url == clientURL && s.UserSessionIssuerID == issuerID {
			return s.LastSeenAt.Time
		}
	}
	t.Fatalf("no sighting of %s by %s", clientURL, issuerID)
	return time.Time{}
}

func TestBackfill_JoiningSpendsTheBudget(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_backfill_budget")
	logger := testenv.NewLogger(t)
	issuer := seedIssuer(t, conn, "issuer", admission.ModeOpen)
	other := seedIssuer(t, conn, "other", admission.ModeOpen)

	recorder, _ := newRecorder(t, conn)
	for i := range cimdcandidates.MaxPendingPerIssuer - 1 {
		recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: fmt.Sprintf("https://flood-%d.example.test/client.json", i), ClientName: "", UserSessionIssuerID: issuer.id})
		recorder.Wait()
	}
	recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "", UserSessionIssuerID: other.id})
	recorder.Wait()

	seedClient(t, conn, issuer, uncoveredURL)
	seedClient(t, conn, issuer, "https://one-too-many.example.test/client.json")

	counts, err := cimdcandidates.Backfill(ctx, logger, conn, testCatalog(), testOrigin(t))
	require.NoError(t, err)
	require.Equal(t, cimdcandidates.BackfillCounts{Scanned: 2, Recorded: 1, Skipped: 1}, counts, "joining the existing candidate spends the last unit of budget")
	sightingTime(t, conn, uncoveredURL, issuer.id)
}

func TestBackfill_JoiningANewURLSpendsTheBudgetFirst(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_backfill_new_join")
	logger := testenv.NewLogger(t)
	first := seedIssuer(t, conn, "first", admission.ModeOpen)
	second := seedIssuer(t, conn, "second", admission.ModeOpen)
	creator, joiner := first, second
	if joiner.id.String() < creator.id.String() {
		creator, joiner = joiner, creator
	}
	recorder, _ := newRecorder(t, conn)
	for i := range cimdcandidates.MaxPendingPerIssuer - 1 {
		recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: fmt.Sprintf("https://flood-%d.example.test/client.json", i), ClientName: "", UserSessionIssuerID: joiner.id})
		recorder.Wait()
	}
	privateURL := "https://private.example.test/client.json"
	seedClient(t, conn, creator, uncoveredURL)
	seedClient(t, conn, joiner, privateURL)
	seedClient(t, conn, joiner, uncoveredURL)

	counts, err := cimdcandidates.Backfill(ctx, logger, conn, testCatalog(), testOrigin(t))
	require.NoError(t, err)
	require.Equal(t, cimdcandidates.BackfillCounts{Scanned: 3, Recorded: 2, Skipped: 1}, counts, "joining the URL an earlier issuer created spends the joiner's last unit")
	sightings, err := testrepo.New(conn).ListCimdClientCandidateSightingsFixture(ctx)
	require.NoError(t, err)
	var pending int
	for _, s := range sightings {
		require.NotEqual(t, privateURL, s.Url)
		if s.UserSessionIssuerID == joiner.id {
			pending++
		}
	}
	require.Equal(t, cimdcandidates.MaxPendingPerIssuer, pending)
}

func TestBackfill_DatesSightingsFromSignIns(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_backfill_dates")
	issuer := seedIssuer(t, conn, "issuer", admission.ModeOpen)
	row := seedClientWithoutSession(t, conn, issuer, uncoveredURL)
	now := time.Now().Truncate(time.Microsecond)
	firstSignIn, secondSignIn := now.Add(-3*time.Hour), now.Add(-2*time.Hour)

	rotated := seedSession(t, conn, row.ID, sessionAt{created: firstSignIn, expires: time.Time{}, refreshExpires: time.Time{}, deleted: now.Add(-time.Hour), credential: uuid.Nil})
	seedSession(t, conn, row.ID, sessionAt{created: now.Add(-time.Hour), expires: time.Time{}, refreshExpires: time.Time{}, deleted: time.Time{}, credential: rotated})
	seedSession(t, conn, row.ID, sessionAt{created: secondSignIn, expires: time.Time{}, refreshExpires: time.Time{}, deleted: time.Time{}, credential: uuid.Nil})
	seedSession(t, conn, row.ID, sessionAt{created: now.Add(-30 * time.Minute), expires: now.Add(-time.Minute), refreshExpires: now.Add(-time.Minute), deleted: time.Time{}, credential: uuid.Nil})
	require.NoError(t, testrepo.New(conn).SetUserSessionClientCIMDFetchedAtFixture(ctx, testrepo.SetUserSessionClientCIMDFetchedAtFixtureParams{
		FetchedAt: conv.ToPGTimestamptz(now),
		ID:        row.ID,
	}))

	_, err := cimdcandidates.Backfill(ctx, testenv.NewLogger(t), conn, testCatalog(), testOrigin(t))
	require.NoError(t, err)

	candidates, err := testrepo.New(conn).ListCimdClientCandidatesFixture(ctx)
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.True(t, candidates[0].FirstSeenAt.Time.Equal(firstSignIn), "first seen is the sign-in a rotated session continues")
	require.True(t, candidates[0].LastSeenAt.Time.Equal(secondSignIn), "last seen ignores rotation, expired sessions and document fetches")
	require.True(t, sightingTime(t, conn, uncoveredURL, issuer.id).Equal(secondSignIn))
}

func TestBackfill_ReadsOnlyLiveSessions(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_backfill_live")
	issuer := seedIssuer(t, conn, "issuer", admission.ModeOpen)
	now := time.Now()
	expiredURL := "https://expired.example.test/client.json"
	refreshableURL := "https://refreshable.example.test/client.json"

	expired := seedClientWithoutSession(t, conn, issuer, expiredURL)
	seedSession(t, conn, expired.ID, sessionAt{created: time.Time{}, expires: now.Add(-time.Hour), refreshExpires: now.Add(-time.Minute), deleted: time.Time{}, credential: uuid.Nil})
	refreshable := seedClientWithoutSession(t, conn, issuer, refreshableURL)
	seedSession(t, conn, refreshable.ID, sessionAt{created: time.Time{}, expires: now.Add(-time.Hour), refreshExpires: now.Add(time.Hour), deleted: time.Time{}, credential: uuid.Nil})

	counts, err := cimdcandidates.Backfill(ctx, testenv.NewLogger(t), conn, testCatalog(), testOrigin(t))
	require.NoError(t, err)
	require.Equal(t, cimdcandidates.BackfillCounts{Scanned: 1, Recorded: 1, Skipped: 0}, counts)

	candidates, err := testrepo.New(conn).ListCimdClientCandidatesFixture(ctx)
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.Equal(t, refreshableURL, candidates[0].Url, "a past access deadline with a future refresh deadline is live; an expired session is not")
}

func TestBackfill_BoundsHeldRows(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_backfill_held")
	first := seedIssuer(t, conn, "first", admission.ModeOpen)
	second := seedIssuer(t, conn, "second", admission.ModeOpen)
	capped, creator := first, second
	if creator.id.String() < capped.id.String() {
		capped, creator = creator, capped
	}
	fillPendingCap(t, conn, capped)
	for i := range 3 {
		clientURL := fmt.Sprintf("https://held-%d.example.test/client.json", i)
		seedClient(t, conn, capped, clientURL)
		seedClient(t, conn, creator, clientURL)
	}
	seedClient(t, conn, capped, "https://held-only.example.test/client.json")

	counts, err := cimdcandidates.BackfillWithLimits(ctx, testenv.NewLogger(t), conn, testCatalog(), testOrigin(t), 1, 10, 1)
	require.NoError(t, err)
	require.Equal(t, cimdcandidates.BackfillCounts{Scanned: 7, Recorded: 6, Skipped: 1}, counts, "rows past the bound still attach to URLs a later issuer created")
	for i := range 3 {
		sightingTime(t, conn, fmt.Sprintf("https://held-%d.example.test/client.json", i), capped.id)
	}
}

func TestAttachOverflow_MergesIntoALiveSighting(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_overflow_live")
	issuer := seedIssuer(t, conn, "issuer", admission.ModeOpen)
	row := seedClientWithoutSession(t, conn, issuer, uncoveredURL)
	signedIn := time.Now().Add(-time.Hour).Truncate(time.Microsecond)
	seedSession(t, conn, row.ID, sessionAt{created: signedIn, expires: time.Time{}, refreshExpires: time.Time{}, deleted: time.Time{}, credential: uuid.Nil})
	recorder, _ := newRecorder(t, conn)
	recorder.Record(ctx, testenv.NewLogger(t), cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "", UserSessionIssuerID: issuer.id})
	recorder.Wait()

	counts, err := cimdcandidates.AttachOverflow(ctx, conn, testCatalog(), testOrigin(t), []uuid.UUID{issuer.id})
	require.NoError(t, err)
	require.Equal(t, cimdcandidates.BackfillCounts{Scanned: 0, Recorded: 0, Skipped: 0}, counts, "an existing sighting is not counted again")

	candidates, err := testrepo.New(conn).ListCimdClientCandidatesFixture(ctx)
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.True(t, candidates[0].FirstSeenAt.Time.Equal(signedIn), "first seen takes the older historical sign-in")
}

func TestListSightingsForBackfill_OnlyRequestedPairs(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_sightings_pairs")
	logger := testenv.NewLogger(t)
	x := seedIssuer(t, conn, "x", admission.ModeOpen)
	y := seedIssuer(t, conn, "y", admission.ModeOpen)
	urlA := "https://pair-a.example.test/client.json"
	urlB := "https://pair-b.example.test/client.json"
	recorder, _ := newRecorder(t, conn)
	for _, u := range []string{urlA, urlB} {
		for _, iss := range []testIssuer{x, y} {
			recorder.Record(ctx, logger, cimdcandidates.Sighting{URL: u, ClientName: "", UserSessionIssuerID: iss.id})
			recorder.Wait()
		}
	}

	rows, err := repo.New(conn).ListSightingsForBackfill(ctx, repo.ListSightingsForBackfillParams{
		Urls:                 []string{urlA, urlB},
		UserSessionIssuerIds: []uuid.UUID{x.id, y.id},
	})
	require.NoError(t, err)
	require.ElementsMatch(t, []repo.ListSightingsForBackfillRow{
		{Url: urlA, UserSessionIssuerID: x.id},
		{Url: urlB, UserSessionIssuerID: y.id},
	}, rows)
}

func TestBackfillSightings_NameComparesItsOwnObservation(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_backfill_name_time")
	stored := seedIssuer(t, conn, "stored", admission.ModeOpen)
	named := seedIssuer(t, conn, "named", admission.ModeOpen)
	unnamed := seedIssuer(t, conn, "unnamed", admission.ModeOpen)
	now := time.Now()

	_, err := repo.New(conn).RecordSighting(ctx, repo.RecordSightingParams{
		Url:                 uncoveredURL,
		ClientName:          conv.ToPGText("Current"),
		FirstSeenAt:         conv.ToPGTimestamptz(now.Add(-time.Hour)),
		LastSeenAt:          conv.ToPGTimestamptz(now.Add(-time.Hour)),
		UserSessionIssuerID: stored.id,
		MaxPendingPerIssuer: cimdcandidates.MaxPendingPerIssuer,
	})
	require.NoError(t, err)

	// The only name is older than the stored sighting; the newest row has none.
	_, err = repo.New(conn).BackfillSightings(ctx, repo.BackfillSightingsParams{
		Urls:                 []string{uncoveredURL, uncoveredURL},
		ClientNames:          []string{"Old", ""},
		FirstSeenAts:         []pgtype.Timestamptz{conv.ToPGTimestamptz(now.Add(-2 * time.Hour)), conv.ToPGTimestamptz(now)},
		LastSeenAts:          []pgtype.Timestamptz{conv.ToPGTimestamptz(now.Add(-2 * time.Hour)), conv.ToPGTimestamptz(now)},
		UserSessionIssuerIds: []uuid.UUID{named.id, unnamed.id},
	})
	require.NoError(t, err)

	candidates, err := testrepo.New(conn).ListCimdClientCandidatesFixture(ctx)
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.Equal(t, "Current", candidates[0].ClientName.String)
}

func TestRecordSighting_ProjectIssuerTakesItsProjectOrganization(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := newTestDB(t, "cimd_candidates_project_org")
	project, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{Name: "project", Slug: "project", OrganizationID: testOrgID})
	require.NoError(t, err)
	issuer, err := usersessionsrepo.New(conn).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:               project.ID,
		OrganizationID:          pgtype.Text{},
		Slug:                    "no-org",
		AuthnChallengeMode:      "interactive",
		SessionDuration:         pgtype.Interval{Microseconds: 3_600_000_000, Days: 0, Months: 0, Valid: true},
		AuthorizationServerMode: pgtype.Text{},
		UseAuthenticationHost:   pgtype.Bool{},
	})
	require.NoError(t, err)
	require.False(t, issuer.OrganizationID.Valid)

	recorder, _ := newRecorder(t, conn)
	recorder.Record(ctx, testenv.NewLogger(t), cimdcandidates.Sighting{URL: uncoveredURL, ClientName: "", UserSessionIssuerID: issuer.ID})
	recorder.Wait()
	now := conv.ToPGTimestamptz(time.Now())
	_, err = repo.New(conn).BackfillSightings(ctx, repo.BackfillSightingsParams{
		Urls:                 []string{exactURL},
		ClientNames:          []string{""},
		FirstSeenAts:         []pgtype.Timestamptz{now},
		LastSeenAts:          []pgtype.Timestamptz{now},
		UserSessionIssuerIds: []uuid.UUID{issuer.ID},
	})
	require.NoError(t, err)

	sightings, err := testrepo.New(conn).ListCimdClientCandidateSightingsFixture(ctx)
	require.NoError(t, err)
	require.Len(t, sightings, 2)
	for _, s := range sightings {
		require.Equal(t, testOrgID, s.OrganizationID.String)
	}
}
