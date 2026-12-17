// Package ingresscredentials seals, opens and stores the provider credentials
// of network ingresses: the Tailscale OAuth client an organization connects
// its private network with.
//
// Credentials are stored only in network_ingresses.credentials_org_encrypted,
// sealed under the owning organization's key: the tailscale-oauth-clients use
// case is always in org_kms (orgencryption.UseCase.AlwaysOrgKMS) and never
// uses the platform key. network_ingresses.credentials_encrypted is no longer
// written or read. Every reader and writer goes through Credentials, and every
// statement that writes either column lives in credential_queries.sql in
// package networkingress.
//
// In a process with organization encryption, Set creates the organization's
// key and data key before its first write (orgencryption.FirstWriteProvisioner)
// and fails rather than writing under the platform key. That provisioning
// locks the organization row on its own connection, so a caller must not hold
// a lock on that row when it calls Set inside a transaction. A process without
// organization encryption fails closed.
//
// Every network ingress row carries its organization, so nothing is ever
// unattributed.
package ingresscredentials

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/networkingress/repo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
)

// UseCase is the organization encryption use case the credentials are sealed
// under.
const UseCase = orgencryption.UseCaseTailscaleOAuthClients

// Columns names the credentials' columns. OrgColumn is bound into every
// organization-key ciphertext, so it must never change.
var Columns = orgencryption.CopyColumns{
	UseCase:        UseCase,
	PlatformColumn: "network_ingresses.credentials_encrypted",
	OrgColumn:      "network_ingresses.credentials_org_encrypted",
}

// maxWriteAttempts bounds how often a write decides, seals and writes again
// after its decision expired or the transition row moved under it, as when a
// concurrent first write records the organization's org_kms row.
const maxWriteAttempts = 3

// ErrIngressNotFound means the ingress to write does not exist, is deleted, or
// belongs to another organization.
var ErrIngressNotFound = errors.New("ingresscredentials: network ingress not found")

// Stored returns the copies a network ingress row stores.
func Stored(row repo.NetworkIngress) orgencryption.Copies {
	return orgencryption.Copies{Platform: row.CredentialsEncrypted, Org: row.CredentialsOrgEncrypted}
}

// Has reports whether a row stores credentials in either copy.
func Has(stored orgencryption.Copies) bool {
	return (stored.Platform.Valid && stored.Platform.String != "") || (stored.Org.Valid && stored.Org.String != "")
}

// Credentials is the one seam for network ingress credentials.
type Credentials struct {
	logger *slog.Logger
	cipher *orgencryption.Cipher
}

// New builds Credentials over the process's cipher.
func New(logger *slog.Logger, cipher *orgencryption.Cipher) *Credentials {
	return &Credentials{
		logger: logger.With(attr.SlogComponent("ingresscredentials")),
		cipher: cipher,
	}
}

// Open decrypts the organization-key copy. db is
// whatever the caller already holds (a connection or a transaction); a cache
// miss reads transition state through it. A nil db reads through the
// process's pool.
func (c *Credentials) Open(ctx context.Context, db repo.DBTX, organizationID string, stored orgencryption.Copies) ([]byte, error) {
	decision, err := c.decide(ctx, db, organizationID)
	if err != nil {
		return nil, err
	}

	plaintext, err := c.cipher.Open(ctx, decision, Columns, stored)
	if err != nil {
		return nil, fmt.Errorf("open network ingress credentials: %w", err)
	}

	return plaintext, nil
}

func (c *Credentials) decide(ctx context.Context, db repo.DBTX, organizationID string) (orgencryption.Decision, error) {
	var decision orgencryption.Decision
	var err error
	if db == nil {
		decision, err = c.cipher.Decide(ctx, organizationID, UseCase)
	} else {
		decision, err = c.cipher.DecideIn(ctx, db, organizationID, UseCase)
	}
	if err != nil {
		return orgencryption.Decision{}, fmt.Errorf("decide network ingress credential state: %w", err)
	}

	return decision, nil
}

// Set stores plaintext as the ingress's new or replaced credentials and
// returns the updated row, which is pending reconciliation again. Run it in
// the same transaction as the write that created or changed the ingress.
//
// The organization's key is created first if this is its first write. When
// the transition row moves between the decision and the write, Set decides
// again and seals the same plaintext again.
func (c *Credentials) Set(ctx context.Context, dbtx repo.DBTX, ingressID uuid.UUID, organizationID string, plaintext []byte) (repo.NetworkIngress, error) {
	q := repo.New(dbtx)

	decision, err := c.cipher.DecideToWriteIn(ctx, dbtx, organizationID, UseCase)
	if err != nil {
		return repo.NetworkIngress{}, fmt.Errorf("decide network ingress credential state: %w", err)
	}

	for range maxWriteAttempts {
		copies, err := c.cipher.Seal(ctx, decision, Columns, plaintext)
		if errors.Is(err, orgencryption.ErrDecisionExpired) {
			decision, err = c.cipher.RedecideIn(ctx, dbtx, decision)
			if err != nil {
				return repo.NetworkIngress{}, fmt.Errorf("decide network ingress credential state again: %w", err)
			}
			continue
		}
		if err != nil {
			return repo.NetworkIngress{}, fmt.Errorf("seal network ingress credentials: %w", err)
		}

		row, err := q.SetNetworkIngressCredentials(ctx, repo.SetNetworkIngressCredentialsParams{
			PlatformCopy:      copies.Platform,
			OrgCopy:           copies.Org,
			ID:                ingressID,
			OrganizationID:    organizationID,
			DecidedGeneration: decision.Generation,
		})
		switch {
		case err == nil:
			return row, nil
		case !errors.Is(err, pgx.ErrNoRows):
			return repo.NetworkIngress{}, fmt.Errorf("store network ingress credentials: %w", err)
		}

		fresh, err := c.cipher.RedecideIn(ctx, dbtx, decision)
		if err != nil {
			return repo.NetworkIngress{}, fmt.Errorf("decide network ingress credential state again: %w", err)
		}
		if fresh.Generation == decision.Generation {
			return repo.NetworkIngress{}, ErrIngressNotFound
		}

		c.logger.InfoContext(ctx, "network ingress credential write fenced by a transition, sealing again",
			attr.SlogOrganizationID(organizationID), attr.SlogOrgEncryptionUseCase(UseCase))
		decision = fresh
	}

	return repo.NetworkIngress{}, fmt.Errorf("store network ingress credentials: %w", orgencryption.ErrFenced)
}
