package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// ErrIdleAPIKeyRevoked marks the denial of a key the idle key revocation job
// revoked. A caller that tries several ways to authenticate a token returns
// this denial, which says why the key stopped working, in place of its own
// generic 401.
var ErrIdleAPIKeyRevoked = errors.New("api key revoked by the idle api key revocation job")

const (
	// IdleAPIKeyWindowDays is how long a key must go unused, counted from its
	// creation and from its last use, before the idle key revocation job
	// revokes it. A key that expires within the same window is left to expire.
	IdleAPIKeyWindowDays int32 = 30

	// IdleAPIKeyRevokerComponent is the system actor the idle key revocation
	// job audits each revocation as. Key authentication looks for it to tell
	// the holder of a revoked key why it stopped working.
	IdleAPIKeyRevokerComponent = "idle-api-key-revoker" //nolint:gosec // G101: a system actor name, not a credential
)

// unknownKeyError is the error for a key hash that matches no usable key.
// When the idle key revocation job revoked the key, the error says so and
// how to replace it, since the holder otherwise sees a key that worked a
// month ago reported as not found. Only the holder of the key can match its
// hash, so this reveals nothing about other keys.
func (k *ByKey) unknownKeyError(ctx context.Context, keyHash string, notFound error) error {
	revokedAt, err := k.keyDB.GetIdleRevokedAPIKeyByKeyHash(ctx, repo.GetIdleRevokedAPIKeyByKeyHashParams{
		KeyHash: keyHash,
		Revoker: IdleAPIKeyRevokerComponent,
	})
	if err != nil || !revokedAt.Valid {
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			k.logger.WarnContext(ctx, "could not check whether an unknown api key was revoked for being idle", attr.SlogError(err))
		}
		return oops.E(oops.CodeUnauthorized, notFound, "unauthorized: api key not found")
	}
	return oops.E(oops.CodeUnauthorized, fmt.Errorf("%w: %w", ErrIdleAPIKeyRevoked, notFound), "%s", IdleAPIKeyRevokedMessage(revokedAt.Time.UTC().Format("2 January 2006")))
}

// IdleAPIKeyRevokedMessage is the error a request made with a key the idle
// key revocation job revoked gets back.
func IdleAPIKeyRevokedMessage(revokedOn string) string {
	return fmt.Sprintf("unauthorized: this API key was revoked automatically on %s because it was not used for %d days. "+
		"Issue a new key the way this one was issued, for example on the API Keys page of your organization settings, "+
		"or in the agent's credentials setup for an agent key, then use it in place of this one.",
		revokedOn, IdleAPIKeyWindowDays)
}
