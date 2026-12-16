package demoseed

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/demoseed/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
)

// demoInertClientSecret is the client secret the seeded clients of reserved
// example hosts hold. It is sealed like any stored secret, so it reads as
// present, and the example hosts keep it from ever reaching a provider.
const demoInertClientSecret = "DEMO-CLIENT-SECRET-NOT-A-SECRET" //nolint:gosec // G101: a fixture placeholder, not a credential

// Encryption stores the seed's OAuth values through the same code the product
// stores them with, so the seeded organization's values are sealed under its
// organization key like any other organization's.
type Encryption struct {
	// ClientSecrets stores the client secrets of the seeded outbound session
	// clients.
	ClientSecrets *clientsecrets.Secrets

	// Tokens stores the tokens of the seeded outbound sessions.
	Tokens *upstreamtokens.Tokens
}

// validate reports whether every value store is set.
func (e Encryption) validate() error {
	if e.ClientSecrets == nil || e.Tokens == nil {
		return errors.New("demo seed needs the client secret and session token stores")
	}

	return nil
}

// prepareEncryption readies the tenant's OAuth use cases before the seed's
// transaction opens. It commits the organization row in a short transaction,
// after the same preflight the seed runs, and only inserts it: an existing
// row's metadata is repaired in the seed's transaction, so a run that fails
// here changes nothing about it. It then asks each value store whether it can
// write for the organization now. A store that can create keys creates the
// organization's key and data keys then, on its own connections, which lock
// the organization row: inside the seed's transaction, which holds that row
// from its upsert, that would wait on the seed and fail. A store that cannot
// create keys fails here when the organization has none, before anything is
// deleted. Asking also loads the organization's data keys, so sealing in the
// transaction does not wait on KMS.
func prepareEncryption(ctx context.Context, db txBeginner, enc Encryption, spec Spec) error {
	if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		s := &seeder{spec: spec, catalog: nil, enc: enc, assistantIssuer: "", serverURL: nil, tx: tx, q: repo.New(tx), logger: nil, now: time.Time{}, signalSequences: nil}
		if err := s.orgPreflight(ctx); err != nil {
			return err
		}
		if err := s.q.OrgInsertMetadataIfMissing(ctx, repo.OrgInsertMetadataIfMissingParams{OrgID: spec.OrgID, OrgName: spec.OrgName, OrgSlug: spec.OrgSlug}); err != nil {
			return fmt.Errorf("insert org metadata: %w", err)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("prepare organization encryption: %w", err)
	}

	org := conv.ToPGText(spec.OrgID)
	if err := enc.ClientSecrets.RequireUsable(ctx, nil, clientsecrets.OwnerOf(org, uuid.NullUUID{UUID: uuid.Nil, Valid: false})); err != nil {
		return fmt.Errorf("prepare client secret encryption: %w", err)
	}
	if err := enc.Tokens.RequireUsable(ctx, nil, org); err != nil {
		return fmt.Errorf("prepare session token encryption: %w", err)
	}

	return nil
}

// setClientSecret stores plaintext as the secret of a seeded client of the
// tenant. projectID is the client's project, or invalid for an organization
// client.
func (s *seeder) setClientSecret(ctx context.Context, clientID uuid.UUID, projectID uuid.NullUUID, plaintext string) error {
	owner := clientsecrets.OwnerOf(conv.ToPGText(s.orgID()), projectID)
	noExpiry := pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	if _, err := s.enc.ClientSecrets.Set(ctx, s.tx, clientID, owner, []byte(plaintext), noExpiry); err != nil {
		return fmt.Errorf("store client secret: %w", err)
	}

	return nil
}

// setSessionTokens stores the tokens of a seeded outbound session, for the
// organization its insert or update returned.
func (s *seeder) setSessionTokens(ctx context.Context, sessionID uuid.UUID, organizationID pgtype.Text, tokens upstreamtokens.RemoteSessionTokens) error {
	if _, err := s.enc.Tokens.SetRemoteSession(ctx, s.tx, sessionID, organizationID, tokens); err != nil {
		return fmt.Errorf("store session tokens: %w", err)
	}

	return nil
}

// localEncryption is the value stores the local fixtures write through. They
// only store client secrets.
func localEncryption(opts LocalUpstreamOptions) Encryption {
	return Encryption{ClientSecrets: opts.ClientSecrets, Tokens: nil}
}
