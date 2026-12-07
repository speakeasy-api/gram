package cimdcandidates

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/aivendors/cimdcandidates/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
)

const (
	// BackfillSeedName identifies the one-time startup backfill.
	BackfillSeedName = "cimd-client-candidates"

	// BackfillSeedVersion changes only when the backfill semantics change.
	BackfillSeedVersion = "2026-12-03-v1"

	// BackfillSeedTimeout bounds one backfill attempt. A run reads each live
	// CIMD client with a session on an open or reporting issuer once, in pages
	// of backfillClientPage rows at about five statements a page, so this
	// leaves room for a few hundred thousand rows. A retry repeats the whole
	// scan, which is safe because every write is an idempotent upsert.
	BackfillSeedTimeout = 15 * time.Minute

	// backfillIssuerPage is how many issuers one page reads.
	backfillIssuerPage = 500

	// backfillClientPage bounds the client rows one statement reads and one
	// upsert writes, so each statement stays small however many clients a
	// page of issuers holds.
	backfillClientPage = 1000

	// backfillMaxHeld bounds the rows held back for the final attach pass. They
	// come only from issuers at their cap, and 10,000 rows of at most ~2 KiB
	// URLs stay within tens of MiB; issuers with rows past it are reread at
	// the end instead.
	backfillMaxHeld = 10_000
)

// BackfillCounts reports what one backfill run did.
type BackfillCounts struct {
	// Scanned is the number of live CIMD client rows read on issuers whose
	// mode admits uncovered clients.
	Scanned int64

	// Recorded is the number of sightings written, new or bumped.
	Recorded int64

	// Skipped is the number of uncovered rows not recorded because their
	// issuer is at its pending cap.
	Skipped int64
}

// Backfill records candidates and sightings for the CIMD client rows issuers
// already hold, by the same rule as sign-in. Only clients holding a live
// session count, since live recording waits for a completed token exchange; a
// client fetched by an /authorize that never finished is skipped, and its
// sightings are dated by the sign-ins behind those sessions. A URL counts as
// covered when the database catalog or the built-in one covers it, so a deploy whose catalog
// seed has not run yet does not record its new documents as pending.
// assistantOrigin is the deployment's outbound origin; nil matches assistant
// documents on any origin.
//
// It only upserts, keeping existing decisions, the earliest first sighting and
// the latest last sighting, so it is safe to repeat and to run beside live
// recording.
//
// Rows an issuer at its cap cannot use to create a URL are held back and,
// after every page has run, attached to whichever of those URLs another
// issuer created, so one run converges and a second run changes nothing. Past
// the held-row bound, those issuers' rows are reread page by page instead.
func Backfill(ctx context.Context, logger *slog.Logger, db *pgxpool.Pool, catalog *aivendors.Snapshot, assistantOrigin *url.URL) (BackfillCounts, error) {
	return backfill(ctx, logger, db, catalog, assistantOrigin, backfillIssuerPage, backfillClientPage, backfillMaxHeld)
}

// backfill is Backfill with its page sizes and held-row bound as parameters,
// so tests can cross those limits with a handful of rows.
func backfill(ctx context.Context, logger *slog.Logger, db *pgxpool.Pool, catalog *aivendors.Snapshot, assistantOrigin *url.URL, issuerPage, clientPage int32, maxHeld int) (BackfillCounts, error) {
	counts := BackfillCounts{Scanned: 0, Recorded: 0, Skipped: 0}
	compiled := aivendors.CompiledSnapshot()
	q := repo.New(db)
	var deferred []repo.ListCIMDClientsForBackfillRow
	overflow := make(map[uuid.UUID]struct{})
	after := uuid.Nil
	for {
		issuers, err := q.ListIssuersForBackfill(ctx, repo.ListIssuersForBackfillParams{AfterID: after, PageSize: issuerPage})
		if err != nil {
			return counts, fmt.Errorf("list issuers for cimd candidate backfill: %w", err)
		}
		if len(issuers) == 0 {
			break
		}
		after = issuers[len(issuers)-1].ID

		var ids []uuid.UUID
		for _, iss := range issuers {
			mode, _ := admission.ResolveMode(iss.ClientIDMetadataAdmissionMode.String, iss.ClientIDMetadataAdmissionMode.Valid)
			if admitsUncovered(mode) {
				ids = append(ids, iss.ID)
			}
		}
		if len(ids) == 0 {
			continue
		}

		pending, err := q.CountPendingSightingsByIssuer(ctx, ids)
		if err != nil {
			return counts, fmt.Errorf("count pending cimd candidate sightings: %w", err)
		}
		budget := make(map[uuid.UUID]int64, len(ids))
		for _, id := range ids {
			budget[id] = MaxPendingPerIssuer
		}
		for _, p := range pending {
			budget[p.UserSessionIssuerID] = MaxPendingPerIssuer - p.Pending
		}

		afterIssuer, afterClient := uuid.Nil, uuid.Nil
		for {
			clients, err := q.ListCIMDClientsForBackfill(ctx, repo.ListCIMDClientsForBackfillParams{
				UserSessionIssuerIds: ids,
				AfterIssuerID:        afterIssuer,
				AfterID:              afterClient,
				PageSize:             clientPage,
			})
			if err != nil {
				return counts, fmt.Errorf("list cimd clients for candidate backfill: %w", err)
			}
			if len(clients) == 0 {
				break
			}
			last := clients[len(clients)-1]
			afterIssuer, afterClient = last.UserSessionIssuerID, last.ID
			counts.Scanned += int64(len(clients))

			uncovered := uncoveredRows(catalog, compiled, assistantOrigin, clients)
			include, held, err := planBatch(ctx, q, uncovered, budget)
			if err != nil {
				return counts, err
			}
			for _, c := range held {
				if len(deferred) < maxHeld {
					deferred = append(deferred, c)
					continue
				}
				if len(overflow) == 0 {
					logger.WarnContext(ctx, "cimd client candidate backfill holds its maximum of capped rows; rescanning their issuers at the end")
				}
				overflow[c.UserSessionIssuerID] = struct{}{}
				counts.Skipped++
			}
			n, err := writeBatch(ctx, q, include)
			if err != nil {
				return counts, err
			}
			counts.Recorded += n
			if len(clients) < int(clientPage) {
				break
			}
		}
		logger.InfoContext(ctx, "cimd client candidate backfill progress",
			attr.SlogCIMDCandidateRowsScanned(counts.Scanned),
			attr.SlogCIMDCandidateSightingsRecorded(counts.Recorded),
			attr.SlogCIMDCandidateRowsSkipped(counts.Skipped),
			attr.SlogCIMDCandidateRowsHeld(int64(len(deferred))),
		)
	}

	for start := 0; start < len(deferred); start += int(clientPage) {
		chunk := deferred[start:min(start+int(clientPage), len(deferred))]
		existing, err := existingCandidates(ctx, q, chunk)
		if err != nil {
			return counts, err
		}
		var attach []repo.ListCIMDClientsForBackfillRow
		for _, c := range chunk {
			if _, ok := existing[c.Url]; ok {
				attach = append(attach, c)
			} else {
				counts.Skipped++
			}
		}
		n, err := writeBatch(ctx, q, attach)
		if err != nil {
			return counts, err
		}
		counts.Recorded += n
	}

	if len(overflow) > 0 {
		if err := attachOverflow(ctx, q, catalog, compiled, assistantOrigin, overflow, issuerPage, clientPage, &counts); err != nil {
			return counts, err
		}
	}

	logger.InfoContext(ctx, "cimd client candidate backfill applied",
		attr.SlogCIMDCandidateRowsScanned(counts.Scanned),
		attr.SlogCIMDCandidateSightingsRecorded(counts.Recorded),
		attr.SlogCIMDCandidateRowsSkipped(counts.Skipped),
	)
	return counts, nil
}

func uncoveredRows(catalog, compiled *aivendors.Snapshot, assistantOrigin *url.URL, clients []repo.ListCIMDClientsForBackfillRow) []repo.ListCIMDClientsForBackfillRow {
	var uncovered []repo.ListCIMDClientsForBackfillRow
	for _, c := range clients {
		if Recordable(catalog, admission.ModeOpen, assistantOrigin, c.Url) && Recordable(compiled, admission.ModeOpen, assistantOrigin, c.Url) {
			uncovered = append(uncovered, c)
		}
	}
	return uncovered
}

// attachOverflow rereads the clients of issuers whose held rows passed the
// bound, page by page, and attaches each row whose URL is now a candidate,
// merging its timestamps into a sighting a live write already made. It never
// creates a candidate.
func attachOverflow(ctx context.Context, q *repo.Queries, catalog, compiled *aivendors.Snapshot, assistantOrigin *url.URL, overflow map[uuid.UUID]struct{}, issuerPage, clientPage int32, counts *BackfillCounts) error {
	ids := slices.SortedFunc(maps.Keys(overflow), func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	for start := 0; start < len(ids); start += int(issuerPage) {
		chunk := ids[start:min(start+int(issuerPage), len(ids))]
		afterIssuer, afterClient := uuid.Nil, uuid.Nil
		for {
			clients, err := q.ListCIMDClientsForBackfill(ctx, repo.ListCIMDClientsForBackfillParams{
				UserSessionIssuerIds: chunk,
				AfterIssuerID:        afterIssuer,
				AfterID:              afterClient,
				PageSize:             clientPage,
			})
			if err != nil {
				return fmt.Errorf("list cimd clients for candidate backfill: %w", err)
			}
			if len(clients) == 0 {
				break
			}
			last := clients[len(clients)-1]
			afterIssuer, afterClient = last.UserSessionIssuerID, last.ID

			uncovered := uncoveredRows(catalog, compiled, assistantOrigin, clients)
			var attach, refresh []repo.ListCIMDClientsForBackfillRow
			if len(uncovered) > 0 {
				existing, err := existingCandidates(ctx, q, uncovered)
				if err != nil {
					return err
				}
				sighted, err := existingSightings(ctx, q, uncovered)
				if err != nil {
					return err
				}
				for _, c := range uncovered {
					if _, ok := existing[c.Url]; !ok {
						continue
					}
					if sighted[sightingKey{url: c.Url, issuerID: c.UserSessionIssuerID}] {
						refresh = append(refresh, c)
					} else {
						attach = append(attach, c)
					}
				}
			}
			n, err := writeBatch(ctx, q, attach)
			if err != nil {
				return err
			}
			counts.Recorded += n
			// Rewriting an existing sighting only merges timestamps, so it is not counted.
			if _, err := writeBatch(ctx, q, refresh); err != nil {
				return err
			}
			counts.Skipped = max(0, counts.Skipped-int64(len(attach)))
			if len(clients) < int(clientPage) {
				break
			}
		}
	}
	return nil
}

type sightingKey struct {
	url      string
	issuerID uuid.UUID
}

// existingSightings marks the rows' (URL, issuer) pairs that already have a sighting.
func existingSightings(ctx context.Context, q *repo.Queries, rows []repo.ListCIMDClientsForBackfillRow) (map[sightingKey]bool, error) {
	urls := make([]string, 0, len(rows))
	issuers := make([]uuid.UUID, 0, len(rows))
	for _, c := range rows {
		urls = append(urls, c.Url)
		issuers = append(issuers, c.UserSessionIssuerID)
	}
	found, err := q.ListSightingsForBackfill(ctx, repo.ListSightingsForBackfillParams{Urls: urls, UserSessionIssuerIds: issuers})
	if err != nil {
		return nil, fmt.Errorf("list cimd candidate sightings: %w", err)
	}
	sighted := make(map[sightingKey]bool, len(found))
	for _, s := range found {
		sighted[sightingKey{url: s.Url, issuerID: s.UserSessionIssuerID}] = true
	}
	return sighted, nil
}

// planBatch splits uncovered rows into those to write now and those held back
// because their issuer is out of budget for a URL that is not a candidate yet.
//
// Every new pending sighting spends one unit of its issuer's budget, whether
// it creates the URL or joins a pending candidate, matching the pending count
// the live cap reads. Joins to URLs that already exist go first, and creating
// a URL joins every row of it at once, so an issuer cannot join its way past
// the cap and then still create a URL. A join to an existing URL is never held
// back.
func planBatch(ctx context.Context, q *repo.Queries, rows []repo.ListCIMDClientsForBackfillRow, budget map[uuid.UUID]int64) (include, held []repo.ListCIMDClientsForBackfillRow, err error) {
	if len(rows) == 0 {
		return nil, nil, nil
	}
	status, err := existingCandidates(ctx, q, rows)
	if err != nil {
		return nil, nil, err
	}
	sighted, err := existingSightings(ctx, q, rows)
	if err != nil {
		return nil, nil, err
	}

	join := func(c repo.ListCIMDClientsForBackfillRow) {
		key := sightingKey{url: c.Url, issuerID: c.UserSessionIssuerID}
		if status[c.Url] == string(StatusPending) && !sighted[key] {
			budget[c.UserSessionIssuerID]--
		}
		sighted[key] = true
		include = append(include, c)
	}

	done := make([]bool, len(rows))
	byURL := make(map[string][]int)
	for i, c := range rows {
		if _, ok := status[c.Url]; ok {
			join(c)
			done[i] = true
		} else {
			byURL[c.Url] = append(byURL[c.Url], i)
		}
	}
	for i, c := range rows {
		if done[i] || budget[c.UserSessionIssuerID] <= 0 {
			continue
		}
		status[c.Url] = string(StatusPending)
		for _, j := range byURL[c.Url] {
			join(rows[j])
			done[j] = true
		}
	}
	for i, c := range rows {
		if !done[i] {
			held = append(held, c)
		}
	}
	return include, held, nil
}

// existingCandidates maps the rows' URLs that are candidates to their status.
func existingCandidates(ctx context.Context, q *repo.Queries, rows []repo.ListCIMDClientsForBackfillRow) (map[string]string, error) {
	urls := make([]string, 0, len(rows))
	for _, c := range rows {
		urls = append(urls, c.Url)
	}
	found, err := q.ListExistingCandidates(ctx, urls)
	if err != nil {
		return nil, fmt.Errorf("list existing cimd candidates: %w", err)
	}
	status := make(map[string]string, len(found))
	for _, f := range found {
		status[f.Url] = f.Status
	}
	return status, nil
}

func writeBatch(ctx context.Context, q *repo.Queries, rows []repo.ListCIMDClientsForBackfillRow) (int64, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	batch := repo.BackfillSightingsParams{Urls: nil, ClientNames: nil, FirstSeenAts: nil, LastSeenAts: nil, UserSessionIssuerIds: nil}
	for _, c := range rows {
		batch.Urls = append(batch.Urls, c.Url)
		batch.ClientNames = append(batch.ClientNames, c.ClientName)
		batch.FirstSeenAts = append(batch.FirstSeenAts, c.FirstSeenAt)
		batch.LastSeenAts = append(batch.LastSeenAts, c.LastSeenAt)
		batch.UserSessionIssuerIds = append(batch.UserSessionIssuerIds, c.UserSessionIssuerID)
	}
	n, err := q.BackfillSightings(ctx, batch)
	if err != nil {
		return 0, fmt.Errorf("write cimd candidate backfill batch: %w", err)
	}
	return n, nil
}
