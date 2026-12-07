// Package riskresultsplaintext deletes the matched text that risk_results
// still holds in match and spans, and removes server URLs and commands from
// shadow-MCP and account-identity finding descriptions. Staff run it from the
// admin dashboard's backfills page.
package riskresultsplaintext

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/o11y"
)

// Counts is what is left to clean.
type Counts struct {
	// Plaintext is the number of findings with a match or spans value.
	Plaintext int64

	// ShadowMCPLocations is the number of shadow-MCP findings whose
	// description still names the server's URL or command.
	ShadowMCPLocations int64

	// AccountEmails counts account-identity findings whose description still
	// names the account's email.
	AccountEmails int64
}

// Progress is how far one Scrub call got.
type Progress struct {
	// Scanned is the number of findings read.
	Scanned int64

	// Scrubbed is the number of findings updated.
	Scrubbed int64

	// Next is the id to continue after. It is uuid.Nil once the walk reached
	// the end of the table.
	Next uuid.UUID
}

// Scrub walks risk_results in id order after the given id, one page per
// statement, until the table ends or the deadline passes. Each page commits on
// its own, so a run that stops can continue from the returned id, or start
// over.
func Scrub(ctx context.Context, db DBTX, after uuid.UUID, pageSize int32, deadline time.Time) (Progress, error) {
	q := New(db)
	progress := Progress{Scanned: 0, Scrubbed: 0, Next: after}

	for {
		if err := ctx.Err(); err != nil {
			return progress, fmt.Errorf("scrub risk results: %w", err)
		}

		page, err := q.ListRiskResultsPage(ctx, ListRiskResultsPageParams{AfterID: progress.Next, PageSize: pageSize})
		if err != nil {
			return progress, fmt.Errorf("list risk results: %w", err)
		}

		ids := make([]uuid.UUID, 0, len(page))
		descriptions := make([]string, 0, len(page))
		for _, row := range page {
			newDescription := ""
			if row.Description.Valid {
				scrubbed := row.Description.String
				switch {
				case row.Source == "shadow_mcp":
					scrubbed = ScrubShadowMCPDescription(scrubbed, row.Match.String)
				case row.RuleID.Valid:
					scrubbed = ScrubAccountDescription(row.RuleID.String, scrubbed)
				}
				if scrubbed != row.Description.String {
					newDescription = scrubbed
				}
			}
			if row.HasPlaintext || newDescription != "" {
				ids = append(ids, row.ID)
				descriptions = append(descriptions, newDescription)
			}
		}
		if len(ids) > 0 {
			n, err := q.ScrubRiskResults(ctx, ScrubRiskResultsParams{Ids: ids, NewDescriptions: descriptions})
			if err != nil {
				return progress, fmt.Errorf("scrub risk results: %w", err)
			}
			progress.Scrubbed += n
		}
		progress.Scanned += int64(len(page))

		if len(page) < int(pageSize) {
			progress.Next = uuid.Nil
			return progress, nil
		}
		progress.Next = page[len(page)-1].ID
		if !time.Now().Before(deadline) {
			return progress, nil
		}
	}
}

// Count counts what is left to clean across the whole table, in a transaction
// whose statement timeout is raised to the given limit.
func Count(ctx context.Context, db *pgxpool.Pool, timeout time.Duration) (Counts, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return Counts{}, fmt.Errorf("begin the count transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(context.WithoutCancel(ctx)) })

	q := New(tx)
	if _, err := q.SetLocalStatementTimeout(ctx, strconv.FormatInt(timeout.Milliseconds(), 10)); err != nil {
		return Counts{}, fmt.Errorf("raise the statement timeout: %w", err)
	}
	counts, err := q.CountRiskResultsPlaintext(ctx)
	if err != nil {
		return Counts{}, fmt.Errorf("count risk results: %w", err)
	}

	return Counts{Plaintext: counts.Plaintext, ShadowMCPLocations: counts.ShadowMcpLocations, AccountEmails: counts.AccountEmails}, nil
}

var serverSuffix = regexp.MustCompile(` \(server: [^()]*\)$`)

// ScrubShadowMCPDescription removes the " (URL: …)" or " (command: …)" part
// of a shadow-MCP finding description and keeps a trailing " (server: name)".
// When match, the finding's stored server location, appears in that part,
// it marks exactly where the part ends, so a server name with parentheses
// survives. It returns the description unchanged when it names no location.
func ScrubShadowMCPDescription(description, match string) string {
	scrubbed := scrubShadowMCPLocation(description, match)
	// A server label can itself be a URL: cut at the first label that a URL
	// follows.
	if i := strings.Index(scrubbed, " (server: "); i > 0 && strings.Contains(scrubbed[i:], "://") {
		return scrubbed[:i]
	}
	return scrubbed
}

func scrubShadowMCPLocation(description, match string) string {
	if match != "" {
		description = strings.TrimSuffix(description, " (server: "+match+")")
		for _, marker := range []string{" (URL: ", " (command: "} {
			location := marker + match + ")"
			if i := strings.Index(description, location); i > 0 {
				return description[:i] + description[i+len(location):]
			}
		}
	}
	cut := -1
	for _, marker := range []string{" (URL: ", " (command: "} {
		if i := strings.Index(description, marker); i > 0 && (cut < 0 || i < cut) {
			cut = i
		}
	}
	if cut < 0 {
		return description
	}
	head := description[:cut]
	if strings.Count(head, "(") > strings.Count(head, ")") {
		// The location-like text sat inside an earlier server label.
		if i := strings.LastIndex(head, " (server: "); i > 0 {
			return description[:i]
		}
	}
	return head + serverSuffix.FindString(description[cut:])
}

// ScrubAccountDescription rewrites an account-identity finding description
// that names the account's email to the same sentence without it.
func ScrubAccountDescription(ruleID, description string) string {
	if !strings.Contains(description, "@") {
		return description
	}
	switch ruleID {
	case "identity.personal_account":
		return "Session authenticated with a personal AI account."
	case "identity.unapproved_domain":
		return "Session authenticated with an AI account whose email domain is not on the approved corporate domain list."
	}
	return description
}
