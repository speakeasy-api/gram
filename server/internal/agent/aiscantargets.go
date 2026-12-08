package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/agent"
	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	"github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// requireOrganizationAdmin resolves the session's auth context and checks the
// org:admin scope, the gate the scan target endpoints share with the fleet
// configuration endpoints.
func (s *Service) requireOrganizationAdmin(ctx context.Context) (*contextvalues.AuthContext, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}
	return authCtx, nil
}

func (s *Service) ListAiScanTargets(ctx context.Context, _ *gen.ListAiScanTargetsPayload) (*gen.ListAiScanTargetsResult, error) {
	catalog := s.aiCatalog.SnapshotFor(ctx)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	// A read: org:admin implies demo_admin_read, which the read-only demo
	// also holds.
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).AdminRead()); err != nil {
		return nil, err
	}
	list, err := aitargets.LoadOrganizationList(ctx, s.repo, authCtx.ActiveOrganizationID, catalog)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list ai scan targets").LogError(ctx, s.logger)
	}
	return mv.BuildAiScanTargetListView(list), nil
}

func (s *Service) UpsertAiScanTarget(ctx context.Context, payload *gen.UpsertAiScanTargetPayload) (*gen.AiScanTargetMutationResult, error) {
	catalog := s.aiCatalog.SnapshotFor(ctx)
	authCtx, err := s.requireOrganizationAdmin(ctx)
	if err != nil {
		return nil, err
	}
	organizationID := authCtx.ActiveOrganizationID

	target := aitargets.Target{
		ID:            strings.TrimSpace(payload.ID),
		DisplayName:   strings.TrimSpace(payload.DisplayName),
		Category:      aitargets.Category(strings.TrimSpace(payload.Category)),
		Signatures:    signaturesFromPayload(payload.Signatures),
		VersionHint:   nil,
		GatewayClient: gatewayClientFromPayload(payload.GatewayClient),
	}
	if key := strings.TrimSpace(conv.PtrValOr(payload.VersionPlistKey, "")); key != "" {
		target.VersionHint = &aitargets.VersionHint{PlistKey: key}
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin ai scan target update").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)
	if err := queries.AcquireAIScanTargetsLock(ctx, organizationID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "serialize ai scan target update").LogError(ctx, s.logger)
	}
	catalog, err = s.currentAICatalog(ctx, dbtx, catalog)
	if err != nil {
		return nil, err
	}

	before, err := aiScanTargetBefore(ctx, catalog, queries, organizationID, target.ID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "read existing ai scan target").LogError(ctx, s.logger)
	}
	// gateway_client is the one attribute an omitted field leaves alone rather
	// than clearing. Every other field is a full replacement, but a client that
	// predates gateway matchers — or one just flipping a built-in off — would
	// otherwise silently unlink the target from the caller it blocks, and for a
	// built-in that carries matchers the read-only check below would reject the
	// toggle outright. Sending gateway_client with empty lists still clears it.
	if payload.GatewayClient == nil && before != nil {
		target.GatewayClient = before.GatewayClient.Clone()
	}

	var saved []string
	if before != nil {
		saved = before.GatewayClient.CIMDVendorKeys
	}
	if err := aitargets.ValidateTarget(catalog, target, saved); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "%v", err)
	}
	// Built-in targets are system-supplied, the same contract Detection Rules
	// holds its built-ins to. There is nothing left for an organization to
	// write about one: the definition comes from the AI client catalog, and being in the
	// inventory is what makes it probed for, so there is no per-organization
	// switch either. The access decision is recorded through the AI tool
	// decision endpoint, not here.
	//
	// So a write under a built-in's id is refused rather than accepted as a
	// no-op. Accepting it would create a row carrying nothing, mark the
	// built-in customized on the management surface, and log an update for a
	// change that changed nothing.
	//
	// Enforced here and not only in the dashboard because the API is the
	// contract: a hand-rolled call must not be able to silently redefine what
	// every agent in the organization probes for.
	if _, isBuiltin := aitargets.DefaultByID(catalog, target.ID); isBuiltin {
		return nil, oops.E(oops.CodeBadRequest, nil, "%q is a built-in scan target: Speakeasy supplies its definition, so there is nothing to write here; record an access decision about it through the AI tool decision endpoint instead", target.ID)
	}
	// Current built-ins were refused above, so a decided row with no definition
	// of its own records a decision about a product that is no longer a scan
	// target. It may still be enforced, or apply again later, so a definition
	// written over it must not clear it as a side effect.
	existing, err := queries.GetAIScanTargetForUpdate(ctx, repo.GetAIScanTargetForUpdateParams{OrganizationID: organizationID, ID: target.ID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeUnexpected, err, "read existing ai scan target").LogError(ctx, s.logger)
	}
	if err == nil && existing.Status != string(aitargets.DecisionUnreviewed) && strings.TrimSpace(existing.DisplayName.String) == "" {
		return nil, oops.E(oops.CodeConflict, nil, "%q already has an access decision for an AI client Speakeasy no longer scans for: choose a different ID, or delete the existing scan target with this ID first, which also removes that decision and any block it enforces", target.ID)
	}
	// A create cannot displace a default, and an edit can only leave it
	// deferred if this organization was already over the rollout limit.
	builtin, hasStock := aitargets.DefaultByID(catalog, aitargets.OpenWhisprID)
	keepStock := before == nil
	if hasStock && !keepStock {
		previous, err := aitargets.LoadOrganizationList(ctx, queries, organizationID, catalog)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "read previous ai scan targets").LogError(ctx, s.logger)
		}
		_, keepStock = previous.Snapshot.ByID(builtin.ID)
	}
	if _, err := queries.UpsertAIScanTarget(ctx, aitargets.UpsertParams(organizationID, target)); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "save ai scan target").LogError(ctx, s.logger)
	}
	list, err := aitargets.LoadOrganizationList(ctx, queries, organizationID, catalog)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "read updated ai scan targets").LogError(ctx, s.logger)
	}
	// The served set is bounded by what agents accept; the check runs under
	// the organization's lock so concurrent writers cannot slip past it.
	targets := list.Snapshot.Targets()
	if _, served := list.Snapshot.ByID(builtin.ID); hasStock && !served {
		if keepStock {
			targets = append(targets, builtin)
		} else if err := aitargets.Validate(catalog, []aitargets.Target{builtin, target}); err != nil {
			// A deferred default still owns its gateway matchers.
			return nil, oops.E(oops.CodeBadRequest, err, "%v", err)
		}
	}
	if err := aitargets.ValidateServed(catalog, targets); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "%v", err)
	}
	entry, ok := list.Entry(target.ID)
	if !ok {
		return nil, oops.E(oops.CodeUnexpected, nil, "saved ai scan target %q missing from the organization's list", target.ID).LogError(ctx, s.logger)
	}

	actor := urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID)

	// A decision outlives the matchers it was enforced through. The upsert
	// replaces the definition and never touches status, so an edit that clears
	// a target's last gateway matcher leaves a block recorded that nothing can
	// enforce, and adding a matcher back months later would bring that block
	// back to life with nobody having decided again. So losing enforceability
	// clears the decision: the organization decides afresh once the target can
	// be recognized at the gateway again. Logged as a decision change, since
	// that is what it is, on top of the target update below.
	if !aitargets.Enforceable(entry.Target) && entry.Decision.Decision != aitargets.DecisionUnreviewed {
		decisionBefore := entry.Decision
		saved, err := queries.SetAIScanTargetStatus(ctx, repo.SetAIScanTargetStatusParams{
			OrganizationID: organizationID,
			ID:             target.ID,
			Status:         string(aitargets.DecisionUnreviewed),
			AiProductID:    pgtype.Text{String: "", Valid: false},
			Rationale:      conv.ToPGTextEmpty(""),
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "clear ai tool decision on an unenforceable target").LogError(ctx, s.logger)
		}
		refreshed := aitargets.EntryFromRow(saved)
		decisionAfter := refreshed.Decision
		if err := s.audit.LogAIToolDecisionSet(ctx, dbtx, audit.LogAIToolDecisionSetEvent{
			OrganizationID:         organizationID,
			Actor:                  actor,
			ActorDisplayName:       authCtx.Email,
			ActorSlug:              nil,
			DecisionURN:            urn.NewAIToolDecision(organizationID, target.ID),
			TargetDisplayName:      entry.DisplayName,
			DecisionSnapshotBefore: &decisionBefore,
			DecisionSnapshotAfter:  &decisionAfter,
		}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "log cleared ai tool decision").LogError(ctx, s.logger)
		}
		// The status write happened after the list was read, so carry its
		// row forward or the response reports the pre-clearing timestamp.
		entry.Decision = decisionAfter
		entry.UpdatedAt = refreshed.UpdatedAt
	}

	after := entry.Target
	if before == nil {
		err = s.audit.LogAiScanTargetCreate(ctx, dbtx, audit.LogAiScanTargetCreateEvent{
			OrganizationID:            organizationID,
			Actor:                     actor,
			ActorDisplayName:          authCtx.Email,
			ActorSlug:                 nil,
			AiScanTargetURN:           urn.NewAiScanTarget(organizationID, after.ID),
			TargetDisplayName:         after.DisplayName,
			AiScanTargetSnapshotAfter: &after,
		})
	} else {
		err = s.audit.LogAiScanTargetUpdate(ctx, dbtx, audit.LogAiScanTargetUpdateEvent{
			OrganizationID:             organizationID,
			Actor:                      actor,
			ActorDisplayName:           authCtx.Email,
			ActorSlug:                  nil,
			AiScanTargetURN:            urn.NewAiScanTarget(organizationID, after.ID),
			TargetDisplayName:          after.DisplayName,
			AiScanTargetSnapshotBefore: before,
			AiScanTargetSnapshotAfter:  &after,
		})
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log ai scan target change").LogError(ctx, s.logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit ai scan target update").LogError(ctx, s.logger)
	}

	return &gen.AiScanTargetMutationResult{
		ListVersion: int(list.Snapshot.ListVersion),
		Target:      mv.BuildAiScanTargetView(entry),
	}, nil
}

func (s *Service) DeleteAiScanTarget(ctx context.Context, payload *gen.DeleteAiScanTargetPayload) (*gen.DeleteAiScanTargetResult, error) {
	catalog := s.aiCatalog.SnapshotFor(ctx)
	authCtx, err := s.requireOrganizationAdmin(ctx)
	if err != nil {
		return nil, err
	}
	organizationID := authCtx.ActiveOrganizationID
	id := strings.TrimSpace(payload.ID)

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin ai scan target delete").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)
	if err := queries.AcquireAIScanTargetsLock(ctx, organizationID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "serialize ai scan target delete").LogError(ctx, s.logger)
	}

	key := repo.GetAIScanTargetForUpdateParams{OrganizationID: organizationID, ID: id}
	row, err := queries.GetAIScanTargetForUpdate(ctx, key)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, nil, "ai scan target %q is not one this organization added or customized", id)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "read ai scan target").LogError(ctx, s.logger)
	}
	if _, err := queries.DeleteAIScanTarget(ctx, repo.DeleteAIScanTargetParams{OrganizationID: organizationID, ID: id}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "delete ai scan target").LogError(ctx, s.logger)
	}
	// Dropping a customization serves the default again, which can grow the
	// served set, so it is checked like any other write.
	list, err := aitargets.LoadOrganizationList(ctx, queries, organizationID, catalog)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "read updated ai scan targets").LogError(ctx, s.logger)
	}
	if err := aitargets.ValidateServed(catalog, list.Snapshot.Targets()); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "%v", err)
	}

	before := aitargets.ResolveBuiltinDefinition(catalog, aitargets.EntryFromRow(row).Target)
	if err := s.audit.LogAiScanTargetDelete(ctx, dbtx, audit.LogAiScanTargetDeleteEvent{
		OrganizationID:             organizationID,
		Actor:                      urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:           authCtx.Email,
		ActorSlug:                  nil,
		AiScanTargetURN:            urn.NewAiScanTarget(organizationID, before.ID),
		TargetDisplayName:          before.DisplayName,
		AiScanTargetSnapshotBefore: &before,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log ai scan target delete").LogError(ctx, s.logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit ai scan target delete").LogError(ctx, s.logger)
	}

	return &gen.DeleteAiScanTargetResult{ListVersion: int(list.Snapshot.ListVersion)}, nil
}

// aiScanTargetBefore is what the organization's list held for id ahead of a
// write: its own row, locked for the transaction; else the default the write
// customizes; else nothing.
//
// A built-in's row carries only the organization's choice about it, so the row
// is resolved back against the catalog snapshot's definition. Both callers read the
// definition off this: the omitted-gateway_client carry-over above, which
// would otherwise unlink a built-in from the caller it blocks and then fail
// the read-only check, and the update audit's before-snapshot.
func aiScanTargetBefore(ctx context.Context, catalog *aivendors.Snapshot, queries *repo.Queries, organizationID string, id string) (*aitargets.Target, error) {
	row, err := queries.GetAIScanTargetForUpdate(ctx, repo.GetAIScanTargetForUpdateParams{OrganizationID: organizationID, ID: id})
	switch {
	case err == nil:
		target := aitargets.ResolveBuiltinDefinition(catalog, aitargets.EntryFromRow(row).Target)
		return &target, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return nil, fmt.Errorf("lock ai scan target %q: %w", id, err)
	}
	if builtin, isBuiltin := aitargets.DefaultByID(catalog, id); isBuiltin {
		return &builtin, nil
	}
	return nil, nil
}

// gatewayClientFromPayload keeps empty matcher lists nil rather than empty, so
// a target nobody has linked to a gateway caller stays out of the served-list
// fingerprint entirely.
func gatewayClientFromPayload(gateway *gen.AiScanTargetGatewayClient) aitargets.GatewayClient {
	if gateway == nil {
		return aitargets.GatewayClient{CIMDVendorKeys: nil, OAuthClientIDs: nil, ClientInfoNames: nil}
	}
	return aitargets.GatewayClient{
		CIMDVendorKeys:  nilIfEmpty(trimAll(gateway.CimdVendorKeys)),
		OAuthClientIDs:  nilIfEmpty(trimAll(gateway.OauthClientIds)),
		ClientInfoNames: nilIfEmpty(trimAll(gateway.ClientInfoNames)),
	}
}

func nilIfEmpty(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	return values
}

func signaturesFromPayload(signatures *gen.AiScanTargetSignatures) aitargets.Signatures {
	if signatures == nil {
		return aitargets.Signatures{BundleIDs: []string{}, Binaries: []string{}, ConfigDirs: []string{}, ProcessNames: []string{}}
	}
	return aitargets.Signatures{
		BundleIDs:    trimAll(signatures.BundleIds),
		Binaries:     trimAll(signatures.Binaries),
		ConfigDirs:   trimAll(signatures.ConfigDirs),
		ProcessNames: trimAll(signatures.ProcessNames),
	}
}

// trimAll trims entries and drops blank ones.
func trimAll(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// currentAICatalog reads the catalog through tx under a shared hold on the
// staff catalog write lock, so this write and a staff catalog edit never pass
// their checks against each other's uncommitted rows, and a staff edit the
// cached snapshot has not caught up with still counts. Servers serve the
// cached snapshot while the tables would be rejected, so this does too.
func (s *Service) currentAICatalog(ctx context.Context, tx pgx.Tx, cached *aivendors.Snapshot) (*aivendors.Snapshot, error) {
	if err := repo.New(tx).AcquireAICatalogReadLock(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "serialize with ai catalog writes").LogError(ctx, s.logger)
	}
	snapshot, rejection, err := aivendors.Check(ctx, tx, aitargets.ValidateCatalog)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "read ai catalog").LogError(ctx, s.logger)
	}
	if rejection != nil {
		return cached, nil
	}
	return snapshot, nil
}
