package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

const (
	// staleUserSessionClientMinIdleDays is the shortest idle period a revoke
	// may use, matching the design's minimum for the preview.
	staleUserSessionClientMinIdleDays = 30

	// staleUserSessionClientRevokeTimeout bounds one revoke, which outlives
	// the request so a closed tab does not cut it short. Either the whole
	// revoke commits or none of it does.
	staleUserSessionClientRevokeTimeout = 5 * time.Minute
)

func (s *Service) GetStaleUserSessionClients(ctx context.Context, payload *gen.GetStaleUserSessionClientsPayload) (*gen.AdminStaleUserSessionClients, error) {
	idleDays := payload.IdleDays
	if idleDays < staleUserSessionClientMinIdleDays {
		return nil, oops.E(oops.CodeBadRequest, nil, "idle_days must be at least %d", staleUserSessionClientMinIdleDays)
	}

	// Whole seconds, so the cutoff survives the round trip through the page
	// unchanged.
	cutoff := time.Now().UTC().Add(-time.Duration(idleDays) * 24 * time.Hour).Truncate(time.Second)
	pgCutoff := pgtype.Timestamptz{Time: cutoff, Valid: true, InfinityModifier: pgtype.Finite}

	// One read-only snapshot, so the totals and the organization rows describe
	// the same state.
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly, DeferrableMode: pgx.NotDeferrable, BeginQuery: "", CommitQuery: ""})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin stale user session client preview").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(context.WithoutCancel(ctx)) })

	queries := repo.New(tx)
	counts, err := queries.AdminCountStaleUserSessionClients(ctx, pgCutoff)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count stale user session clients").LogError(ctx, s.logger)
	}

	rows, err := queries.AdminListStaleUserSessionClientOrganizations(ctx, pgCutoff)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list organizations with stale user session clients").LogError(ctx, s.logger)
	}

	var organizationCount, platformGlobal int64
	organizations := make([]*gen.AdminStaleUserSessionClientsOrganization, 0, len(rows))
	for _, row := range rows {
		organizationCount = row.OrganizationCount
		platformGlobal = row.PlatformGlobal
		organizations = append(organizations, &gen.AdminStaleUserSessionClientsOrganization{
			OrganizationID: row.OrganizationID,
			Name:           row.Name,
			Slug:           row.Slug,
			Revocable:      row.Revocable,
		})
	}

	return &gen.AdminStaleUserSessionClients{
		Cutoff:                  cutoff.Format(time.RFC3339),
		IdleDays:                idleDays,
		Revocable:               counts.NeverUsed + counts.UsedBeforeCutoff,
		Fingerprint:             counts.Fingerprint,
		OrganizationCount:       organizationCount,
		PlatformGlobal:          platformGlobal,
		NeverUsed:               counts.NeverUsed,
		UsedBeforeCutoff:        counts.UsedBeforeCutoff,
		SkippedWorkload:         counts.SkippedWorkload,
		SkippedMetadataDocument: counts.SkippedMetadataDocument,
		SkippedLiveRefresh:      counts.SkippedLiveRefresh,
		Organizations:           organizations,
	}, nil
}

// errStaleUserSessionClientRevokeRunning reports that another revoke holds
// the lock.
var errStaleUserSessionClientRevokeRunning = errors.New("another stale client revoke is in progress")

// staleUserSessionClientSetChangedError reports that the revoke would have
// removed different clients than the preview the operator read.
type staleUserSessionClientSetChangedError struct {
	expected int64
	actual   int64
}

func (e staleUserSessionClientSetChangedError) Error() string {
	if e.actual == e.expected {
		return fmt.Sprintf("%d clients are revocable now, as the preview showed, but not the same ones", e.actual)
	}
	return fmt.Sprintf("%d clients are revocable now, not the %d the preview showed", e.actual, e.expected)
}

// staleUserSessionClientFingerprint is the preview's fingerprint of a set of
// client ids: the SHA-256 of the ids, sorted and comma-joined. It matches
// AdminCountStaleUserSessionClients, whose uuid order is the order of their
// text form.
func staleUserSessionClientFingerprint(ids []uuid.UUID) string {
	text := make([]string, len(ids))
	for i, id := range ids {
		text[i] = id.String()
	}
	slices.Sort(text)
	sum := sha256.Sum256([]byte(strings.Join(text, ",")))
	return hex.EncodeToString(sum[:])
}

type staleUserSessionClientRevoke struct {
	clients  int64
	sessions int64
}

// RevokeStaleUserSessionClients revokes every revocable stale client in one
// transaction, and soft-deletes their remaining sessions as a single client
// revoke does. Unlike the per-client revoke, it leaves upstream grants alone,
// and it writes no audit_logs rows: those are the customer's audit log, and
// this is staff cleanup. The run is recorded in the staff log line instead.
func (s *Service) RevokeStaleUserSessionClients(ctx context.Context, payload *gen.RevokeStaleUserSessionClientsPayload) (*gen.AdminRevokeStaleUserSessionClientsResult, error) {
	subject, err := secretBackfillOperator(ctx)
	if err != nil {
		return nil, err
	}

	cutoff, err := time.Parse(time.RFC3339, payload.Cutoff)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "cutoff must be an RFC 3339 time")
	}
	// The cutoff comes from a preview, so it can be older than the minimum,
	// never newer. A newer one would revoke clients used within the minimum.
	if latest := time.Now().Add(-staleUserSessionClientMinIdleDays * 24 * time.Hour); cutoff.After(latest) {
		return nil, oops.E(oops.CodeBadRequest, nil, "cutoff must be at least %d days ago", staleUserSessionClientMinIdleDays)
	}
	if payload.ExpectedCount < 1 {
		return nil, oops.E(oops.CodeBadRequest, nil, "expected_count must be at least 1")
	}

	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), staleUserSessionClientRevokeTimeout)
	defer cancel()

	run, err := s.revokeStaleUserSessionClients(runCtx, cutoff, payload.ExpectedCount, payload.Fingerprint)
	var changed staleUserSessionClientSetChangedError
	switch {
	case errors.Is(err, errStaleUserSessionClientRevokeRunning):
		return nil, oops.E(oops.CodeConflict, err, "%s", err.Error()).LogInfo(ctx, s.logger)
	case errors.As(err, &changed):
		return nil, oops.E(oops.CodeConflict, err, "%s; nothing was revoked. Refresh the preview and try again", changed.Error()).LogInfo(ctx, s.logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "revoke stale user session clients; nothing was revoked").LogError(ctx, s.logger)
	}

	s.logger.InfoContext(ctx, "stale user session clients revoked",
		attr.SlogAuditAction("admin:revoke_stale_user_session_clients"),
		attr.SlogAdminOIDCSubject(subject),
		attr.SlogStaleClientsCutoff(cutoff.UTC().Format(time.RFC3339)),
		attr.SlogStaleClientsRevokedCount(run.clients),
		attr.SlogStaleClientsClosedSessionsCount(run.sessions),
	)

	return &gen.AdminRevokeStaleUserSessionClientsResult{
		RevokedClients: run.clients,
		ClosedSessions: run.sessions,
	}, nil
}

func (s *Service) revokeStaleUserSessionClients(ctx context.Context, cutoff time.Time, expected int64, fingerprint string) (staleUserSessionClientRevoke, error) {
	var none staleUserSessionClientRevoke
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return none, fmt.Errorf("begin: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(context.WithoutCancel(ctx)) })

	queries := repo.New(tx)
	locked, err := queries.AdminTryLockStaleUserSessionClientRevoke(ctx)
	if err != nil {
		return none, fmt.Errorf("take the revoke lock: %w", err)
	}
	if !locked {
		return none, errStaleUserSessionClientRevokeRunning
	}

	pgCutoff := pgtype.Timestamptz{Time: cutoff, Valid: true, InfinityModifier: pgtype.Finite}
	// Lock first, then check again in a new statement: the lock waits for any
	// session issuance in flight, and the revoke then sees its session.
	candidates, err := queries.AdminLockStaleUserSessionClients(ctx, pgCutoff)
	if err != nil {
		return none, fmt.Errorf("lock clients: %w", err)
	}
	ids, err := queries.AdminRevokeStaleUserSessionClients(ctx, repo.AdminRevokeStaleUserSessionClientsParams{ClientIds: candidates, Cutoff: pgCutoff})
	if err != nil {
		return none, fmt.Errorf("revoke clients: %w", err)
	}
	// The rollback above undoes the revoke when the clients differ from the
	// preview, so the operator only ever applies what they read.
	if int64(len(ids)) != expected || staleUserSessionClientFingerprint(ids) != fingerprint {
		return none, staleUserSessionClientSetChangedError{expected: expected, actual: int64(len(ids))}
	}

	// Upstream grants are left alone: a grant belongs to the session's subject,
	// not its client, and the person's other, live clients may still use it.
	// Every session closed here already has expired tokens, so none of them can
	// reach a grant anyway.
	sessions, err := queries.AdminSoftDeleteUserSessionsOfClients(ctx, ids)
	if err != nil {
		return none, fmt.Errorf("soft-delete the clients' sessions: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return none, fmt.Errorf("commit: %w", err)
	}

	return staleUserSessionClientRevoke{clients: int64(len(ids)), sessions: sessions}, nil
}
