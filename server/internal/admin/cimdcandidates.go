package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	neturl "net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	"github.com/speakeasy-api/gram/server/internal/aivendors/cimdcandidates"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd"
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
			ReviewedAt:        decidedAt(row.Status, row.ReviewedAt),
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
	decided, err := runAICatalogTx(ctx, s, func(tx pgx.Tx) (*gen.AdminCIMDClientCandidateDetail, AICatalogOutcome, error) {
		return s.DecideCIMDClientCandidateTx(ctx, tx, p, "")
	})
	if err != nil {
		return nil, err
	}
	// One snapshot, so the reach summary and the sightings agree.
	return s.cimdClientCandidateDetail(ctx, uuid.MustParse(decided.Candidate.ID))
}

// DecideCIMDClientCandidateTx is DecideCIMDClientCandidate in the caller's
// transaction. A retry of this staff member's own decision is unchanged. A
// non-empty expectedReview refuses a pending candidate whose review changed
// since that revision was read, so a delayed decision can't close a new
// review.
func (s *Service) DecideCIMDClientCandidateTx(ctx context.Context, tx pgx.Tx, p *gen.DecideCIMDClientCandidatePayload, expectedReview string) (*gen.AdminCIMDClientCandidateDetail, AICatalogOutcome, error) {
	if _, ok := contextvalues.GetAdminAuthContext(ctx); !ok {
		return nil, AICatalogOutcome{}, oops.C(oops.CodeUnauthorized)
	}

	id, err := uuid.Parse(p.ID)
	if err != nil {
		return nil, AICatalogOutcome{}, oops.E(oops.CodeBadRequest, nil, "invalid candidate id")
	}

	// Approval adds a catalog document, so it has its own endpoint.
	decision := cimdcandidates.Status(p.Decision)
	switch decision {
	case cimdcandidates.StatusDismissed, cimdcandidates.StatusCustomerSpecific:
	case cimdcandidates.StatusPending, cimdcandidates.StatusApproved:
		return nil, AICatalogOutcome{}, oops.E(oops.CodeBadRequest, nil, "decision must be dismissed or customer_specific")
	default:
		return nil, AICatalogOutcome{}, oops.E(oops.CodeBadRequest, nil, "decision must be dismissed or customer_specific")
	}

	reason := pgtype.Text{String: "", Valid: false}
	if p.Reason != nil {
		if strings.ContainsRune(*p.Reason, 0) {
			return nil, AICatalogOutcome{}, oops.E(oops.CodeBadRequest, nil, "reason must not contain NUL")
		}
		if trimmed := strings.TrimSpace(*p.Reason); trimmed != "" {
			reason = conv.ToPGText(trimmed)
		}
	}
	if decision == cimdcandidates.StatusDismissed && !reason.Valid {
		return nil, AICatalogOutcome{}, oops.E(oops.CodeBadRequest, nil, "a reason is required to dismiss a candidate")
	}

	actor, _, _ := adminActor(ctx)
	q := repo.New(tx)
	outcome := AICatalogOutcome{Changed: true, Reopened: 0, logs: nil}
	if expectedReview != "" {
		// Held to commit, as for approval. A candidate no longer pending
		// falls through, so a repeat of this staff member's own decision
		// still reads as unchanged.
		locked, err := q.AdminLockCIMDClientCandidateForApproval(ctx, id)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, AICatalogOutcome{}, oops.E(oops.CodeNotFound, nil, "candidate not found").LogInfo(ctx, s.logger)
		case err != nil:
			return nil, AICatalogOutcome{}, oops.E(oops.CodeUnexpected, err, "lock cimd client candidate").LogError(ctx, s.logger)
		case locked.Status == string(cimdcandidates.StatusPending) && cimdReviewRevision(id, locked.Status, locked.ReviewedBy, locked.ReviewedAt, locked.DocumentID) != expectedReview:
			return nil, AICatalogOutcome{}, oops.E(oops.CodeConflict, ErrAICatalogStale, "This client's review changed since you read it. Read it again before deciding.").LogInfo(ctx, s.logger)
		}
	}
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
			return nil, AICatalogOutcome{}, oops.E(oops.CodeNotFound, nil, "candidate not found").LogInfo(ctx, s.logger)
		case err != nil:
			return nil, AICatalogOutcome{}, oops.E(oops.CodeUnexpected, err, "get cimd client candidate").LogError(ctx, s.logger)
		}
		// A retry of a decision that landed but whose response was lost gets
		// that decision back rather than a conflict.
		retried := current.Status == string(decision) &&
			current.ReviewedBy.Valid && current.ReviewedBy.String == actor.String() &&
			current.Reason == reason
		if !retried {
			return nil, AICatalogOutcome{}, oops.E(oops.CodeConflict, nil, "candidate is already %s", candidateStatusPhrase(current.Status)).LogInfo(ctx, s.logger)
		}
		outcome.Changed = false
	case err != nil:
		return nil, AICatalogOutcome{}, oops.E(oops.CodeUnexpected, err, "decide cimd client candidate").LogError(ctx, s.logger)
	default:
		outcome.logs = append(outcome.logs, func(ctx context.Context) {
			s.logger.InfoContext(ctx, "cimd client candidate decided",
				attr.SlogAuditAction(decisionAuditAction(decision)),
				attr.SlogAuthorizationActorID(actor.String()),
				attr.SlogCIMDClientCandidateID(id.String()),
			)
		})
	}

	detail, err := s.candidateDetailFrom(ctx, q, id)
	if err != nil {
		return nil, AICatalogOutcome{}, err
	}
	return detail, outcome, nil
}

// approvalTarget is the product an approval adds its document to: an
// existing one at the revision staff chose it from, or one created with it.
type approvalTarget struct {
	productID string

	// revision is the existing product's revision; zero for a new product.
	revision time.Time

	// newProduct is set when the approval creates the product.
	newProduct *aiProductDefinition

	// vendorKey is the new product's vendor key.
	vendorKey string
}

func newApprovalTarget(p *gen.ApproveCIMDClientCandidatePayload) (approvalTarget, error) {
	target := approvalTarget{productID: "", revision: time.Time{}, newProduct: nil, vendorKey: ""}
	switch {
	case p.NewProduct != nil && (p.ProductID != nil || p.Revision != nil):
		return target, oops.E(oops.CodeBadRequest, nil, "Choose an existing AI product or a new one, not both.")
	case p.NewProduct != nil:
		if err := newAIProductKeys(p.NewProduct.ID, p.NewProduct.VendorKey); err != nil {
			return target, err
		}
		def, err := newAIProductDefinition(p.NewProduct.DisplayName, nil, nil, nil, nil, nil, nil, nil)
		if err != nil {
			return target, err
		}
		target.productID = p.NewProduct.ID
		target.vendorKey = p.NewProduct.VendorKey
		target.newProduct = &def
		return target, nil
	case p.ProductID == nil || p.Revision == nil:
		return target, oops.E(oops.CodeBadRequest, nil, "Choose an AI product.")
	}
	if !validCatalogText(*p.ProductID) {
		return target, oops.E(oops.CodeBadRequest, nil, "product_id must be valid UTF-8 without NUL")
	}
	revision, err := time.Parse(time.RFC3339Nano, *p.Revision)
	if err != nil {
		return target, oops.E(oops.CodeBadRequest, nil, "revision is not valid")
	}
	target.productID = *p.ProductID
	target.revision = revision
	return target, nil
}

// approvalRetried reports whether a candidate that is no longer pending holds
// this staff member's approval onto productID through a document that is
// still live, so a retry after a lost response gets it back; any other
// decision is a conflict.
func (s *Service) approvalRetried(ctx context.Context, status string, reviewedBy, approvedProductID pgtype.Text, documentLive bool, actor, productID string) (bool, error) {
	if status == string(cimdcandidates.StatusPending) {
		return false, nil
	}
	if status == string(cimdcandidates.StatusApproved) && documentLive &&
		reviewedBy.Valid && reviewedBy.String == actor &&
		approvedProductID.Valid && approvedProductID.String == productID {
		return true, nil
	}
	return false, oops.E(oops.CodeConflict, nil, "candidate is already %s", candidateStatusPhrase(status)).LogInfo(ctx, s.logger)
}

// approvedDocumentName names the new document after the client as the queue
// recorded it, since the host can change the name it serves between review
// and approval; then the name just fetched; then the address's host.
func approvedDocumentName(recordedName, fetchedName, address string) string {
	for _, candidate := range []string{recordedName, fetchedName} {
		name := strings.TrimSpace(candidate)
		if runes := []rune(name); len(runes) > aitargets.MaxDisplayNameLength {
			name = strings.TrimSpace(string(runes[:aitargets.MaxDisplayNameLength]))
		}
		if name != "" && validCatalogText(name) {
			return name
		}
	}
	if u, err := neturl.Parse(address); err == nil && u.Host != "" {
		return u.Host
	}
	return "Approved client"
}

func (s *Service) ApproveCIMDClientCandidate(ctx context.Context, p *gen.ApproveCIMDClientCandidatePayload) (*gen.AdminCIMDClientCandidateDetail, error) {
	approval, err := s.CheckCIMDApproval(ctx, p, "")
	if err != nil {
		return nil, err
	}
	if approval.retried {
		return approval.retriedDetail, nil
	}
	return runAICatalogTx(ctx, s, func(tx pgx.Tx) (*gen.AdminCIMDClientCandidateDetail, AICatalogOutcome, error) {
		return s.ApproveCIMDClientCandidateTx(ctx, tx, approval)
	})
}

// CIMDApproval is an approval whose live document check passed, ready to
// apply.
type CIMDApproval struct {
	id      uuid.UUID
	target  approvalTarget
	current repo.AdminGetCIMDClientCandidateRow

	// retried is set when the candidate already holds this approval, so no
	// check ran. retriedDetail is the candidate as the same snapshot found it.
	retried       bool
	retriedDetail *gen.AdminCIMDClientCandidateDetail
	documentName  string

	// confirmedDocument is the document at the address before the check, or
	// uuid.Nil.
	confirmedDocument uuid.UUID

	// expectedDocuments, when set, is the documents revision of the existing
	// product staff approved onto.
	expectedDocuments string
}

// URL is the client address the approval adds to the catalog.
func (a CIMDApproval) URL() string { return a.current.Url }

// HoldingDocuments refuses the approval if the existing product's documents
// changed since revision was read, since that decides whether approval links
// to a document or adds one.
func (a CIMDApproval) HoldingDocuments(revision string) CIMDApproval {
	a.expectedDocuments = revision
	return a
}

// cimdReviewRevision is an opaque version of a candidate's review: every
// decision, approval and return to review changes it, and no other candidate
// shares it. It is a digest so a pending candidate's stored review time is not
// exposed.
func cimdReviewRevision(id uuid.UUID, status string, reviewedBy pgtype.Text, reviewedAt pgtype.Timestamptz, documentID uuid.NullUUID) string {
	at := ""
	if reviewedAt.Valid {
		at = reviewedAt.Time.UTC().Format(time.RFC3339Nano)
	}
	doc := ""
	if documentID.Valid {
		doc = documentID.UUID.String()
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{id.String(), status, reviewedBy.String, at, doc}, "\x00")))
	return hex.EncodeToString(sum[:16])
}

// CIMDClientCandidateReviewRevision returns the review revision
// CheckCIMDApproval can be held to.
func (s *Service) CIMDClientCandidateReviewRevision(ctx context.Context, id string) (string, error) {
	if _, ok := contextvalues.GetAdminAuthContext(ctx); !ok {
		return "", oops.C(oops.CodeUnauthorized)
	}
	candidateID, err := uuid.Parse(id)
	if err != nil {
		return "", oops.E(oops.CodeBadRequest, nil, "invalid candidate id")
	}
	row, err := repo.New(s.db).AdminGetCIMDClientCandidate(ctx, candidateID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", oops.E(oops.CodeNotFound, nil, "candidate not found").LogInfo(ctx, s.logger)
	case err != nil:
		return "", oops.E(oops.CodeUnexpected, err, "get cimd client candidate").LogError(ctx, s.logger)
	}
	return cimdReviewRevision(candidateID, row.Status, row.ReviewedBy, row.ReviewedAt, row.DocumentID), nil
}

// CheckCIMDApproval checks an approval and fetches the client's live
// document, as ApproveCIMDClientCandidate does before it writes. Run it
// outside any transaction: the fetch can be slow. A non-empty expectedReview
// refuses a candidate whose review changed since that revision was read; the
// write then refuses any change after this read.
func (s *Service) CheckCIMDApproval(ctx context.Context, p *gen.ApproveCIMDClientCandidatePayload, expectedReview string) (CIMDApproval, error) {
	if _, ok := contextvalues.GetAdminAuthContext(ctx); !ok {
		return CIMDApproval{}, oops.C(oops.CodeUnauthorized)
	}

	id, err := uuid.Parse(p.ID)
	if err != nil {
		return CIMDApproval{}, oops.E(oops.CodeBadRequest, nil, "invalid candidate id")
	}
	target, err := newApprovalTarget(p)
	if err != nil {
		return CIMDApproval{}, err
	}

	actor, _, _ := adminActor(ctx)
	current, retriedDetail, err := s.readCandidateForApproval(ctx, id, actor.String(), target.productID)
	if err != nil {
		return CIMDApproval{}, err
	}
	approval := CIMDApproval{id: id, target: target, current: current, retried: false, retriedDetail: nil, documentName: "", confirmedDocument: uuid.Nil, expectedDocuments: ""}
	if retriedDetail != nil {
		approval.retried = true
		approval.retriedDetail = retriedDetail
		return approval, nil
	}
	if expectedReview != "" && expectedReview != cimdReviewRevision(id, current.Status, current.ReviewedBy, current.ReviewedAt, current.DocumentID) {
		return CIMDApproval{}, oops.E(oops.CodeConflict, ErrAICatalogStale, "This client's review changed since you read it. Read it again before approving.").LogInfo(ctx, s.logger)
	}

	// The catalog would read * as a pattern, which an approval never adds.
	if strings.Contains(current.Url, "*") {
		return CIMDApproval{}, oops.E(oops.CodeBadRequest, nil, "This CIMD URL contains *, which the catalog reads as a URL pattern. Add it on the AI product's page instead.")
	}
	if err := aitargets.ValidateMetadataURL(current.Url, ""); err != nil {
		return CIMDApproval{}, oops.E(oops.CodeBadRequest, nil, "The CIMD URL can't be added to the catalog: %v.", err)
	}

	// The document already at this address, which staff saw when confirming.
	// A delete or add meanwhile changes no revision, so it is compared below.
	confirmed, err := repo.New(s.db).AdminFindLiveAIProductDocumentByURL(ctx, current.Url)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return CIMDApproval{}, oops.E(oops.CodeUnexpected, err, "find ai product document").LogError(ctx, s.logger)
	default:
		approval.confirmedDocument = confirmed.ID
	}

	check, err := s.inspectCIMDDocument(ctx, current.Url)
	if err != nil {
		return CIMDApproval{}, err
	}
	if check.Outcome != cimd.OutcomeValid {
		// Detail can quote the document, so only the outcome is logged.
		s.logger.InfoContext(ctx, "cimd client candidate approval refused",
			attr.SlogOutcome(string(check.Outcome)),
			attr.SlogAuthorizationActorID(actor.String()),
			attr.SlogCIMDClientCandidateID(id.String()),
		)
		return CIMDApproval{}, oops.E(oops.CodeInvalid, nil, "The live check of the CIMD failed, so the client was not approved. %s", check.Detail)
	}
	fetchedName := ""
	if check.Document != nil {
		fetchedName = check.Document.ClientName
	}
	approval.documentName = approvedDocumentName(current.ClientName.String, fetchedName, current.Url)
	return approval, nil
}

// ApproveCIMDClientCandidateTx applies a checked approval in the caller's
// transaction. A retry of this staff member's own approval is unchanged.
func (s *Service) ApproveCIMDClientCandidateTx(ctx context.Context, tx pgx.Tx, approval CIMDApproval) (*gen.AdminCIMDClientCandidateDetail, AICatalogOutcome, error) {
	if _, ok := contextvalues.GetAdminAuthContext(ctx); !ok {
		return nil, AICatalogOutcome{}, oops.C(oops.CodeUnauthorized)
	}
	if approval.id == uuid.Nil {
		return nil, AICatalogOutcome{}, oops.E(oops.CodeBadRequest, nil, "invalid candidate id")
	}

	id, target, current := approval.id, approval.target, approval.current
	actor, _, _ := adminActor(ctx)
	var documentID uuid.UUID
	var approved *gen.AdminCIMDClientCandidateDetail
	_, outcome, err := s.writeAICatalogTx(ctx, tx, func(q *repo.Queries) (catalogWrite, error) {
		// Held to commit, so a decision made meanwhile waits and then finds
		// the candidate decided.
		locked, err := q.AdminLockCIMDClientCandidateForApproval(ctx, id)
		if err != nil {
			return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "lock cimd client candidate").LogError(ctx, s.logger)
		}
		retried, err := s.approvalRetried(ctx, locked.Status, locked.ReviewedBy, locked.ProductID, locked.DocumentLive, actor.String(), target.productID)
		if err != nil {
			return catalogWrite{}, err
		}
		if retried {
			approved, err = s.candidateDetailFrom(ctx, q, id)
			if err != nil {
				return catalogWrite{}, err
			}
			return catalogWrite{productID: target.productID, definition: false, changed: false, removal: false}, nil
		}
		// A decision since the candidate was read, such as an approval staff
		// then undid by deleting its document, means the check was for a
		// review that is over. Sightings never write these fields.
		if approval.retried || locked.Status != current.Status || locked.ReviewedBy != current.ReviewedBy ||
			locked.ReviewedAt.Valid != current.ReviewedAt.Valid || !locked.ReviewedAt.Time.Equal(current.ReviewedAt.Time) ||
			locked.DocumentID != current.DocumentID {
			return catalogWrite{}, oops.E(oops.CodeConflict, ErrAICatalogStale, "This client was decided or returned to review while Speakeasy checked it. Approve again.").LogInfo(ctx, s.logger)
		}

		if target.newProduct != nil {
			if err := s.createAIProduct(ctx, q, target.productID, target.vendorKey, *target.newProduct); err != nil {
				return catalogWrite{}, err
			}
		} else {
			state, err := q.AdminGetAIProductState(ctx, target.productID)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				return catalogWrite{}, oops.E(oops.CodeNotFound, nil, "This AI product no longer exists. Choose another AI product.").LogInfo(ctx, s.logger)
			case err != nil:
				return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "read ai product").LogError(ctx, s.logger)
			case state.Deleted:
				return catalogWrite{}, oops.E(oops.CodeConflict, nil, "This AI product is deleted. Restore it before approving clients onto it.")
			case !state.UpdatedAt.Time.Equal(target.revision):
				return catalogWrite{}, oops.E(oops.CodeConflict, ErrAICatalogStale, "This AI product changed after you chose it. Approve again to use the latest version.")
			}
			if approval.expectedDocuments != "" {
				documents, err := s.readAIProductDocumentsRevision(ctx, q, target.productID)
				if err != nil {
					return catalogWrite{}, err
				}
				if documents != approval.expectedDocuments {
					return catalogWrite{}, oops.E(oops.CodeConflict, ErrAICatalogStale, "This AI product's CIMDs changed since you read it. Read the AI product again before approving.").LogInfo(ctx, s.logger)
				}
			}
		}

		// The product may already list the address, added in the editor or
		// kept through a delete and restore; the approval then links to that
		// document and records the check on it, leaving it on or off.
		existing, err := q.AdminFindLiveAIProductDocumentByURL(ctx, locked.Url)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "find ai product document").LogError(ctx, s.logger)
		}
		if existing.ID != approval.confirmedDocument {
			return catalogWrite{}, oops.E(oops.CodeConflict, nil, "A CIMD with this URL was added or deleted while Speakeasy checked the client. Approve again.").LogInfo(ctx, s.logger)
		}
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			documentID, err = s.createAIProductDocument(ctx, q, repo.AdminCreateAIProductDocumentParams{
				Url:         locked.Url,
				DisplayName: approval.documentName,
				Enabled:     true,
				IsPattern:   false,
				Verified:    true,
				Actor:       actor.String(),
				AiProductID: target.productID,
			})
			if err != nil {
				return catalogWrite{}, err
			}
		case err != nil:
			return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "find ai product document").LogError(ctx, s.logger)
		case existing.AiProductID == target.productID && !existing.IsPattern:
			documentID = existing.ID
			if _, err := q.AdminSetAIProductDocumentVerification(ctx, repo.AdminSetAIProductDocumentVerificationParams{VerificationError: pgtype.Text{String: "", Valid: false}, ID: documentID}); err != nil {
				return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "record ai product document check").LogError(ctx, s.logger)
			}
		default:
			return catalogWrite{}, addressHeld(existing, target.productID)
		}
		n, err := q.AdminApproveCIMDClientCandidate(ctx, repo.AdminApproveCIMDClientCandidateParams{ReviewedBy: actor.String(), DocumentID: documentID, ID: id})
		if err != nil {
			return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "approve cimd client candidate").LogError(ctx, s.logger)
		}
		if n == 0 {
			return catalogWrite{}, oops.E(oops.CodeConflict, nil, "candidate is no longer pending").LogInfo(ctx, s.logger)
		}
		// Read before commit, so the answer is this approval even if another
		// write lands right after it.
		approved, err = s.candidateDetailFrom(ctx, q, id)
		if err != nil {
			return catalogWrite{}, err
		}
		return catalogWrite{productID: target.productID, definition: target.newProduct != nil, changed: true, removal: false}, nil
	})
	if err != nil {
		return nil, AICatalogOutcome{}, err
	}

	if target.newProduct != nil {
		outcome.logWrite(s, "ai_product:create", target.productID, "")
	}
	outcome.logWrite(s, "cimd_client_candidate:approve", target.productID, documentID.String(), attr.SlogCIMDClientCandidateID(id.String()))
	return approved, outcome, nil
}

// readCandidateForApproval reads the candidate before an approval. A retry of
// an approval that stands gets it back from the same snapshot that found it,
// so a removal landing meanwhile can't answer with a reopened candidate.
func (s *Service) readCandidateForApproval(ctx context.Context, id uuid.UUID, actor, productID string) (repo.AdminGetCIMDClientCandidateRow, *gen.AdminCIMDClientCandidateDetail, error) {
	var none repo.AdminGetCIMDClientCandidateRow
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly, DeferrableMode: "", BeginQuery: "", CommitQuery: ""})
	if err != nil {
		return none, nil, oops.E(oops.CodeUnexpected, err, "begin cimd client candidate read").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(context.WithoutCancel(ctx)) })

	q := repo.New(tx)
	current, err := q.AdminGetCIMDClientCandidate(ctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return none, nil, oops.E(oops.CodeNotFound, nil, "candidate not found").LogInfo(ctx, s.logger)
	case err != nil:
		return none, nil, oops.E(oops.CodeUnexpected, err, "get cimd client candidate").LogError(ctx, s.logger)
	}
	retried, err := s.approvalRetried(ctx, current.Status, current.ReviewedBy, current.ProductID, current.DocumentLive, actor, productID)
	if err != nil {
		return none, nil, err
	}
	if !retried {
		return current, nil, nil
	}
	detail, err := s.candidateDetailFrom(ctx, q, id)
	if err != nil {
		return none, nil, err
	}
	return current, detail, nil
}

func (s *Service) cimdClientCandidateDetail(ctx context.Context, id uuid.UUID) (*gen.AdminCIMDClientCandidateDetail, error) {
	// One snapshot, so the candidate and its sightings agree.
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly, DeferrableMode: "", BeginQuery: "", CommitQuery: ""})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin cimd client candidate read").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(context.WithoutCancel(ctx)) })

	return s.candidateDetailFrom(ctx, repo.New(tx), id)
}

// candidateDetailFrom reads one candidate through q, so a write can answer
// from its own transaction.
func (s *Service) candidateDetailFrom(ctx context.Context, q *repo.Queries, id uuid.UUID) (*gen.AdminCIMDClientCandidateDetail, error) {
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
	// Reach rides on the sightings rows; none means no sightings, so no reach.
	var issuerCount, organizationCount int64
	platformWide := false
	if len(sightings) > 0 {
		issuerCount = sightings[0].IssuerCount
		organizationCount = sightings[0].OrganizationCount
		platformWide = sightings[0].PlatformWide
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
			ReviewedAt:        decidedAt(row.Status, row.ReviewedAt),
			IssuerCount:       int(issuerCount),
			OrganizationCount: int(organizationCount),
			PlatformWide:      platformWide,
		},
		Reason:             conv.FromPGText[string](row.Reason),
		ReviewedBy:         conv.FromPGText[string](row.ReviewedBy),
		DocumentID:         documentID,
		ProductID:          conv.FromPGText[string](row.ProductID),
		ProductName:        conv.FromPGText[string](row.ProductName),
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

// decidedAt is when a decided candidate was decided. A pending candidate has
// no decision, though one returned to review keeps the time it was reopened.
func decidedAt(status string, reviewedAt pgtype.Timestamptz) *string {
	if status == string(cimdcandidates.StatusPending) {
		return nil
	}
	return optionalAICatalogTime(reviewedAt)
}

func optionalAICatalogTime(t pgtype.Timestamptz) *string {
	if !t.Valid {
		return nil
	}
	return new(formatAICatalogTime(t))
}
