package admin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcrrollout"
)

// GetOrganizationDcrUsage reports an organization's DCR usage, for each MCP
// sign-in it owns directly or through its projects.
func (s *Service) GetOrganizationDcrUsage(ctx context.Context, payload *gen.GetOrganizationDcrUsagePayload) (*gen.AdminDcrUsageReport, error) {
	logger := s.logger.With(attr.SlogOrganizationID(payload.OrganizationID))
	if err := s.requireDCRRolloutOrganization(ctx, logger, payload.OrganizationID); err != nil {
		return nil, err
	}
	catalog, err := s.dcrRolloutCatalog(ctx, logger)
	if err != nil {
		return nil, err
	}

	report, err := dcrrollout.Describe(ctx, s.db, catalog, payload.OrganizationID, uuid.NullUUID{UUID: uuid.Nil, Valid: false}, time.Now())
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "read DCR usage").LogError(ctx, logger)
	}
	return DCRUsageReportView(report), nil
}

// PreviewDcrAdmissionChange reports what setting the DCR admission mode would
// do, without changing anything.
func (s *Service) PreviewDcrAdmissionChange(ctx context.Context, payload *gen.PreviewDcrAdmissionChangePayload) (*gen.AdminDcrAdmissionChange, error) {
	logger := s.logger.With(attr.SlogOrganizationID(payload.OrganizationID))
	change, err := dcrAdmissionChange(ctx, logger, payload.OrganizationID, payload.IssuerID, string(payload.DcrMode))
	if err != nil {
		return nil, err
	}
	if err := s.requireDCRRolloutOrganization(ctx, logger, payload.OrganizationID); err != nil {
		return nil, err
	}
	catalog, err := s.dcrChangeCatalog(ctx, logger, change)
	if err != nil {
		return nil, err
	}

	plan, err := dcrrollout.Preview(ctx, s.db, catalog, change, time.Now())
	if err != nil {
		return nil, mapDCRRolloutError(ctx, logger, err, "preview DCR admission change")
	}
	return DCRAdmissionChangeView(plan), nil
}

// SetDcrAdmissionMode applies a previewed DCR admission mode change, recording
// an audit entry for each MCP sign-in it changes.
func (s *Service) SetDcrAdmissionMode(ctx context.Context, payload *gen.SetDcrAdmissionModePayload) (*gen.AdminDcrAdmissionChange, error) {
	logger := s.logger.With(attr.SlogOrganizationID(payload.OrganizationID))
	change, err := dcrAdmissionChange(ctx, logger, payload.OrganizationID, payload.IssuerID, string(payload.DcrMode))
	if err != nil {
		return nil, err
	}
	if err := s.requireDCRRolloutOrganization(ctx, logger, payload.OrganizationID); err != nil {
		return nil, err
	}
	// Disabling rechecks the lockout warnings under the issuer locks.
	catalog, err := s.dcrChangeCatalog(ctx, logger, change)
	if err != nil {
		return nil, err
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin DCR admission change").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	actor, displayName, _ := adminActor(ctx)
	plan, err := dcrrollout.Apply(ctx, tx, s.audit, dcrrollout.Actor{Principal: actor, DisplayName: displayName}, catalog, change, payload.ExpectedFingerprint, time.Now())
	if err != nil {
		return nil, mapDCRRolloutError(ctx, logger, err, "set DCR admission mode")
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit DCR admission change").LogError(ctx, logger)
	}
	return DCRAdmissionChangeView(plan), nil
}

// requireDCRRolloutOrganization checks the organization exists, so a mistyped
// ID is a 404 rather than an empty report.
func (s *Service) requireDCRRolloutOrganization(ctx context.Context, logger *slog.Logger, organizationID string) error {
	if _, err := repo.New(s.db).AdminGetOrganization(ctx, repo.AdminGetOrganizationParams{ID: organizationID, AllowSlug: false}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "organization not found").LogWarn(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "get organization").LogError(ctx, logger)
	}
	return nil
}

// dcrChangeCatalog loads the catalog a change disabling DCR checks its
// lockout warnings against. Enabling needs none, so restoring registration
// does not depend on it.
func (s *Service) dcrChangeCatalog(ctx context.Context, logger *slog.Logger, change dcrrollout.Change) (*aivendors.Snapshot, error) {
	if change.Mode != dcr.ModeDisabled {
		return nil, nil
	}
	return s.dcrRolloutCatalog(ctx, logger)
}

// rejectEmptyDCRIssuerID refuses an issuer_id sent empty, which the generated
// decoder would read as omitted and so widen to every MCP sign-in.
func (s *Service) rejectEmptyDCRIssuerID(next http.Handler) http.Handler {
	return oops.ErrHandle(s.logger, func(w http.ResponseWriter, r *http.Request) error {
		query := r.URL.Query()
		if query.Has("issuer_id") && query.Get("issuer_id") == "" {
			return oops.E(oops.CodeInvalid, nil, "issuer_id must be an MCP sign-in ID; omit it to cover every MCP sign-in")
		}
		next.ServeHTTP(w, r)
		return nil
	})
}

// dcrRolloutCatalog loads the AI client catalog the coverage check reads.
func (s *Service) dcrRolloutCatalog(ctx context.Context, logger *slog.Logger) (*aivendors.Snapshot, error) {
	catalog, err := aivendors.Load(ctx, s.db, logger, aitargets.ValidateCatalog)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load AI client catalog").LogError(ctx, logger)
	}
	return catalog, nil
}

func dcrAdmissionChange(ctx context.Context, logger *slog.Logger, organizationID string, issuerID *string, mode string) (dcrrollout.Change, error) {
	change := dcrrollout.Change{OrganizationID: organizationID, IssuerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, Mode: dcr.Mode(mode)}
	if issuerID != nil {
		if *issuerID == "" {
			return dcrrollout.Change{}, oops.E(oops.CodeBadRequest, nil, "issuer_id must be an MCP sign-in ID; omit it to cover every MCP sign-in").LogWarn(ctx, logger)
		}
		id, err := uuid.Parse(*issuerID)
		if err != nil {
			return dcrrollout.Change{}, oops.E(oops.CodeBadRequest, err, "invalid issuer_id").LogWarn(ctx, logger)
		}
		change.IssuerID = uuid.NullUUID{UUID: id, Valid: true}
	}
	if !dcr.IsValidMode(mode) {
		return dcrrollout.Change{}, oops.E(oops.CodeBadRequest, dcrrollout.ErrInvalidMode, "mode must be one of %v", dcr.Modes()).LogWarn(ctx, logger)
	}
	return change, nil
}

func mapDCRRolloutError(ctx context.Context, logger *slog.Logger, err error, action string) error {
	// Each refusal answers with its own message, never the cause it wraps.
	refusals := []struct {
		err  error
		code oops.Code
	}{
		{dcrrollout.ErrInvalidMode, oops.CodeBadRequest},
		{dcrrollout.ErrIssuerNotFound, oops.CodeNotFound},
		{dcrrollout.ErrNoIssuers, oops.CodeConflict},
		{dcrrollout.ErrTooManyIssuers, oops.CodeConflict},
		{dcrrollout.ErrIncompleteReport, oops.CodeConflict},
		{dcrrollout.ErrStale, oops.CodeConflict},
	}
	for _, refusal := range refusals {
		if errors.Is(err, refusal.err) {
			return oops.E(refusal.code, err, "%s", refusal.err.Error()).LogInfo(ctx, logger)
		}
	}
	return oops.E(oops.CodeUnexpected, err, "%s", action).LogError(ctx, logger)
}

// DCRUsageReportView is the API view of a DCR usage report.
func DCRUsageReportView(report dcrrollout.Report) *gen.AdminDcrUsageReport {
	issuers := make([]*gen.AdminDcrUsageIssuer, 0, len(report.Issuers))
	for _, issuer := range report.Issuers {
		groups := make([]*gen.AdminDcrClientGroup, 0, len(issuer.ClientGroups))
		for _, group := range issuer.ClientGroups {
			groups = append(groups, &gen.AdminDcrClientGroup{
				Kind:           gen.AdminDcrClientKind(group.Kind),
				Name:           group.Name,
				Clients:        group.Clients,
				ActiveClients:  group.ActiveClients,
				LastActivityAt: formatTime(group.LastActivityAt),
				ProductID:      optionalString(group.ProductID),
				CimdCoverage:   gen.AdminDcrCimdCoverage(group.Coverage),
			})
		}
		issuers = append(issuers, &gen.AdminDcrUsageIssuer{
			ID:                       issuer.ID.String(),
			Slug:                     issuer.Slug,
			Owner:                    gen.AdminDcrIssuerOwner(issuer.Owner),
			ProjectID:                optionalProjectID(issuer.ProjectID),
			ProjectName:              optionalString(issuer.ProjectName),
			ProjectSlug:              optionalString(issuer.ProjectSlug),
			DcrModeStored:            issuer.DCRModeStored,
			DcrMode:                  gen.AdminDcrAdmissionMode(issuer.DCRMode),
			DcrModeUnrecognized:      !issuer.DCRModeRecognized,
			CimdModeStored:           issuer.CIMDModeStored,
			CimdMode:                 gen.AdminCimdAdmissionMode(issuer.CIMDMode),
			CimdModeUnrecognized:     !issuer.CIMDModeRecognized,
			CustomCimdClientCount:    issuer.CustomCIMDClients,
			Clients:                  clientCountsView(issuer.Clients),
			ActiveClients:            clientCountsView(issuer.ActiveClients),
			LastActivityAt:           formatTime(issuer.LastActivityAt),
			DcrRegistrationsInWindow: issuer.DCRRegistrations,
			ClientGroups:             groups,
			ClientGroupsTruncated:    issuer.ClientGroupsTruncated,
			Warnings:                 warningViews(issuer.Warnings),
		})
	}
	return &gen.AdminDcrUsageReport{
		OrganizationID:   report.OrganizationID,
		GeneratedAt:      report.GeneratedAt.UTC().Format(time.RFC3339),
		WindowStart:      report.WindowStart.UTC().Format(time.RFC3339),
		Issuers:          issuers,
		IssuersTruncated: report.IssuersTruncated,
		ClientsTruncated: report.ClientsTruncated,
	}
}

// DCRAdmissionChangeView is the API view of a previewed or applied DCR
// admission mode change.
func DCRAdmissionChangeView(plan dcrrollout.Plan) *gen.AdminDcrAdmissionChange {
	issuers := make([]*gen.AdminDcrAdmissionIssuerChange, 0, len(plan.Issuers))
	for _, issuer := range plan.Issuers {
		issuers = append(issuers, &gen.AdminDcrAdmissionIssuerChange{
			ID:           issuer.ID.String(),
			Slug:         issuer.Slug,
			Owner:        gen.AdminDcrIssuerOwner(issuer.Owner),
			ProjectID:    optionalProjectID(issuer.ProjectID),
			ProjectName:  optionalString(issuer.ProjectName),
			ProjectSlug:  optionalString(issuer.ProjectSlug),
			BeforeStored: issuer.BeforeStored,
			Before:       gen.AdminDcrAdmissionMode(issuer.Before),
			After:        gen.AdminDcrAdmissionMode(issuer.After),
			Changed:      issuer.Changed,
			Warnings:     warningViews(issuer.Warnings),
		})
	}
	return &gen.AdminDcrAdmissionChange{
		OrganizationID: plan.OrganizationID,
		DcrMode:        gen.AdminDcrAdmissionMode(plan.Mode),
		Issuers:        issuers,
		Fingerprint:    plan.Fingerprint,
	}
}

func clientCountsView(counts dcrrollout.ClientCounts) *gen.AdminDcrClientCounts {
	return &gen.AdminDcrClientCounts{Dcr: counts.DCR, Operator: counts.Operator, Cimd: counts.CIMD, FirstParty: counts.FirstParty}
}

func warningViews(warnings []dcrrollout.Warning) []gen.AdminDcrWarning {
	out := make([]gen.AdminDcrWarning, 0, len(warnings))
	for _, warning := range warnings {
		out = append(out, gen.AdminDcrWarning(warning))
	}
	return out
}

func formatTime(t *time.Time) *string {
	if t == nil {
		return nil
	}
	return new(t.UTC().Format(time.RFC3339))
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func optionalProjectID(id uuid.NullUUID) *string {
	if !id.Valid {
		return nil
	}
	return new(id.UUID.String())
}
