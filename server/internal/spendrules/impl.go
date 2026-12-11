package spendrules

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	srv "github.com/speakeasy-api/gram/server/gen/http/spend_rules/server"
	gen "github.com/speakeasy-api/gram/server/gen/spend_rules"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/celeval"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsRepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/spendrules/celenv"
	chrepo "github.com/speakeasy-api/gram/server/internal/spendrules/chrepo"
	"github.com/speakeasy-api/gram/server/internal/spendrules/money"
	"github.com/speakeasy-api/gram/server/internal/spendrules/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

var _ gen.Service = (*Service)(nil)
var _ gen.Auther = (*Service)(nil)

const (
	defaultEventsPageLimit = 50
	// previewActorCap bounds the per-actor breakdown returned by the preview
	// endpoint. Kept in sync with the "Capped at 50 entries" contract documented
	// on PreviewSpendRuleResult.actors in the Goa design. The dashboard shows the
	// top few and lets admins search the rest of this list.
	previewActorCap = 50
)

// EvaluationSignaler triggers an immediate evaluation cycle for an
// organization — after a rule mutation, or when fresh usage lands (see
// UsageTrigger) — so circuits open and close quickly instead of waiting for
// the next scheduled cycle. Best-effort: a failed signal is logged, not
// fatal.
type EvaluationSignaler interface {
	Signal(ctx context.Context, organizationID string) error
}

type ActorEvaluationSignal struct {
	OrganizationID string
	UserID         string
	Email          string
}

type ActorEvaluationSignaler interface {
	SignalActor(ctx context.Context, signal ActorEvaluationSignal) error
}

type Service struct {
	tracer trace.Tracer
	logger *slog.Logger
	db     *pgxpool.Pool
	chConn chrepo.CHTX
	auth   *auth.Auth
	authz  *authz.Engine
	audit  *audit.Logger
	celEng *celenv.Engine
	cache  cache.Cache
	flags  feature.Provider
	// signaler is optional; nil disables mutation-triggered re-evaluation.
	signaler EvaluationSignaler
}

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	chConn chrepo.CHTX,
	sessionManager *sessions.Manager,
	authzEngine *authz.Engine,
	auditLogger *audit.Logger,
	celEng *celenv.Engine,
	cacheImpl cache.Cache,
	flags feature.Provider,
	signaler EvaluationSignaler,
) *Service {
	logger = logger.With(attr.SlogComponent("spendrules"))

	return &Service{
		tracer:   tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/spendrules"),
		logger:   logger,
		db:       db,
		chConn:   chConn,
		auth:     auth.New(logger, db, sessionManager, authzEngine),
		authz:    authzEngine,
		audit:    auditLogger,
		celEng:   celEng,
		cache:    cacheImpl,
		flags:    flags,
		signaler: signaler,
	}
}

func Attach(mux goahttp.Muxer, service *Service) {
	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	srv.Mount(
		mux,
		srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil),
	)
}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	return s.auth.Authorize(ctx, key, schema)
}

func (s *Service) CreateSpendRule(ctx context.Context, payload *gen.CreateSpendRulePayload) (*types.SpendRule, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID); err != nil {
		return nil, err
	}

	if payload.Name == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "rule name is required")
	}
	if payload.LimitUsd <= 0 {
		return nil, oops.E(oops.CodeBadRequest, nil, "limit must be greater than zero")
	}
	limitUSDCents, err := money.FromUSD(payload.LimitUsd)
	if err != nil || limitUSDCents <= 0 {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid limit")
	}
	if payload.Target == nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "target is required")
	}
	targetExpr, err := buildTarget(payload.Target.Attribute, payload.Target.Operator, payload.Target.Value, celenv.MaxTargetValueBytes)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid target")
	}
	if _, err := s.celEng.Compile(targetExpr); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid target expression: %s", err.Error())
	}
	ruleExpr := DefaultRuleExpr
	if _, err := s.celEng.Compile(ruleExpr); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid rule expression: %s", err.Error())
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	queries := repo.New(dbtx)

	slug, err := ruleSlug(ctx, queries, authCtx.ActiveOrganizationID, payload.Name)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "derive spend rule slug").LogError(ctx, s.logger)
	}

	row, err := queries.CreateSpendRule(ctx, repo.CreateSpendRuleParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		Name:           payload.Name,
		Slug:           slug,
		Description:    payload.Description,
		TargetExpr:     targetExpr,
		RuleExpr:       ruleExpr,
		LimitUsdCents:  limitUSDCents,
		WindowKind:     payload.WindowKind,
		WarnAtPct:      int32(payload.WarnAtPct), //nolint:gosec // design constrains warn_at_pct to 1..100
		Action:         payload.Action,
		Enabled:        payload.Enabled,
		Version:        1,
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
		// Lost a race with a concurrent create picking the same slug.
		return nil, oops.E(oops.CodeConflict, err, "a rule with a conflicting name was just created, try again")
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "create spend rule").LogError(ctx, s.logger)
	}

	if err := s.audit.LogSpendRuleCreate(ctx, dbtx, audit.LogSpendRuleCreateEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		SpendRuleURN:     urn.NewSpendRule(row.Slug, row.Version),
		SpendRuleName:    row.Name,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log spend rule create").LogError(ctx, s.logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit spend rule create").LogError(ctx, s.logger)
	}
	s.refreshGateRulesAfterCommit(ctx, authCtx.ActiveOrganizationID)
	s.signalEvaluation(ctx, authCtx.ActiveOrganizationID)

	return buildSpendRuleView(row), nil
}

func (s *Service) ListSpendRules(ctx context.Context, payload *gen.ListSpendRulesPayload) (*gen.ListSpendRulesResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).AdminRead()); err != nil {
		return nil, err
	}

	rows, err := repo.New(s.db).ListSpendRules(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list spend rules").LogError(ctx, s.logger)
	}

	rules := make([]*types.SpendRule, 0, len(rows))
	for _, row := range rows {
		rules = append(rules, buildSpendRuleView(row))
	}

	return &gen.ListSpendRulesResult{Rules: rules}, nil
}

// ListActorAttributes returns the static catalog of member attributes a target
// condition may reference. The source of truth is celenv.ActorAttributes,
// shared with the CEL environment and target validation, so the editor can
// never offer an attribute the server would reject.
func (s *Service) ListActorAttributes(ctx context.Context, payload *gen.ListActorAttributesPayload) (*gen.ListActorAttributesResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).AdminRead()); err != nil {
		return nil, err
	}

	attributes := make([]*gen.ActorAttribute, 0, len(celenv.ActorAttributes))
	for _, a := range celenv.ActorAttributes {
		attributes = append(attributes, &gen.ActorAttribute{
			Name:        a.Name,
			Type:        string(a.Kind),
			Description: a.Description,
		})
	}

	return &gen.ListActorAttributesResult{Attributes: attributes}, nil
}

func (s *Service) GetSpendRule(ctx context.Context, payload *gen.GetSpendRulePayload) (*types.SpendRule, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).AdminRead()); err != nil {
		return nil, err
	}

	id, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid rule id")
	}

	row, err := repo.New(s.db).GetSpendRule(ctx, repo.GetSpendRuleParams{
		ID:             id,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeNotFound, err, "spend rule not found")
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get spend rule").LogError(ctx, s.logger)
	}

	return buildSpendRuleView(row), nil
}

func (s *Service) UpdateSpendRule(ctx context.Context, payload *gen.UpdateSpendRulePayload) (*types.SpendRule, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID); err != nil {
		return nil, err
	}

	id, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid rule id")
	}

	// Validate caller-supplied fields before opening a transaction so a
	// malformed request is rejected without taking a row lock that would
	// contend with real rule changes.
	if payload.Name != nil && *payload.Name == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "rule name is required")
	}
	if payload.LimitUsd != nil && *payload.LimitUsd <= 0 {
		return nil, oops.E(oops.CodeBadRequest, nil, "limit must be greater than zero")
	}
	var suppliedLimitUSDCents money.Cents
	if payload.LimitUsd != nil {
		suppliedLimitUSDCents, err = money.FromUSD(*payload.LimitUsd)
		if err != nil || suppliedLimitUSDCents <= 0 {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid limit")
		}
	}
	// A supplied target is only composed here, bounded by the saved-target
	// limit. Once the stored rule shows it changed, it is held to the
	// new-target checks and compiled: the dashboard resubmits the saved
	// target on every edit.
	var suppliedTargetExpr string
	if payload.Target != nil {
		if len(payload.Target.Value) > celenv.MaxExpressionBytes {
			return nil, oops.E(oops.CodeBadRequest, nil, "invalid target: target value exceeds %d bytes", celenv.MaxExpressionBytes)
		}
		suppliedTargetExpr, err = targetConditionExpr(payload.Target.Attribute, payload.Target.Operator, payload.Target.Value)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid target")
		}
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	queries := repo.New(dbtx)

	existing, err := queries.GetSpendRuleForUpdate(ctx, repo.GetSpendRuleForUpdateParams{
		ID:             id,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeNotFound, err, "spend rule not found")
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load spend rule").LogError(ctx, s.logger)
	}

	name := conv.PtrValOr(payload.Name, existing.Name)
	description := existing.Description
	if payload.Description != nil {
		description = *payload.Description
	}
	targetExpr := existing.TargetExpr
	if payload.Target != nil {
		if suppliedTargetExpr != existing.TargetExpr {
			if _, err := buildTarget(payload.Target.Attribute, payload.Target.Operator, payload.Target.Value, celenv.MaxTargetValueBytes); err != nil {
				return nil, oops.E(oops.CodeBadRequest, err, "invalid target")
			}
			if _, err := s.celEng.Compile(suppliedTargetExpr); err != nil {
				return nil, oops.E(oops.CodeBadRequest, err, "invalid target expression: %s", err.Error())
			}
		}
		targetExpr = suppliedTargetExpr
	}
	ruleExpr := existing.RuleExpr
	limitUSDCents := existing.LimitUsdCents
	if payload.LimitUsd != nil {
		limitUSDCents = suppliedLimitUSDCents
	}
	windowKind := conv.PtrValOr(payload.WindowKind, existing.WindowKind)
	warnAtPct := existing.WarnAtPct
	if payload.WarnAtPct != nil {
		warnAtPct = int32(*payload.WarnAtPct) //nolint:gosec // design constrains warn_at_pct to 1..100
	}
	action := conv.PtrValOr(payload.Action, existing.Action)
	enabled := existing.Enabled
	if payload.Enabled != nil {
		enabled = *payload.Enabled
	}

	// Rule rows are immutable version snapshots. Any change beyond the enabled
	// toggle archives the current row and inserts a successor at version + 1,
	// so events keep resolving to the exact config that fired them.
	configChanged := name != existing.Name ||
		description != existing.Description ||
		targetExpr != existing.TargetExpr ||
		ruleExpr != existing.RuleExpr ||
		limitUSDCents != existing.LimitUsdCents ||
		windowKind != existing.WindowKind ||
		warnAtPct != existing.WarnAtPct ||
		action != existing.Action

	var row repo.SpendRule
	switch {
	case !configChanged && enabled == existing.Enabled:
		// Nothing to change; return the live row as-is.
		return buildSpendRuleView(existing), nil
	case !configChanged:
		// enabled is an operational kill switch, not config: toggle the live
		// row in place without minting a new version.
		row, err = queries.ToggleSpendRuleEnabled(ctx, repo.ToggleSpendRuleEnabledParams{
			ID:             id,
			OrganizationID: authCtx.ActiveOrganizationID,
			Enabled:        enabled,
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "toggle spend rule").LogError(ctx, s.logger)
		}
	default:
		// Archive first: the partial unique index on live (organization_id,
		// slug) rejects the successor while the current row is still live.
		if _, err := queries.ArchiveSpendRule(ctx, repo.ArchiveSpendRuleParams{
			ID:             id,
			OrganizationID: authCtx.ActiveOrganizationID,
		}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "archive superseded spend rule version").LogError(ctx, s.logger)
		}

		row, err = queries.CreateSpendRule(ctx, repo.CreateSpendRuleParams{
			OrganizationID: authCtx.ActiveOrganizationID,
			Name:           name,
			Slug:           existing.Slug,
			Description:    description,
			TargetExpr:     targetExpr,
			RuleExpr:       ruleExpr,
			LimitUsdCents:  limitUSDCents,
			WindowKind:     windowKind,
			WarnAtPct:      warnAtPct,
			Action:         action,
			Enabled:        enabled,
			Version:        existing.Version + 1,
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "create spend rule version").LogError(ctx, s.logger)
		}

		// The successor now exists, so the archived row can point at it.
		if err := queries.SetSpendRuleSupersededBy(ctx, repo.SetSpendRuleSupersededByParams{
			ID:             id,
			OrganizationID: authCtx.ActiveOrganizationID,
			SupersededBy:   uuid.NullUUID{UUID: row.ID, Valid: true},
		}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "link superseded spend rule version").LogError(ctx, s.logger)
		}
	}

	if err := s.audit.LogSpendRuleUpdate(ctx, dbtx, audit.LogSpendRuleUpdateEvent{
		OrganizationID:          authCtx.ActiveOrganizationID,
		Actor:                   urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:        authCtx.Email,
		ActorSlug:               nil,
		SpendRuleURN:            urn.NewSpendRule(row.Slug, row.Version),
		SpendRuleName:           row.Name,
		SpendRuleSnapshotBefore: buildSpendRuleView(existing),
		SpendRuleSnapshotAfter:  buildSpendRuleView(row),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log spend rule update").LogError(ctx, s.logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit spend rule update").LogError(ctx, s.logger)
	}
	s.refreshGateRulesAfterCommit(ctx, authCtx.ActiveOrganizationID)
	s.signalEvaluation(ctx, authCtx.ActiveOrganizationID)

	return buildSpendRuleView(row), nil
}

func (s *Service) ArchiveSpendRule(ctx context.Context, payload *gen.ArchiveSpendRulePayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID); err != nil {
		return err
	}

	id, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid rule id")
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	queries := repo.New(dbtx)

	// superseded_by stays NULL: an admin archive ends the lineage outright,
	// unlike the archive an edit performs on the way to a successor row.
	row, err := queries.ArchiveSpendRule(ctx, repo.ArchiveSpendRuleParams{
		ID:             id,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// Archive is delete-like and must be retry-safe: a retry after a
		// timed-out request finds the row already archived. Distinguish the
		// three cases so a transient DB error is never masked as a 404:
		//   - lookup succeeds -> already archived, treat as success (no second
		//     audit event);
		//   - lookup returns ErrNoRows -> the rule never existed, 404;
		//   - lookup fails otherwise -> surface the real (retryable) error.
		_, lookupErr := queries.GetArchivedSpendRule(ctx, repo.GetArchivedSpendRuleParams{
			ID:             id,
			OrganizationID: authCtx.ActiveOrganizationID,
		})
		switch {
		case lookupErr == nil:
			return nil
		case errors.Is(lookupErr, pgx.ErrNoRows):
			return oops.E(oops.CodeNotFound, err, "spend rule not found")
		default:
			return oops.E(oops.CodeUnexpected, lookupErr, "look up archived spend rule").LogError(ctx, s.logger)
		}
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "archive spend rule").LogError(ctx, s.logger)
	}

	if err := s.audit.LogSpendRuleArchive(ctx, dbtx, audit.LogSpendRuleArchiveEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		SpendRuleURN:     urn.NewSpendRule(row.Slug, row.Version),
		SpendRuleName:    row.Name,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log spend rule archive").LogError(ctx, s.logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit spend rule archive").LogError(ctx, s.logger)
	}
	s.refreshGateRulesAfterCommit(ctx, authCtx.ActiveOrganizationID)
	s.signalEvaluation(ctx, authCtx.ActiveOrganizationID)

	return nil
}

func (s *Service) PreviewSpendRule(ctx context.Context, payload *gen.PreviewSpendRulePayload) (*gen.PreviewSpendRuleResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).AdminRead()); err != nil {
		return nil, err
	}

	if payload.LimitUsd <= 0 {
		return nil, oops.E(oops.CodeBadRequest, nil, "limit must be greater than zero")
	}
	if payload.Target == nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "target is required")
	}
	ruleExpr := DefaultRuleExpr
	if _, err := s.celEng.Compile(ruleExpr); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid rule expression: %s", err.Error())
	}

	now := time.Now().UTC()
	windowStart, windowEnd, err := WindowBounds(payload.WindowKind, now)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid window kind")
	}

	actors, err := LoadActors(ctx, repo.New(s.db), authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load org actors").LogError(ctx, s.logger)
	}

	// Preview persists nothing and the dashboard previews saved targets, so
	// it uses the saved-target bound.
	targetExpr, err := buildTarget(payload.Target.Attribute, payload.Target.Operator, payload.Target.Value, celenv.MaxExpressionBytes)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid target")
	}

	matched, err := MatchActors(ctx, s.celEng, targetExpr, actors)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid target expression: %s", err.Error())
	}

	spendByEmail := map[string]float64{}
	if len(matched) > 0 {
		spendByEmail, err = s.actorSpendByEmail(ctx, authCtx.ActiveOrganizationID, windowStart, now)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "load actor spend").LogError(ctx, s.logger)
		}
	}

	usages := BuildActorUsages(matched, spendByEmail, payload.LimitUsd)
	usages, err = EvalRuleUsages(ctx, s.celEng, ruleExpr, int32(payload.WarnAtPct), usages) //nolint:gosec // design constrains warn_at_pct to 1..100
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid rule expression: %s", err.Error())
	}
	capped := usages
	if len(capped) > previewActorCap {
		capped = capped[:previewActorCap]
	}

	actorViews := make([]*gen.SpendRuleActorUsage, 0, len(capped))
	for _, u := range capped {
		actorViews = append(actorViews, &gen.SpendRuleActorUsage{
			Email:       u.Actor.Email,
			DisplayName: conv.PtrEmpty(u.Actor.DisplayName),
			UserID:      conv.PtrEmpty(u.Actor.UserID),
			SpendUsd:    u.SpendUSD,
			LimitUsd:    u.LimitUSD,
			UsedPct:     u.UsedPct,
			Breached:    u.Breached,
		})
	}

	return &gen.PreviewSpendRuleResult{
		MatchedCount: len(matched),
		WindowStart:  windowStart.Format(time.RFC3339),
		WindowEnd:    windowEnd.Format(time.RFC3339),
		Actors:       actorViews,
	}, nil
}

func (s *Service) ListSpendRuleEvents(ctx context.Context, payload *gen.ListSpendRuleEventsPayload) (*gen.ListSpendRuleEventsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).AdminRead()); err != nil {
		return nil, err
	}

	limit := defaultEventsPageLimit
	if payload.Limit != nil {
		limit = *payload.Limit
	}

	var ruleID uuid.NullUUID
	if payload.RuleID != nil && *payload.RuleID != "" {
		parsed, err := uuid.Parse(*payload.RuleID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid rule id")
		}
		ruleID = uuid.NullUUID{UUID: parsed, Valid: true}
	}

	var cursor uuid.NullUUID
	if payload.Cursor != nil && *payload.Cursor != "" {
		parsed, err := uuid.Parse(*payload.Cursor)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor")
		}
		cursor = uuid.NullUUID{UUID: parsed, Valid: true}
	}

	rows, err := repo.New(s.db).ListSpendRuleEvents(ctx, repo.ListSpendRuleEventsParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		SpendRuleID:    ruleID,
		EventType:      conv.PtrToPGTextEmpty(payload.EventType),
		CursorID:       cursor,
		PageLimit:      int32(limit),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list spend rule events").LogError(ctx, s.logger)
	}

	events := make([]*gen.SpendRuleEvent, 0, len(rows))
	for _, row := range rows {
		events = append(events, &gen.SpendRuleEvent{
			ID:          row.ID.String(),
			RuleID:      row.SpendRuleID.String(),
			RuleUrn:     row.RuleUrn,
			RuleName:    row.RuleName,
			EventType:   row.EventType,
			UserID:      conv.FromPGText[string](row.UserID),
			Email:       row.Email,
			DisplayName: conv.FromPGText[string](row.DisplayName),
			SpendUsd:    row.SpendUsdCents.USD(),
			LimitUsd:    row.LimitUsdCents.USD(),
			WindowStart: row.WindowStart.Time.UTC().Format(time.RFC3339),
			WindowEnd:   row.WindowEnd.Time.UTC().Format(time.RFC3339),
			CreatedAt:   row.CreatedAt.Time.UTC().Format(time.RFC3339),
		})
	}

	var nextCursor *string
	if len(rows) == limit && len(rows) > 0 {
		lastID := rows[len(rows)-1].ID.String()
		nextCursor = &lastID
	}

	return &gen.ListSpendRuleEventsResult{
		Events:     events,
		NextCursor: nextCursor,
	}, nil
}

func (s *Service) GetSpendRulesOverview(ctx context.Context, payload *gen.GetSpendRulesOverviewPayload) (*gen.SpendRulesOverviewResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).AdminRead()); err != nil {
		return nil, err
	}

	rules, err := repo.New(s.db).ListEnabledSpendRules(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list enabled spend rules").LogError(ctx, s.logger)
	}

	result := &gen.SpendRulesOverviewResult{
		TotalSpendUsd:      0,
		TotalBudgetUsd:     0,
		UsersBreached:      0,
		UsersTotal:         0,
		RulesUnhealthy:     0,
		RulesTotal:         len(rules),
		SpendOverBudgetUsd: 0,
		Rules:              []*gen.SpendRuleUsage{},
	}
	if len(rules) == 0 {
		return result, nil
	}

	actors, err := LoadActors(ctx, repo.New(s.db), authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load org actors").LogError(ctx, s.logger)
	}

	now := time.Now().UTC()
	projects, err := projectsRepo.New(s.db).ListProjectsByOrganization(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list organization projects").LogError(ctx, s.logger)
	}
	projectIDs := make([]string, 0, len(projects))
	for _, p := range projects {
		projectIDs = append(projectIDs, p.ID.String())
	}
	actorWindowSpend, err := chrepo.LoadActorWindowSpend(ctx, chrepo.New(s.chConn), projectIDs, now)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load actor window spend").LogError(ctx, s.logger)
	}

	matchedEmails := map[string]struct{}{}
	breachedEmails := map[string]struct{}{}

	for _, rule := range rules {
		limitUSD := rule.LimitUsdCents.USD()
		// MatchActors and EvalRuleUsages fail closed, so the overview shows
		// the audience and breaches the gate and evaluator enforce.
		matched, err := MatchActors(ctx, s.celEng, rule.TargetExpr, actors)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, oops.E(oops.CodeUnexpected, ctxErr, "match spend rule actors").LogError(ctx, s.logger)
			}
			s.logger.ErrorContext(ctx, "spend rule target failed; showing rule fail-closed", attr.SlogError(celeval.Classify(err)), attr.SlogOrganizationID(rule.OrganizationID), attr.SlogSpendRuleID(rule.ID.String()))
		}

		_, _, err = WindowBounds(rule.WindowKind, now)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "compute window bounds").LogError(ctx, s.logger)
		}

		usages := []ActorUsage{}
		if len(matched) > 0 {
			usages, err = BuildActorWindowUsages(matched, actorWindowSpend, rule.WindowKind, limitUSD)
			if err != nil {
				return nil, oops.E(oops.CodeUnexpected, err, "load actor spend").LogError(ctx, s.logger)
			}
		}

		usages, err = EvalRuleUsages(ctx, s.celEng, rule.RuleExpr, rule.WarnAtPct, usages)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, oops.E(oops.CodeUnexpected, ctxErr, "evaluate spend rule expression").LogError(ctx, s.logger)
			}
			s.logger.ErrorContext(ctx, "spend rule expression failed; showing rule fail-closed", attr.SlogError(celeval.Classify(err)), attr.SlogOrganizationID(rule.OrganizationID), attr.SlogSpendRuleID(rule.ID.String()))
		}

		ruleSpend := 0.0
		usersWarned := 0
		usersBreached := 0
		worstPct := 0.0
		for _, u := range usages {
			ruleSpend += u.SpendUSD
			email := conv.NormalizeEmail(u.Actor.Email)
			matchedEmails[email] = struct{}{}
			if u.Breached {
				usersBreached++
				breachedEmails[email] = struct{}{}
			} else if u.UsedPct >= float64(rule.WarnAtPct) {
				usersWarned++
			}
			if u.SpendUSD > u.LimitUSD {
				result.SpendOverBudgetUsd += u.SpendUSD - u.LimitUSD
			}
			if u.UsedPct > worstPct {
				worstPct = u.UsedPct
			}
		}

		budget := limitUSD * float64(len(matched))
		status := RuleStatus(rule.Action, rule.WarnAtPct, usages)

		result.TotalSpendUsd += ruleSpend
		result.TotalBudgetUsd += budget
		if status != StatusHealthy {
			result.RulesUnhealthy++
		}

		result.Rules = append(result.Rules, &gen.SpendRuleUsage{
			RuleID:        rule.ID.String(),
			MatchedUsers:  len(matched),
			UsersWarned:   usersWarned,
			UsersBreached: usersBreached,
			SpendUsd:      ruleSpend,
			BudgetUsd:     budget,
			WorstUsedPct:  worstPct,
			Status:        status,
		})
	}

	result.UsersTotal = len(matchedEmails)
	result.UsersBreached = len(breachedEmails)

	return result, nil
}

// actorSpendByEmail sums each actor's LLM cost across the organization's
// projects over [from, now], keyed by normalized email.
func (s *Service) actorSpendByEmail(ctx context.Context, organizationID string, from, to time.Time) (map[string]float64, error) {
	projects, err := projectsRepo.New(s.db).ListProjectsByOrganization(ctx, organizationID)
	if err != nil {
		return nil, fmt.Errorf("list organization projects: %w", err)
	}
	projectIDs := make([]string, 0, len(projects))
	for _, p := range projects {
		projectIDs = append(projectIDs, p.ID.String())
	}

	rows, err := chrepo.New(s.chConn).ListActorSpendForRules(ctx, projectIDs, from.UnixNano(), to.UnixNano())
	if err != nil {
		return nil, fmt.Errorf("list actor spend: %w", err)
	}

	spend := make(map[string]float64, len(rows))
	for _, row := range rows {
		spend[conv.NormalizeEmail(row.Email)] += row.TotalCost
	}
	return spend, nil
}

func (s *Service) signalEvaluation(ctx context.Context, organizationID string) {
	if s.signaler == nil {
		return
	}
	if err := s.signaler.Signal(ctx, organizationID); err != nil {
		s.logger.ErrorContext(ctx, "signal spend rule evaluation", attr.SlogError(err), attr.SlogOrganizationID(organizationID))
	}
}

func (s *Service) refreshGateRules(ctx context.Context, organizationID string, queries *repo.Queries) error {
	if s.cache == nil {
		return nil
	}
	if !s.budgetsEnabled(ctx, organizationID) {
		if err := WriteGateRules(ctx, s.cache, organizationID, GateRules{SourceUpdatedAt: time.Now().UTC(), Rules: nil}); err != nil {
			return fmt.Errorf("clear disabled gate rules: %w", err)
		}
		return nil
	}
	if err := WriteGateRulesFromDB(ctx, s.cache, queries, organizationID, time.Now().UTC()); err != nil {
		return fmt.Errorf("refresh gate rules from db: %w", err)
	}
	return nil
}

func (s *Service) refreshGateRulesAfterCommit(ctx context.Context, organizationID string) {
	if err := s.refreshGateRules(ctx, organizationID, repo.New(s.db)); err != nil {
		s.logger.ErrorContext(ctx, "refresh spend gate rules after commit",
			attr.SlogError(err),
			attr.SlogOrganizationID(organizationID),
		)
	}
}

func (s *Service) budgetsEnabled(ctx context.Context, organizationID string) bool {
	if s.flags == nil {
		return false
	}

	var groups map[string]string
	org, err := orgRepo.New(s.db).GetOrganizationMetadata(ctx, organizationID)
	if err != nil {
		s.logger.WarnContext(ctx, "resolve organization slug for budgets flag", attr.SlogError(err), attr.SlogOrganizationID(organizationID))
	} else {
		groups = feature.OrgProjectGroups(org.Slug, "")
	}

	on, err := s.flags.IsFlagEnabled(ctx, feature.FlagBudgets, organizationID, groups)
	if err != nil {
		s.logger.WarnContext(ctx, "budgets flag check failed; treating as disabled", attr.SlogError(err), attr.SlogOrganizationID(organizationID))
		return false
	}
	return on
}

// ruleSlug derives the URN slug for a new rule from its name, appending a
// random suffix when the plain slug is already taken in the organization.
// Slugs are immutable after creation: the versioned rule URN embeds them, so
// a rename must not detach historical events from the rule.
func ruleSlug(ctx context.Context, queries *repo.Queries, organizationID, name string) (string, error) {
	slug := conv.URLToSlug(name)
	if len(slug) > 60 {
		slug = strings.TrimRight(slug[:60], "-")
	}
	if slug == "" {
		slug = "rule"
	}

	taken, err := queries.SpendRuleSlugExists(ctx, repo.SpendRuleSlugExistsParams{
		OrganizationID: organizationID,
		Slug:           slug,
	})
	if err != nil {
		return "", fmt.Errorf("check spend rule slug: %w", err)
	}
	if !taken {
		return slug, nil
	}

	suffix, err := conv.GenerateRandomSlug(5)
	if err != nil {
		return "", fmt.Errorf("generate spend rule slug suffix: %w", err)
	}
	return slug + "-" + suffix, nil
}

var (
	targetComparisonExpr = regexp.MustCompile(`^([A-Za-z_]\w*)\s*(==|!=)\s*("(?:\\.|[^"])*")$`)
	targetCallExpr       = regexp.MustCompile(`^([A-Za-z_]\w*)\.(startsWith|endsWith|contains|matches)\(("(?:\\.|[^"])*")\)$`)
	targetInExpr         = regexp.MustCompile(`^("(?:\\.|[^"])*")\s+in\s+([A-Za-z_]\w*)$`)
)

// buildTarget validates a structured target condition and composes its CEL
// expression without compiling it. Checks run cheapest first: the raw value
// length against maxValueBytes, then the composed expression against
// celenv.MaxExpressionBytes, then the matches pattern with the RE2 engine CEL
// uses (CEL reports a malformed pattern only at evaluation time).
//
// New and changed targets use celenv.MaxTargetValueBytes. Saved targets
// (preview, or an update that resubmits the saved target) use
// celenv.MaxExpressionBytes, which every stored target fits.
func buildTarget(attribute, operator, value string, maxValueBytes int) (string, error) {
	if len(value) > maxValueBytes {
		return "", fmt.Errorf("target value exceeds %d bytes", maxValueBytes)
	}
	expr, err := targetConditionExpr(attribute, operator, value)
	if err != nil {
		return "", err
	}
	if len(expr) > celenv.MaxExpressionBytes {
		return "", fmt.Errorf("target expression exceeds %d bytes", celenv.MaxExpressionBytes)
	}
	if operator == "matches" {
		if _, err := regexp.Compile(value); err != nil {
			return "", fmt.Errorf("invalid matches pattern: %w", err)
		}
	}
	return expr, nil
}

func targetConditionExpr(attribute, operator, value string) (string, error) {
	attrKind, ok := celenv.TargetAttributeKind(attribute)
	if !ok {
		return "", fmt.Errorf("unknown target attribute %q", attribute)
	}
	requireString := func() error {
		if attrKind != celenv.KindString {
			return fmt.Errorf("operator %q requires a string attribute", operator)
		}
		return nil
	}
	quoted := strconv.Quote(value)
	switch operator {
	case "equals":
		if err := requireString(); err != nil {
			return "", err
		}
		return attribute + " == " + quoted, nil
	case "not_equals":
		if err := requireString(); err != nil {
			return "", err
		}
		return attribute + " != " + quoted, nil
	case "starts_with":
		if err := requireString(); err != nil {
			return "", err
		}
		return attribute + ".startsWith(" + quoted + ")", nil
	case "ends_with":
		if err := requireString(); err != nil {
			return "", err
		}
		return attribute + ".endsWith(" + quoted + ")", nil
	case "contains":
		if err := requireString(); err != nil {
			return "", err
		}
		return attribute + ".contains(" + quoted + ")", nil
	case "matches":
		if err := requireString(); err != nil {
			return "", err
		}
		return attribute + ".matches(" + quoted + ")", nil
	case "includes":
		if attrKind != celenv.KindList {
			return "", fmt.Errorf("operator %q requires a list attribute", operator)
		}
		return quoted + " in " + attribute, nil
	default:
		return "", fmt.Errorf("unknown target operator %q", operator)
	}
}

func targetConditionFromExpr(expr string) *types.SpendRuleTargetCondition {
	if match := targetComparisonExpr.FindStringSubmatch(expr); match != nil {
		value, err := strconv.Unquote(match[3])
		if err != nil {
			value = ""
		}
		operator := "equals"
		if match[2] == "!=" {
			operator = "not_equals"
		}
		return &types.SpendRuleTargetCondition{
			Attribute: match[1],
			Operator:  operator,
			Value:     value,
		}
	}
	if match := targetCallExpr.FindStringSubmatch(expr); match != nil {
		value, err := strconv.Unquote(match[3])
		if err != nil {
			value = ""
		}
		operator := map[string]string{
			"startsWith": "starts_with",
			"endsWith":   "ends_with",
			"contains":   "contains",
			"matches":    "matches",
		}[match[2]]
		return &types.SpendRuleTargetCondition{
			Attribute: match[1],
			Operator:  operator,
			Value:     value,
		}
	}
	if match := targetInExpr.FindStringSubmatch(expr); match != nil {
		value, err := strconv.Unquote(match[1])
		if err != nil {
			value = ""
		}
		return &types.SpendRuleTargetCondition{
			Attribute: match[2],
			Operator:  "includes",
			Value:     value,
		}
	}
	return &types.SpendRuleTargetCondition{
		Attribute: "email",
		Operator:  "contains",
		Value:     "",
	}
}

func buildSpendRuleView(row repo.SpendRule) *types.SpendRule {
	return &types.SpendRule{
		ID:             row.ID.String(),
		Urn:            urn.NewSpendRule(row.Slug, row.Version).String(),
		OrganizationID: row.OrganizationID,
		Name:           row.Name,
		Slug:           row.Slug,
		Description:    row.Description,
		Target:         targetConditionFromExpr(row.TargetExpr),
		TargetExpr:     row.TargetExpr,
		RuleExpr:       row.RuleExpr,
		LimitUsd:       row.LimitUsdCents.USD(),
		WindowKind:     row.WindowKind,
		WarnAtPct:      int(row.WarnAtPct),
		Action:         row.Action,
		Enabled:        row.Enabled,
		Version:        row.Version,
		CreatedAt:      row.CreatedAt.Time.UTC().Format(time.RFC3339),
		UpdatedAt:      row.UpdatedAt.Time.UTC().Format(time.RFC3339),
	}
}
