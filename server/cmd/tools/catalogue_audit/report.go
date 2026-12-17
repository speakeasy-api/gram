package main

import (
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
)

type report struct {
	Now        time.Time
	DryRun     bool
	Entries    int
	Guides     int
	LinksSkip  bool
	Links      map[string]linkResult
	Outcomes   []outcome
	Checked    bool
	FilingNote string
	RunURL     string
}

func (r report) write(stdout io.Writer, summaryPath string) error {
	text := r.markdown()
	if _, err := io.WriteString(stdout, text); err != nil {
		return fmt.Errorf("write report: %w", err)
	}
	if summaryPath == "" {
		return nil
	}
	f, err := os.OpenFile(summaryPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // The path is the workflow's step summary file.
	if err != nil {
		return fmt.Errorf("open summary: %w", err)
	}
	_, werr := io.WriteString(f, text)
	cerr := f.Close()
	if werr != nil {
		return fmt.Errorf("write summary: %w", werr)
	}
	if cerr != nil {
		return fmt.Errorf("close summary: %w", cerr)
	}
	return nil
}

func (r report) markdown() string {
	var b strings.Builder
	b.WriteString("## Catalogue audit\n\n")
	mode := "Filing run"
	if r.DryRun {
		mode = "Dry run, nothing filed"
	}
	fmt.Fprintf(&b, "%s on %s. Checked %d catalogue entries and %d setup guides.", mode, r.Now.Format(time.DateOnly), r.Entries, r.Guides)
	if !r.Checked {
		b.WriteString(" Linear was not checked, so findings that already have tickets are listed too.")
	}
	b.WriteString("\n\n")
	if r.FilingNote != "" {
		fmt.Fprintf(&b, "**Filing stopped:** %s\n\n", r.FilingNote)
	}

	if len(r.Outcomes) == 0 {
		b.WriteString("No findings.\n\n")
	} else {
		b.WriteString("| Check | Subject | Ticket |\n| --- | --- | --- |\n")
		for _, o := range r.Outcomes {
			fmt.Fprintf(&b, "| %s | `%s` | %s |\n", o.Finding.Check, o.Finding.Subject, o.describe())
		}
		b.WriteString("\n")
	}

	if r.DryRun {
		r.previews(&b, statusFile, "Tickets that would be filed")
	}
	// Filing stopped part way: these descriptions only live here.
	r.previews(&b, statusRejected, "Rejected by Linear (not created)")
	r.previews(&b, statusUnconfirmed, "Filing not confirmed (Linear may have created these: search Linear for the audit key before filing one by hand)")
	r.previews(&b, statusUnattempted, "Not attempted because filing stopped")
	// Unchecked findings were never filed, in a dry run or after a failed
	// history read, so their evidence only lives in this report.
	r.previews(&b, statusUnchecked, "Findings not checked against Linear (not deduplicated against earlier tickets, and the cap was not applied)")
	// The pinned-module ticket keeps the list it was filed with, so its
	// current list only lives here.
	for _, o := range r.Outcomes {
		if o.Status == statusOpen && o.Finding.Subject == pinnedSubject {
			fmt.Fprintf(&b, "### Current list for %s\n\n<details><summary>%s</summary>\n\n%s\n\n</details>\n\n", o.describe(), o.Finding.Title, o.Finding.Body)
		}
	}

	switch {
	case r.LinksSkip:
		b.WriteString("Documentation links were not checked.\n")
	default:
		var unverified []linkResult
		for _, l := range r.Links {
			if l.Status == linkUnverified {
				unverified = append(unverified, l)
			}
		}
		sort.Slice(unverified, func(i, j int) bool { return unverified[i].URL < unverified[j].URL })
		fmt.Fprintf(&b, "Checked %d documentation links.", len(r.Links))
		if len(unverified) > 0 {
			fmt.Fprintf(&b, " %d could not be verified and are not ticketed:\n\n", len(unverified))
			for _, l := range unverified {
				fmt.Fprintf(&b, "- <%s>: %s\n", l.URL, l.Detail)
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}

// previews writes the full ticket description, as it would be filed, for
// every outcome with the given status.
func (r report) previews(b *strings.Builder, status outcomeStatus, heading string) {
	first := true
	for _, o := range r.Outcomes {
		if o.Status != status {
			continue
		}
		if first {
			fmt.Fprintf(b, "### %s\n\n", heading)
			first = false
		}
		fmt.Fprintf(b, "<details><summary>%s</summary>\n\n%s\n\n</details>\n\n", o.Finding.Title, description(o.Finding, r.RunURL))
	}
}

func (o outcome) describe() string {
	link := func(t existingTicket) string {
		return "[" + t.Identifier + "](" + t.URL + ")"
	}
	switch o.Status {
	case statusFile:
		return "would file"
	case statusFiled:
		return "filed " + link(o.Ticket)
	case statusOpen:
		return "open: " + link(o.Ticket)
	case statusSnoozed:
		return "canceled " + o.Ticket.ClosedAt.Format(time.DateOnly) + ": " + link(o.Ticket)
	case statusDeferred:
		return "next run (over this run's cap)"
	case statusUnchecked:
		return "not checked against Linear"
	case statusUnconfirmed:
		return "filing not confirmed"
	case statusRejected:
		return "filing rejected"
	case statusUnattempted:
		return "not attempted"
	}
	return string(o.Status)
}
