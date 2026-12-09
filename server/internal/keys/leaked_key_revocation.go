package keys

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// LeakedAPIKeyRevokerComponent is the system actor recorded in the audit log
// for keys revoked because a secret scanner found them in public.
const LeakedAPIKeyRevokerComponent = "leaked-api-key-revoker" //nolint:gosec // G101: a system actor name, not a credential

// leakedAPIKeyRevokerDisplayName is the reason the audit log shows as the
// actor, so an admin sees why the key stopped working.
var leakedAPIKeyRevokerDisplayName = "Revoked automatically because the key was found in public"

// leakedAPIKeyRevokeBatchSize bounds the hashes one statement and one
// transaction handle.
const leakedAPIKeyRevokeBatchSize = 500

// LeakedAPIKeyRevocation revokes keys a secret scanner reported as public.
type LeakedAPIKeyRevocation struct {
	DB     *pgxpool.Pool
	Audit  *audit.Logger
	Logger *slog.Logger
}

// RevokedLeakedAPIKey is one key that a call to Revoke revoked.
type RevokedLeakedAPIKey struct {
	ID             uuid.UUID
	OrganizationID string
	KeyHash        string
}

// Revoke revokes every live key whose hash is in keyHashes, removes its policy
// grants and records an audit entry with a system actor. Unknown hashes and
// keys already revoked or expired are skipped, so calling it again with the
// same hashes revokes nothing. It returns the keys it revoked.
func (r LeakedAPIKeyRevocation) Revoke(ctx context.Context, keyHashes []string) ([]RevokedLeakedAPIKey, error) {
	keyHashes = slices.Compact(slices.Sorted(slices.Values(keyHashes)))
	ctx = contextvalues.SetActingSurface(ctx, string(audit.SurfaceSystem))

	var out []RevokedLeakedAPIKey
	for batch := range slices.Chunk(keyHashes, leakedAPIKeyRevokeBatchSize) {
		revoked, err := r.revokeBatch(ctx, batch)
		if err != nil {
			return out, err
		}
		out = append(out, revoked...)
	}
	return out, nil
}

func (r LeakedAPIKeyRevocation) revokeBatch(ctx context.Context, keyHashes []string) ([]RevokedLeakedAPIKey, error) {
	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	revoked, err := repo.New(tx).RevokeLeakedAPIKeys(ctx, keyHashes)
	if err != nil {
		return nil, fmt.Errorf("revoke leaked api keys: %w", err)
	}
	if err := finishSystemKeyRevocations(ctx, r.Logger, r.Audit, tx, revoked, urn.NewSystemPrincipal(LeakedAPIKeyRevokerComponent), &leakedAPIKeyRevokerDisplayName); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit leaked api key revocation: %w", err)
	}

	out := make([]RevokedLeakedAPIKey, 0, len(revoked))
	for _, key := range revoked {
		out = append(out, RevokedLeakedAPIKey{ID: key.ID, OrganizationID: key.OrganizationID, KeyHash: key.KeyHash})
	}
	return out, nil
}

// LeakedAPIKeyEmail asks for the email that tells an organization one of its
// keys was revoked because it was found in public. FoundURL is where it was
// found, with the key itself removed.
type LeakedAPIKeyEmail struct {
	OrganizationID string `json:"organization_id"`
	KeyID          string `json:"key_id"`
	FoundURL       string `json:"found_url"`
}
