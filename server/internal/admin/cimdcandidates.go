package admin

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/aivendors/cimdcandidates"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// maxListedCIMDClientCandidates bounds one review queue response; a search
// narrows anything beyond it.
const maxListedCIMDClientCandidates = 500

// maxListedCIMDClientCandidateSightings bounds the issuers one candidate lists.
const maxListedCIMDClientCandidateSightings = 100

func (s *Service) ListCIMDClientCandidates(ctx context.Context, p *gen.ListCIMDClientCandidatesPayload) (*gen.ListCIMDClientCandidatesResult, error) {
	if _, ok := contextvalues.GetAdminAuthContext(ctx); !ok {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	query := pgtype.Text{String: "", Valid: false}
	if p.Query != nil {
		if !validCatalogText(*p.Query) {
			return nil, oops.E(oops.CodeBadRequest, nil, "query must be valid UTF-8 without NUL")
		}
		if trimmed := strings.TrimSpace(*p.Query); trimmed != "" {
			query = conv.ToPGText(trimmed)
		}
	}

	status := string(cimdcandidates.StatusPending)
	if p.Status != nil {
		status = string(*p.Status)
	}

	limit := maxListedCIMDClientCandidates
	if s.cimdCandidateListLimit > 0 {
		limit = s.cimdCandidateListLimit
	}

	rows, err := s.listCIMDClientCandidates(ctx, status, query, conv.SafeInt32(limit+1))
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list cimd client candidates").LogError(ctx, s.logger)
	}

	truncated := len(rows) > limit
	if truncated {
		rows = rows[:limit]
	}

	candidates := make([]*gen.AdminCIMDClientCandidate, 0, len(rows))
	for _, row := range rows {
		candidates = append(candidates, &gen.AdminCIMDClientCandidate{
			ID:                row.ID.String(),
			URL:               row.Url,
			ClientName:        conv.FromPGText[string](row.ClientName),
			Status:            row.Status,
			FirstSeenAt:       formatAICatalogTime(row.FirstSeenAt),
			LastSeenAt:        formatAICatalogTime(row.LastSeenAt),
			ReviewedAt:        optionalAICatalogTime(row.ReviewedAt),
			IssuerCount:       int(row.IssuerCount),
			OrganizationCount: int(row.OrganizationCount),
			PlatformWide:      row.PlatformWide,
		})
	}
	return &gen.ListCIMDClientCandidatesResult{Candidates: candidates, Truncated: truncated}, nil
}

// listCIMDClientCandidates sorts pending candidates by reach and decided ones
// by decision time; the two have the same row shape.
func (s *Service) listCIMDClientCandidates(ctx context.Context, status string, query pgtype.Text, rowLimit int32) ([]repo.AdminListPendingCIMDClientCandidatesRow, error) {
	q := repo.New(s.db)
	if status == string(cimdcandidates.StatusPending) {
		rows, err := q.AdminListPendingCIMDClientCandidates(ctx, repo.AdminListPendingCIMDClientCandidatesParams{Query: query, RowLimit: rowLimit})
		if err != nil {
			return nil, fmt.Errorf("list pending candidates: %w", err)
		}
		return rows, nil
	}
	decided, err := q.AdminListDecidedCIMDClientCandidates(ctx, repo.AdminListDecidedCIMDClientCandidatesParams{Status: status, Query: query, RowLimit: rowLimit})
	if err != nil {
		return nil, fmt.Errorf("list decided candidates: %w", err)
	}
	rows := make([]repo.AdminListPendingCIMDClientCandidatesRow, 0, len(decided))
	for _, row := range decided {
		rows = append(rows, repo.AdminListPendingCIMDClientCandidatesRow(row))
	}
	return rows, nil
}

func (s *Service) GetCIMDClientCandidate(ctx context.Context, p *gen.GetCIMDClientCandidatePayload) (*gen.AdminCIMDClientCandidateDetail, error) {
	if _, ok := contextvalues.GetAdminAuthContext(ctx); !ok {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	id, err := uuid.Parse(p.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid candidate id")
	}
	return s.cimdClientCandidateDetail(ctx, id)
}

func (s *Service) DecideCIMDClientCandidate(ctx context.Context, p *gen.DecideCIMDClientCandidatePayload) (*gen.AdminCIMDClientCandidateDetail, error) {
	if _, ok := contextvalues.GetAdminAuthContext(ctx); !ok {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	id, err := uuid.Parse(p.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid candidate id")
	}

	// Approval needs catalog editing, so it is not a decision this takes.
	decision := cimdcandidates.Status(p.Decision)
	switch decision {
	case cimdcandidates.StatusDismissed, cimdcandidates.StatusCustomerSpecific:
	case cimdcandidates.StatusPending, cimdcandidates.StatusApproved:
		return nil, oops.E(oops.CodeBadRequest, nil, "decision must be dismissed or customer_specific")
	default:
		return nil, oops.E(oops.CodeBadRequest, nil, "decision must be dismissed or customer_specific")
	}

	reason := pgtype.Text{String: "", Valid: false}
	if p.Reason != nil {
		if strings.ContainsRune(*p.Reason, 0) {
			return nil, oops.E(oops.CodeBadRequest, nil, "reason must not contain NUL")
		}
		if trimmed := strings.TrimSpace(*p.Reason); trimmed != "" {
			reason = conv.ToPGText(trimmed)
		}
	}
	if decision == cimdcandidates.StatusDismissed && !reason.Valid {
		return nil, oops.E(oops.CodeBadRequest, nil, "a reason is required to dismiss a candidate")
	}

	actor, _, _ := adminActor(ctx)
	q := repo.New(s.db)
	_, err = q.AdminDecideCIMDClientCandidate(ctx, repo.AdminDecideCIMDClientCandidateParams{
		Status:     string(decision),
		Reason:     reason,
		ReviewedBy: actor.String(),
		ID:         id,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		current, err := q.AdminGetCIMDClientCandidate(ctx, id)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, oops.E(oops.CodeNotFound, nil, "candidate not found").LogInfo(ctx, s.logger)
		case err != nil:
			return nil, oops.E(oops.CodeUnexpected, err, "get cimd client candidate").LogError(ctx, s.logger)
		}
		// A retry of a decision that landed but whose response was lost gets
		// that decision back rather than a conflict.
		retried := current.Status == string(decision) &&
			current.ReviewedBy.Valid && current.ReviewedBy.String == actor.String() &&
			current.Reason == reason
		if !retried {
			return nil, oops.E(oops.CodeConflict, nil, "candidate is already %s", candidateStatusPhrase(current.Status)).LogInfo(ctx, s.logger)
		}
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "decide cimd client candidate").LogError(ctx, s.logger)
	default:
		s.logger.InfoContext(ctx, "cimd client candidate decided",
			attr.SlogAuditAction(decisionAuditAction(decision)),
			attr.SlogAuthorizationActorID(actor.String()),
			attr.SlogCIMDClientCandidateID(id.String()),
		)
	}

	return s.cimdClientCandidateDetail(ctx, id)
}

func (s *Service) cimdClientCandidateDetail(ctx context.Context, id uuid.UUID) (*gen.AdminCIMDClientCandidateDetail, error) {
	// One snapshot, so the reach summary and the sightings agree.
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly, DeferrableMode: "", BeginQuery: "", CommitQuery: ""})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin cimd client candidate read").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(context.WithoutCancel(ctx)) })

	q := repo.New(tx)
	row, err := q.AdminGetCIMDClientCandidate(ctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.E(oops.CodeNotFound, nil, "candidate not found").LogInfo(ctx, s.logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "get cimd client candidate").LogError(ctx, s.logger)
	}

	sightings, err := q.AdminListCIMDClientCandidateSightings(ctx, repo.AdminListCIMDClientCandidateSightingsParams{
		CandidateID: id,
		RowLimit:    maxListedCIMDClientCandidateSightings + 1,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list cimd client candidate sightings").LogError(ctx, s.logger)
	}
	sightingsTruncated := len(sightings) > maxListedCIMDClientCandidateSightings
	if sightingsTruncated {
		sightings = sightings[:maxListedCIMDClientCandidateSightings]
	}

	var documentID *string
	if row.DocumentID.Valid {
		documentID = new(row.DocumentID.UUID.String())
	}

	result := &gen.AdminCIMDClientCandidateDetail{
		Candidate: &gen.AdminCIMDClientCandidate{
			ID:                row.ID.String(),
			URL:               row.Url,
			ClientName:        conv.FromPGText[string](row.ClientName),
			Status:            row.Status,
			FirstSeenAt:       formatAICatalogTime(row.FirstSeenAt),
			LastSeenAt:        formatAICatalogTime(row.LastSeenAt),
			ReviewedAt:        optionalAICatalogTime(row.ReviewedAt),
			IssuerCount:       int(row.IssuerCount),
			OrganizationCount: int(row.OrganizationCount),
			PlatformWide:      row.PlatformWide,
		},
		Reason:             conv.FromPGText[string](row.Reason),
		ReviewedBy:         conv.FromPGText[string](row.ReviewedBy),
		DocumentID:         documentID,
		Sightings:          make([]*gen.AdminCIMDClientCandidateSighting, 0, len(sightings)),
		SightingsTruncated: sightingsTruncated,
	}
	for _, sighting := range sightings {
		result.Sightings = append(result.Sightings, &gen.AdminCIMDClientCandidateSighting{
			UserSessionIssuerID: sighting.UserSessionIssuerID.String(),
			IssuerSlug:          sighting.IssuerSlug,
			IssuerDeleted:       sighting.IssuerDeleted,
			OrganizationID:      conv.FromPGText[string](sighting.OrganizationID),
			OrganizationName:    conv.FromPGText[string](sighting.OrganizationName),
			OrganizationSlug:    conv.FromPGText[string](sighting.OrganizationSlug),
			LastSeenAt:          formatAICatalogTime(sighting.LastSeenAt),
		})
	}
	return result, nil
}

func decisionAuditAction(decision cimdcandidates.Status) string {
	if decision == cimdcandidates.StatusCustomerSpecific {
		return "cimd_client_candidate:mark_customer_specific"
	}
	return "cimd_client_candidate:dismiss"
}

func candidateStatusPhrase(status string) string {
	switch cimdcandidates.Status(status) {
	case cimdcandidates.StatusCustomerSpecific:
		return "marked customer-specific"
	case cimdcandidates.StatusDismissed, cimdcandidates.StatusApproved, cimdcandidates.StatusPending:
		return status
	default:
		return status
	}
}

func optionalAICatalogTime(t pgtype.Timestamptz) *string {
	if !t.Valid {
		return nil
	}
	return new(formatAICatalogTime(t))
}
