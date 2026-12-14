package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/speakeasy-api/gram/server/internal/guardian"
)

const (
	linearEndpoint = "https://api.linear.app/graphql"

	// labelAudit marks every ticket the audit files. Dedupe reads only
	// tickets that carry it.
	labelAudit = "catalogue-audit"
)

// keyLinePattern matches the dedupe key line that ends every audit ticket.
// The key is a visible footer line rather than an HTML comment because
// Linear converts descriptions to its own document format and may not keep
// comments.
var keyLinePattern = regexp.MustCompile("^Audit key: `([^`]+)`$")

func keyLine(key string) string {
	return "Audit key: `" + key + "`"
}

// footerKey reads the audit key from the description's last line only, so a
// key quoted earlier in the body is never mistaken for the ticket's own.
func footerKey(description string) (string, bool) {
	trimmed := strings.TrimRight(description, " \t\r\n")
	last := trimmed[strings.LastIndex(trimmed, "\n")+1:]
	m := keyLinePattern.FindStringSubmatch(strings.TrimSpace(last))
	if m == nil {
		return "", false
	}
	return m[1], true
}

// existingTicket is the most relevant earlier ticket for one audit key.
type existingTicket struct {
	Identifier string
	URL        string
	Open       bool
	// ClosedAt is when a canceled (or duplicate) ticket was closed. Zero for
	// open and completed tickets.
	ClosedAt time.Time
}

type linearClient struct {
	apiKey string
	team   string
	http   *guardian.HTTPClient
}

func newLinearClient(policy *guardian.Policy, apiKey, team string) *linearClient {
	client := policy.Client()
	client.Timeout = 30 * time.Second
	return &linearClient{apiKey: apiKey, team: team, http: client}
}

func (c *linearClient) do(ctx context.Context, query string, vars map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return fmt.Errorf("encode linear request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, linearEndpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build linear request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", c.apiKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("call linear: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return fmt.Errorf("decode linear response (status %d): %w", resp.StatusCode, err)
	}
	if len(envelope.Errors) > 0 {
		msgs := make([]string, 0, len(envelope.Errors))
		for _, e := range envelope.Errors {
			msgs = append(msgs, e.Message)
		}
		return fmt.Errorf("linear: %s", strings.Join(msgs, "; "))
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("linear returned status %d", resp.StatusCode)
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return fmt.Errorf("decode linear data: %w", err)
	}
	return nil
}

type ticketNode struct {
	Identifier  string     `json:"identifier"`
	URL         string     `json:"url"`
	Description string     `json:"description"`
	CanceledAt  *time.Time `json:"canceledAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	State       struct {
		Type string `json:"type"`
	} `json:"state"`
}

// existing returns every earlier audit ticket in the team, archived ones
// included, keyed by audit key. Any error means the run cannot tell what is
// already filed, so the caller must not file anything. The audit key can only
// read its own team, so a ticket moved to another team is no longer seen;
// the ticket footer asks people to keep audit tickets in the team.
func (c *linearClient) existing(ctx context.Context) (map[string]existingTicket, error) {
	const query = `query($team: String!, $label: String!, $after: String) {
  issues(first: 100, after: $after, includeArchived: true, filter: {
    team: { key: { eq: $team } }
    labels: { some: { name: { eq: $label } } }
  }) {
    nodes { identifier url description canceledAt updatedAt state { type } }
    pageInfo { hasNextPage endCursor }
  }
}`
	var nodes []ticketNode
	vars := map[string]any{"team": c.team, "label": labelAudit, "after": nil}
	seen := map[string]bool{}
	for {
		var out struct {
			Issues *struct {
				Nodes    []ticketNode `json:"nodes"`
				PageInfo *pageInfo    `json:"pageInfo"`
			} `json:"issues"`
		}
		if err := c.do(ctx, query, vars, &out); err != nil {
			return nil, fmt.Errorf("list audit tickets: %w", err)
		}
		// An empty answer would make every finding look new, so treat it
		// as a failure rather than "no earlier tickets".
		if out.Issues == nil || out.Issues.Nodes == nil {
			return nil, errors.New("list audit tickets: linear returned no issue list")
		}
		nodes = append(nodes, out.Issues.Nodes...)
		next, more, err := nextCursor(out.Issues.PageInfo, seen)
		if err != nil {
			return nil, fmt.Errorf("list audit tickets: %w", err)
		}
		if !more {
			return indexTickets(nodes), nil
		}
		seen[next] = true
		vars["after"] = next
	}
}

type pageInfo struct {
	HasNextPage *bool   `json:"hasNextPage"`
	EndCursor   *string `json:"endCursor"`
}

// nextCursor validates a page's pagination metadata. A missing page info or
// hasNextPage could hide an unread page, and a missing cursor or one already
// followed (a cycle) would stall the run, so both fail rather than end the
// listing.
func nextCursor(p *pageInfo, seen map[string]bool) (string, bool, error) {
	if p == nil || p.HasNextPage == nil {
		return "", false, errors.New("linear returned no pagination info")
	}
	if !*p.HasNextPage {
		return "", false, nil
	}
	if p.EndCursor == nil || *p.EndCursor == "" || seen[*p.EndCursor] {
		return "", false, errors.New("linear reported another page without a new cursor")
	}
	return *p.EndCursor, true, nil
}

// indexTickets keeps, per key, an open ticket if there is one, otherwise the
// most recently canceled one. Completed tickets are kept only when nothing
// else is: a problem that comes back after a fix is filed again.
func indexTickets(nodes []ticketNode) map[string]existingTicket {
	out := map[string]existingTicket{}
	for _, n := range nodes {
		key, ok := footerKey(n.Description)
		if !ok {
			continue
		}
		t := existingTicket{Identifier: n.Identifier, URL: n.URL, Open: false, ClosedAt: time.Time{}}
		switch n.State.Type {
		case "completed":
		case "canceled", "duplicate":
			t.ClosedAt = n.UpdatedAt
			if n.CanceledAt != nil {
				t.ClosedAt = *n.CanceledAt
			}
		default:
			t.Open = true
		}
		prev, seen := out[key]
		switch {
		case !seen, t.Open && !prev.Open, !prev.Open && t.ClosedAt.After(prev.ClosedAt):
			out[key] = t
		}
	}
	return out
}

// target is where new tickets go.
type target struct {
	TeamID    string
	StateID   string
	ProjectID string
	LabelIDs  map[string]string
}

// resolveTarget finds the team's Triage state, confirms the configured project
// belongs to the team and finds the labels. The audit key cannot create labels,
// so missing ones are an error that names them.
func (c *linearClient) resolveTarget(ctx context.Context, projectID string, labels []string) (target, error) {
	var out struct {
		Teams struct {
			Nodes []struct {
				ID     string `json:"id"`
				States struct {
					Nodes []struct {
						ID string `json:"id"`
					} `json:"nodes"`
				} `json:"states"`
				Projects struct {
					Nodes []struct {
						ID string `json:"id"`
					} `json:"nodes"`
				} `json:"projects"`
			} `json:"nodes"`
		} `json:"teams"`
		IssueLabels struct {
			Nodes []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
				Team *struct {
					Key string `json:"key"`
				} `json:"team"`
			} `json:"nodes"`
		} `json:"issueLabels"`
	}
	const query = `query($team: String!, $projectID: ID!, $labels: [String!]!) {
  teams(filter: { key: { eq: $team } }) {
    nodes {
      id
      states(filter: { type: { eq: "triage" } }) { nodes { id } }
      projects(filter: { id: { eq: $projectID } }) { nodes { id } }
    }
  }
  issueLabels(filter: { name: { in: $labels } }) { nodes { id name team { key } } }
}`
	if err := c.do(ctx, query, map[string]any{"team": c.team, "projectID": projectID, "labels": labels}, &out); err != nil {
		return target{}, fmt.Errorf("find team, project and labels: %w", err)
	}
	if len(out.Teams.Nodes) != 1 {
		return target{}, fmt.Errorf("found %d teams with key %s", len(out.Teams.Nodes), c.team)
	}
	team := out.Teams.Nodes[0]
	if len(team.States.Nodes) == 0 {
		return target{}, fmt.Errorf("team %s has no Triage state; turn on triage for the team", c.team)
	}
	if len(team.Projects.Nodes) != 1 || team.Projects.Nodes[0].ID != projectID {
		return target{}, fmt.Errorf("could not verify the configured Linear project in team %s; check %s and the audit key's access", c.team, projectIDEnv)
	}
	ids := map[string]string{}
	for _, l := range out.IssueLabels.Nodes {
		if l.Team == nil || l.Team.Key == c.team {
			ids[l.Name] = l.ID
		}
	}
	var missing []string
	for _, name := range labels {
		if ids[name] == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return target{}, fmt.Errorf("create these labels in Linear (workspace or team %s) first: %s", c.team, strings.Join(missing, ", "))
	}
	return target{TeamID: team.ID, StateID: team.States.Nodes[0].ID, ProjectID: projectID, LabelIDs: ids}, nil
}

// create files one ticket, unassigned and undelegated, so a person decides
// who works it.
func (c *linearClient) create(ctx context.Context, t target, f finding, description string) (existingTicket, error) {
	labelIDs := []string{t.LabelIDs[labelAudit], t.LabelIDs[checkLabels[f.Check]]}
	if slices.Contains(labelIDs, "") {
		return existingTicket{}, errors.New("labels for " + f.Check + " were not resolved")
	}
	var out struct {
		IssueCreate *createAck `json:"issueCreate"`
	}
	const mutation = `mutation($input: IssueCreateInput!) { issueCreate(input: $input) { success issue { identifier url } } }`
	input := map[string]any{
		"teamId":      t.TeamID,
		"stateId":     t.StateID,
		"projectId":   t.ProjectID,
		"title":       f.Title,
		"description": description,
		"labelIds":    labelIDs,
	}
	if err := c.do(ctx, mutation, map[string]any{"input": input}, &out); err != nil {
		return existingTicket{}, fmt.Errorf("file %s: %w", f.Key(), err)
	}
	ticket, err := out.IssueCreate.result()
	if err != nil {
		return existingTicket{}, fmt.Errorf("file %s: %w", f.Key(), err)
	}
	return ticket, nil
}

// errCreateRejected is an explicit "success: false" from Linear: the ticket
// was not created. Every other create failure leaves it unknown.
var errCreateRejected = errors.New("linear rejected the ticket (success: false)")

type createAck struct {
	Success *bool `json:"success"`
	Issue   *struct {
		Identifier string `json:"identifier"`
		URL        string `json:"url"`
	} `json:"issue"`
}

// result reads Linear's acknowledgment of a create. Only an explicit
// success: false is a rejection. A missing acknowledgment, or success
// without the new ticket's details, leaves the outcome unknown.
func (a *createAck) result() (existingTicket, error) {
	switch {
	case a == nil || a.Success == nil:
		return existingTicket{}, errors.New("linear returned no create acknowledgment, so the ticket may or may not exist")
	case !*a.Success:
		return existingTicket{}, errCreateRejected
	case a.Issue == nil || a.Issue.Identifier == "" || a.Issue.URL == "":
		return existingTicket{}, errors.New("linear reported success but returned no ticket details")
	}
	return existingTicket{Identifier: a.Issue.Identifier, URL: a.Issue.URL, Open: true, ClosedAt: time.Time{}}, nil
}
