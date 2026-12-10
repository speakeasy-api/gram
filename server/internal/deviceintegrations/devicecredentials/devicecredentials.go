// Package devicecredentials seals, opens and stores the secret credentials of
// device integration configs: the API keys and OAuth client secrets an
// organization saves for its MDM and GRC providers.
//
// Credentials have two stored copies:
// device_integration_configs.credentials_encrypted under the platform key and
// device_integration_configs.credentials_org_encrypted under the owning
// organization's key. Which copies are written and read follows the
// organization's transition state for the device-integration-credentials use
// case (package orgencryption). Every reader and writer goes through
// Credentials, and every statement that writes either copy lives in
// credential_queries.sql in package deviceintegrations.
//
// Every config row carries its organization, so nothing is ever unattributed.
package devicecredentials

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/deviceintegrations/repo"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
)

// UseCase is the organization encryption use case the credentials move to.
const UseCase = orgencryption.UseCaseDeviceIntegrationCredentials

// Columns names the credentials' two copies. OrgColumn is bound into every
// organization-key ciphertext, so it must never change.
var Columns = orgencryption.CopyColumns{
	UseCase:        UseCase,
	PlatformColumn: "device_integration_configs.credentials_encrypted",
	OrgColumn:      "device_integration_configs.credentials_org_encrypted",
}

// maxWriteAttempts bounds how often a write decides, seals and writes again
// after the transition moved under it. Each retry follows a committed
// transition, and an organization changes state a handful of times in its
// life, so a third consecutive move means something is wrong.
const maxWriteAttempts = 3

// ErrConfigNotFound means the config to write does not exist, is deleted, or
// belongs to another organization.
var ErrConfigNotFound = errors.New("devicecredentials: device integration config not found")

// Stored returns the copies a row stores, from its two credential columns.
func Stored(platform, org pgtype.Text) orgencryption.Copies {
	return orgencryption.Copies{Platform: platform, Org: org}
}

// Credentials is the one seam for device integration credentials.
type Credentials struct {
	logger *slog.Logger
	cipher *orgencryption.Cipher
}

// New builds Credentials over the process's cipher.
func New(logger *slog.Logger, cipher *orgencryption.Cipher) *Credentials {
	return &Credentials{
		logger: logger.With(attr.SlogComponent("devicecredentials")),
		cipher: cipher,
	}
}

// WithoutOrganizationEncryption builds Credentials for a process without
// organization encryption, over its own transition state: organizations in
// platform_key work, and any other transition state fails closed.
func WithoutOrganizationEncryption(logger *slog.Logger, db *pgxpool.Pool, platform *encryption.Client) *Credentials {
	transitions := orgencryption.NewTransitions(logger, db, nil, nil, orgencryption.TransitionsConfig{ClearSettleDelay: 0})

	return New(logger, orgencryption.NewCipher(logger, platform, nil, transitions))
}

// Open decrypts the copy the organization's transition state reads. db is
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
		return nil, fmt.Errorf("open device integration credentials: %w", err)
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
		return orgencryption.Decision{}, fmt.Errorf("decide device integration credential state: %w", err)
	}

	return decision, nil
}

// RequireUsable reports whether credentials for organizationID can be sealed
// right now. Check it before a call that is hard to undo and whose result
// only these credentials can manage, such as creating a vendor-side object.
// db is whatever the caller already holds, or nil to read through the pool.
func (c *Credentials) RequireUsable(ctx context.Context, db repo.DBTX, organizationID string) error {
	decision, err := c.decide(ctx, db, organizationID)
	if err != nil {
		return err
	}

	if err := c.cipher.RequireUsable(ctx, decision); err != nil {
		return fmt.Errorf("check device integration credential key: %w", err)
	}

	return nil
}

// Set stores plaintext as the config's new or replaced credentials and
// returns the updated row. Run it in the same transaction as the write that
// created or changed the config.
//
// When the transition moves between the decision and the write, Set decides
// again and seals the same plaintext again.
func (c *Credentials) Set(ctx context.Context, dbtx repo.DBTX, configID uuid.UUID, organizationID string, plaintext []byte) (repo.DeviceIntegrationConfig, error) {
	q := repo.New(dbtx)

	decision, err := c.cipher.DecideIn(ctx, dbtx, organizationID, UseCase)
	if err != nil {
		return repo.DeviceIntegrationConfig{}, fmt.Errorf("decide device integration credential state: %w", err)
	}

	for range maxWriteAttempts {
		copies, err := c.cipher.Seal(ctx, decision, Columns, plaintext)
		if errors.Is(err, orgencryption.ErrDecisionExpired) {
			decision, err = c.cipher.RedecideIn(ctx, dbtx, decision)
			if err != nil {
				return repo.DeviceIntegrationConfig{}, fmt.Errorf("decide device integration credential state again: %w", err)
			}
			continue
		}
		if err != nil {
			return repo.DeviceIntegrationConfig{}, fmt.Errorf("seal device integration credentials: %w", err)
		}

		row, err := q.SetDeviceIntegrationCredentials(ctx, repo.SetDeviceIntegrationCredentialsParams{
			PlatformCopy:      copies.Platform,
			OrgCopy:           copies.Org,
			ID:                configID,
			OrganizationID:    organizationID,
			DecidedGeneration: decision.Generation,
		})
		switch {
		case err == nil:
			return row, nil
		case !errors.Is(err, pgx.ErrNoRows):
			return repo.DeviceIntegrationConfig{}, fmt.Errorf("store device integration credentials: %w", err)
		}

		fresh, err := c.cipher.RedecideIn(ctx, dbtx, decision)
		if err != nil {
			return repo.DeviceIntegrationConfig{}, fmt.Errorf("decide device integration credential state again: %w", err)
		}
		if fresh.Generation == decision.Generation {
			return repo.DeviceIntegrationConfig{}, ErrConfigNotFound
		}

		c.logger.InfoContext(ctx, "device integration credential write fenced by a transition, sealing again",
			attr.SlogOrganizationID(organizationID), attr.SlogOrgEncryptionUseCase(UseCase))
		decision = fresh
	}

	return repo.DeviceIntegrationConfig{}, fmt.Errorf("store device integration credentials: %w", orgencryption.ErrFenced)
}
