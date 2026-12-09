//nolint:exhaustruct_v5 // Generated repository parameter types intentionally use documented zero-value optional fields.
package platformmcp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/conv"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
)

type ReadinessState string

const (
	ReadinessReady                  ReadinessState = "ready"
	ReadinessNeedsProviderSetup     ReadinessState = "needs_provider_setup"
	ReadinessNeedsGramAuthorization ReadinessState = "needs_gram_authorization"
	ReadinessNeedsConfiguration     ReadinessState = "needs_configuration"
	ReadinessAuthFailed             ReadinessState = "auth_failed"
	ReadinessUnreachable            ReadinessState = "unreachable"
	ReadinessUnsupported            ReadinessState = "unsupported"
	ReadinessUnauthorized           ReadinessState = "unauthorized"
	ReadinessGuideUnavailable       ReadinessState = "guide_unavailable"
	ReadinessDegraded               ReadinessState = "degraded"
)

var (
	ErrSetupHandoffInvalid = errors.New("invalid platform mcp setup handoff")
	ErrReadinessInvalid    = errors.New("invalid platform mcp readiness")
)

type ReadinessBinding struct {
	ProjectID                        uuid.UUID
	RegistrationID                   uuid.UUID
	ProviderAuthorizationFingerprint string
}

type Readiness struct {
	ID                   uuid.UUID
	ProjectID            uuid.UUID
	RegistrationID       uuid.UUID
	State                ReadinessState
	EvidenceCode         string
	CheckedAt            time.Time
	ExpiresAt            time.Time
	ConnectionID         uuid.UUID
	ConnectionGeneration uuid.UUID
	Fresh                bool
}

// ProbeProviderReadiness probes a registration through its persisted Remote
// MCP source and persists only normalized, generation-bound evidence.
func (s *RegistrationStore) ProbeProviderReadiness(ctx context.Context, principal Principal, projectID, registrationID uuid.UUID, prober CatalogReadinessProber) (Readiness, error) {
	if s == nil || s.db == nil || prober == nil {
		return Readiness{}, ErrUnavailable
	}
	connectionID, generation, err := parseConnection(principal)
	if err != nil {
		return Readiness{}, err
	}
	registration, err := lifecycleRegistration(ctx, platformrepo.New(s.db), principal, projectID, registrationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Readiness{}, ErrReadinessInvalid
	}
	if err != nil {
		return Readiness{}, fmt.Errorf("load platform mcp readiness registration: %w", err)
	}
	if registration.Status != registrationStatusRegistered || !registrationComponentsComplete(registration) {
		return Readiness{}, ErrReadinessInvalid
	}
	// Every complete registration persists a Remote MCP source plus
	// user-session issuer, so it is probed through that source. The provider
	// key selects only the registration workflow.
	result, err := prober.ProbeCatalogReadiness(ctx, principal, projectID, registrationID, registration.McpServerID.UUID, registration.RemoteMcpServerID.UUID, registration.UserSessionIssuerID.UUID, connectionID, generation)
	if err != nil {
		return Readiness{}, fmt.Errorf("probe platform mcp provider readiness: %w", err)
	}
	if err := validateProviderReadinessProbeResult(result); err != nil {
		return Readiness{}, err
	}
	fingerprint, err := ProviderAuthorizationFingerprint(result.AuthorizationIdentity)
	if err != nil {
		return Readiness{}, ErrReadinessInvalid
	}
	return s.RecordReadiness(ctx, principal, ReadinessBinding{
		ProjectID:                        projectID,
		RegistrationID:                   registrationID,
		ProviderAuthorizationFingerprint: fingerprint,
	}, result.State, result.EvidenceCode, result.CheckedAt, result.ExpiresAt)
}

// GetProviderReadiness returns the most recent normalized evidence for the
// principal's active connection generation. It never returns the stored
// authorization fingerprint or attempts provider egress.
func (s *RegistrationStore) GetProviderReadiness(ctx context.Context, principal Principal, projectID, registrationID uuid.UUID) (Readiness, bool, error) {
	if s == nil || s.db == nil {
		return Readiness{}, false, ErrUnavailable
	}
	connectionID, generation, err := principalConnection(principal)
	if err != nil {
		return Readiness{}, false, err
	}
	q := platformrepo.New(s.db)
	if _, err := q.DeleteExpiredPlatformMCPReadiness(ctx, platformrepo.DeleteExpiredPlatformMCPReadinessParams{
		OrganizationID:       principal.OrganizationID,
		ProjectID:            projectID,
		RegistrationID:       registrationID,
		ConnectionID:         connectionID,
		ConnectionGeneration: generation,
		UserID:               conv.ToPGText(principal.UserID),
		ActingSurface:        conv.ToPGText(string(principal.surface())),
	}); err != nil {
		return Readiness{}, false, fmt.Errorf("delete expired platform mcp readiness: %w", err)
	}
	row, err := q.GetLatestPlatformMCPReadinessForLifecycle(ctx, platformrepo.GetLatestPlatformMCPReadinessForLifecycleParams{
		OrganizationID:       principal.OrganizationID,
		ProjectID:            projectID,
		RegistrationID:       registrationID,
		ConnectionID:         connectionID,
		ConnectionGeneration: generation,
		UserID:               conv.ToPGText(principal.UserID),
		ActingSurface:        conv.ToPGText(string(principal.surface())),
		SubjectUrn:           userSubjectURN(principal.UserID),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Readiness{}, false, nil
	}
	if err != nil {
		return Readiness{}, false, fmt.Errorf("load platform mcp readiness: %w", err)
	}
	if !isReadinessState(ReadinessState(row.State)) || !row.CheckedAt.Valid || !row.ExpiresAt.Valid || !row.ExpiresAt.Time.After(row.CheckedAt.Time) {
		return Readiness{}, false, ErrReadinessInvalid
	}
	return readinessFromRow(row, time.Now()), true, nil
}

func (s *RegistrationStore) RecordReadiness(ctx context.Context, principal Principal, binding ReadinessBinding, state ReadinessState, evidenceCode string, checkedAt, expiresAt time.Time) (Readiness, error) {
	if s == nil || s.db == nil {
		return Readiness{}, ErrUnavailable
	}
	// Only the managed project assistant can persist readiness without an OAuth
	// connection. External and dashboard setup probes remain connection-bound.
	if !principal.HasConnection() && principal.surface() != SurfaceProjectAssistant {
		return Readiness{}, ErrReadinessInvalid
	}
	connectionID, generation, err := principalConnection(principal)
	if err != nil {
		return Readiness{}, err
	}
	if err := validateReadiness(principal.OrganizationID, binding, state, checkedAt, expiresAt); err != nil {
		return Readiness{}, err
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return Readiness{}, fmt.Errorf("begin platform mcp readiness: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := platformrepo.New(tx)
	if _, err := lifecycleRegistration(ctx, q, principal, binding.ProjectID, binding.RegistrationID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Readiness{}, ErrReadinessInvalid
		}
		return Readiness{}, fmt.Errorf("load platform mcp readiness registration lifecycle: %w", err)
	}

	fingerprint := binding.ProviderAuthorizationFingerprint
	if !principal.HasConnection() {
		// The retained legacy NULLS-NOT-DISTINCT binding index cannot distinguish
		// connectionless actors. Scope its persisted key to this user and trusted
		// surface as well as the provider's authorization state, so two assistants
		// cannot collide before the assistant partial-index arbiter applies.
		fingerprint = assistantReadinessFingerprint(fingerprint, principal.UserID, principal.surface())
	}
	readinessParams := platformrepo.UpsertPlatformMCPReadinessAssistantParams{
		OrganizationID:                   principal.OrganizationID,
		ProjectID:                        binding.ProjectID,
		RegistrationID:                   binding.RegistrationID,
		ConnectionID:                     connectionID,
		ConnectionGeneration:             generation,
		UserID:                           conv.ToPGText(principal.UserID),
		ActingSurface:                    conv.ToPGText(string(principal.surface())),
		ProviderAuthorizationFingerprint: fingerprint,
		State:                            string(state),
		EvidenceCode:                     optionalText(evidenceCode),
		CheckedAt:                        timestamp(checkedAt),
		ExpiresAt:                        optionalLifecycleTimestamp(expiresAt),
	}
	var row platformrepo.PlatformMcpReadiness
	if principal.HasConnection() {
		// Both generated query params deliberately share this exact persistence
		// shape; conversion keeps the external write synchronized with it.
		row, err = q.UpsertPlatformMCPReadinessExternal(ctx, platformrepo.UpsertPlatformMCPReadinessExternalParams(readinessParams))
	} else {
		row, err = q.UpsertPlatformMCPReadinessAssistant(ctx, readinessParams)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		current, loadErr := q.GetPlatformMCPReadiness(ctx, platformrepo.GetPlatformMCPReadinessParams{
			OrganizationID:                   principal.OrganizationID,
			ProjectID:                        binding.ProjectID,
			RegistrationID:                   binding.RegistrationID,
			ConnectionID:                     connectionID,
			ConnectionGeneration:             generation,
			UserID:                           conv.ToPGText(principal.UserID),
			ActingSurface:                    conv.ToPGText(string(principal.surface())),
			ProviderAuthorizationFingerprint: fingerprint,
		})
		if loadErr == nil {
			if err := tx.Commit(ctx); err != nil {
				return Readiness{}, fmt.Errorf("commit current platform mcp readiness: %w", err)
			}
			return readinessFromRow(current, time.Now()), nil
		}
		if errors.Is(loadErr, pgx.ErrNoRows) {
			return Readiness{}, ErrReadinessInvalid
		}
		return Readiness{}, fmt.Errorf("load current platform mcp readiness: %w", loadErr)
	}
	if err != nil {
		return Readiness{}, fmt.Errorf("upsert platform mcp readiness: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Readiness{}, fmt.Errorf("commit platform mcp readiness: %w", err)
	}
	return readinessFromRow(row, time.Now()), nil
}

// lifecycleRegistration resolves a registration in the project. The caller has
// already been authorized by RBAC; a caller holding an OAuth connection
// additionally has its generation checked live, which a connectionless surface
// has no equivalent of and is instead authorized on every call upstream.
func lifecycleRegistration(ctx context.Context, q *platformrepo.Queries, principal Principal, projectID, registrationID uuid.UUID) (platformrepo.PlatformMcpCatalogRegistration, error) {
	connectionID, generation, err := principalConnection(principal)
	if err != nil {
		return platformrepo.PlatformMcpCatalogRegistration{}, err
	}
	registration, err := q.GetPlatformMCPCatalogRegistrationForLifecycle(ctx, platformrepo.GetPlatformMCPCatalogRegistrationForLifecycleParams{
		RegistrationID:       registrationID,
		OrganizationID:       principal.OrganizationID,
		ProjectID:            projectID,
		ConnectionID:         connectionID,
		ConnectionGeneration: generation,
		SubjectUrn:           userSubjectURN(principal.UserID),
	})
	if err != nil {
		return platformrepo.PlatformMcpCatalogRegistration{}, fmt.Errorf("load platform mcp lifecycle registration: %w", err)
	}
	return registration, nil
}

func validateReadiness(organizationID string, binding ReadinessBinding, state ReadinessState, checkedAt, expiresAt time.Time) error {
	if organizationID == "" || binding.ProjectID == uuid.Nil || binding.RegistrationID == uuid.Nil || binding.ProviderAuthorizationFingerprint == "" || !isReadinessState(state) || checkedAt.IsZero() || expiresAt.IsZero() || !expiresAt.After(checkedAt) {
		return ErrReadinessInvalid
	}
	return nil
}

func isReadinessState(state ReadinessState) bool {
	switch state {
	case ReadinessReady, ReadinessNeedsProviderSetup, ReadinessNeedsGramAuthorization, ReadinessNeedsConfiguration, ReadinessAuthFailed, ReadinessUnreachable, ReadinessUnsupported, ReadinessUnauthorized, ReadinessGuideUnavailable, ReadinessDegraded:
		return true
	default:
		return false
	}
}

func readinessFromRow(row platformrepo.PlatformMcpReadiness, now time.Time) Readiness {
	return Readiness{
		ID:                   row.ID,
		ProjectID:            row.ProjectID,
		RegistrationID:       row.RegistrationID,
		State:                ReadinessState(row.State),
		EvidenceCode:         row.EvidenceCode.String,
		CheckedAt:            row.CheckedAt.Time,
		ExpiresAt:            row.ExpiresAt.Time,
		ConnectionID:         row.ConnectionID.UUID,
		ConnectionGeneration: row.ConnectionGeneration.UUID,
		Fresh:                row.ExpiresAt.Valid && row.ExpiresAt.Time.After(now),
	}
}

func optionalText(value string) pgtype.Text {
	if value == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: value, Valid: true}
}

func optionalLifecycleTimestamp(value time.Time) pgtype.Timestamptz {
	if value.IsZero() {
		return pgtype.Timestamptz{}
	}
	return timestamp(value)
}
