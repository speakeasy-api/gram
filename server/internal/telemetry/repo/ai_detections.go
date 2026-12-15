package repo

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/Masterminds/squirrel"

	"github.com/speakeasy-api/gram/server/internal/o11y"
)

// aiDetectionCategories is the category vocabulary accepted on the way into
// ClickHouse. The column is LowCardinality(String), so extending it needs no
// migration — but it must stay in step with aitargets.KnownCategories, which
// the scan-report ingest enforces at the API boundary. This layer cannot
// import that package without inverting the dependency, so
// TestUpsertAIDetectionsAcceptsEveryKnownCategory holds the two in step.
var aiDetectionCategories = []string{"harness", "assistant", "local_model"}

// UpsertAIDetectionParams is one (organization, target, device, user, signal)
// detection observation from a device-agent AI scan.
type UpsertAIDetectionParams struct {
	OrganizationID string
	TargetID       string
	DeviceSerial   string
	UserEmail      string
	Signal         string
	Category       string
	Version        string
	SeenAt         time.Time
	UpdatedAt      time.Time
}

// AIDetectionRow is the merged state of one detection key, resolved across
// ReplacingMergeTree row versions with argMax/min/max the way the shadow MCP
// inventory reads resolve theirs.
type AIDetectionRow struct {
	TargetID     string    `ch:"target_id"`
	DeviceSerial string    `ch:"device_serial"`
	UserEmail    string    `ch:"user_email"`
	Signal       string    `ch:"signal"`
	Category     string    `ch:"category"`
	Version      string    `ch:"version"`
	FirstSeen    time.Time `ch:"first_seen"`
	LastSeen     time.Time `ch:"last_seen"`
	// UpdatedAt is aliased max_updated_at in queries: an alias equal to the
	// base column name is substituted into sibling argMax aggregates and
	// trips ILLEGAL_AGGREGATION.
	UpdatedAt time.Time `ch:"max_updated_at"`
}

type aiDetectionUpsert struct {
	OrganizationID string
	TargetID       string
	DeviceSerial   string
	UserEmail      string
	Signal         string
	Category       string
	Version        string
	FirstSeen      time.Time
	LastSeen       time.Time
	UpdatedAt      time.Time
}

type aiDetectionKey struct {
	OrganizationID string
	DeviceSerial   string
	UserEmail      string
	TargetID       string
	Signal         string
}

type aiDetectionScope struct {
	OrganizationID string
	DeviceSerial   string
	UserEmail      string
}

// UpsertAIDetections merges the given detections with any existing rows (one
// batched lookup per reporting device+user scope) and writes them with an
// acknowledged async insert. ClickHouse buffers the tiny batch, while
// wait_for_async_insert=1 preserves the immediate visibility required by the
// read-merge-write cycle.
// It also reports which target ids were new to the organization: rows are
// merged per reporting device and user, so "new here" is not "new anywhere",
// and only an organization-wide check can tell a genuinely new agent from a
// known one appearing on a second laptop.
func (q *Queries) UpsertAIDetections(ctx context.Context, args []UpsertAIDetectionParams) ([]string, error) {
	if len(args) == 0 {
		return nil, nil
	}

	upserts := make(map[aiDetectionKey]*aiDetectionUpsert, len(args))
	for _, arg := range args {
		if arg.OrganizationID == "" {
			return nil, fmt.Errorf("validating ai detection: organization id is required")
		}
		if arg.TargetID == "" {
			return nil, fmt.Errorf("validating ai detection: target id is required")
		}
		if arg.UserEmail == "" {
			return nil, fmt.Errorf("validating ai detection: user email is required")
		}
		if arg.Signal != "installed" && arg.Signal != "running" {
			return nil, fmt.Errorf("validating ai detection: invalid signal %q", arg.Signal)
		}
		if !slices.Contains(aiDetectionCategories, arg.Category) {
			return nil, fmt.Errorf("validating ai detection: invalid category %q", arg.Category)
		}
		if arg.SeenAt.IsZero() {
			return nil, fmt.Errorf("validating ai detection: seen at is required")
		}
		seenAt := arg.SeenAt
		updatedAt := arg.UpdatedAt
		if updatedAt.IsZero() {
			updatedAt = time.Now()
		}

		key := aiDetectionKey{
			OrganizationID: arg.OrganizationID,
			DeviceSerial:   arg.DeviceSerial,
			UserEmail:      arg.UserEmail,
			TargetID:       arg.TargetID,
			Signal:         arg.Signal,
		}
		upsert := upserts[key]
		if upsert == nil {
			upserts[key] = &aiDetectionUpsert{
				OrganizationID: arg.OrganizationID,
				TargetID:       arg.TargetID,
				DeviceSerial:   arg.DeviceSerial,
				UserEmail:      arg.UserEmail,
				Signal:         arg.Signal,
				Category:       arg.Category,
				Version:        arg.Version,
				FirstSeen:      seenAt.UTC(),
				LastSeen:       seenAt.UTC(),
				UpdatedAt:      updatedAt.UTC(),
			}
			continue
		}
		if arg.Category != "" {
			upsert.Category = arg.Category
		}
		if arg.Version != "" {
			upsert.Version = arg.Version
		}
		if seenAt.UTC().Before(upsert.FirstSeen) {
			upsert.FirstSeen = seenAt.UTC()
		}
		if seenAt.UTC().After(upsert.LastSeen) {
			upsert.LastSeen = seenAt.UTC()
		}
		if updatedAt.UTC().After(upsert.UpdatedAt) {
			upsert.UpdatedAt = updatedAt.UTC()
		}
	}

	// Fetch existing rows with one batched lookup per (org, device, user)
	// scope — a scan report always lands in exactly one scope, so the usual
	// case is a single lookup covering every target in the report.
	targetsByScope := make(map[aiDetectionScope][]string)
	for _, upsert := range upserts {
		scope := aiDetectionScope{
			OrganizationID: upsert.OrganizationID,
			DeviceSerial:   upsert.DeviceSerial,
			UserEmail:      upsert.UserEmail,
		}
		targetsByScope[scope] = append(targetsByScope[scope], upsert.TargetID)
	}
	for scope, targetIDs := range targetsByScope {
		existingRows, err := q.listAIDetectionRowsByScope(ctx, scope, targetIDs)
		if err != nil {
			return nil, err
		}
		for _, existing := range existingRows {
			key := aiDetectionKey{
				OrganizationID: scope.OrganizationID,
				DeviceSerial:   scope.DeviceSerial,
				UserEmail:      scope.UserEmail,
				TargetID:       existing.TargetID,
				Signal:         existing.Signal,
			}
			upsert, ok := upserts[key]
			if !ok {
				continue
			}
			if upsert.Version == "" {
				upsert.Version = existing.Version
			}
			if existing.FirstSeen.Before(upsert.FirstSeen) {
				upsert.FirstSeen = existing.FirstSeen
			}
			if existing.LastSeen.After(upsert.LastSeen) {
				upsert.LastSeen = existing.LastSeen
			}
			// The merged row must dominate the state read above or the
			// argMax(_, updated_at) reads resolve against a stale row.
			if !upsert.UpdatedAt.After(existing.UpdatedAt) {
				upsert.UpdatedAt = existing.UpdatedAt.Add(time.Nanosecond)
			}
		}
	}

	// Asked before the insert, so the answer describes the organization as it
	// was: which of these targets it had never seen on any device, by any user.
	firstInOrganization, err := q.listUnseenOrganizationTargets(ctx, upserts)
	if err != nil {
		return nil, err
	}

	rows := make([]*aiDetectionUpsert, 0, len(upserts))
	for _, upsert := range upserts {
		rows = append(rows, upsert)
	}
	if err := q.insertAIDetectionRows(ctx, rows); err != nil {
		return nil, fmt.Errorf("upserting ai detections: %w", err)
	}

	return firstInOrganization, nil
}

// listUnseenOrganizationTargets returns the target ids in this batch that the
// organization has no detection for yet.
//
// The read-merge-write above is keyed by device serial and user email, because
// that is the storage key. That makes its notion of "existing" per-device: a
// harness already known on one laptop looks brand new on the next one. An
// organization-wide question needs its own lookup, keyed on nothing but the
// organization and the target.
//
// ReplacingMergeTree may hold unmerged duplicates, which does not matter here:
// the question is existence, and any surviving row answers it.
func (q *Queries) listUnseenOrganizationTargets(ctx context.Context, upserts map[aiDetectionKey]*aiDetectionUpsert) ([]string, error) {
	byOrganization := map[string]map[string]struct{}{}
	for key := range upserts {
		targets, ok := byOrganization[key.OrganizationID]
		if !ok {
			targets = map[string]struct{}{}
			byOrganization[key.OrganizationID] = targets
		}
		targets[key.TargetID] = struct{}{}
	}

	var unseen []string
	for organizationID, targets := range byOrganization {
		targetIDs := make([]string, 0, len(targets))
		for targetID := range targets {
			targetIDs = append(targetIDs, targetID)
		}
		sort.Strings(targetIDs)

		query, queryArgs, err := sq.Select("DISTINCT target_id").
			From("ai_detections").
			Where("organization_id = ?", organizationID).
			Where(squirrel.Eq{"target_id": targetIDs}).
			ToSql()
		if err != nil {
			return nil, fmt.Errorf("building organization target lookup query: %w", err)
		}

		seen := map[string]struct{}{}
		err = func() error {
			rows, err := q.conn.Query(ctx, query, queryArgs...)
			if err != nil {
				return fmt.Errorf("querying organization targets: %w", err)
			}
			defer o11y.NoLogDefer(func() error { return rows.Close() })

			for rows.Next() {
				var targetID string
				if err := rows.Scan(&targetID); err != nil {
					return fmt.Errorf("scanning organization target: %w", err)
				}
				seen[targetID] = struct{}{}
			}

			return rows.Err()
		}()
		if err != nil {
			return nil, err
		}

		for _, targetID := range targetIDs {
			if _, ok := seen[targetID]; !ok {
				unseen = append(unseen, targetID)
			}
		}
	}

	sort.Strings(unseen)

	return unseen, nil
}

// insertAIDetectionRows buffers tiny batches with async_insert=1 and waits for
// the server flush with wait_for_async_insert=1, so the next read sees the rows.
// Timestamps are sent as fromUnixTimestamp64Nano expressions
// because clickhouse-go's positional binder truncates time.Time arguments to
// whole seconds, which collapses distinct updated_at versions written within
// the same second and makes the argMax(_, updated_at) reads nondeterministic.
func (q *Queries) insertAIDetectionRows(ctx context.Context, rows []*aiDetectionUpsert) error {
	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"async_insert":          1,
		"wait_for_async_insert": 1,
	}))

	builder := sq.Insert("ai_detections").
		Columns(
			"organization_id",
			"target_id",
			"device_serial",
			"user_email",
			"signal",
			"category",
			"version",
			"first_seen",
			"last_seen",
			"updated_at",
		)

	for _, row := range rows {
		builder = builder.Values(
			row.OrganizationID,
			row.TargetID,
			row.DeviceSerial,
			row.UserEmail,
			row.Signal,
			row.Category,
			row.Version,
			squirrel.Expr("fromUnixTimestamp64Nano(?)", row.FirstSeen.UTC().UnixNano()),
			squirrel.Expr("fromUnixTimestamp64Nano(?)", row.LastSeen.UTC().UnixNano()),
			squirrel.Expr("fromUnixTimestamp64Nano(?)", row.UpdatedAt.UTC().UnixNano()),
		)
	}

	query, queryArgs, err := builder.ToSql()
	if err != nil {
		return fmt.Errorf("building ai detection insert query: %w", err)
	}

	if err := q.conn.Exec(ctx, query, queryArgs...); err != nil {
		return fmt.Errorf("inserting ai detection rows: %w", err)
	}

	return nil
}

func (q *Queries) listAIDetectionRowsByScope(ctx context.Context, scope aiDetectionScope, targetIDs []string) ([]AIDetectionRow, error) {
	if len(targetIDs) == 0 {
		return []AIDetectionRow{}, nil
	}

	sb := sq.Select(
		"target_id",
		"device_serial",
		"user_email",
		"signal",
		"argMax(category, updated_at) AS category",
		"argMaxIf(version, updated_at, version != '') AS version",
		"min(first_seen) AS first_seen",
		"max(last_seen) AS last_seen",
		"max(updated_at) AS max_updated_at",
	).
		From("ai_detections").
		Where("organization_id = ?", scope.OrganizationID).
		Where("device_serial = ?", scope.DeviceSerial).
		// This is a storage-key lookup for the read-merge-write cycle, not an
		// analytics filter: user_email is part of the ai_detections sort key
		// and rows must be matched exactly as written, or merges would move
		// rows between keys as the identity map changes.
		Where("user_email = ?", scope.UserEmail). //nolint:glint // norawuseremailfilter: exact sort-key lookup, not identity-scoped analytics
		Where(squirrel.Eq{"target_id": targetIDs}).
		GroupBy("organization_id", "target_id", "device_serial", "user_email", "signal") //nolint:glint // norawuseremailfilter: grouping by the exact sort key to resolve row versions, not identity bucketing

	query, queryArgs, err := sb.ToSql()
	if err != nil {
		return nil, fmt.Errorf("building ai detection scope lookup query: %w", err)
	}

	rows, err := q.conn.Query(ctx, query, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("querying ai detection scope lookup: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return rows.Close() })

	result := make([]AIDetectionRow, 0, len(targetIDs))
	for rows.Next() {
		var row AIDetectionRow
		if err := rows.ScanStruct(&row); err != nil {
			return nil, fmt.Errorf("scanning ai detection scope lookup row: %w", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating ai detection scope lookup rows: %w", err)
	}

	return result, nil
}

// ListAIDetectionSummariesParams filters the per-target aggregation. Both
// filters are optional; empty slices mean no restriction.
type ListAIDetectionSummariesParams struct {
	OrganizationID string
	// TargetID restricts to one detection target; empty is every target.
	TargetID string
	// Categories restricts to detections stored with these categories.
	Categories []string
	// UserEmails restricts to detections attributed to these normalized
	// emails (the team-filter pushdown).
	UserEmails []string
	// ExactUserEmail restricts to one canonical enrolled-user identity.
	ExactUserEmail string
	// CanonicalIdentityOrg enables the identity fold for the UserEmails
	// and ExactUserEmail filters: the org id folds, "" does not.
	CanonicalIdentityOrg string
}

// AIDetectionSummaryRow aggregates one target's detections across an
// organization. Aggregating over unmerged ReplacingMergeTree versions is
// sound here: the merge preserves min(first_seen)/max(last_seen), so stale
// versions never widen the true range, and the uniq counts key on columns
// that are part of the sort key.
type AIDetectionSummaryRow struct {
	TargetID string `ch:"target_id"`
	// Category is aliased detected_category in the query: an alias equal to
	// the base column name would be substituted into the WHERE category
	// filter and trip ILLEGAL_AGGREGATION.
	Category    string    `ch:"detected_category"`
	UserCount   uint64    `ch:"user_count"`
	DeviceCount uint64    `ch:"device_count"`
	Signals     []string  `ch:"signals"`
	Versions    []string  `ch:"versions"`
	FirstSeen   time.Time `ch:"first_seen"`
	LastSeen    time.Time `ch:"last_seen"`
}

// ListAIDetectionSummaries aggregates detections per target for one
// organization, most recently seen first.
func (q *Queries) ListAIDetectionSummaries(ctx context.Context, arg ListAIDetectionSummariesParams) ([]AIDetectionSummaryRow, error) {
	query, queryArgs, err := buildListAIDetectionSummariesQuery(arg)
	if err != nil {
		return nil, err
	}

	rows, err := q.conn.Query(ctx, query, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("querying ai detection summaries: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return rows.Close() })

	result := []AIDetectionSummaryRow{}
	for rows.Next() {
		var row AIDetectionSummaryRow
		if err := rows.ScanStruct(&row); err != nil {
			return nil, fmt.Errorf("scanning ai detection summary row: %w", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating ai detection summary rows: %w", err)
	}

	return result, nil
}

// resolvedAIDetections is the inner read every aggregation of ai_detections
// starts from: one row per storage key with that key's ReplacingMergeTree
// versions resolved, so the outer aggregates count each detection once. The
// filters sit on this read, where organization_id and target_id lead the
// sort key, so ClickHouse prunes by key; an empty targetID reads every
// target.
func resolvedAIDetections(organizationID, targetID string) squirrel.SelectBuilder {
	resolved := sq.Select(
		"organization_id",
		"target_id",
		"device_serial",
		"user_email",
		"signal",
		"argMax(category, updated_at) AS resolved_category",
		"argMaxIf(version, updated_at, version != '') AS resolved_version",
		"min(first_seen) AS resolved_first_seen",
		"max(last_seen) AS resolved_last_seen",
	).
		From("ai_detections").
		Where("organization_id = ?", organizationID).
		GroupBy("organization_id", "target_id", "device_serial", "user_email", "signal") //nolint:glint // norawuseremailfilter: resolve ReplacingMergeTree rows by their exact storage key before canonical identity folding
	if targetID != "" {
		resolved = resolved.Where("target_id = ?", targetID)
	}
	return resolved
}

// aiDetectionEvidenceAggregates are the evidence columns every aggregation
// over resolvedAIDetections reports, whether it buckets by target or by
// person, so the inventory row and its per-user rows are computed alike.
var aiDetectionEvidenceAggregates = []string{
	"uniqExactIf(device_serial, device_serial != '') AS device_count",
	"arraySort(groupUniqArray(signal)) AS signals",
	"arraySort(groupUniqArrayIf(resolved_version, resolved_version != '')) AS versions",
	"min(resolved_first_seen) AS first_seen",
	"max(resolved_last_seen) AS last_seen",
}

// foldedUserEmailExpr is the user_email column folded through the identity
// map when a canonical org is set, and the bare column otherwise.
func foldedUserEmailExpr(canonicalOrgLit string) string {
	if canonicalOrgLit == "" {
		return "user_email"
	}
	return canonicalEmailExpr(canonicalOrgLit, "user_email")
}

func buildListAIDetectionSummariesQuery(arg ListAIDetectionSummariesParams) (string, []any, error) {
	canonicalOrgLit := canonicalIdentityOrgLiteral(arg.CanonicalIdentityOrg)
	userEmailExpr := foldedUserEmailExpr(canonicalOrgLit)

	sb := sq.Select(
		"target_id",
		"argMax(resolved_category, resolved_last_seen) AS detected_category",
		"uniqExact("+userEmailExpr+") AS user_count",
	).
		Columns(aiDetectionEvidenceAggregates...).
		FromSelect(resolvedAIDetections(arg.OrganizationID, arg.TargetID), "resolved_ai_detections")

	if len(arg.Categories) > 0 {
		sb = sb.Where(squirrel.Eq{"resolved_category": arg.Categories})
	}
	if len(arg.UserEmails) > 0 {
		// Fold the team filter through the identity map when set, so
		// detections stored under an employee's linked alias emails still
		// match their directory email.
		if canonicalOrgLit != "" {
			sb = sb.Where(canonicalEmailFilter(canonicalOrgLit, "user_email", arg.UserEmails))
		} else {
			sb = sb.Where(squirrel.Eq{"user_email": arg.UserEmails}) //nolint:glint // norawuseremailfilter: no canonical org to fold under; both sides are lowercase-normalized
		}
	}
	if arg.ExactUserEmail != "" {
		if canonicalOrgLit != "" {
			sb = sb.Where(canonicalEmailFilter(canonicalOrgLit, "user_email", []string{arg.ExactUserEmail}))
		} else {
			sb = sb.Where("lowerUTF8(user_email) = ?", arg.ExactUserEmail) //nolint:glint // norawuseremailfilter: no canonical org to fold under; both sides are lowercase-normalized
		}
	}

	sb = sb.GroupBy("organization_id", "target_id").
		OrderBy("last_seen DESC", "target_id ASC")

	query, args, err := withCanonicalFoldSettings(sb, canonicalOrgLit).ToSql()
	if err != nil {
		return "", nil, fmt.Errorf("building ai detection summary query: %w", err)
	}

	return query, args, nil
}

// ListAIDetectionUsersParams names the target to expand into the users it
// was detected for.
type ListAIDetectionUsersParams struct {
	OrganizationID string
	TargetID       string
	AfterEmail     string
	// CanonicalIdentityOrg enables the identity fold on user_email: the org
	// id folds, "" does not. Folded, a person's alias emails collapse into one row.
	CanonicalIdentityOrg string
}

// AIDetectionDeviceRow aggregates evidence for a reported serial and canonical user.
// No row is emitted for an empty serial.
type AIDetectionDeviceRow struct {
	UserEmail    string    `ch:"person_email"`
	DeviceSerial string    `ch:"device_serial"`
	Signals      []string  `ch:"signals"`
	Versions     []string  `ch:"versions"`
	FirstSeen    time.Time `ch:"first_seen"`
	LastSeen     time.Time `ch:"last_seen"`
}

// AIDetectionUserRow aggregates one target's detections for one user, over
// unmerged ReplacingMergeTree versions on the same grounds as
// AIDetectionSummaryRow.
type AIDetectionUserRow struct {
	Devices []AIDetectionDeviceRow
	// UserEmail is aliased person_email in the query: the folded expression
	// reads the base user_email column, and an alias of the same name would
	// shadow it in GROUP BY. One row is one person, however many emails the
	// fold collapsed into it.
	UserEmail   string    `ch:"person_email"`
	DeviceCount uint64    `ch:"device_count"`
	Signals     []string  `ch:"signals"`
	Versions    []string  `ch:"versions"`
	FirstSeen   time.Time `ch:"first_seen"`
	LastSeen    time.Time `ch:"last_seen"`
}

// ListAIDetectionUsers aggregates one target's detections per user for one
// organization, most recently seen first.
func (q *Queries) ListAIDetectionUsers(ctx context.Context, arg ListAIDetectionUsersParams) ([]AIDetectionUserRow, error) {
	query, queryArgs, err := buildListAIDetectionUsersQuery(arg)
	if err != nil {
		return nil, err
	}

	rows, err := q.conn.Query(ctx, query, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("querying ai detection users: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return rows.Close() })

	result := []AIDetectionUserRow{}
	for rows.Next() {
		var row AIDetectionUserRow
		var serials []string
		var signals, versions [][]string
		var firstSeen, lastSeen []time.Time
		if err := rows.Scan(&row.UserEmail, &row.DeviceCount, &row.Signals, &row.Versions, &row.FirstSeen, &row.LastSeen,
			&serials, &signals, &versions, &firstSeen, &lastSeen); err != nil {
			return nil, fmt.Errorf("scanning ai detection user row: %w", err)
		}
		// The eleventh user is only pagination lookahead, not visible evidence.
		if len(result) < 10 {
			for i, serial := range serials {
				row.Devices = append(row.Devices, AIDetectionDeviceRow{
					UserEmail: row.UserEmail, DeviceSerial: serial,
					Signals: signals[i], Versions: versions[i], FirstSeen: firstSeen[i], LastSeen: lastSeen[i],
				})
			}
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating ai detection user rows: %w", err)
	}
	return result, nil
}

// User totals and bounded device evidence must come from the same table read:
// separate queries (including repeated CTE references) can see different ingestion
// states. Rank canonical users in that one resolved stream before constructing
// device arrays, retaining every row of the first eleven users, including empty
// serials for full user totals. Then aggregate by device and roll up by person.
func buildListAIDetectionUsersQuery(arg ListAIDetectionUsersParams) (string, []any, error) {
	if arg.TargetID == "" {
		return "", nil, fmt.Errorf("building ai detection users query: target id is required")
	}
	canonicalOrgLit := canonicalIdentityOrgLiteral(arg.CanonicalIdentityOrg)
	folded := sq.Select(foldedUserEmailExpr(canonicalOrgLit)+" AS person_email",
		"device_serial", "signal", "resolved_version", "resolved_first_seen", "resolved_last_seen").
		FromSelect(resolvedAIDetections(arg.OrganizationID, arg.TargetID), "resolved_ai_detections")
	// dense_rank counts people rather than signal/device rows, so neither a busy
	// user nor linked aliases can consume another user's place in the page.
	ranked := sq.Select("*", "dense_rank() OVER (ORDER BY person_email ASC) AS user_rank").
		FromSelect(folded, "canonical_ai_detections").
		Where(squirrel.Gt{"person_email": arg.AfterEmail})
	page := sq.Select("*").FromSelect(ranked, "ranked_ai_detections").Where("user_rank <= 11")
	devices := sq.Select("person_email", "user_rank", "device_serial").
		Columns(
			"arraySort(groupUniqArrayIf(signal, user_rank <= 10)) AS device_signals",
			"arraySort(groupUniqArrayIf(resolved_version, resolved_version != '' AND user_rank <= 10)) AS device_versions",
			"min(resolved_first_seen) AS device_first_seen",
			"max(resolved_last_seen) AS device_last_seen",
		).
		FromSelect(page, "paged_ai_detections").
		GroupBy("person_email", "user_rank", "device_serial")
	users := sq.Select("person_email",
		"countIf(device_serial != '') AS device_count",
		"arraySort(groupUniqArrayArray(device_signals)) AS signals",
		"arraySort(groupUniqArrayArray(device_versions)) AS versions",
		"min(device_first_seen) AS first_seen",
		"max(device_last_seen) AS last_seen",
		// The leading tuple fields sort newest first with serial as a stable
		// tiebreaker. Only visible users build device arrays; rank eleven is a
		// continuation marker, with counts/timestamps but no signal/version arrays.
		// The aggregate retains at most ten nonempty devices per visible user.
		"groupArraySortedIf(10)(tuple(-toUnixTimestamp64Nano(device_last_seen), device_serial, device_signals, device_versions, device_first_seen, device_last_seen), device_serial != '' AND user_rank <= 10) AS device_evidence",
	).
		FromSelect(devices, "device_evidence_rows").
		GroupBy("person_email").
		OrderBy("person_email ASC").
		Limit(11)
	sb := sq.Select("person_email", "device_count", "signals", "versions", "first_seen", "last_seen",
		"arrayMap(d -> d.2, device_evidence) AS device_serials",
		"arrayMap(d -> d.3, device_evidence) AS device_signals",
		"arrayMap(d -> d.4, device_evidence) AS device_versions",
		"arrayMap(d -> d.5, device_evidence) AS device_first_seen",
		"arrayMap(d -> d.6, device_evidence) AS device_last_seen",
	).FromSelect(users, "user_evidence_rows").OrderBy("person_email ASC")
	query, args, err := withCanonicalFoldSettings(sb, canonicalOrgLit).ToSql()
	if err != nil {
		return "", nil, fmt.Errorf("building ai detection users query: %w", err)
	}
	return query, args, nil
}

// InsertAIScanReceiptParams is one scan receipt: proof a device ran an AI
// scan, posted even when nothing matched.
type InsertAIScanReceiptParams struct {
	OrganizationID    string
	DeviceSerial      string
	UserEmail         string
	ScanStartedAt     time.Time
	ScanCompletedAt   time.Time
	TargetListVersion int32
	MatchCount        uint32
	ReceivedAt        time.Time
}

// InsertAIScanReceipts buffers tiny receipt batches with async_insert=1 and
// waits for the server flush so a caller's follow-up read sees them.
func (q *Queries) InsertAIScanReceipts(ctx context.Context, args []InsertAIScanReceiptParams) error {
	if len(args) == 0 {
		return nil
	}

	ctx = clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"async_insert":          1,
		"wait_for_async_insert": 1,
	}))

	builder := sq.Insert("ai_scan_receipts").
		Columns(
			"organization_id",
			"device_serial",
			"user_email",
			"scan_started_at",
			"scan_completed_at",
			"target_list_version",
			"match_count",
			"received_at",
		)

	for _, arg := range args {
		receivedAt := arg.ReceivedAt
		if receivedAt.IsZero() {
			receivedAt = time.Now()
		}
		builder = builder.Values(
			arg.OrganizationID,
			arg.DeviceSerial,
			arg.UserEmail,
			squirrel.Expr("fromUnixTimestamp64Nano(?)", arg.ScanStartedAt.UTC().UnixNano()),
			squirrel.Expr("fromUnixTimestamp64Nano(?)", arg.ScanCompletedAt.UTC().UnixNano()),
			arg.TargetListVersion,
			arg.MatchCount,
			squirrel.Expr("fromUnixTimestamp64Nano(?)", receivedAt.UTC().UnixNano()),
		)
	}

	query, queryArgs, err := builder.ToSql()
	if err != nil {
		return fmt.Errorf("building ai scan receipt insert query: %w", err)
	}

	if err := q.conn.Exec(ctx, query, queryArgs...); err != nil {
		return fmt.Errorf("inserting ai scan receipt rows: %w", err)
	}

	return nil
}

// ListAIScanReceiptsParams filters receipt reads. DeviceSerial is optional.
type ListAIScanReceiptsParams struct {
	OrganizationID string
	DeviceSerial   string
	Limit          int
}

// AIScanReceiptRow is one stored scan receipt.
type AIScanReceiptRow struct {
	DeviceSerial      string    `ch:"device_serial"`
	UserEmail         string    `ch:"user_email"`
	ScanStartedAt     time.Time `ch:"scan_started_at"`
	ScanCompletedAt   time.Time `ch:"scan_completed_at"`
	TargetListVersion int32     `ch:"target_list_version"`
	MatchCount        uint32    `ch:"match_count"`
	ReceivedAt        time.Time `ch:"received_at"`
}

// ListAIScanReceipts lists stored scan receipts for one organization, most
// recent first.
func (q *Queries) ListAIScanReceipts(ctx context.Context, arg ListAIScanReceiptsParams) ([]AIScanReceiptRow, error) {
	limit := arg.Limit
	if limit <= 0 {
		limit = 100
	}

	sb := sq.Select(
		"device_serial",
		"user_email",
		"scan_started_at",
		"scan_completed_at",
		"target_list_version",
		"match_count",
		"received_at",
	).
		From("ai_scan_receipts").
		Where("organization_id = ?", arg.OrganizationID)

	if arg.DeviceSerial != "" {
		sb = sb.Where("device_serial = ?", arg.DeviceSerial)
	}

	sb = sb.OrderBy("received_at DESC").Limit(uint64(limit))

	query, queryArgs, err := sb.ToSql()
	if err != nil {
		return nil, fmt.Errorf("building ai scan receipt list query: %w", err)
	}

	rows, err := q.conn.Query(ctx, query, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("querying ai scan receipts: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return rows.Close() })

	result := []AIScanReceiptRow{}
	for rows.Next() {
		var row AIScanReceiptRow
		if err := rows.ScanStruct(&row); err != nil {
			return nil, fmt.Errorf("scanning ai scan receipt row: %w", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating ai scan receipt rows: %w", err)
	}

	return result, nil
}
