// Command sweep_builtin_presets is an offline operator tool that re-evaluates
// stored risk findings against current policy filters. ClickHouse candidate
// mode applies disabled rules and the built-in preset false-positive catalog.
// Postgres candidate mode preserves the historical preset-only behavior.
//
// It is meant to be run rarely and by hand, against production databases
// reached through tunnels:
//
//	GRAM_DATABASE_URL=postgres://USER:PASS@127.0.0.1:5432/gram \
//	GRAM_CLICKHOUSE_URL=clickhouse://USER:PASS@HOST:9440/gram?secure=true \
//	  go run ./server/cmd/tools/sweep_builtin_presets \
//	  -candidates clickhouse -org <ORG_ID> -project <PROJECT_ID> \
//	  -from 2024-01-01T00:00:00Z -to 2024-06-01T00:00:00Z \
//	  -dry-run=false
//
// Safety properties:
//   - -dry-run defaults to true: a plain run only reports what it would mark.
//   - Candidates come from ClickHouse and use each policy's current disabled
//     rules and built-in preset toggle. Postgres findings no longer store the
//     matched text, so there is no Postgres mode.
//   - ClickHouse candidates are latest live, non-shadow copies, keyset-paged by
//     (created_at, id). The reported id resumes through -cursor.
//   - Marks are appended to ClickHouse. Every write is scoped by
//     organization_id + project_id + id and skips findings already dismissed,
//     so re-runs and resumes are idempotent.
//   - Marks are reversible through the risk results restore API, which
//     appends ClickHouse reversal copies.
//   - clickhouse mode skips a built-in preset candidate anchored on a chat
//     message kept only in an encrypted transcript: the tool cannot open it,
//     so it would read an empty body. The sweep finishes, applying every other
//     candidate, then fails with the number it skipped.
//
// On interruption (Ctrl-C) or error it prints a resume cursor: pass it to
// -cursor to resume the run. When the sweep skipped a finding, the resume
// cursor sits just before the first skipped finding, not at the last processed
// id, so the resumed run revisits every skipped finding. Findings it applied
// after that point are already dismissed, so revisiting them changes nothing.
// A resume cursor of "(none)" means rerun the original scope without -cursor.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/cmd/tools/internal/clickhouseconn"
	"github.com/speakeasy-api/gram/server/cmd/tools/internal/falsepositivesweep"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assets/blobio"
	"github.com/speakeasy-api/gram/server/internal/background/activities/risk_analysis"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/risk"
	"github.com/speakeasy-api/gram/server/internal/risk/chrepo"
	"github.com/speakeasy-api/gram/server/internal/risk/maskdisplay"
	"github.com/speakeasy-api/gram/server/internal/risk/presetlib"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/uuidv7"
)

const (
	defaultBatchSize = 5000
	maxBatchSize     = 1_000_000

	candidateSourceClickHouse candidateSource = "clickhouse"

	filterBuiltinPreset = "builtin_preset"
	filterDisabledRule  = "disabled_rule"
)

type candidateSource string

// errTranscriptOnlyMessages fails a ClickHouse sweep that skipped candidates
// whose chat message body this tool cannot read.
var errTranscriptOnlyMessages = errors.New("chat messages kept only in encrypted transcripts, which this tool cannot open")

type config struct {
	dbURL          string
	clickhouseURL  string
	assetsBackend  string
	assetsURI      string
	orgID          string
	projectID      uuid.UUID
	policyID       uuid.NullUUID
	from           time.Time
	to             time.Time
	cursor         uuid.UUID
	cursorProvided bool
	batchSize      int
	dryRun         bool
	candidates     candidateSource
}

type report struct {
	scanned           int64
	flagged           int64
	updated           int64
	missingPolicy     int64
	disabledPolicy    int64
	unreconstructable int64
	redactionMismatch int64
	transcriptOnly    int64
	bySource          map[string]int64
	byFilter          map[string]int64
	byReason          map[string]int64
	lastCursor        uuid.UUID
	// retryCursor is the id just before the first skipped finding of a fully
	// processed page. retrySet reports whether it holds a value.
	retryCursor uuid.UUID
	retrySet    bool
}

// resumeCursor is the -cursor value that resumes the sweep without missing a
// finding. uuid.Nil means rerun without -cursor.
func (r report) resumeCursor() uuid.UUID {
	if r.retrySet {
		return r.retryCursor
	}
	return r.lastCursor
}

type policySweepFilters struct {
	disabledRules         risk_analysis.DisabledRuleSet
	builtinPresetsEnabled bool
	found                 bool
	enabled               bool
}

func emptyPolicySweepFilters() policySweepFilters {
	return policySweepFilters{
		disabledRules:         risk_analysis.NewDisabledRuleSet(nil),
		builtinPresetsEnabled: false,
		found:                 false,
		enabled:               false,
	}
}

func main() {
	os.Exit(run())
}

func run() int {
	cfg, err := parseFlags()
	if err != nil {
		log.Printf("invalid arguments: %v", err)
		return 2
	}

	lib, err := presetlib.New()
	if err != nil {
		log.Printf("load built-in exclusion library: %v", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, cfg.dbURL)
	if err != nil {
		log.Printf("connect database: %v", err)
		return 1
	}
	defer pool.Close()

	if err := pool.Ping(ctx); err != nil {
		log.Printf("ping database: %v", err)
		return 1
	}

	chConn, err := clickhouseconn.Open(ctx, cfg.clickhouseURL)
	if err != nil {
		log.Printf("connect ClickHouse: %v", err)
		return 1
	}
	defer func() { _ = chConn.Close() }()

	var assetStorage blobio.Reader
	closeAssets := func() error { return nil }
	if cfg.candidates == candidateSourceClickHouse {
		assetStorage, closeAssets, err = openAssetStorage(ctx, slog.Default(), cfg.assetsBackend, cfg.assetsURI)
		if err != nil {
			log.Printf("connect asset storage: %v", err)
			return 1
		}
	}
	defer func() {
		if err := closeAssets(); err != nil {
			log.Printf("close asset storage: %v", err)
		}
	}()

	rep, runErr := sweep(ctx, pool, chrepo.New(chConn), cfg, lib, assetStorage)
	printReport(cfg, rep, lib)

	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		log.Printf("sweep failed: %v", runErr)
		return 1
	}
	return 0
}

func parseFlags() (config, error) {
	var (
		dbURL         = flag.String("db", os.Getenv("GRAM_DATABASE_URL"), "Postgres connection string (defaults to $GRAM_DATABASE_URL)")
		clickhouseURL = flag.String("clickhouse", os.Getenv("GRAM_CLICKHOUSE_URL"), "ClickHouse connection string (defaults to $GRAM_CLICKHOUSE_URL)")
		assetsBackend = flag.String("assets-backend", os.Getenv("GRAM_ASSETS_BACKEND"), "optional asset backend for content-part reconstruction: fs or gcs (defaults to $GRAM_ASSETS_BACKEND)")
		assetsURI     = flag.String("assets-uri", os.Getenv("GRAM_ASSETS_URI"), "optional asset storage location for content-part reconstruction (defaults to $GRAM_ASSETS_URI)")
		orgID         = flag.String("org", "", "organization_id to scope the sweep (required)")
		projectID     = flag.String("project", "", "project_id (uuid) to scope the sweep (required)")
		policyID      = flag.String("policy", "", "optional risk_policy_id (uuid) to scope to one policy; all policies if empty")
		fromStr       = flag.String("from", "", "lower time bound, RFC3339 (required); findings created at/after this are scanned")
		toStr         = flag.String("to", "", "upper time bound, RFC3339 (required); findings created before this are scanned")
		cursorStr     = flag.String("cursor", "", "optional finding id to resume after (exclusive)")
		batchSize     = flag.Int("batch-size", defaultBatchSize, "rows fetched and updated per page")
		dryRun        = flag.Bool("dry-run", true, "when true (default) only report; pass -dry-run=false to write")
		candidates    = flag.String("candidates", string(candidateSourceClickHouse), "candidate source: clickhouse (the only one left)")
	)
	flag.Parse()

	var cfg config
	cfg.dbURL = *dbURL
	cfg.clickhouseURL = *clickhouseURL
	cfg.assetsBackend = *assetsBackend
	cfg.assetsURI = *assetsURI
	cfg.orgID = *orgID
	cfg.dryRun = *dryRun
	cfg.candidates = candidateSource(*candidates)
	switch cfg.candidates {
	case candidateSourceClickHouse:
	default:
		return cfg, errors.New("-candidates must be clickhouse; Postgres findings no longer store the matched text")
	}

	if cfg.dbURL == "" {
		return cfg, errors.New("missing -db / $GRAM_DATABASE_URL")
	}
	if cfg.clickhouseURL == "" {
		return cfg, errors.New("missing -clickhouse / $GRAM_CLICKHOUSE_URL")
	}
	if cfg.candidates == candidateSourceClickHouse {
		if (cfg.assetsBackend == "") != (cfg.assetsURI == "") {
			return cfg, errors.New("-assets-backend and -assets-uri must be provided together")
		}
		if cfg.assetsBackend != "" && cfg.assetsBackend != "fs" && cfg.assetsBackend != "gcs" {
			return cfg, errors.New("-assets-backend must be fs or gcs")
		}
	}
	if cfg.orgID == "" {
		return cfg, errors.New("missing -org")
	}

	pid, err := uuid.Parse(*projectID)
	if err != nil {
		return cfg, fmt.Errorf("invalid -project: %w", err)
	}
	cfg.projectID = pid

	if *policyID != "" {
		pol, err := uuid.Parse(*policyID)
		if err != nil {
			return cfg, fmt.Errorf("invalid -policy: %w", err)
		}
		cfg.policyID = uuid.NullUUID{UUID: pol, Valid: true}
	}

	cfg.from, err = time.Parse(time.RFC3339, *fromStr)
	if err != nil {
		return cfg, fmt.Errorf("invalid -from: %w", err)
	}
	cfg.to, err = time.Parse(time.RFC3339, *toStr)
	if err != nil {
		return cfg, fmt.Errorf("invalid -to: %w", err)
	}
	if !cfg.from.Before(cfg.to) {
		return cfg, errors.New("-from must be before -to")
	}

	if *batchSize <= 0 || *batchSize > maxBatchSize {
		return cfg, fmt.Errorf("-batch-size must be in [1, %d]", maxBatchSize)
	}
	cfg.batchSize = *batchSize

	// The keyset cursor is exclusive (id > cursor). Start just below the lower
	// time bound so the first real finding at -from is included; -cursor lets a
	// resumed run pick up where an interrupted one stopped.
	if *cursorStr != "" {
		cfg.cursor, err = uuid.Parse(*cursorStr)
		if err != nil {
			return cfg, fmt.Errorf("invalid -cursor: %w", err)
		}
		cfg.cursorProvided = true
	} else {
		cfg.cursor = uuidv7.LowerBound(cfg.from)
	}

	return cfg, nil
}

func openAssetStorage(ctx context.Context, logger *slog.Logger, backend, uri string) (blobio.Reader, func() error, error) {
	closeStorage := func() error { return nil }
	switch backend {
	case "":
		return nil, closeStorage, nil
	case "fs":
		root, err := os.OpenRoot(filepath.Clean(uri))
		if err != nil {
			return nil, closeStorage, fmt.Errorf("open fs assets root: %w", err)
		}
		return assets.NewFSBlobStore(logger, root), root.Close, nil
	case "gcs":
		store, err := assets.NewGCSBlobStore(ctx, logger, uri)
		if err != nil {
			return nil, closeStorage, fmt.Errorf("create gcs blob store: %w", err)
		}
		return store, closeStorage, nil
	default:
		return nil, closeStorage, fmt.Errorf("invalid assets backend %q", backend)
	}
}

func sweep(ctx context.Context, pool *pgxpool.Pool, ch *chrepo.Queries, cfg config, lib *presetlib.Library, assetStorage blobio.Reader) (report, error) {
	rep := report{
		scanned:           0,
		flagged:           0,
		updated:           0,
		missingPolicy:     0,
		disabledPolicy:    0,
		unreconstructable: 0,
		redactionMismatch: 0,
		transcriptOnly:    0,
		bySource:          map[string]int64{},
		byFilter:          map[string]int64{},
		byReason:          map[string]int64{},
		lastCursor:        cfg.cursor,
		retryCursor:       uuid.Nil,
		retrySet:          false,
	}
	if cfg.candidates == candidateSourceClickHouse && !cfg.cursorProvided {
		rep.lastCursor = uuid.Nil
	}

	switch cfg.candidates {
	case candidateSourceClickHouse:
		return sweepClickHouse(ctx, pool, ch, cfg, lib, rep, assetStorage)
	default:
		return rep, fmt.Errorf("unsupported candidate source %q", cfg.candidates)
	}
}

func sweepClickHouse(ctx context.Context, pool *pgxpool.Pool, ch *chrepo.Queries, cfg config, lib *presetlib.Library, rep report, assetStorage blobio.Reader) (report, error) {
	cursorTime := cfg.from
	cursorID := uuid.Nil
	if cfg.cursorProvided {
		resolved, err := ch.GetPolicyFilterSweepCursorTime(ctx, cfg.orgID, cfg.projectID.String(), cfg.cursor)
		if err != nil {
			return rep, fmt.Errorf("resolve ClickHouse resume cursor: %w", err)
		}
		cursorTime = resolved
		cursorID = cfg.cursor
	}

	policyID := ""
	if cfg.policyID.Valid {
		policyID = cfg.policyID.UUID.String()
	}
	policyCache := map[uuid.UUID]policySweepFilters{}
	// The reader opens no transcript. reconstructCandidateMatch checks that
	// each chat message it reads keeps its body in the plaintext columns.
	reveal := risk.NewRevealMatcher(slog.Default(), pool, nil, assetStorage)
	provenance := "preset:" + lib.Version() + " "

	for {
		if err := ctx.Err(); err != nil {
			return rep, fmt.Errorf("sweep interrupted, resume cursor %s: %w", rep.resumeCursor(), err)
		}

		candidates, err := ch.ListPolicyFilterSweepCandidates(ctx, chrepo.ListPolicyFilterSweepCandidatesParams{
			OrganizationID: cfg.orgID,
			ProjectID:      cfg.projectID.String(),
			PolicyID:       policyID,
			From:           cfg.from,
			To:             cfg.to,
			CursorTime:     cursorTime,
			CursorID:       cursorID,
			Limit:          cfg.batchSize,
		})
		if err != nil {
			return rep, fmt.Errorf("select ClickHouse page after %s: %w", cursorID, err)
		}

		ids := make([]uuid.UUID, 0, len(candidates))
		reasons := make([]string, 0, len(candidates))
		anchors := make(map[string]risk.RevealAnchor)
		missingPolicies := make(map[uuid.UUID]struct{})
		// pageRetry is the id just before this page's first skipped finding. It
		// moves to rep only once the page is applied: an error mid-page resumes
		// from the previous page, which already revisits this one.
		pageRetry := uuid.Nil
		pageSkipped := false
		for i := range candidates {
			candidate := &candidates[i]
			prevID := cursorID
			cursorTime = candidate.CreatedAt
			cursorID = candidate.ID

			filters, err := loadPolicySweepFilters(ctx, pool, policyCache, missingPolicies, cfg.projectID, candidate.RiskPolicyID)
			if err != nil {
				return rep, err
			}
			if !filters.found {
				rep.missingPolicy++
				continue
			}
			if !filters.enabled {
				rep.disabledPolicy++
				continue
			}

			var (
				filter string
				detail string
			)
			switch {
			case filters.disabledRules.Contains(candidate.RuleID):
				filter = filterDisabledRule
				detail = filterDisabledRule + ":" + candidate.RuleID
			case filters.builtinPresetsEnabled:
				match, ok, err := reconstructCandidateMatch(ctx, pool, reveal, cfg.projectID, candidate, anchors)
				if errors.Is(err, errTranscriptOnlyMessages) {
					rep.transcriptOnly++
					if !pageSkipped {
						pageRetry = prevID
						pageSkipped = true
					}
					continue
				}
				if err != nil {
					return rep, fmt.Errorf("reconstruct finding %s: %w", candidate.ID, err)
				}
				if !ok {
					rep.unreconstructable++
					continue
				}
				if maskdisplay.Display(candidate.Source, candidate.RuleID, match) != candidate.MatchRedacted {
					rep.redactionMismatch++
					continue
				}
				if !risk_analysis.IsBuiltinFalsePositive(lib, candidate.Source, candidate.RuleID, match) {
					continue
				}
				reason := lib.Reason(presetlib.Match{Source: candidate.Source, RuleID: candidate.RuleID, Value: match})
				filter = filterBuiltinPreset
				detail = provenance + reason
				rep.byReason[reason]++
			default:
				continue
			}

			ids = append(ids, candidate.ID)
			reasons = append(reasons, detail)
			rep.bySource[candidate.Source]++
			rep.byFilter[filter]++
		}

		rep.scanned += int64(len(candidates))
		rep.flagged += int64(len(ids))
		if err := applyBatch(ctx, ch, cfg, &rep, ids, reasons, cursorID); err != nil {
			return rep, err
		}
		if pageSkipped && !rep.retrySet {
			rep.retryCursor = pageRetry
			rep.retrySet = true
		}
		rep.lastCursor = cursorID
		logProgress(cfg, rep)

		if len(candidates) < cfg.batchSize {
			break
		}
	}
	if rep.transcriptOnly > 0 {
		return rep, fmt.Errorf("skipped %d findings, resume cursor %s revisits them: %w", rep.transcriptOnly, rep.resumeCursor(), errTranscriptOnlyMessages)
	}
	return rep, nil
}

func loadPolicySweepFilters(
	ctx context.Context,
	pool *pgxpool.Pool,
	cache map[uuid.UUID]policySweepFilters,
	missing map[uuid.UUID]struct{},
	projectID uuid.UUID,
	rawPolicyID string,
) (policySweepFilters, error) {
	policyID, err := uuid.Parse(rawPolicyID)
	if err != nil {
		return emptyPolicySweepFilters(), nil
	}
	if filters, ok := cache[policyID]; ok {
		return filters, nil
	}
	if _, ok := missing[policyID]; ok {
		return emptyPolicySweepFilters(), nil
	}

	policy, err := riskrepo.New(pool).GetRiskPolicy(ctx, riskrepo.GetRiskPolicyParams{
		ID:        policyID,
		ProjectID: projectID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		missing[policyID] = struct{}{}
		return emptyPolicySweepFilters(), nil
	}
	if err != nil {
		return policySweepFilters{}, fmt.Errorf("get risk policy %s: %w", policyID, err)
	}

	filters := policySweepFilters{
		disabledRules:         risk_analysis.NewDisabledRuleSet(policy.DisabledRules),
		builtinPresetsEnabled: risk_analysis.BuiltinPresetsEnabledFromConfig(policy.AnalyzerConfig),
		found:                 true,
		enabled:               policy.Enabled,
	}
	cache[policyID] = filters
	return filters, nil
}

// reconstructCandidateMatch rebuilds the finding's matched value from its
// anchor. The reveal reader opens no transcript, so an anchor chat message
// kept only in an encrypted transcript fails with errTranscriptOnlyMessages
// instead of reading as an empty body.
func reconstructCandidateMatch(ctx context.Context, db transcriptstore.DBTX, reveal *risk.RevealMatcher, projectID uuid.UUID, candidate *chrepo.RiskFindingUnmaskRow, anchors map[string]risk.RevealAnchor) (string, bool, error) {
	anchorKey := candidate.ChatMessageID + "\x00" + candidate.ContentPartID
	anchor, ok := anchors[anchorKey]
	if !ok {
		if err := requirePlaintextAnchor(ctx, db, projectID, candidate.ChatMessageID); err != nil {
			return "", false, err
		}
		anchor = reveal.LoadAnchor(ctx, projectID, candidate)
		reveal.HydratePartContent(ctx, &anchor)
		anchors[anchorKey] = anchor
	}
	chatID, attributed := risk.ResolveChatID(candidate, anchor)
	if !attributed {
		return "", false, nil
	}
	match, ok := risk.MatchingReconstruction(candidate.MatchLen, reveal.Candidates(ctx, chatID, candidate, anchor))
	return match, ok, nil
}

// requirePlaintextAnchor fails when the finding's chat message keeps its body
// only in an encrypted transcript. A finding with no chat message anchor, such
// as one on a content part, reads no message body.
func requirePlaintextAnchor(ctx context.Context, db transcriptstore.DBTX, projectID uuid.UUID, rawMessageID string) error {
	messageID, err := uuid.Parse(rawMessageID)
	if err != nil {
		return nil
	}
	transcriptOnly, err := transcriptstore.HasTranscriptOnlyMessages(ctx, db, projectID, []uuid.UUID{messageID})
	if err != nil {
		return fmt.Errorf("check chat message %s: %w", messageID, err)
	}
	if transcriptOnly {
		return fmt.Errorf("chat message %s: %w", messageID, errTranscriptOnlyMessages)
	}
	return nil
}

func applyBatch(ctx context.Context, ch *chrepo.Queries, cfg config, rep *report, ids []uuid.UUID, reasons []string, cursor uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	changed, err := falsepositivesweep.Apply(ctx, ch, cfg.orgID, cfg.projectID, ids, reasons, cfg.dryRun)
	if !cfg.dryRun {
		rep.updated += changed
	}
	if err != nil {
		return fmt.Errorf("apply batch ending at %s: %w", cursor, err)
	}
	return nil
}

func logProgress(cfg config, rep report) {
	log.Printf("candidates=%s scanned=%d flagged=%d updated=%d missing_policy=%d disabled_policy=%d unreconstructable=%d redaction_mismatch=%d transcript_only=%d cursor=%s resume_cursor=%s",
		cfg.candidates, rep.scanned, rep.flagged, rep.updated, rep.missingPolicy, rep.disabledPolicy, rep.unreconstructable, rep.redactionMismatch, rep.transcriptOnly, rep.lastCursor, resumeCursorLabel(rep))
}

func printReport(cfg config, rep report, lib *presetlib.Library) {
	mode := "DRY RUN (no writes)"
	if !cfg.dryRun {
		mode = "APPLIED"
	}
	fmt.Println()
	fmt.Println("policy filter sweep summary")
	fmt.Printf("  catalog:        preset:%s\n", lib.Version())
	fmt.Printf("  mode:           %s\n", mode)
	fmt.Printf("  candidates:     %s\n", cfg.candidates)
	fmt.Printf("  org:            %s\n", cfg.orgID)
	fmt.Printf("  project:        %s\n", cfg.projectID)
	if cfg.policyID.Valid {
		fmt.Printf("  policy:         %s\n", cfg.policyID.UUID)
	} else {
		fmt.Printf("  policy:         (all)\n")
	}
	fmt.Printf("  window:              %s .. %s\n", cfg.from.Format(time.RFC3339), cfg.to.Format(time.RFC3339))
	fmt.Printf("  scanned:             %d\n", rep.scanned)
	fmt.Printf("  flagged:             %d\n", rep.flagged)
	fmt.Printf("  updated:             %d\n", rep.updated)
	fmt.Printf("  missing policy:      %d\n", rep.missingPolicy)
	fmt.Printf("  disabled policy:     %d\n", rep.disabledPolicy)
	fmt.Printf("  unreconstructable:   %d\n", rep.unreconstructable)
	fmt.Printf("  redaction mismatch:  %d\n", rep.redactionMismatch)
	fmt.Printf("  transcript only:     %d\n", rep.transcriptOnly)
	fmt.Printf("  last cursor:         %s\n", rep.lastCursor)
	fmt.Printf("  resume cursor:       %s\n", resumeCursorLabel(rep))

	printCounts("  by source:", rep.bySource)
	printCounts("  by filter:", rep.byFilter)

	if len(rep.byReason) > 0 {
		fmt.Println("  by reason:")
		reasons := make([]string, 0, len(rep.byReason))
		for r := range rep.byReason {
			reasons = append(reasons, r)
		}
		sort.Slice(reasons, func(i, j int) bool {
			if rep.byReason[reasons[i]] != rep.byReason[reasons[j]] {
				return rep.byReason[reasons[i]] > rep.byReason[reasons[j]]
			}
			return reasons[i] < reasons[j]
		})
		for _, r := range reasons {
			fmt.Printf("    %6d  %s\n", rep.byReason[r], r)
		}
	}
	if cfg.dryRun && rep.flagged > 0 {
		fmt.Println()
		fmt.Println("re-run with -dry-run=false to apply.")
	}
}

// resumeCursorLabel renders the resume cursor for operators. A nil cursor has
// no -cursor value: the run resumes by repeating its original scope.
func resumeCursorLabel(rep report) string {
	cursor := rep.resumeCursor()
	if cursor == uuid.Nil {
		return "(none, rerun without -cursor)"
	}
	return cursor.String()
}

func printCounts(heading string, counts map[string]int64) {
	if len(counts) == 0 {
		return
	}
	fmt.Println(heading)
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		return keys[i] < keys[j]
	})
	for _, key := range keys {
		fmt.Printf("    %6d  %s\n", counts[key], key)
	}
}
