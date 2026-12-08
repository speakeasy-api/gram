package keys

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/keys/repo"
	litellmrepo "github.com/speakeasy-api/gram/server/internal/litellm/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// MaxStaffRevocationKeys caps one staff revocation. An organization with more
// live keys than this is revoked in project-sized pieces instead, so one
// request never holds an unbounded set of row locks.
const MaxStaffRevocationKeys = 5000

// MaxStaffRevocationTargets caps how many projects or organizations one staff
// revocation names. An incident covers a handful; 100 keeps the request and
// its review screen readable while leaving room for a sweep.
const MaxStaffRevocationTargets = 100

// ErrStaffRevocationTooLarge reports a target matching more than
// MaxStaffRevocationKeys live keys.
var ErrStaffRevocationTooLarge = fmt.Errorf("more than %d API keys match; revoke them one project at a time", MaxStaffRevocationKeys)

// ErrStaffRevocationChanged reports that a selected key is no longer live or no
// longer matches the target, so nothing was revoked.
var ErrStaffRevocationChanged = errors.New("a selected api key is no longer live or no longer matches the target")

// ErrInvalidStaffRevocationTarget reports a target that names no key set.
var ErrInvalidStaffRevocationTarget = errors.New("invalid api key revocation target")

// StaffRevocationTarget names the live API keys a staff revocation applies
// to. Exactly one filter is set.
type StaffRevocationTarget struct {
	// KeyID names one key by its ID.
	KeyID uuid.NullUUID

	// KeyHash names one key by the hash of its full value.
	KeyHash pgtype.Text

	// ProjectIDs names every live key bound to any of these projects.
	ProjectIDs []uuid.UUID

	// OrganizationIDs names every live key in any of these organizations.
	OrganizationIDs []string
}

// The unset filters of a target, declared once so every constructor names all four.
var (
	noUUID  uuid.NullUUID
	noText  pgtype.Text
	noUUIDs []uuid.UUID
	noTexts []string
)

// StaffKeyTarget names one key by its ID or by its full plaintext value. The
// plaintext is hashed here and never stored or logged.
func StaffKeyTarget(value string) (StaffRevocationTarget, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return StaffRevocationTarget{}, fmt.Errorf("%w: a key or key ID is required", ErrInvalidStaffRevocationTarget)
	}
	if id, err := uuid.Parse(value); err == nil {
		return StaffRevocationTarget{KeyID: uuid.NullUUID{UUID: id, Valid: true}, KeyHash: noText, ProjectIDs: noUUIDs, OrganizationIDs: noTexts}, nil
	}
	hash, err := auth.GetAPIKeyHash(auth.StripBearerScheme(value))
	if err != nil {
		return StaffRevocationTarget{}, fmt.Errorf("hash api key: %w", err)
	}
	return StaffRevocationTarget{KeyID: noUUID, KeyHash: conv.ToPGText(hash), ProjectIDs: noUUIDs, OrganizationIDs: noTexts}, nil
}

// StaffKeyIDTarget names one key by its ID.
func StaffKeyIDTarget(id uuid.UUID) StaffRevocationTarget {
	return StaffRevocationTarget{KeyID: uuid.NullUUID{UUID: id, Valid: true}, KeyHash: noText, ProjectIDs: noUUIDs, OrganizationIDs: noTexts}
}

// StaffProjectsTarget names every live key bound to any of the projects.
// Repeated IDs are ignored.
func StaffProjectsTarget(projectIDs ...uuid.UUID) StaffRevocationTarget {
	return StaffRevocationTarget{KeyID: noUUID, KeyHash: noText, ProjectIDs: uniqueSorted(projectIDs, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) }), OrganizationIDs: noTexts}
}

// StaffOrganizationsTarget names every live key in any of the organizations,
// project-bound or not. Repeated IDs are ignored.
func StaffOrganizationsTarget(organizationIDs ...string) StaffRevocationTarget {
	return StaffRevocationTarget{KeyID: noUUID, KeyHash: noText, ProjectIDs: noUUIDs, OrganizationIDs: uniqueSorted(organizationIDs, strings.Compare)}
}

func uniqueSorted[T comparable](values []T, cmp func(a, b T) int) []T {
	if len(values) == 0 {
		return nil
	}
	out := slices.Clone(values)
	slices.SortFunc(out, cmp)
	return slices.Compact(out)
}

func (t StaffRevocationTarget) validate() error {
	set := 0
	for _, ok := range []bool{t.KeyID.Valid, t.KeyHash.Valid, len(t.ProjectIDs) > 0, len(t.OrganizationIDs) > 0} {
		if ok {
			set++
		}
	}
	if set != 1 {
		return fmt.Errorf("%w: exactly one of key, projects or organizations is required", ErrInvalidStaffRevocationTarget)
	}
	if len(t.ProjectIDs) > MaxStaffRevocationTargets || len(t.OrganizationIDs) > MaxStaffRevocationTargets {
		return fmt.Errorf("%w: at most %d projects or organizations per revocation", ErrInvalidStaffRevocationTarget, MaxStaffRevocationTargets)
	}
	if slices.ContainsFunc(t.OrganizationIDs, func(id string) bool { return strings.TrimSpace(id) == "" }) {
		return fmt.Errorf("%w: organization is required", ErrInvalidStaffRevocationTarget)
	}
	return nil
}

// StaffListAPIKeysForRevocationTx returns the live keys a target names for
// review. It takes no row locks, so a preview never delays authentication's
// usage writes; StaffRevokeAPIKeysTx locks and rechecks the set itself.
func StaffListAPIKeysForRevocationTx(ctx context.Context, tx pgx.Tx, target StaffRevocationTarget) ([]repo.StaffListAPIKeysForRevocationRow, error) {
	if err := target.validate(); err != nil {
		return nil, err
	}
	rows, err := repo.New(tx).StaffListAPIKeysForRevocation(ctx, repo.StaffListAPIKeysForRevocationParams{
		KeyID:           target.KeyID,
		KeyHash:         target.KeyHash,
		ProjectIds:      target.ProjectIDs,
		OrganizationIds: target.OrganizationIDs,
		KeyIds:          nil,
		RowLimit:        MaxStaffRevocationKeys + 1,
	})
	if err != nil {
		return nil, fmt.Errorf("list api keys for revocation: %w", err)
	}
	if len(rows) > MaxStaffRevocationKeys {
		return nil, ErrStaffRevocationTooLarge
	}
	return rows, nil
}

// StaffRevokeAPIKeysTx revokes the keys the operator selected from a target's
// preview: it soft-deletes the rows (authentication reads api_keys directly, so
// the key stops working when tx commits), removes each key's own policy grants,
// and writes one api_key:revoke audit entry per key naming the staff actor. The
// caller commits.
//
// Every selected key must still be live and still match the target; otherwise
// it returns ErrStaffRevocationChanged and revokes nothing. Keys the target
// matches but the operator did not select, and their LiteLLM instances, are
// never touched.
func StaffRevokeAPIKeysTx(
	ctx context.Context,
	tx pgx.Tx,
	auditLogger *audit.Logger,
	target StaffRevocationTarget,
	selectedKeyIDs []uuid.UUID,
	actor urn.Principal,
	actorDisplayName *string,
) ([]repo.StaffListAPIKeysForRevocationRow, error) {
	if err := target.validate(); err != nil {
		return nil, err
	}
	selected := uniqueSorted(selectedKeyIDs, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	if len(selected) == 0 {
		return nil, fmt.Errorf("%w: select at least one key", ErrInvalidStaffRevocationTarget)
	}
	if len(selected) > MaxStaffRevocationKeys {
		return nil, ErrStaffRevocationTooLarge
	}
	// Instances before keys: the order customer rotation and retirement use.
	// Only the selected keys' instances: no other key is revoked.
	if _, err := litellmrepo.New(tx).LockLiteLLMInstancesForStaffRevocation(ctx, selected); err != nil {
		return nil, fmt.Errorf("lock litellm instances for revocation: %w", err)
	}

	ids, err := repo.New(tx).StaffLockAPIKeysForRevocation(ctx, repo.StaffLockAPIKeysForRevocationParams{
		KeyID:           target.KeyID,
		KeyHash:         target.KeyHash,
		ProjectIds:      target.ProjectIDs,
		OrganizationIds: target.OrganizationIDs,
		KeyIds:          selected,
	})
	if err != nil {
		return nil, fmt.Errorf("lock api keys for revocation: %w", err)
	}
	// The lock returns only selected keys that are live and match the target,
	// so a shorter list means one of them is revoked, expired or outside it.
	if len(ids) != len(selected) {
		return nil, ErrStaffRevocationChanged
	}
	// The lock query can judge expiry before a lock wait, and a holder that
	// releases a row without writing it does not make PostgreSQL judge it
	// again. Take one cutoff now that every lock is held and refuse the batch
	// if any locked key has expired by then.
	cutoff, err := repo.New(tx).CurrentDatabaseTime(ctx)
	if err != nil {
		return nil, fmt.Errorf("read revocation expiry cutoff: %w", err)
	}
	// The locked rows cannot change, so describing exactly them is stable. The
	// description ignores expiry so it covers every locked key.
	locked, err := repo.New(tx).StaffListAPIKeysForRevocation(ctx, repo.StaffListAPIKeysForRevocationParams{
		KeyID:           target.KeyID,
		KeyHash:         target.KeyHash,
		ProjectIds:      target.ProjectIDs,
		OrganizationIds: target.OrganizationIDs,
		KeyIds:          ids,
		RowLimit:        MaxStaffRevocationKeys + 1,
	})
	if err != nil {
		return nil, fmt.Errorf("describe api keys for revocation: %w", err)
	}
	if slices.ContainsFunc(locked, func(key repo.StaffListAPIKeysForRevocationRow) bool {
		return key.ExpiresAt.Valid && !key.ExpiresAt.Time.After(cutoff.Time)
	}) {
		return nil, ErrStaffRevocationChanged
	}
	revoked, err := repo.New(tx).StaffRevokeAPIKeys(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("revoke api keys: %w", err)
	}

	for _, key := range revoked {
		principal := urn.NewAPIKeyPrincipal(key.ID)
		authority, err := revokedKeyAuthority(ctx, tx, key, principal)
		if err != nil {
			return nil, err
		}
		if _, err := accessrepo.New(tx).DeletePrincipalGrantsByPrincipal(ctx, accessrepo.DeletePrincipalGrantsByPrincipalParams{
			OrganizationID: key.OrganizationID,
			PrincipalUrn:   principal,
		}); err != nil {
			return nil, fmt.Errorf("remove api key policy: %w", err)
		}
		if err := auditLogger.LogKeyRevoke(ctx, tx, audit.LogKeyRevokeEvent{
			OrganizationID:   key.OrganizationID,
			ProjectID:        key.ProjectID,
			Actor:            actor,
			ActorDisplayName: actorDisplayName,
			ActorSlug:        nil,
			KeyURN:           urn.NewAPIKey(key.ID),
			KeyName:          key.Name,
			Scopes:           authority.scopes,
			AgentCredential:  authority.agentCredential,
			PolicyGrants:     authority.policyGrants,
		}); err != nil {
			return nil, fmt.Errorf("audit api key revocation: %w", err)
		}
	}

	// A LiteLLM instance is its credential: retire every instance whose key was
	// just revoked so none is left listed as live without a working key.
	retired, err := litellmrepo.New(tx).RetireLiteLLMInstancesByAPIKeyIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("retire litellm instances: %w", err)
	}
	for _, instance := range retired {
		if err := auditLogger.LogLiteLLMInstanceRevoke(ctx, tx, audit.LogLiteLLMInstanceRevokeEvent{
			OrganizationID:   instance.OrganizationID,
			ProjectID:        instance.ProjectID,
			Actor:            actor,
			ActorDisplayName: actorDisplayName,
			ActorSlug:        nil,
			InstanceURN:      urn.NewLiteLLMInstance(instance.ID),
			InstanceName:     instance.Name,
		}); err != nil {
			return nil, fmt.Errorf("audit litellm instance retirement: %w", err)
		}
	}

	return locked, nil
}

// revokedKeyAuthority is what a revoked key could do, for its audit entry.
type revokedKeyAuthorityAudit struct {
	scopes          []string
	agentCredential *audit.AgentKeyCredentialMetadata
	policyGrants    json.RawMessage
}

// revokedKeyAuthority describes a key's authority before its grants are
// removed. An agent key's authority is its delegated credential, recorded the
// way the owner's own agent-key revocation records it. A legacy key's
// authority is its scopes and its own policy grants.
func revokedKeyAuthority(ctx context.Context, tx pgx.Tx, key repo.ApiKey, principal urn.Principal) (revokedKeyAuthorityAudit, error) {
	if key.SubjectUrn.Valid {
		credential, err := agentKeyAuditMetadata(key)
		if err != nil {
			return revokedKeyAuthorityAudit{}, fmt.Errorf("decode revoked agent api key: %w", err)
		}
		return revokedKeyAuthorityAudit{scopes: []string{}, agentCredential: credential, policyGrants: nil}, nil
	}
	policy, err := authz.LoadGrants(ctx, tx, key.OrganizationID, []urn.Principal{principal})
	if err != nil {
		return revokedKeyAuthorityAudit{}, fmt.Errorf("load api key policy: %w", err)
	}
	policyGrants, err := PolicyAuditPayload(grantsToRoleGrants(policy))
	if err != nil {
		return revokedKeyAuthorityAudit{}, fmt.Errorf("prepare api key policy audit: %w", err)
	}
	return revokedKeyAuthorityAudit{scopes: key.Scopes, agentCredential: nil, policyGrants: policyGrants}, nil
}
