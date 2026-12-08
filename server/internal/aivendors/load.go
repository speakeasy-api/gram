package aivendors

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/speakeasy-api/gram/server/internal/aivendors/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/o11y"
)

const (
	// RefreshInterval bounds catalog propagation without per-request database reads.
	RefreshInterval = time.Minute

	// loadTimeout bounds one poll so a stalled database does not stop future polls.
	loadTimeout = 10 * time.Second
)

// errRejected marks a catalog that was read but is empty or invalid.
var errRejected = errors.New("AI catalog rejected")

// errRemovedTruncated marks a load that dropped removed documents past the cap;
// blocks on them no longer apply, so it is logged as an error.
var errRemovedTruncated = errors.New("removed AI catalog documents exceed the cap")

// errSharedReportedName marks a clientInfo name another product already claims;
// the catalog still loads and attribution picks that product: an alias first,
// else the product with the lower id.
var errSharedReportedName = errors.New("AI catalog reported name shared by two products")

// logSkipped reports one skipped row, at error level when blocks stop applying.
func logSkipped(ctx context.Context, logger *slog.Logger, row error) {
	if errors.Is(row, errRemovedTruncated) {
		logger.ErrorContext(ctx, "skip AI catalog row", attr.SlogError(row))
		return
	}
	if errors.Is(row, errSharedReportedName) {
		logger.WarnContext(ctx, "AI catalog reported name shared by two products", attr.SlogError(row))
		return
	}
	logger.WarnContext(ctx, "skip AI catalog row", attr.SlogError(row))
}

// Load reads the catalog, falling back to the built-in one minus database removals when it is empty or invalid; only a failed read is an error.
func Load(ctx context.Context, db *pgxpool.Pool, logger *slog.Logger, validate func(*Snapshot) error) (*Snapshot, error) {
	snapshot, skipped, err := load(ctx, db, validate, maxRemovedDocuments)
	keys := make([]string, 0, len(skipped))
	for _, row := range skipped {
		logSkipped(ctx, logger, row)
		keys = append(keys, row.Error())
	}
	if errors.Is(err, errRejected) {
		logger.ErrorContext(ctx, "AI catalog rejected; serving the built-in catalog", attr.SlogError(err))
		if len(keys) > 0 && snapshot == CompiledSnapshot() {
			snapshot = builtInSnapshot(removals{products: nil, documents: nil})
		}
		err = nil
	}
	if err != nil {
		return nil, err
	}
	if len(keys) > 0 {
		snapshot.skipped = keys
	}
	return snapshot, nil
}

// load returns the snapshot and the rows it skipped, so callers decide how often to report them.
// A rejected catalog comes back with errRejected and the built-in fallback as the snapshot.
func load(ctx context.Context, db *pgxpool.Pool, validate func(*Snapshot) error, removedCap int64) (*Snapshot, []error, error) {
	if validate == nil {
		return nil, nil, fmt.Errorf("AI catalog validator is required")
	}
	ctx, cancel := context.WithTimeout(ctx, loadTimeout)
	defer cancel()

	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly, DeferrableMode: "", BeginQuery: "", CommitQuery: ""})
	if err != nil {
		return nil, nil, fmt.Errorf("begin AI catalog read: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	q := repo.New(tx)
	snapshot, removed, skipped, rejection, err := read(ctx, q, validate, removedCap)
	if err != nil {
		return nil, nil, err
	}
	truncated := snapshot.removedTruncated
	if rejection != nil {
		fallback, err := readFallback(ctx, q, removed)
		if err != nil {
			return nil, nil, err
		}
		if truncated {
			if fallback == CompiledSnapshot() {
				fallback = builtInSnapshot(removals{products: nil, documents: nil})
			}
			fallback.markRemovedTruncated()
		}
		return fallback, skipped, fmt.Errorf("%w: %w", errRejected, rejection)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, fmt.Errorf("finish AI catalog read: %w", err)
	}
	return snapshot, skipped, nil
}

// read builds the snapshot the catalog rows in q describe; rejection says why a
// load would refuse it, and err is a failed read.
func read(ctx context.Context, q *repo.Queries, validate func(*Snapshot) error, removedCap int64) (snapshot *Snapshot, removed []removedDocument, skipped []error, rejection error, err error) {
	rows, err := q.ListCatalogProducts(ctx)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("read AI catalog products: %w", err)
	}
	docs, err := q.ListCatalogDocuments(ctx)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("read AI catalog documents: %w", err)
	}
	// One row past the cap tells a full index from a truncated one.
	removedRows, err := q.ListRemovedCatalogDocuments(ctx, removedCap+1)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("read removed AI catalog documents: %w", err)
	}
	var malformed []error
	truncated := int64(len(removedRows)) > removedCap
	if truncated {
		removedRows = removedRows[:removedCap]
		skipped = append(skipped, fmt.Errorf("%w of %d; blocks on older removals no longer apply", errRemovedTruncated, removedCap))
	}
	removed = make([]removedDocument, 0, len(removedRows))
	for _, r := range removedRows {
		if r.IsPattern {
			// It can never match, so it is dropped and reported like a malformed live row.
			if err := ValidatePattern(r.Url); err != nil {
				skipped = append(skipped, fmt.Errorf("removed document %s of %s: %w", r.Url, r.AiProductID, err))
				continue
			}
		}
		removed = append(removed, removedDocument{
			LastKnownProduct: LastKnownProduct{ProductID: r.AiProductID, VendorKey: r.VendorKey, DisplayName: r.ProductDisplayName, Category: Category(r.Category.String), URL: r.Url},
			Pattern:          r.IsPattern,
		})
	}
	products := make([]Product, 0, len(rows))
	byID := make(map[string]int, len(rows))
	for _, p := range rows {
		byID[p.ID] = len(products)
		products = append(products, Product{
			ID:        p.ID,
			VendorKey: p.VendorKey,
			// Families and aliases live in the compiled registry by design.
			Family:      "",
			DisplayName: p.DisplayName,
			Category:    Category(p.Category.String),
			Signatures: Signatures{
				BundleIDs:    p.BundleIds,
				Binaries:     p.Binaries,
				ConfigDirs:   p.ConfigDirs,
				ProcessNames: p.ProcessNames,
			},
			VersionPlistKey: p.VersionPlistKey.String,
			ClientInfoNames: p.ClientInfoNames,
			Aliases:         nil,
			Documents:       nil,
		})
	}
	for _, d := range docs {
		// ListCatalogDocuments joins live products in the same transaction, so the product is present.
		i := byID[d.AiProductID]
		if d.IsPattern {
			if err := ValidatePattern(d.Url); err != nil {
				err = fmt.Errorf("document %s: %w", d.ID, err)
				// A broken enabled pattern would silently drop a working client, so it rejects the catalog.
				if d.Enabled {
					malformed = append(malformed, err)
				} else {
					skipped = append(skipped, err)
				}
				continue
			}
		}
		products[i].Documents = append(products[i].Documents, Document{URL: d.Url, DisplayName: d.DisplayName, Enabled: d.Enabled, Pattern: d.IsPattern})
	}
	snapshot = NewSnapshot(products)
	skipped = append(skipped, sharedReportedNames(snapshot)...)
	snapshot.keepRemoved(removed)
	if truncated {
		snapshot.markRemovedTruncated()
	}
	rejection = errors.Join(malformed...)
	if rejection != nil {
		rejection = fmt.Errorf("%w: %w", errInvalidCatalog, rejection)
	} else if err := validateCatalog(snapshot); err != nil {
		rejection = err
	} else if err := validate(snapshot); err != nil {
		rejection = err
	}
	return snapshot, removed, skipped, rejection, nil
}

// Check reads the catalog through tx: the snapshot its rows describe, and why
// a load would reject it, so a write can refuse a change servers would not
// serve and compare what it changes.
func Check(ctx context.Context, tx repo.DBTX, validate func(*Snapshot) error) (snapshot *Snapshot, rejection error, err error) {
	snapshot, _, _, rejection, err = read(ctx, repo.New(tx), validate, maxRemovedDocuments)
	return snapshot, rejection, err
}

// readFallback builds the built-in catalog minus what the database removed,
// keeping the removed documents for block enforcement.
func readFallback(ctx context.Context, q *repo.Queries, removed []removedDocument) (*Snapshot, error) {
	products, err := q.ListDeletedProductIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("read removed AI catalog products: %w", err)
	}
	documents, err := q.ListRemovedDocumentURLs(ctx)
	if err != nil {
		return nil, fmt.Errorf("read removed AI catalog documents: %w", err)
	}
	if len(products) == 0 && len(documents) == 0 {
		return CompiledSnapshot(), nil
	}
	r := removals{products: make(map[string]struct{}, len(products)), documents: make(map[string]bool, len(documents))}
	for _, id := range products {
		r.products[id] = struct{}{}
	}
	for _, d := range documents {
		r.documents[d.Url] = d.Live
	}
	fallback := builtInSnapshot(r)
	// Removals that leave nothing would stop every block applying, so they are ignored.
	if len(fallback.products) == 0 {
		return CompiledSnapshot(), nil
	}
	fallback.keepRemoved(removed)
	return fallback, nil
}

// Refresh keeps the current snapshot when a load fails, is empty or is invalid.
func (s *Store) Refresh(ctx context.Context, db *pgxpool.Pool, logger *slog.Logger, validate func(*Snapshot) error) error {
	return s.refresh(ctx, db, logger, validate, maxRemovedDocuments)
}

func (s *Store) refresh(ctx context.Context, db *pgxpool.Pool, logger *slog.Logger, validate func(*Snapshot) error, removedCap int64) error {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	next, skipped, err := load(ctx, db, validate, removedCap)
	if err == nil || errors.Is(err, errRejected) {
		reported := make(map[string]struct{}, len(skipped))
		for _, row := range skipped {
			reported[row.Error()] = struct{}{}
			if _, seen := s.reported[row.Error()]; !seen {
				logSkipped(ctx, logger, row)
			}
		}
		s.reported = reported
	}
	if errors.Is(err, errRejected) {
		// A process still on the fallback picks up removals made since it booted.
		if current := s.Snapshot(); current.builtIn && current.Fingerprint() != next.Fingerprint() {
			s.Publish(next)
			logger.InfoContext(ctx, "AI catalog still rejected; the built-in catalog now reflects new removals")
		}
	}
	if err != nil {
		return err
	}
	s.confirmed.Store(time.Now().UnixNano())
	current := s.Snapshot()
	if current.builtIn {
		logger.InfoContext(ctx, "AI catalog loaded from the database; the built-in catalog is no longer served")
	}
	s.Publish(next)
	if !current.builtIn && s.Snapshot() != current {
		logger.InfoContext(ctx, "AI catalog changed; serving the new revision", attr.SlogAICatalogProducts(len(next.products)), attr.SlogAICatalogDocuments(len(next.presets)))
	}
	return nil
}

// Run refreshes until shutdown; each process owns its cache.
func (s *Store) Run(ctx context.Context, db *pgxpool.Pool, logger *slog.Logger, meterProvider metric.MeterProvider, validate func(*Snapshot) error) {
	failures, stop := s.refreshMetrics(logger, meterProvider)
	defer stop()
	s.run(ctx, logger, failures, func(ctx context.Context) error { return s.Refresh(ctx, db, logger, validate) })
}

const (
	meterScope = "github.com/speakeasy-api/gram/server/internal/aivendors"

	meterRefreshFailures = "ai_catalog.refresh.failures"

	meterSnapshotAge = "ai_catalog.snapshot.age"

	meterBuiltIn = "ai_catalog.built_in"

	meterRemovedTruncated = "ai_catalog.removed_documents.truncated"
)

// refreshMetrics returns the failure counter and registers the snapshot gauges until stop.
func (s *Store) refreshMetrics(logger *slog.Logger, meterProvider metric.MeterProvider) (metric.Int64Counter, func()) {
	meter := meterProvider.Meter(meterScope)
	failures, err := meter.Int64Counter(meterRefreshFailures,
		metric.WithDescription("AI client catalog refreshes that failed and kept the current snapshot."),
		metric.WithUnit("{refresh}"))
	if err != nil {
		logger.ErrorContext(context.Background(), "create metric", attr.SlogMetricName(meterRefreshFailures), attr.SlogError(err))
		failures, _ = noop.NewMeterProvider().Meter(meterScope).Int64Counter(meterRefreshFailures)
	}
	age, err := meter.Float64ObservableGauge(meterSnapshotAge,
		metric.WithDescription("Seconds since the served AI client catalog snapshot last matched the database."),
		metric.WithUnit("s"))
	if err != nil {
		logger.ErrorContext(context.Background(), "create metric", attr.SlogMetricName(meterSnapshotAge), attr.SlogError(err))
		return failures, func() {}
	}
	builtIn, err := meter.Int64ObservableGauge(meterBuiltIn,
		metric.WithDescription("1 while the process serves the built-in AI client catalog instead of the database one."),
		metric.WithUnit("{catalog}"))
	if err != nil {
		logger.ErrorContext(context.Background(), "create metric", attr.SlogMetricName(meterBuiltIn), attr.SlogError(err))
		return failures, func() {}
	}
	truncated, err := meter.Int64ObservableGauge(meterRemovedTruncated,
		metric.WithDescription("1 while the served AI client catalog snapshot dropped removed documents past the cap, so blocks on them no longer apply."),
		metric.WithUnit("{catalog}"))
	if err != nil {
		logger.ErrorContext(context.Background(), "create metric", attr.SlogMetricName(meterRemovedTruncated), attr.SlogError(err))
		return failures, func() {}
	}
	registration, err := meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		var serving int64
		if s.Snapshot().builtIn {
			serving = 1
		} else {
			o.ObserveFloat64(age, time.Since(time.Unix(0, s.confirmed.Load())).Seconds())
		}
		o.ObserveInt64(builtIn, serving)
		var dropped int64
		if s.Snapshot().removedTruncated {
			dropped = 1
		}
		o.ObserveInt64(truncated, dropped)
		return nil
	}, age, builtIn, truncated)
	if err != nil {
		logger.ErrorContext(context.Background(), "register metric callback", attr.SlogMetricName(meterSnapshotAge), attr.SlogError(err))
		return failures, func() {}
	}
	return failures, func() { _ = registration.Unregister() }
}

func (s *Store) run(ctx context.Context, logger *slog.Logger, failures metric.Int64Counter, refresh func(context.Context) error) {
	ticker := time.NewTicker(RefreshInterval)
	defer ticker.Stop()
	lastErr := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			err := refreshRecovered(ctx, refresh)
			switch {
			case err != nil:
				failures.Add(ctx, 1)
				if err.Error() != lastErr {
					logger.WarnContext(ctx, "refresh AI catalog; keeping the current snapshot", attr.SlogError(err))
				}
				lastErr = err.Error()
			case lastErr != "":
				logger.InfoContext(ctx, "AI catalog refresh recovered")
				lastErr = ""
			}
		}
	}
}

// refreshRecovered turns a panic in one refresh into an error carrying its stack.
func refreshRecovered(ctx context.Context, refresh func(context.Context) error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("AI catalog refresh panicked: %v\n%s", r, debug.Stack())
		}
	}()
	return refresh(ctx)
}

// sharedReportedNames reports each clientInfo name whose key another product
// already claims, through an alias or an earlier clientInfo name, naming the
// product Identify gives it to.
func sharedReportedNames(s *Snapshot) []error {
	owners := map[string]string{}
	for key, identity := range aliasIdentities() {
		owners[key] = identity.ProductID
	}
	var shared []error
	for _, p := range s.products {
		for _, name := range p.ClientInfoNames {
			key := ReportedNameKey(name)
			if key == "" {
				continue
			}
			owner, taken := owners[key]
			if !taken {
				owners[key] = p.ID
				continue
			}
			if owner != p.ID {
				shared = append(shared, fmt.Errorf("%w: %q of %s matches %s, which attribution picks", errSharedReportedName, name, p.ID, owner))
			}
		}
	}
	return shared
}
