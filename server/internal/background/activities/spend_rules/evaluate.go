// Package spend_rules holds the background activities that evaluate spend
// control rules: per-organization budget evaluation against ClickHouse spend,
// warning/breach event writes, and spend gate cache publication for the hooks
// gate.
package spend_rules

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/celeval"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/feature"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsRepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/spendrules"
	"github.com/speakeasy-api/gram/server/internal/spendrules/celenv"
	chrepo "github.com/speakeasy-api/gram/server/internal/spendrules/chrepo"
	"github.com/speakeasy-api/gram/server/internal/spendrules/money"
	spendrepo "github.com/speakeasy-api/gram/server/internal/spendrules/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// ListOrgs returns the organizations that currently have enabled spend rules.
type ListOrgs struct {
	logger *slog.Logger
	db     *pgxpool.Pool
}

func NewListOrgs(logger *slog.Logger, db *pgxpool.Pool) *ListOrgs {
	return &ListOrgs{
		logger: logger.With(attr.SlogComponent("spend_rules_list_orgs")),
		db:     db,
	}
}

func (a *ListOrgs) Do(ctx context.Context) ([]string, error) {
	orgs, err := spendrepo.New(a.db).ListOrganizationsWithEnabledSpendRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("list organizations with enabled spend rules: %w", err)
	}
	return orgs, nil
}

// EvaluateOrg evaluates every enabled spend rule for one organization:
// CEL-matches directory actors, sums their window spend from ClickHouse,
// records warning/breach events (deduped by the unique index), and refreshes
// the organization's spend gate cache entries.
type EvaluateOrg struct {
	logger    *slog.Logger
	tracer    trace.Tracer
	db        *pgxpool.Pool
	chQueries *chrepo.Queries
	cacheImpl cache.Cache
	celEng    *celenv.Engine
	flags     feature.Provider
}

func NewEvaluateOrg(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	chQueries *chrepo.Queries,
	cacheImpl cache.Cache,
	flags feature.Provider,
) *EvaluateOrg {
	logger = logger.With(attr.SlogComponent("spend_rules_evaluate_org"))

	// The CEL environment is deterministic to build; an error here is a code
	// bug. Keep the nil engine and fail evaluation loudly rather than
	// panicking worker startup.
	celEng, err := celenv.New()
	if err != nil {
		logger.ErrorContext(context.Background(), "build spend rules CEL engine", attr.SlogError(err))
	}

	return &EvaluateOrg{
		logger:    logger,
		tracer:    tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/background/activities/spend_rules"),
		db:        db,
		chQueries: chQueries,
		cacheImpl: cacheImpl,
		celEng:    celEng,
		flags:     flags,
	}
}

type EvaluateOrgArgs struct {
	OrganizationID string
}

type EvaluateActorArgs struct {
	OrganizationID string
	UserID         string
	Email          string
}

func (a *EvaluateOrg) Do(ctx context.Context, args EvaluateOrgArgs) (err error) {
	ctx, span := a.tracer.Start(ctx, "spendrules.evaluateOrg")
	defer func() {
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	logger := a.logger.With(attr.SlogOrganizationID(args.OrganizationID))
	queries := spendrepo.New(a.db)

	// The Budgets rollout flag (feature.FlagBudgets) gates enforcement org by
	// org — the same key hides the dashboard surface. When the flag is off the
	// org's rules stay dormant: no warning/breach events are recorded and the
	// gate rules payload is cleared, so an already-open circuit lifts on this
	// cycle instead of blocking users on a feature they cannot see.
	if !a.budgetsEnabled(ctx, logger, args.OrganizationID) {
		if err := spendrules.WriteGateRules(ctx, a.cacheImpl, args.OrganizationID, spendrules.GateRules{SourceUpdatedAt: time.Now().UTC(), Rules: nil}); err != nil {
			return fmt.Errorf("clear spend gate rules: %w", err)
		}
		return nil
	}

	rules, err := queries.ListEnabledSpendRules(ctx, args.OrganizationID)
	if err != nil {
		return fmt.Errorf("list enabled spend rules: %w", err)
	}

	now := time.Now().UTC()
	gateRules, err := spendrules.BuildGateRules(rules, now)
	if err != nil {
		return fmt.Errorf("build spend gate rules: %w", err)
	}
	if err := spendrules.WriteGateRules(ctx, a.cacheImpl, args.OrganizationID, gateRules); err != nil {
		return fmt.Errorf("write spend gate rules: %w", err)
	}

	if len(rules) == 0 {
		return nil
	}

	actors, err := spendrules.LoadActors(ctx, queries, args.OrganizationID)
	if err != nil {
		return fmt.Errorf("load directory actors: %w", err)
	}

	projects, err := projectsRepo.New(a.db).ListProjectsByOrganization(ctx, args.OrganizationID)
	if err != nil {
		return fmt.Errorf("list organization projects: %w", err)
	}
	projectIDs := make([]string, 0, len(projects))
	for _, p := range projects {
		projectIDs = append(projectIDs, p.ID.String())
	}

	actorWindowSpend, err := chrepo.LoadActorWindowSpend(ctx, a.chQueries, projectIDs, now)
	if err != nil {
		return fmt.Errorf("load actor window spend: %w", err)
	}

	for _, actor := range actors {
		spend := actorWindowSpend[conv.NormalizeEmail(actor.Email)]
		if spend.Email == "" {
			spend = spendrules.EmptyActorSpend(actor.Email)
		}
		if err := spendrules.WriteGateActor(ctx, a.cacheImpl, args.OrganizationID, spendrules.NewGateActor(actor, spend, now)); err != nil {
			return fmt.Errorf("write spend gate actor: %w", err)
		}
	}

	// evaluateRule enforces a rule whose stored expression fails to compile
	// or evaluate fail-closed and reports the failure, so a bad expression
	// neither stalls the org's other rules nor permanently fails the
	// activity. The failures are recorded on the span and logged at error
	// level. The errors it returns are transient event-write failures and
	// interrupted evaluations, which Temporal retries.
	var retryableErrs []error
	var expressionErrs []error
	for _, rule := range rules {
		exprErr, err := a.evaluateRule(ctx, logger, queries, rule, actors, actorWindowSpend, now)
		if exprErr != nil {
			expressionErrs = append(expressionErrs, exprErr)
		}
		if err != nil {
			retryableErrs = append(retryableErrs, err)
		}
	}
	if len(expressionErrs) > 0 {
		exprErr := errors.Join(expressionErrs...)
		span.RecordError(exprErr)
		span.SetStatus(codes.Error, "spend rule expressions failed; enforced fail-closed")
	}

	// A transient failure recording warning/breach events, or an evaluation
	// interrupted by context cancellation, must fail the activity so Temporal
	// retries it. Actor cache entries are already written
	// and events dedupe on the unique index, so the retry is idempotent.
	if len(retryableErrs) > 0 {
		return fmt.Errorf("evaluate spend rules: %w", errors.Join(retryableErrs...))
	}

	return nil
}

func (a *EvaluateOrg) RefreshActor(ctx context.Context, args EvaluateActorArgs) (err error) {
	ctx, span := a.tracer.Start(ctx, "spendrules.refreshActor")
	defer func() {
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	logger := a.logger.With(attr.SlogOrganizationID(args.OrganizationID))
	if args.OrganizationID == "" || (args.UserID == "" && args.Email == "") {
		return nil
	}
	if !a.budgetsEnabled(ctx, logger, args.OrganizationID) {
		return nil
	}

	queries := spendrepo.New(a.db)
	actors, err := spendrules.LoadActors(ctx, queries, args.OrganizationID)
	if err != nil {
		return fmt.Errorf("load directory actors: %w", err)
	}
	actor, ok := findActor(actors, args.UserID, args.Email)
	if !ok || actor.UserID == "" {
		return nil
	}

	projects, err := projectsRepo.New(a.db).ListProjectsByOrganization(ctx, args.OrganizationID)
	if err != nil {
		return fmt.Errorf("list organization projects: %w", err)
	}
	projectIDs := make([]string, 0, len(projects))
	for _, p := range projects {
		projectIDs = append(projectIDs, p.ID.String())
	}

	computedAt := time.Now().UTC()
	spend, err := chrepo.LoadActorWindowSpendByEmail(ctx, a.chQueries, projectIDs, actor.Email, computedAt)
	if err != nil {
		return fmt.Errorf("load actor window spend by email: %w", err)
	}
	if spend.Email == "" {
		spend = spendrules.EmptyActorSpend(actor.Email)
	}
	if err := spendrules.WriteGateActor(ctx, a.cacheImpl, args.OrganizationID, spendrules.NewGateActor(actor, spend, computedAt)); err != nil {
		return fmt.Errorf("write spend gate actor: %w", err)
	}
	return nil
}

func findActor(actors []spendrules.Actor, userID, email string) (spendrules.Actor, bool) {
	normalizedEmail := conv.NormalizeEmail(email)
	for _, actor := range actors {
		if userID != "" && actor.UserID == userID {
			return actor, true
		}
		if normalizedEmail != "" && conv.NormalizeEmail(actor.Email) == normalizedEmail {
			return actor, true
		}
	}
	return spendrules.Actor{
		UserID:      "",
		Email:       "",
		DisplayName: "",
		Attrs: celenv.Actor{
			Email:          "",
			DepartmentName: "",
			JobTitle:       "",
			EmployeeType:   "",
			DivisionName:   "",
			CostCenterName: "",
			Groups:         nil,
			Roles:          nil,
			SpendUSD:       0,
			LimitUSD:       0,
			UsedPct:        0,
			WarnAtPct:      0,
		},
	}, false
}

// budgetsEnabled reports whether the Budgets rollout flag is on for the
// organization. The flag is targeted by PostHog organization group (org
// slug), the same way the dashboard evaluates it, so the org slug is
// forwarded as the group key. Every unresolved state degrades to disabled —
// a nil provider, a failed lookup, or PostHog being disabled outright (the
// provider returns false in that mode). This is deliberate for a blocking
// feature: enforcement stays off until its rollout flag is affirmatively on,
// rather than starting to block users on an unconfirmed flag. Local dev opts
// in by enabling the flag (e.g. via the seed task), not implicitly.
func (a *EvaluateOrg) budgetsEnabled(ctx context.Context, logger *slog.Logger, organizationID string) bool {
	if a.flags == nil {
		return false
	}

	var groups map[string]string
	org, err := orgRepo.New(a.db).GetOrganizationMetadata(ctx, organizationID)
	if err != nil {
		// Group targeting degrades to distinct-id-only evaluation; a flag
		// released purely by org group will read as off for this org until
		// the metadata lookup recovers.
		logger.WarnContext(ctx, "resolve organization slug for budgets flag", attr.SlogError(err))
	} else {
		groups = feature.OrgProjectGroups(org.Slug, "")
	}

	on, err := a.flags.IsFlagEnabled(ctx, feature.FlagBudgets, organizationID, groups)
	if err != nil {
		logger.WarnContext(ctx, "budgets flag check failed; treating as disabled", attr.SlogError(err))
		return false
	}
	return on
}

func (a *EvaluateOrg) evaluateRule(
	ctx context.Context,
	logger *slog.Logger,
	queries *spendrepo.Queries,
	rule spendrepo.SpendRule,
	actors []spendrules.Actor,
	actorWindowSpend map[string]chrepo.ActorWindowSpendRow,
	now time.Time,
) (exprErr error, err error) {
	windowStart, windowEnd, err := spendrules.WindowBounds(rule.WindowKind, now)
	if err != nil {
		logger.ErrorContext(ctx, "window bounds for rule", attr.SlogError(err), attr.SlogSpendRuleID(rule.ID.String()))
		return nil, nil
	}
	ruleURN := urn.NewSpendRule(rule.Slug, rule.Version)
	limitUSD := rule.LimitUsdCents.USD()

	// MatchActors and EvalRuleUsages fail closed. Their errors carry
	// tenant-authored source, so only the failure class is logged and
	// returned.
	matched, err := spendrules.MatchActors(ctx, a.celEng, rule.TargetExpr, actors)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("match actors for rule %s: %w", rule.ID, ctxErr)
		}
		exprErr = fmt.Errorf("spend rule %s target: %w", rule.ID, celeval.Classify(err))
		logger.ErrorContext(ctx, "spend rule target failed; enforcing fail-closed", attr.SlogError(celeval.Classify(err)), attr.SlogSpendRuleID(rule.ID.String()))
	}

	if len(matched) == 0 {
		return exprErr, nil
	}

	usages, err := spendrules.BuildActorWindowUsages(matched, actorWindowSpend, rule.WindowKind, limitUSD)
	if err != nil {
		logger.ErrorContext(ctx, "select actor spend for rule", attr.SlogError(err), attr.SlogSpendRuleID(rule.ID.String()))
		return exprErr, nil
	}

	usages, err = spendrules.EvalRuleUsages(ctx, a.celEng, rule.RuleExpr, rule.WarnAtPct, usages)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return exprErr, fmt.Errorf("evaluate rule expression for rule %s: %w", rule.ID, ctxErr)
		}
		exprErr = errors.Join(exprErr, fmt.Errorf("spend rule %s rule expression: %w", rule.ID, celeval.Classify(err)))
		logger.ErrorContext(ctx, "spend rule expression failed; enforcing fail-closed", attr.SlogError(celeval.Classify(err)), attr.SlogSpendRuleID(rule.ID.String()))
	}

	var writeErrs []error
	for _, usage := range usages {
		breached := usage.Breached
		warned := !breached && usage.UsedPct >= float64(rule.WarnAtPct)

		if !breached && !warned {
			continue
		}

		eventType := spendrules.EventTypeWarning
		if breached {
			eventType = spendrules.EventTypeBreach
		}
		spendUSDCents, err := money.FromUSD(usage.SpendUSD)
		if err != nil {
			// A single actor's unconvertible spend (e.g. non-finite) must not
			// drop the other actors' events; log and skip this one.
			logger.ErrorContext(ctx, "convert spend to cents", attr.SlogError(err), attr.SlogSpendRuleID(rule.ID.String()))
			continue
		}
		limitUSDCents := rule.LimitUsdCents

		if _, err := queries.InsertSpendRuleEvent(ctx, spendrepo.InsertSpendRuleEventParams{
			OrganizationID: rule.OrganizationID,
			SpendRuleID:    rule.ID,
			RuleUrn:        ruleURN.String(),
			EventType:      eventType,
			UserID:         conv.ToPGTextEmpty(usage.Actor.UserID),
			Email:          conv.NormalizeEmail(usage.Actor.Email),
			DisplayName:    conv.ToPGTextEmpty(usage.Actor.DisplayName),
			SpendUsdCents:  spendUSDCents,
			LimitUsdCents:  limitUSDCents,
			WindowStart:    conv.ToPGTimestamptz(windowStart),
			WindowEnd:      conv.ToPGTimestamptz(windowEnd),
		}); err != nil {
			// Surface transient write failures so the activity retries rather
			// than silently succeeding without the event recorded.
			writeErrs = append(writeErrs, fmt.Errorf("record %s event for rule %s: %w", eventType, rule.ID, err))
		}
	}

	return exprErr, errors.Join(writeErrs...)
}
