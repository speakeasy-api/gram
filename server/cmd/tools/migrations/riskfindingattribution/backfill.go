package riskfindingattribution

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/speakeasy-api/gram/server/internal/risk/chrepo"
)

// Why a mutation plus a state refold, not an appended corrected copy.
//
// risk_findings is an event log: state changes append a copy that outranks
// the old one, and risk_finding_states_mv folds every copy into
// risk_finding_states. An appended copy carrying the attribution would update
// the states table through the view, but it would leave the finding's older
// copies unattributed, and two read paths would then see the stale copy:
//
//   - The Risk Events listing orders by message_created_at DESC before it
//     resolves each id with LIMIT 1 BY id. The stale copies carry the scan time
//     there, which is later than the message's real event time, so a stale
//     copy would sort first and win.
//   - Filters applied before the per-id dedup, such as assistant_id = '' for
//     findings with no assistant, would still match the stale copy.
//
// So the backfill rewrites every unattributed copy of each finding in place
// with ALTER TABLE ... UPDATE, which keeps every copy of a finding identical,
// as the read paths assume. A mutation does not fire materialized views, so
// each batch then re-runs the view's own fold over all copies of its findings
// and inserts the result into risk_finding_states. argMax and min states merge
// idempotently, so the refolded row merges with the existing one into the
// same single state per finding: nothing is counted twice, and only the
// attribution columns change. Lightweight UPDATE is not an option: it needs
// table settings risk_findings does not have.
//
// Both steps are idempotent. The mutation only touches copies that are still
// unattributed and still anchored to the CSV row's message, organization and
// project, so already-attributed copies are never changed, and within a
// target copy it only fills columns that are empty, so a value an earlier
// backfill stamped is kept. The refold runs on every batch whose findings are
// still anchored as the CSV says, so a run interrupted between the two steps
// is repaired by running it again.
//
// Each batch then checks its own work: it counts target copies left behind
// (a stale copy appended while the batch ran) and compares every finding's
// merged state with a fresh fold of its copies.

// statesProjection is risk_finding_states_mv's SELECT list, verbatim. The
// refold must produce exactly the states the view produces, and a test pins
// this text to the view in schema.sql.
const statesProjection = `organization_id,
    project_id,
    id,
    argMaxState(toUInt8(excluded_at IS NULL AND false_positive_at IS NULL AND dead_letter_reason = ''), (toUInt8(event_kind IN ('suppression', 'unsuppression')), inserted_at)) AS live,
    argMaxIfState(toString(category), (toUInt8(event_kind IN ('suppression', 'unsuppression')), inserted_at), category != '') AS category,
    argMaxIfState(toString(rule_id), (toUInt8(event_kind IN ('suppression', 'unsuppression')), inserted_at), rule_id != '') AS rule_id,
    argMaxIfState(toString(source), (toUInt8(event_kind IN ('suppression', 'unsuppression')), inserted_at), source != '') AS source,
    argMaxIfState(risk_policy_id, (toUInt8(event_kind IN ('suppression', 'unsuppression')), inserted_at), risk_policy_id != '') AS risk_policy_id,
    argMaxIfState(toString(chat_source), (toUInt8(event_kind IN ('suppression', 'unsuppression')), inserted_at), chat_source != '') AS chat_source,
    argMaxIfState(toString(team), (toUInt8(event_kind IN ('suppression', 'unsuppression')), inserted_at), team != '') AS team,
    argMaxIfState(user_email, (toUInt8(event_kind IN ('suppression', 'unsuppression')), inserted_at), user_email != '') AS user_email,
    argMaxIfState(external_user_id, (toUInt8(event_kind IN ('suppression', 'unsuppression')), inserted_at), external_user_id != '') AS external_user_id,
    argMaxIfState(toString(enforcement_outcome), (toUInt8(event_kind IN ('suppression', 'unsuppression')), inserted_at), enforcement_outcome != '') AS enforcement_outcome,
    min(toUnixTimestamp64Nano(created_at)) AS created_at_unix_nano`

// statesColumns is risk_finding_states' column list, in statesProjection's
// order.
const statesColumns = "organization_id, project_id, id, live, category, rule_id, source, risk_policy_id, chat_source, team, user_email, external_user_id, enforcement_outcome, created_at_unix_nano"

// attributionColumns are the string columns the writer stamps from the
// attribution lookup, each paired with its Record field.
var attributionColumns = []struct {
	name  string
	value func(Record) string
}{
	{name: "chat_id", value: func(r Record) string { return r.ChatID }},
	{name: "user_id", value: func(r Record) string { return r.UserID }},
	{name: "external_user_id", value: func(r Record) string { return r.ExternalUserID }},
	{name: "assistant_id", value: func(r Record) string { return r.AssistantID }},
	{name: "chat_source", value: func(r Record) string { return r.ChatSource }},
	{name: "team", value: func(r Record) string { return r.Team }},
	{name: "user_email", value: func(r Record) string { return r.UserEmail }},
}

// versionKeySQL is the key risk_finding_states_mv ranks a finding's copies
// by: state-change copies first, then the most recently inserted.
const versionKeySQL = "(toUInt8(event_kind IN ('suppression', 'unsuppression')), inserted_at)"

// stateAttributionColumns are the attribution columns risk_finding_states
// folds, compared by the post-apply verification.
var stateAttributionColumns = []string{"chat_source", "team", "user_email", "external_user_id"}

// DefaultMaxStatementBytes bounds the bound text of every statement a batch
// runs. ClickHouse rejects a statement over max_query_size, 256 KiB by
// default; 224 KiB leaves headroom for a server configured slightly lower.
const DefaultMaxStatementBytes = 224 << 10 // 224 KiB

// BackfillParams configures Backfill.
type BackfillParams struct {
	// BatchSize is the most findings rewritten per mutation.
	BatchSize int

	// MaxStatementBytes is the most bytes any one statement of a batch may
	// take once its arguments are bound. A batch holds fewer than BatchSize
	// findings when their values would make a statement longer. Zero means
	// DefaultMaxStatementBytes.
	MaxStatementBytes int

	// DryRun counts what would change without writing. It splits the batches
	// exactly as a real run does.
	DryRun bool

	// Progress, when set, is called after each batch.
	Progress func(batch int, report BackfillReport)
}

// BackfillReport counts what Backfill did, or in a dry run would do.
type BackfillReport struct {
	// Records is the number of CSV rows read.
	Records int64 `json:"records"`

	// SkippedUnresolved is the number of CSV rows Export could not resolve.
	SkippedUnresolved int64 `json:"skipped_unresolved"`

	// FindingsToUpdate is the number of resolved findings that still had at
	// least one unattributed copy matching their CSV row.
	FindingsToUpdate int64 `json:"findings_to_update"`

	// CopiesToUpdate is the number of risk_findings rows those findings had
	// unattributed. A finding has more than one copy after redelivery, a
	// rescan or a state change.
	CopiesToUpdate int64 `json:"copies_to_update"`

	// AlreadyAttributed is the number of resolved findings whose copies match
	// their CSV row but none is unattributed any more, for example from an
	// earlier run.
	AlreadyAttributed int64 `json:"already_attributed"`

	// AnchorMismatch is the number of resolved findings stored in ClickHouse
	// with no copy anchored to the CSV row's message, organization and
	// project, as a CSV from another environment or a hand edit would give.
	// They are neither rewritten nor refolded.
	AnchorMismatch int64 `json:"anchor_mismatch"`

	// Missing is the number of resolved findings not found in ClickHouse, for
	// example because they expired under the table TTL.
	Missing int64 `json:"missing"`

	// Residual is the number of unattributed copies matching their CSV row
	// still present after their batch was applied, such as a stale copy a
	// redelivery appended mid-run. Running the same CSV again rewrites them.
	// Always zero in a dry run.
	Residual int64 `json:"residual"`

	// StateMismatches is the number of findings whose merged
	// risk_finding_states attribution differs from a fresh fold of their
	// copies after their batch was applied. Always zero in a dry run.
	StateMismatches int64 `json:"state_mismatches"`

	// Batches is the number of batches processed.
	Batches int64 `json:"batches"`
}

// Backfill stamps the resolved attribution in records onto ClickHouse. It
// sorts the records by created_at so each batch's statements are bounded to
// as few daily partitions as possible.
func Backfill(ctx context.Context, ch chrepo.CHTX, records []Record, p BackfillParams) (BackfillReport, error) {
	report := BackfillReport{Records: int64(len(records)), SkippedUnresolved: 0, FindingsToUpdate: 0, CopiesToUpdate: 0, AlreadyAttributed: 0, AnchorMismatch: 0, Missing: 0, Residual: 0, StateMismatches: 0, Batches: 0}
	if p.BatchSize <= 0 {
		return report, errors.New("batch size must be positive")
	}
	maxStatementBytes := p.MaxStatementBytes
	if maxStatementBytes == 0 {
		maxStatementBytes = DefaultMaxStatementBytes
	}
	if maxStatementBytes < 0 {
		return report, errors.New("max statement bytes must be positive")
	}

	resolved := make([]Record, 0, len(records))
	seen := make(map[string]struct{}, len(records))
	for _, r := range records {
		if r.Status != StatusResolved {
			report.SkippedUnresolved++
			continue
		}
		if _, dup := seen[r.ID.String()]; dup {
			return report, fmt.Errorf("finding %s appears more than once in the csv", r.ID)
		}
		seen[r.ID.String()] = struct{}{}
		resolved = append(resolved, r)
	}
	slices.SortFunc(resolved, func(a, b Record) int {
		if c := a.FirstCreatedAt.Compare(b.FirstCreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID.String(), b.ID.String())
	})

	batches, err := planBatches(resolved, p.BatchSize, maxStatementBytes)
	if err != nil {
		return report, err
	}

	for _, batch := range batches {
		s := newBatchScope(batch)

		counts, err := countTargets(ctx, ch, s)
		if err != nil {
			return report, err
		}
		report.FindingsToUpdate += counts.findings
		report.CopiesToUpdate += counts.copies
		report.AlreadyAttributed += counts.anchored - counts.findings
		report.AnchorMismatch += counts.present - counts.anchored
		report.Missing += int64(len(batch)) - counts.present

		if !p.DryRun && counts.anchored > 0 {
			if counts.copies > 0 {
				if err := applyAttribution(ctx, ch, s); err != nil {
					return report, err
				}
			}
			// Refold even when nothing was left to update: a previous run may
			// have applied the mutation and stopped before refolding.
			if err := refoldStates(ctx, ch, s); err != nil {
				return report, err
			}

			after, err := countTargets(ctx, ch, s)
			if err != nil {
				return report, err
			}
			report.Residual += after.copies

			mismatches, err := countStateMismatches(ctx, ch, s)
			if err != nil {
				return report, err
			}
			report.StateMismatches += mismatches
		}

		report.Batches++
		if p.Progress != nil {
			p.Progress(int(report.Batches), report)
		}
	}
	return report, nil
}

// planBatches splits records, in order, into batches of at most batchSize
// that keep every statement within maxStatementBytes. A dry run and a real
// run plan identically, so a real run cannot meet an oversized statement the
// dry run did not.
func planBatches(records []Record, batchSize, maxStatementBytes int) ([][]Record, error) {
	var batches [][]Record
	for start := 0; start < len(records); {
		fits := func(n int) bool {
			return newBatchScope(records[start:start+n]).maxStatementBytes() <= maxStatementBytes
		}
		if !fits(1) {
			return nil, fmt.Errorf("finding %s alone needs a statement over %d bytes", records[start].ID, maxStatementBytes)
		}
		// Statement size grows with every record added, so the largest batch
		// that fits is found by binary search.
		lo, hi := 1, min(batchSize, len(records)-start)
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if fits(mid) {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		batches = append(batches, records[start:start+lo])
		start += lo
	}
	return batches, nil
}

// batchScope is one batch's bound parameters. The created_at bounds span
// every copy of every finding in the batch, as Export measured them, so they
// prune ClickHouse to the batch's own daily partitions.
type batchScope struct {
	records  []Record
	ids      []string
	orgs     []string
	fromNano int64
	toNano   int64
}

func newBatchScope(batch []Record) batchScope {
	s := batchScope{
		records:  batch,
		ids:      make([]string, len(batch)),
		orgs:     nil,
		fromNano: batch[0].FirstCreatedAt.UnixNano(),
		toNano:   batch[0].LastCreatedAt.UnixNano(),
	}
	seenOrgs := make(map[string]struct{})
	for i, r := range batch {
		s.ids[i] = r.ID.String()
		if _, ok := seenOrgs[r.OrganizationID]; !ok {
			seenOrgs[r.OrganizationID] = struct{}{}
			s.orgs = append(s.orgs, r.OrganizationID)
		}
		s.fromNano = min(s.fromNano, r.FirstCreatedAt.UnixNano())
		s.toNano = max(s.toNano, r.LastCreatedAt.UnixNano())
	}
	return s
}

// scopeWhere bounds a statement to the batch's findings, tenants and
// partitions. Its args follow its placeholders.
func (s batchScope) scopeWhere() (string, []any) {
	return "id IN ? AND organization_id IN ? AND created_at >= fromUnixTimestamp64Nano(?) AND created_at <= fromUnixTimestamp64Nano(?)",
		[]any{s.ids, s.orgs, s.fromNano, s.toNano}
}

// anchorCond selects, within the scope, the copies anchored to their CSV
// row's message, organization and project, so a CSV from another environment
// or an edited row changes nothing. Its args follow its placeholders.
func (s batchScope) anchorCond() (string, []any) {
	cond := "chat_message_id = transform(toString(id), ?, ?, '')" +
		" AND organization_id = transform(toString(id), ?, ?, '')" +
		" AND project_id = transform(toString(id), ?, ?, '')"
	return cond, []any{
		s.ids, s.values(func(r Record) string { return r.ChatMessageID }),
		s.ids, s.values(func(r Record) string { return r.OrganizationID }),
		s.ids, s.values(func(r Record) string { return r.ProjectID }),
	}
}

// targetCond selects the anchored copies the mutation rewrites: those still
// unattributed. Its args follow its placeholders.
func (s batchScope) targetCond() (string, []any) {
	cond, args := s.anchorCond()
	return unattributedCond + " AND " + cond, args
}

func (s batchScope) values(field func(Record) string) []string {
	out := make([]string, len(s.records))
	for i, r := range s.records {
		out[i] = field(r)
	}
	return out
}

// maxStatementBytes is the bound length of the batch's longest statement.
func (s batchScope) maxStatementBytes() int {
	longest := 0
	for _, build := range []func() (string, []any){s.countQuery, s.mutationQuery, s.refoldQuery, s.verifyQuery} {
		query, args := build()
		longest = max(longest, boundLen(query, args))
	}
	return longest
}

type targetCounts struct {
	// findings is the number of findings with a target copy.
	findings int64

	// copies is the number of target copies.
	copies int64

	// anchored is the number of findings with a copy anchored as the CSV says.
	anchored int64

	// present is the number of findings stored at all.
	present int64
}

func (s batchScope) countQuery() (string, []any) {
	scope, scopeArgs := s.scopeWhere()
	target, targetArgs := s.targetCond()
	anchor, anchorArgs := s.anchorCond()
	query := "SELECT uniqExactIf(id, " + target + "), countIf(" + target + "), uniqExactIf(id, " + anchor + "), uniqExact(id) FROM risk_findings WHERE " + scope

	args := make([]any, 0, 2*len(targetArgs)+len(anchorArgs)+len(scopeArgs))
	args = append(args, targetArgs...)
	args = append(args, targetArgs...)
	args = append(args, anchorArgs...)
	args = append(args, scopeArgs...)
	return query, args
}

func countTargets(ctx context.Context, ch chrepo.CHTX, s batchScope) (targetCounts, error) {
	query, args := s.countQuery()
	rows, err := ch.Query(ctx, query, args...)
	if err != nil {
		return targetCounts{}, fmt.Errorf("count backfill targets: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var findings, copies, anchored, present uint64
	if rows.Next() {
		if err := rows.Scan(&findings, &copies, &anchored, &present); err != nil {
			return targetCounts{}, fmt.Errorf("scan backfill target counts: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return targetCounts{}, fmt.Errorf("read backfill target counts: %w", err)
	}
	return targetCounts{findings: int64(findings), copies: int64(copies), anchored: int64(anchored), present: int64(present)}, nil // #nosec G115 -- counts are bounded by the batch's row count
}

// mutationQuery rewrites the batch's target copies in place. Each attribution
// column is only filled where it is empty, and only from a non-empty CSV
// value: a value already stored, such as an assistant link an earlier
// backfill stamped, is never overwritten. Values are bound, never inlined:
// strings go through the driver's escaping, and message times travel as
// nanosecond integers because the driver binds time.Time at second precision.
func (s batchScope) mutationQuery() (string, []any) {
	sets := make([]string, 0, len(attributionColumns)+1)
	var args []any
	for _, col := range attributionColumns {
		var ids, values []string
		for _, r := range s.records {
			if v := col.value(r); v != "" {
				ids = append(ids, r.ID.String())
				values = append(values, v)
			}
		}
		if len(ids) == 0 {
			continue
		}
		sets = append(sets, col.name+" = if("+col.name+" = '', transform(toString(id), ?, ?, ''), toString("+col.name+"))")
		args = append(args, ids, values)
	}
	messageTimes := make([]int64, len(s.records))
	for i, r := range s.records {
		messageTimes[i] = r.MessageCreatedAt.UnixNano()
	}
	sets = append(sets, "message_created_at = fromUnixTimestamp64Nano(transform(toString(id), ?, CAST(? AS Array(Int64)), toUnixTimestamp64Nano(message_created_at)))")
	args = append(args, s.ids, messageTimes)

	scope, scopeArgs := s.scopeWhere()
	cond, condArgs := s.targetCond()
	args = append(args, scopeArgs...)
	args = append(args, condArgs...)
	return "ALTER TABLE risk_findings UPDATE " + strings.Join(sets, ", ") + " WHERE " + scope + " AND " + cond, args
}

// applyAttribution runs the mutation and waits for it to finish on every
// replica (mutations_sync = 2), so the refold that follows reads the
// rewritten values.
func applyAttribution(ctx context.Context, ch chrepo.CHTX, s batchScope) error {
	query, args := s.mutationQuery()
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"mutations_sync": 2}))
	if err := ch.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("apply attribution to batch [%s..%s]: %w", s.ids[0], s.ids[len(s.ids)-1], err)
	}
	return nil
}

// refoldQuery re-runs risk_finding_states_mv's fold over every enforcing,
// anchored copy of the batch's findings. A finding with no anchored copy is
// left alone.
func (s batchScope) refoldQuery() (string, []any) {
	where, args := s.scopeWhere()
	anchor, anchorArgs := s.anchorCond()
	return "INSERT INTO risk_finding_states (" + statesColumns + ") SELECT " + statesProjection +
		" FROM risk_findings WHERE shadow = 0 AND " + where + " AND " + anchor +
		" GROUP BY organization_id, project_id, id", append(args, anchorArgs...)
}

// refoldStates inserts the refold, so the analytics states pick up the
// rewritten attribution. The insert is synchronous so the batch is durable
// when this returns.
func refoldStates(ctx context.Context, ch chrepo.CHTX, s batchScope) error {
	query, args := s.refoldQuery()
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"async_insert": 0}))
	if err := ch.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("refold risk_finding_states for batch [%s..%s]: %w", s.ids[0], s.ids[len(s.ids)-1], err)
	}
	return nil
}

// verifyQuery counts the batch's findings whose merged state attribution
// differs from a fresh fold of their anchored copies, using the view's own
// version key and non-empty conditions.
func (s batchScope) verifyQuery() (string, []any) {
	folds := make([]string, 0, len(stateAttributionColumns))
	merges := make([]string, 0, len(stateAttributionColumns))
	diffs := make([]string, 0, len(stateAttributionColumns))
	for _, col := range stateAttributionColumns {
		folds = append(folds, "argMaxIf(toString("+col+"), "+versionKeySQL+", "+col+" != '') AS f_"+col)
		merges = append(merges, "argMaxIfMerge("+col+") AS s_"+col)
		diffs = append(diffs, "f_"+col+" != s_"+col)
	}
	where, whereArgs := s.scopeWhere()
	anchor, anchorArgs := s.anchorCond()
	query := "SELECT count() FROM (SELECT organization_id, project_id, id, " + strings.Join(folds, ", ") +
		" FROM risk_findings WHERE shadow = 0 AND " + where + " AND " + anchor +
		" GROUP BY organization_id, project_id, id) AS f" +
		" LEFT JOIN (SELECT organization_id, project_id, id, " + strings.Join(merges, ", ") +
		" FROM risk_finding_states WHERE organization_id IN ? AND id IN ? GROUP BY organization_id, project_id, id) AS s" +
		" USING (organization_id, project_id, id) WHERE " + strings.Join(diffs, " OR ")

	args := make([]any, 0, len(whereArgs)+len(anchorArgs)+2)
	args = append(args, whereArgs...)
	args = append(args, anchorArgs...)
	args = append(args, s.orgs, s.ids)
	return query, args
}

func countStateMismatches(ctx context.Context, ch chrepo.CHTX, s batchScope) (int64, error) {
	query, args := s.verifyQuery()
	rows, err := ch.Query(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("verify risk_finding_states: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var mismatches uint64
	if rows.Next() {
		if err := rows.Scan(&mismatches); err != nil {
			return 0, fmt.Errorf("scan risk_finding_states verification: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read risk_finding_states verification: %w", err)
	}
	return int64(mismatches), nil // #nosec G115 -- bounded by the batch's row count
}

// boundLen is the length of query once the driver binds args into its
// positional placeholders. It mirrors clickhouse-go's formatting of the
// argument types these statements bind: a string is quoted with its
// backslashes and quotes escaped, a slice is bracketed and comma-separated,
// and an integer is written in decimal.
func boundLen(query string, args []any) int {
	n := len(query) - strings.Count(query, "?")
	for _, a := range args {
		n += boundArgLen(a)
	}
	return n
}

func boundArgLen(a any) int {
	switch v := a.(type) {
	case string:
		return len(v) + 2 + strings.Count(v, `\`) + strings.Count(v, "'")
	case int64:
		return len(strconv.FormatInt(v, 10))
	case []string:
		n := 2 + max(0, 2*(len(v)-1))
		for _, e := range v {
			n += boundArgLen(e)
		}
		return n
	case []int64:
		n := 2 + max(0, 2*(len(v)-1))
		for _, e := range v {
			n += boundArgLen(e)
		}
		return n
	default:
		panic(fmt.Sprintf("boundArgLen: unsupported argument type %T", a))
	}
}
