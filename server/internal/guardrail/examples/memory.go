package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/speakeasy-api/gram/server/internal/guardrail"
)

// project scopes assignments to the organisation that owns the project.
type project struct {
	org, id string
}

// policies represents the result of joining assignments to active policies.
type policies map[project][]guardrail.Policy

func (p policies) List(_ context.Context, scope guardrail.Scope) ([]guardrail.Policy, error) {
	if p == nil {
		return nil, errors.New("policy storage unavailable")
	}
	return p[project{scope.OrganizationID, scope.ProjectID}], nil
}

// capsules holds immutable guidance indexed by organisation and revision ID.
type capsules map[string]map[string]guardrail.Capsule

func (c capsules) Get(_ context.Context, scope guardrail.Scope, id string) (guardrail.Capsule, error) {
	capsule, ok := c[scope.OrganizationID][id]
	if !ok {
		return guardrail.Capsule{}, fmt.Errorf("capsule %q unavailable", id)
	}
	return capsule, nil
}

// definitions separates presets shipped in code from each organisation's custom revisions.
type definitions struct {
	builtin map[string]guardrail.Guardrail
	custom  map[string]map[string]guardrail.Guardrail
}

func (d definitions) Get(_ context.Context, scope guardrail.Scope, selected guardrail.PolicyGuardrail) (guardrail.Guardrail, error) {
	var revisions map[string]guardrail.Guardrail
	switch selected.Source {
	case guardrail.SourceBuiltin:
		revisions = d.builtin
	case guardrail.SourceCustom:
		revisions = d.custom[scope.OrganizationID]
	}
	g, ok := revisions[selected.GuardrailID]
	if !ok {
		return guardrail.Guardrail{}, fmt.Errorf("guardrail %q unavailable", selected.GuardrailID)
	}
	for _, labeler := range g.Labelers {
		if labeler == nil {
			return guardrail.Guardrail{}, fmt.Errorf("guardrail %q has an unconfigured labeler", g.ID)
		}
	}
	for _, check := range g.Checks {
		if check.Evaluator == nil {
			return guardrail.Guardrail{}, fmt.Errorf("check %q has no evaluator", check.ID)
		}
	}
	return g, nil
}

// sessionKey keeps conversations separate even when clients reuse session IDs.
type sessionKey struct {
	project
	actor, source, id string
}

func key(s guardrail.Session) sessionKey {
	return sessionKey{project{s.Scope.OrganizationID, s.Scope.ProjectID}, s.Scope.ActorID, s.Source, s.ID}
}

// windows keeps the last three messages per session in a single-threaded example.
type windows struct {
	history map[sessionKey][]guardrail.Message
	reads   int
	writes  int
}

func (w *windows) Append(_ context.Context, event guardrail.Event) error {
	if event.Session.ID == "" {
		return errors.New("missing session ID")
	}
	k := key(event.Session)
	message := event.Message
	w.writes++
	if message.ID == "" {
		message.ID = fmt.Sprintf("message-%d", w.writes)
	}
	message.Arguments = slices.Clone(message.Arguments)
	messages := w.history[k]
	messages = append(messages, message)
	w.history[k] = messages[max(0, len(messages)-3):]
	return nil
}

func (w *windows) Read(_ context.Context, session guardrail.Session) (guardrail.Window, error) {
	w.reads++
	if session.ID == "" {
		return guardrail.Window{}, errors.New("missing session ID")
	}
	return guardrail.Window{
		ID: fmt.Sprintf("window-%d", w.reads), SessionID: session.ID, CreatedAt: time.Now(),
		Summary: "", Messages: slices.Clone(w.history[key(session)]),
	}, nil
}
