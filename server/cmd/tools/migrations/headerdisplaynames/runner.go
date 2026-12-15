// Package headerdisplaynames rewrites the deprecated
// mcp_metadata.header_display_names column so every label it keeps passes the
// rules mcpMetadata.set applies to display names; see
// HEADER_DISPLAY_NAMES_MIGRATION.md.
package headerdisplaynames

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/mcp/httpheaders"
	"github.com/speakeasy-api/gram/server/internal/mcpmetadata"
	"github.com/speakeasy-api/gram/server/internal/o11y"
)

// sessionIDHeader is the MCP session header. The hosted runtime never reads
// it as a variable, so a label that selects it is never usable.
const sessionIDHeader = "Mcp-Session-Id"

// Options bound one run.
type Options struct {
	// Apply writes the rewrite. Otherwise the run only counts.
	Apply bool
}

// Report summarizes one run. A dry run counts what an apply would do.
type Report struct {
	// Rows is the number of metadata rows whose deprecated column holds
	// anything.
	Rows int64

	// Kept is the number of labels that pass the rules and stay as stored.
	Kept int64

	// Cleared is the number of labels replaced with an empty label, plus one
	// for each column that is not a JSON object and is replaced with {}.
	Cleared int64

	// Updated is the number of metadata rows this run rewrote. Always zero in
	// a dry run.
	Updated int64
}

// keepLabel reports whether a deprecated label may stay: a non-empty string
// that mcpMetadata.set would accept as a header display name, whose
// MCP-<label> request header the hosted runtime reads as a variable, for a
// variable name inside constants.VariableNamePattern.
func keepLabel(variableName string, raw json.RawMessage) bool {
	var label string
	if err := json.Unmarshal(raw, &label); err != nil {
		return false
	}
	return constants.VariableNamePatternRE.MatchString(variableName) &&
		label != "" &&
		mcpmetadata.IsValidHeaderDisplayName(label) &&
		!httpheaders.IsReservedVariableHeaderName(label) &&
		!strings.EqualFold(httpheaders.VariableHeaderName(label), sessionIDHeader)
}

// emptyLabel is the stored form of a cleared label. Keeping the variable with
// an empty label leaves every other reading of the entry unchanged: readers
// skip empty labels, and still list the variable as user-provided.
var emptyLabel = json.RawMessage(`""`)

// labelCounts counts what rewriteLabels does with one column.
type labelCounts struct {
	// kept is the number of non-empty labels left as stored.
	kept int64

	// cleared is the number of labels replaced with an empty label, plus one
	// when the column is not a JSON object.
	cleared int64
}

// rewriteLabels returns the column with every label that keepLabel rejects
// replaced by an empty label. A column that is not a JSON object becomes {}.
// When nothing is cleared the column is returned unchanged.
func rewriteLabels(column []byte) ([]byte, labelCounts, error) {
	var labels map[string]json.RawMessage
	if err := json.Unmarshal(column, &labels); err != nil || labels == nil {
		return []byte(`{}`), labelCounts{kept: 0, cleared: 1}, nil
	}

	counts := labelCounts{kept: 0, cleared: 0}
	for variableName, raw := range labels {
		switch {
		case bytes.Equal(bytes.TrimSpace(raw), emptyLabel):
		case keepLabel(variableName, raw):
			counts.kept++
		default:
			labels[variableName] = emptyLabel
			counts.cleared++
		}
	}
	if counts.cleared == 0 {
		return column, counts, nil
	}

	out, err := json.Marshal(labels)
	if err != nil {
		return nil, counts, fmt.Errorf("write labels: %w", err)
	}
	return out, counts, nil
}

// Run rewrites each metadata row in its own transaction, so an interrupted
// run continues where it stopped when run again. A dry run uses read-only
// transactions, takes no locks and writes nothing.
func Run(ctx context.Context, pool *pgxpool.Pool, opts Options) (Report, error) {
	report := Report{Rows: 0, Kept: 0, Cleared: 0, Updated: 0}

	ids, err := New(pool).ListPendingMetadata(ctx)
	if err != nil {
		return report, fmt.Errorf("list metadata with deprecated labels: %w", err)
	}

	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return report, fmt.Errorf("rewrite labels: %w", err)
		}

		if err := rewriteRow(ctx, pool, id, opts.Apply, &report); err != nil {
			return report, err
		}
	}

	return report, nil
}

func rewriteRow(ctx context.Context, pool *pgxpool.Pool, id uuid.UUID, apply bool, report *Report) error {
	accessMode := pgx.ReadOnly
	if apply {
		accessMode = pgx.ReadWrite
	}

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: accessMode, DeferrableMode: pgx.NotDeferrable, BeginQuery: "", CommitQuery: ""})
	if err != nil {
		return fmt.Errorf("begin rewrite: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	q := New(tx)

	var row LockPendingMetadataRow
	if apply {
		row, err = q.LockPendingMetadata(ctx, id)
	} else {
		var read ReadPendingMetadataRow
		read, err = q.ReadPendingMetadata(ctx, id)
		row = LockPendingMetadataRow(read)
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read deprecated labels: %w", err)
	}
	report.Rows++

	rewritten, counts, err := rewriteLabels(row.HeaderDisplayNames)
	if err != nil {
		return err
	}
	report.Kept += counts.kept
	report.Cleared += counts.cleared

	if !apply || counts.cleared == 0 {
		return nil
	}

	if err := q.SetDeprecatedLabels(ctx, SetDeprecatedLabelsParams{HeaderDisplayNames: rewritten, ID: row.ID, ProjectID: row.ProjectID}); err != nil {
		return fmt.Errorf("write deprecated labels: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit rewrite: %w", err)
	}
	report.Updated++

	return nil
}
