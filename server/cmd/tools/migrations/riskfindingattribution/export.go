package riskfindingattribution

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/risk/chrepo"
	"github.com/speakeasy-api/gram/server/internal/risk/repo"
)

// DefaultBatchSize is the number of findings resolved per Postgres query and
// the most rewritten per ClickHouse mutation. Each mutation repeats its
// batch's ids in every per-column lookup, so 200 typical findings keep a
// statement near 100 KiB; Backfill shrinks a batch further when its values
// are long.
const DefaultBatchSize = 200

// stateRankSQL ranks state-change copies of a finding above its finding
// copies, the same way every risk read and risk_finding_states_mv rank them.
const stateRankSQL = "(event_kind IN ('" + chrepo.EventKindSuppression + "', '" + chrepo.EventKindUnsuppression + "'))"

// unattributedCond selects message-anchored copies whose attribution was
// never stamped. A resolved message always yields a chat id, so an empty
// chat_id on a message-anchored row means the lookup missed.
const unattributedCond = "chat_message_id != '' AND chat_id = ''"

// ExportParams bounds which findings Export considers.
type ExportParams struct {
	// OrganizationID limits the export to one organization when set.
	OrganizationID string

	// ProjectID limits the export to one project when set.
	ProjectID string

	// Since is the inclusive lower bound on the finding's created_at.
	Since *time.Time

	// Until is the exclusive upper bound on the finding's created_at.
	Until *time.Time

	// BatchSize is the number of findings resolved per Postgres query.
	BatchSize int
}

// ExportReport counts what Export found. Candidates is the sum of the other
// fields.
type ExportReport struct {
	// Candidates is the number of findings with at least one
	// message-anchored, unattributed copy.
	Candidates int64 `json:"candidates"`

	// Resolved is the number of candidates whose attribution resolved.
	Resolved int64 `json:"resolved"`

	// NotFoundInProject is the number of candidates whose message does not
	// resolve in the finding's own project.
	NotFoundInProject int64 `json:"not_found_in_project"`

	// InvalidAnchor is the number of candidates with a malformed message or
	// project id.
	InvalidAnchor int64 `json:"invalid_anchor"`

	// UnencodableValue is the number of candidates whose resolved
	// attribution holds a carriage return and so was not exported.
	UnencodableValue int64 `json:"unencodable_value"`
}

func (r *ExportReport) count(s Status) {
	r.Candidates++
	switch s {
	case StatusResolved:
		r.Resolved++
	case StatusNotFoundInProject:
		r.NotFoundInProject++
	case StatusInvalidAnchor:
		r.InvalidAnchor++
	case StatusUnencodableValue:
		r.UnencodableValue++
	}
}

// candidate is one finding with an unattributed copy, read from ClickHouse.
// Its anchor and createdAt come from its latest unattributed copy; the
// created_at range spans every copy.
type candidate struct {
	id             uuid.UUID
	organizationID string
	projectID      string
	chatMessageID  string
	createdAt      time.Time
	firstCreatedAt time.Time
	lastCreatedAt  time.Time
}

// Export lists the findings with a message-anchored, unattributed copy,
// resolves each one's attribution from Postgres exactly as the ClickHouse
// findings writer does, and writes one record per finding to out. Unresolved
// findings are written too, with the reason in their status, so the CSV
// accounts for every candidate. A finding is a candidate even when a later
// copy is attributed: the stale copy can still win the Risk Events listing,
// and Backfill only ever rewrites unattributed copies.
//
// pg should be the primary (or a replica known to be caught up): the misses
// being repaired came from a lagging replica in the first place.
func Export(ctx context.Context, ch chrepo.CHTX, pg repo.DBTX, p ExportParams, out *Writer) (ExportReport, error) {
	report := ExportReport{Candidates: 0, Resolved: 0, NotFoundInProject: 0, InvalidAnchor: 0, UnencodableValue: 0}
	if p.BatchSize <= 0 {
		return report, errors.New("batch size must be positive")
	}

	query, args := candidatesQuery(p)
	rows, err := ch.Query(ctx, query, args...)
	if err != nil {
		return report, fmt.Errorf("query unattributed findings: %w", err)
	}
	defer func() { _ = rows.Close() }()

	flush := func(batch []candidate) error {
		records, err := resolve(ctx, pg, batch)
		if err != nil {
			return err
		}
		for _, rec := range records {
			if err := out.Write(rec); err != nil {
				return err
			}
			report.count(rec.Status)
		}
		return nil
	}

	batch := make([]candidate, 0, p.BatchSize)
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.organizationID, &c.projectID, &c.chatMessageID, &c.createdAt, &c.firstCreatedAt, &c.lastCreatedAt); err != nil {
			return report, fmt.Errorf("scan unattributed finding: %w", err)
		}
		c.createdAt = c.createdAt.UTC()
		c.firstCreatedAt = c.firstCreatedAt.UTC()
		c.lastCreatedAt = c.lastCreatedAt.UTC()
		batch = append(batch, c)
		if len(batch) == p.BatchSize {
			if err := flush(batch); err != nil {
				return report, err
			}
			batch = batch[:0]
		}
	}
	if err := rows.Err(); err != nil {
		return report, fmt.Errorf("read unattributed findings: %w", err)
	}
	if err := flush(batch); err != nil {
		return report, err
	}

	if err := out.Flush(); err != nil {
		return report, err
	}
	return report, nil
}

// candidatesQuery selects each finding with an unattributed copy whose
// created_at is within the bounds. The created_at range spans every copy of
// the finding, inside the bounds or not, so Backfill reaches each copy: a
// rescan republishes a finding id with a new scan time. Gathering that range
// reads the id column across the organization and project bounds, but not
// the time bounds, once per export.
func candidatesQuery(p ExportParams) (string, []any) {
	var tenant []string
	var tenantArgs []any
	if p.OrganizationID != "" {
		tenant = append(tenant, "organization_id = ?")
		tenantArgs = append(tenantArgs, p.OrganizationID)
	}
	if p.ProjectID != "" {
		tenant = append(tenant, "project_id = ?")
		tenantArgs = append(tenantArgs, p.ProjectID)
	}
	window := slices.Clone(tenant)
	windowArgs := slices.Clone(tenantArgs)
	if p.Since != nil {
		window = append(window, "created_at >= fromUnixTimestamp64Nano(?)")
		windowArgs = append(windowArgs, p.Since.UnixNano())
	}
	if p.Until != nil {
		window = append(window, "created_at < fromUnixTimestamp64Nano(?)")
		windowArgs = append(windowArgs, p.Until.UnixNano())
	}
	tenant = append(tenant, "id IN (SELECT id FROM risk_findings WHERE "+strings.Join(append(window, unattributedCond), " AND ")+")")

	// Aliases are prefixed so none shadows a column the WHERE clause or the
	// aggregates read.
	const latest = "(" + stateRankSQL + ", inserted_at)"
	query := `SELECT id,
	argMaxIf(organization_id, ` + latest + `, ` + unattributedCond + `) AS c_organization_id,
	argMaxIf(project_id, ` + latest + `, ` + unattributedCond + `) AS c_project_id,
	argMaxIf(chat_message_id, ` + latest + `, ` + unattributedCond + `) AS c_chat_message_id,
	argMaxIf(created_at, ` + latest + `, ` + unattributedCond + `) AS c_created_at,
	min(created_at) AS c_first_created_at,
	max(created_at) AS c_last_created_at
FROM risk_findings
WHERE ` + strings.Join(tenant, " AND ") + `
GROUP BY id
ORDER BY c_first_created_at, id`

	args := make([]any, 0, len(tenantArgs)+len(windowArgs))
	args = append(args, tenantArgs...)
	args = append(args, windowArgs...)
	return query, args
}

// resolve looks up attribution for one batch with the writer's own query,
// bounded to the batch's projects, and maps each result onto the finding the
// way FindingCHWriter.ProcessBatch does, including its re-check that the
// message's project is the finding's own.
func resolve(ctx context.Context, pg repo.DBTX, batch []candidate) ([]Record, error) {
	if len(batch) == 0 {
		return nil, nil
	}

	var messageIDs, projectIDs []uuid.UUID
	seenMessages := make(map[uuid.UUID]struct{}, len(batch))
	seenProjects := make(map[uuid.UUID]struct{})
	for _, c := range batch {
		messageID, msgErr := uuid.Parse(c.chatMessageID)
		projectID, projErr := uuid.Parse(c.projectID)
		if msgErr != nil || projErr != nil {
			continue
		}
		if _, ok := seenMessages[messageID]; !ok {
			seenMessages[messageID] = struct{}{}
			messageIDs = append(messageIDs, messageID)
		}
		if _, ok := seenProjects[projectID]; !ok {
			seenProjects[projectID] = struct{}{}
			projectIDs = append(projectIDs, projectID)
		}
	}

	attribution := make(map[uuid.UUID]repo.GetChatMessageAttributionRow, len(messageIDs))
	if len(messageIDs) > 0 {
		rows, err := repo.New(pg).GetChatMessageAttribution(ctx, repo.GetChatMessageAttributionParams{
			Ids:        messageIDs,
			ProjectIds: projectIDs,
		})
		if err != nil {
			return nil, fmt.Errorf("resolve chat message attribution: %w", err)
		}
		for _, row := range rows {
			attribution[row.ID] = row
		}
	}

	records := make([]Record, 0, len(batch))
	for _, c := range batch {
		var a *repo.GetChatMessageAttributionRow
		if messageID, err := uuid.Parse(c.chatMessageID); err == nil {
			if row, found := attribution[messageID]; found {
				a = &row
			}
		}
		records = append(records, newRecord(c, a))
	}
	return records, nil
}

// newRecord maps one candidate and its attribution lookup onto a CSV record
// the way FindingCHWriter.ProcessBatch maps a finding, including its re-check
// that the message's project is the finding's own. a is nil when the lookup
// found no message.
func newRecord(c candidate, a *repo.GetChatMessageAttributionRow) Record {
	rec := Record{
		ID:               c.id,
		OrganizationID:   c.organizationID,
		ProjectID:        c.projectID,
		ChatMessageID:    c.chatMessageID,
		FirstCreatedAt:   c.firstCreatedAt,
		LastCreatedAt:    c.lastCreatedAt,
		Status:           StatusInvalidAnchor,
		ChatID:           "",
		UserID:           "",
		ExternalUserID:   "",
		AssistantID:      "",
		ChatSource:       "",
		Team:             "",
		UserEmail:        "",
		MessageCreatedAt: c.createdAt,
	}
	_, msgErr := uuid.Parse(c.chatMessageID)
	projectID, projErr := uuid.Parse(c.projectID)
	switch {
	case msgErr != nil || projErr != nil:
		return rec
	case a == nil || !a.ProjectID.Valid || a.ProjectID.UUID != projectID:
		rec.Status = StatusNotFoundInProject
		return rec
	}

	resolved := rec
	resolved.Status = StatusResolved
	resolved.ChatID = a.ChatID.String()
	resolved.UserID = a.UserID
	resolved.ExternalUserID = a.ExternalUserID
	resolved.ChatSource = chat.CanonicalSource(a.ChatSource)
	resolved.Team = a.Team
	resolved.UserEmail = a.UserEmail
	if a.AssistantID != uuid.Nil {
		resolved.AssistantID = a.AssistantID.String()
	}
	if a.MessageCreatedAt.Valid {
		resolved.MessageCreatedAt = a.MessageCreatedAt.Time.UTC()
	}
	for _, v := range []string{resolved.UserID, resolved.ExternalUserID, resolved.ChatSource, resolved.Team, resolved.UserEmail} {
		if strings.ContainsRune(v, '\r') {
			rec.Status = StatusUnencodableValue
			return rec
		}
	}
	return resolved
}
