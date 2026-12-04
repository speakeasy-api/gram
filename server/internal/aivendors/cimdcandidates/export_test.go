package cimdcandidates

import (
	"context"
	"log/slog"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/aivendors/cimdcandidates/repo"
)

// BackfillWithLimits runs the backfill with small pages and held-row bound.
func BackfillWithLimits(ctx context.Context, logger *slog.Logger, db *pgxpool.Pool, catalog *aivendors.Snapshot, assistantOrigin *url.URL, issuerPage, clientPage int32, maxHeld int) (BackfillCounts, error) {
	return backfill(ctx, logger, db, catalog, assistantOrigin, issuerPage, clientPage, maxHeld)
}

// Wait blocks until every write started so far has finished, without closing
// admission.
func (r *Recorder) Wait() { r.inflight.Wait() }

// SetWriteTimeout replaces the per-write timeout, so a test holding writes
// blocked is not raced by it.
func (r *Recorder) SetWriteTimeout(d time.Duration) { r.timeout = d }

// Closed reports whether Close has stopped admitting writes.
func (r *Recorder) Closed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

// AttachOverflow runs the backfill's reread of issuers past the held-row bound.
func AttachOverflow(ctx context.Context, db *pgxpool.Pool, catalog *aivendors.Snapshot, assistantOrigin *url.URL, issuerIDs []uuid.UUID) (BackfillCounts, error) {
	counts := BackfillCounts{Scanned: 0, Recorded: 0, Skipped: 0}
	overflow := make(map[uuid.UUID]struct{}, len(issuerIDs))
	for _, id := range issuerIDs {
		overflow[id] = struct{}{}
	}
	err := attachOverflow(ctx, repo.New(db), catalog, aivendors.CompiledSnapshot(), assistantOrigin, overflow, backfillIssuerPage, backfillClientPage, &counts)
	return counts, err
}
