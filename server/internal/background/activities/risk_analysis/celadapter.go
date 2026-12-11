package risk_analysis

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/cel-go/cel"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/celeval"
	"github.com/speakeasy-api/gram/server/internal/risk/celenv"
	"github.com/speakeasy-api/gram/server/internal/risk/customrules"
	"github.com/speakeasy-api/gram/server/internal/scanners"
)

// celMessage adapts the structured MessageView into the celenv input model.
func celMessage(view MessageView) celenv.Message {
	tools := make([]celenv.Tool, len(view.Tools))
	for i, t := range view.Tools {
		tools[i] = celenv.Tool{Name: t.Name, Server: t.Server, Function: t.Function, Args: t.Arguments}
	}
	return celenv.Message{Content: view.Content, Type: view.Type, Tools: tools}
}

// CompiledCELRule is a custom rule whose detection predicate is compiled once.
type CompiledCELRule struct {
	rule customrules.Rule
	prg  cel.Program
}

// CompileCELRules compiles each rule's detection predicate.
func CompileCELRules(eng *celenv.Engine, rules []customrules.Rule) ([]CompiledCELRule, error) {
	if eng == nil {
		return []CompiledCELRule{}, nil
	}
	out := make([]CompiledCELRule, 0, len(rules))
	for _, rule := range rules {
		expr := rule.EffectiveDetectionExpr()
		if expr == "" {
			continue
		}
		prg, err := eng.Compile(expr)
		if err != nil {
			return nil, fmt.Errorf("custom rule %s: compile %q: %w", rule.RuleID, expr, err)
		}
		rule.RuleID = scanners.GuardRuleID(rule.RuleID)
		out = append(out, CompiledCELRule{rule: rule, prg: prg})
	}
	return out, nil
}

// ScanCELRules evaluates custom detector rules over a message view. A failing
// rule is recorded without stopping the remaining rules.
func ScanCELRules(ctx context.Context, eng *celenv.Engine, view MessageView, rules []CompiledCELRule) ([]scanners.Finding, error) {
	msg := celMessage(view)
	findings := []scanners.Finding{}
	var errs []error
	for _, r := range rules {
		spans, matched, err := eng.EvalDetection(ctx, r.prg, msg)
		if err != nil {
			errs = append(errs, fmt.Errorf("custom rule %s: eval: %w", r.rule.RuleID, err))
			continue
		}
		if !matched {
			continue
		}
		for _, s := range spans {
			findings = append(findings, scanners.Finding{
				RuleID:      r.rule.RuleID,
				Description: r.rule.DisplayDescription(),
				Match:       s.Value,
				StartPos:    s.Start,
				EndPos:      s.End,
				Tags:        []string{},
				Source:      SourceCustom,
				Confidence:  1.0,
				// The span's ToolCallID is the tool NAME (per-name grouping
				// key), not a recorded call id, so it must never be published
				// as McpLookupToolCallID / tool_call_id.
				DeadLetterReason:    "",
				McpLookupToolCallID: "",
				SpanGroupKey:        s.ToolCallID,
				Field:               s.Target,
				Path:                s.Path,
			})
		}
	}
	return findings, errors.Join(errs...)
}

// CompiledScope is a policy's compiled scope predicates.
type CompiledScope struct {
	eng        *celenv.Engine
	logger     *slog.Logger
	include    cel.Program
	exempt     cel.Program
	includeCEL string
	exemptCEL  string
}

// CompileScope compiles a policy's scope predicates.
func CompileScope(eng *celenv.Engine, includeCEL, exemptCEL string) (CompiledScope, error) {
	var s CompiledScope
	s.eng = eng
	includeCEL = strings.TrimSpace(includeCEL)
	exemptCEL = strings.TrimSpace(exemptCEL)
	s.includeCEL = includeCEL
	s.exemptCEL = exemptCEL
	if eng == nil {
		if includeCEL != "" || exemptCEL != "" {
			return CompiledScope{eng: nil, logger: nil, include: nil, exempt: nil, includeCEL: "", exemptCEL: ""}, fmt.Errorf("cel engine unavailable")
		}
		return s, nil
	}
	if expr := includeCEL; expr != "" {
		prg, err := eng.Compile(expr)
		if err != nil {
			return CompiledScope{eng: nil, logger: nil, include: nil, exempt: nil, includeCEL: "", exemptCEL: ""}, fmt.Errorf("compile scope_include %q: %w", expr, err)
		}
		s.include = prg
	}
	if expr := exemptCEL; expr != "" {
		prg, err := eng.Compile(expr)
		if err != nil {
			return CompiledScope{eng: nil, logger: nil, include: nil, exempt: nil, includeCEL: "", exemptCEL: ""}, fmt.Errorf("compile scope_exempt %q: %w", expr, err)
		}
		s.exempt = prg
	}
	return s, nil
}

// CompileScopeFailClosed compiles stored scope predicates for runtime scanning.
// When a stored predicate fails compilation, a redacted failure classification
// is logged and that predicate is omitted so messages stay in scope (fail
// closed).
func CompileScopeFailClosed(ctx context.Context, logger *slog.Logger, eng *celenv.Engine, includeCEL, exemptCEL string) CompiledScope {
	s := CompiledScope{
		eng:        eng,
		logger:     logger,
		include:    nil,
		exempt:     nil,
		includeCEL: "",
		exemptCEL:  "",
	}
	includeCEL = strings.TrimSpace(includeCEL)
	exemptCEL = strings.TrimSpace(exemptCEL)
	if eng == nil {
		if (includeCEL != "" || exemptCEL != "") && logger != nil {
			logger.WarnContext(ctx, "risk scope CEL engine unavailable; scanning unconditionally")
		}
		return s
	}
	if includeCEL != "" {
		prg, err := eng.Compile(includeCEL)
		if err != nil {
			if logger != nil {
				logger.WarnContext(ctx, "compile stored scope_include failed; failing closed to include", attr.SlogError(celeval.Classify(err)))
			}
		} else {
			s.include = prg
			s.includeCEL = includeCEL
		}
	}
	if exemptCEL != "" {
		prg, err := eng.Compile(exemptCEL)
		if err != nil {
			if logger != nil {
				logger.WarnContext(ctx, "compile stored scope_exempt failed; failing closed to non-exempt", attr.SlogError(celeval.Classify(err)))
			}
		} else {
			s.exempt = prg
			s.exemptCEL = exemptCEL
		}
	}
	return s
}

// Active reports whether the scope has any predicate to evaluate.
func (s CompiledScope) Active() bool { return s.include != nil || s.exempt != nil }

// InScope reports whether a message passes include and does not match exempt.
func (s CompiledScope) InScope(ctx context.Context, view MessageView) (bool, error) {
	msg := celMessage(view)
	if s.include != nil {
		in, err := s.eng.EvalScope(ctx, s.include, msg)
		if err != nil {
			return false, fmt.Errorf("eval scope_include: %w", err)
		}
		if !in {
			return false, nil
		}
	}
	if s.exempt != nil {
		ex, err := s.eng.EvalScope(ctx, s.exempt, msg)
		if err != nil {
			return false, fmt.Errorf("eval scope_exempt: %w", err)
		}
		if ex {
			return false, nil
		}
	}
	return true, nil
}

// Includes reports whether a message is in scope. Evaluation errors are logged
// and fail closed (return true) so scanning continues.
func (s CompiledScope) Includes(ctx context.Context, view MessageView) bool {
	if s.include == nil {
		return true
	}
	in, err := s.eng.EvalScope(ctx, s.include, celMessage(view))
	if err != nil {
		if s.logger != nil {
			s.logger.WarnContext(ctx, "evaluate scope_include failed; failing closed to include", attr.SlogError(err))
		}
		return true
	}
	return in
}

// Exempts reports whether a message is exempted. Evaluation errors are logged
// and fail closed (return false) so scanning continues.
func (s CompiledScope) Exempts(ctx context.Context, view MessageView) bool {
	if s.exempt == nil {
		return false
	}
	ex, err := s.eng.EvalScope(ctx, s.exempt, celMessage(view))
	if err != nil {
		if s.logger != nil {
			s.logger.WarnContext(ctx, "evaluate scope_exempt failed; failing closed to non-exempt", attr.SlogError(err))
		}
		return false
	}
	return ex
}
