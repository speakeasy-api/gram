// Command catalogue_audit checks the MCP catalogue in this checkout against
// the public setup guides in mcp-setup-docs, and files a Linear ticket for
// each problem that needs a person, or the software factory, to act:
//
//	go run ./server/cmd/tools/catalogue_audit -guides ../mcp-setup-docs/guides -dry-run
//
// Checks:
//
//   - drift: a published entry and its guide disagree on an endpoint, on
//     client registration, or on whether readers use the catalogue.
//   - doc-links: a guide's provider documentation or an entry's
//     documentationUrl returns 404 or 410, or redirects to another site.
//   - revalidation: a guide's oldest provider documentation was checked
//     -stale-days ago or more.
//   - coverage: a published entry lacks a guide (unless it supports dynamic
//     client registration and needs no other setup, so installing is just
//     signing in) or a default icon in Git, or a guide for a shared endpoint
//     has no entry. It also reports published guides that the
//     mcp-setup-docs module version pinned in go.mod does not include yet,
//     since the dashboard only shows guides from that version.
//
// A guide and an entry are paired when the guide lists the entry's name in
// its aliases or they share an endpoint URL. Tickets go to the team's
// Triage in the given project, unassigned and undelegated, labelled
// catalogue-audit plus one label per check. Each carries an "Audit key" line;
// a key with an open ticket, or one canceled in the last 30 days, is not filed
// again. At most -max new tickets are filed per run; the rest wait for the
// next run. If earlier tickets cannot be read, nothing is filed.
//
// Filing requires CATALOGUE_AUDIT_LINEAR_API_KEY and a project UUID in
// CATALOGUE_AUDIT_LINEAR_PROJECT_ID. A dry run with the key reports which
// tickets would be filed; without it, every finding is listed. The Markdown
// report goes to stdout and, with -summary, is appended to that file (the
// workflow passes $GITHUB_STEP_SUMMARY).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/speakeasy-api/gram/server/internal/guardian"
)

const (
	apiKeyEnv    = "CATALOGUE_AUDIT_LINEAR_API_KEY"
	projectIDEnv = "CATALOGUE_AUDIT_LINEAR_PROJECT_ID"

	// snoozeAfterCancel is how long a canceled ticket keeps its finding from
	// being filed again.
	snoozeAfterCancel = 30 * 24 * time.Hour
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "catalogue audit:", err)
		os.Exit(1)
	}
}

type options struct {
	GuidesDir  string
	DryRun     bool
	Max        int
	StaleAfter time.Duration
	SkipLinks  bool
	Team       string
	ProjectID  string
	Summary    string
	RunURL     string
}

func run(ctx context.Context, argv []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("catalogue_audit", flag.ContinueOnError)
	guidesDir := fs.String("guides", "", "guides directory of an mcp-setup-docs checkout (required)")
	dryRun := fs.Bool("dry-run", false, "report what would be filed without filing anything")
	maxNew := fs.Int("max", 5, "most new tickets to file in one run")
	staleDays := fs.Int("stale-days", 90, "ask for revalidation once a guide's provider documentation was checked this many days ago")
	skipLinks := fs.Bool("skip-links", false, "do not fetch documentation links")
	team := fs.String("team", "GRW", "Linear team key; tickets go to its Triage")
	summary := fs.String("summary", "", "file to append the Markdown report to")
	if err := fs.Parse(argv); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}
	if *guidesDir == "" {
		return errors.New("-guides is required")
	}
	if *maxNew < 0 || *staleDays < 1 {
		return errors.New("-max must be 0 or more and -stale-days at least 1")
	}
	apiKey := os.Getenv(apiKeyEnv)
	var projectID string
	if !*dryRun {
		if apiKey == "" {
			return errors.New(apiKeyEnv + " must be set unless -dry-run is given")
		}
		id, err := uuid.Parse(strings.TrimSpace(os.Getenv(projectIDEnv)))
		if err != nil || id == uuid.Nil {
			return errors.New(projectIDEnv + " must be set to a Linear project UUID unless -dry-run is given")
		}
		projectID = id.String()
	}

	opts := options{
		GuidesDir:  *guidesDir,
		DryRun:     *dryRun,
		Max:        *maxNew,
		StaleAfter: time.Duration(*staleDays) * 24 * time.Hour,
		SkipLinks:  *skipLinks,
		Team:       *team,
		ProjectID:  projectID,
		Summary:    *summary,
		RunURL:     runURL(),
	}
	policy := guardian.NewDefaultPolicy(noop.NewTracerProvider())
	var linear *linearClient
	if apiKey != "" {
		linear = newLinearClient(policy, apiKey, opts.Team)
	}
	return audit(ctx, opts, newLinkChecker(policy), linear, time.Now().UTC(), stdout)
}

func runURL() string {
	server, repo, id := os.Getenv("GITHUB_SERVER_URL"), os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_RUN_ID")
	if server == "" || repo == "" || id == "" {
		return ""
	}
	return server + "/" + repo + "/actions/runs/" + id
}

func audit(ctx context.Context, opts options, links *linkChecker, linear *linearClient, now time.Time, stdout io.Writer) error {
	entries, err := loadEntries()
	if err != nil {
		return err
	}
	guides, err := loadGuides(os.DirFS(opts.GuidesDir))
	if err != nil {
		return fmt.Errorf("load guides from %s: %w", opts.GuidesDir, err)
	}

	var results map[string]linkResult
	if !opts.SkipLinks {
		results = links.checkAll(ctx, docLinks(guides, entries))
	}

	p := pair(guides, entries)
	var findings []finding
	findings = append(findings, driftFindings(entries, p)...)
	findings = append(findings, docLinkFindings(guides, entries, results)...)
	findings = append(findings, revalidationFindings(guides, now, opts.StaleAfter)...)
	findings = append(findings, coverageFindings(guides, entries, p)...)
	findings = append(findings, iconFindings(entries)...)
	findings = append(findings, pinnedFindings(entries, p, pinnedGuideSlugs, pinnedVersion)...)
	sortFindings(findings)

	rep := report{
		Now:        now,
		DryRun:     opts.DryRun,
		Entries:    len(entries),
		Guides:     len(guides),
		LinksSkip:  opts.SkipLinks,
		Links:      results,
		Outcomes:   nil,
		Checked:    linear != nil,
		FilingNote: "",
		RunURL:     opts.RunURL,
	}

	// Fail closed: without the earlier tickets every finding would look new,
	// so a read failure files nothing. The findings are still reported.
	var runErr error
	var existing map[string]existingTicket
	if linear != nil {
		existing, runErr = linear.existing(ctx)
		if runErr != nil {
			rep.Checked = false
			rep.FilingNote = "could not read earlier tickets, so nothing was filed: " + runErr.Error()
		}
	}
	rep.Outcomes = decide(findings, existing, rep.Checked, now, opts.Max)

	if runErr == nil && !opts.DryRun {
		runErr = file(ctx, linear, opts, rep.Outcomes)
		if runErr != nil {
			rep.FilingNote = runErr.Error()
		}
	}

	if err := rep.write(stdout, opts.Summary); err != nil {
		return err
	}
	return runErr
}

type outcomeStatus string

const (
	statusFile      outcomeStatus = "file"      // new, within this run's cap
	statusFiled     outcomeStatus = "filed"     // filed by this run
	statusOpen      outcomeStatus = "open"      // an open ticket already tracks it
	statusSnoozed   outcomeStatus = "snoozed"   // canceled in the last 30 days
	statusDeferred  outcomeStatus = "deferred"  // new, over this run's cap
	statusUnchecked outcomeStatus = "unchecked" // dry run without Linear access
	// statusUnconfirmed is a create that failed in a way that does not prove
	// Linear rejected it: the ticket may exist.
	statusUnconfirmed outcomeStatus = "unconfirmed"
	// statusRejected is a create Linear explicitly refused: not filed.
	statusRejected outcomeStatus = "rejected"
	// statusUnattempted was due to be filed when filing stopped.
	statusUnattempted outcomeStatus = "unattempted"
)

type outcome struct {
	Finding finding
	Status  outcomeStatus
	Ticket  existingTicket
}

// decide works out what happens to each finding, in filing order.
func decide(findings []finding, existing map[string]existingTicket, checked bool, now time.Time, maxNew int) []outcome {
	out := make([]outcome, 0, len(findings))
	filing := 0
	for _, f := range findings {
		o := outcome{Finding: f, Status: statusFile, Ticket: existingTicket{Identifier: "", URL: "", Open: false, ClosedAt: time.Time{}}}
		t, seen := existing[f.Key()]
		switch {
		case !checked:
			o.Status = statusUnchecked
		case seen && t.Open:
			o.Status, o.Ticket = statusOpen, t
		case seen && !t.ClosedAt.IsZero() && now.Sub(t.ClosedAt) < snoozeAfterCancel:
			o.Status, o.Ticket = statusSnoozed, t
		case filing >= maxNew:
			o.Status = statusDeferred
		default:
			filing++
		}
		out = append(out, o)
	}
	return out
}

// file creates the tickets decide chose, stopping at the first failure. A
// create Linear explicitly refused is marked rejected; any other failed
// create is unconfirmed, since Linear may have created it before the
// response was lost. Everything after it is marked unattempted.
func file(ctx context.Context, linear *linearClient, opts options, outcomes []outcome) error {
	stopAt := func(from int) {
		for j := from; j < len(outcomes); j++ {
			if outcomes[j].Status == statusFile {
				outcomes[j].Status = statusUnattempted
			}
		}
	}
	var labels []string
	pending := 0
	for _, o := range outcomes {
		if o.Status == statusFile {
			pending++
		}
	}
	if pending == 0 {
		return nil
	}
	labels = append(labels, labelAudit)
	for _, check := range sortedKeys(checkLabels) {
		labels = append(labels, checkLabels[check])
	}
	t, err := linear.resolveTarget(ctx, opts.ProjectID, labels)
	if err != nil {
		stopAt(0)
		return err
	}
	for i, o := range outcomes {
		if o.Status != statusFile {
			continue
		}
		ticket, err := linear.create(ctx, t, o.Finding, description(o.Finding, opts.RunURL))
		if err != nil {
			outcomes[i].Status = statusUnconfirmed
			if errors.Is(err, errCreateRejected) {
				outcomes[i].Status = statusRejected
			}
			stopAt(i + 1)
			return err
		}
		outcomes[i].Status, outcomes[i].Ticket = statusFiled, ticket
	}
	return nil
}

// description is the ticket body: the finding, how the audit treats the
// ticket, and the dedupe key.
func description(f finding, runURL string) string {
	source := "the catalogue audit (`.github/workflows/catalogue-audit.yaml` in aicp)"
	if runURL != "" {
		source = "the [catalogue audit](" + runURL + ")"
	}
	return f.Body + "\n\n---\n\nFiled by " + source + ". While this ticket is open the audit will not file it again. Cancel it to silence this finding for 30 days. Keep it in this team: the audit cannot see tickets moved elsewhere and would file this again.\n\n" + keyLine(f.Key())
}
