// Package slackcredentials seals, opens and stores the OAuth token bundles of
// the Slack workspaces organizations connect to their directory.
//
// A token bundle has two stored copies:
// slack_directory_connections.credentials_encrypted under the platform key and
// slack_directory_connections.credentials_org_encrypted under the owning
// organization's key. Which copies are written and read follows the
// organization's transition state for the slack-workspace-tokens use case
// (package orgencryption). Every reader and writer goes through Credentials,
// and every statement that writes either copy lives in credential_queries.sql
// in package slackdirectoryconnections.
//
// Every connection row carries its organization, so nothing is ever
// unattributed.
package slackcredentials

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections/repo"
)

// UseCase is the organization encryption use case the token bundles move to.
const UseCase = orgencryption.UseCaseSlackWorkspaceTokens

// Columns names the token bundle's two copies. OrgColumn is bound into every
// organization-key ciphertext, so it must never change.
var Columns = orgencryption.CopyColumns{
	UseCase:        UseCase,
	PlatformColumn: "slack_directory_connections.credentials_encrypted",
	OrgColumn:      "slack_directory_connections.credentials_org_encrypted",
}

// maxWriteAttempts bounds how often a write decides, seals and writes again
// after the transition moved under it. Each retry follows a committed
// transition, and an organization changes state a handful of times in its
// life, so a third consecutive move means something is wrong.
const maxWriteAttempts = 3

// ErrConnectionSuperseded means the connection to write does not exist,
// belongs to another organization, was disconnected, or moved to another
// generation: a newer authorization owns its token bundle.
var ErrConnectionSuperseded = errors.New("slackcredentials: Slack workspace connection was disconnected or reauthorized")

// Stored returns the copies a connection row stores.
func Stored(row repo.SlackDirectoryConnection) orgencryption.Copies {
	return orgencryption.Copies{Platform: row.CredentialsEncrypted, Org: row.CredentialsOrgEncrypted}
}

// Has reports whether a row stores a token bundle in either copy.
func Has(row repo.SlackDirectoryConnection) bool {
	return row.CredentialsEncrypted.Valid || row.CredentialsOrgEncrypted.Valid
}

// Credentials is the one seam for Slack workspace token bundles.
type Credentials struct {
	logger *slog.Logger
	cipher *orgencryption.Cipher
}

// New builds Credentials over the process's cipher.
func New(logger *slog.Logger, cipher *orgencryption.Cipher) *Credentials {
	return &Credentials{
		logger: logger.With(attr.SlogComponent("slackcredentials")),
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
		return nil, fmt.Errorf("open Slack workspace tokens: %w", err)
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
		return orgencryption.Decision{}, fmt.Errorf("decide Slack workspace token state: %w", err)
	}

	return decision, nil
}

// RequireUsable checks that the organization's token bundles can be sealed
// right now. Callers run it before an irreversible call to Slack, such as a
// refresh that rotates the refresh token, and skip the call when it fails, so
// the new bundle is never lost to a key that cannot seal it. It reads cached
// state, so a key revoked within the cache periods can still pass. A nil db
// reads transition state through the process's pool.
func (c *Credentials) RequireUsable(ctx context.Context, db repo.DBTX, organizationID string) error {
	decision, err := c.decide(ctx, db, organizationID)
	if err != nil {
		return err
	}

	if err := c.cipher.RequireUsable(ctx, decision); err != nil {
		return fmt.Errorf("check Slack workspace token key: %w", err)
	}

	return nil
}

// SetParams names the connection whose token bundle Set stores.
type SetParams struct {
	// OrganizationID owns the connection.
	OrganizationID string

	// ConnectionID is the connection's id.
	ConnectionID uuid.UUID

	// Generation is the connection generation the token bundle belongs to.
	// A disconnect or reauthorization moves it, and the write then reports
	// ErrConnectionSuperseded.
	Generation uuid.UUID
}

// Set stores plaintext as the connection's token bundle and returns the
// updated row. Run it in the same transaction as the write that authorized the
// connection, or on its own for a refreshed bundle.
//
// When the transition moves between the decision and the write, Set decides
// again and seals the same plaintext again. It never asks Slack again: a
// refresh already rotated the refresh token, and the only copy of the new one
// is plaintext.
func (c *Credentials) Set(ctx context.Context, dbtx repo.DBTX, params SetParams, plaintext []byte) (repo.SlackDirectoryConnection, error) {
	q := repo.New(dbtx)

	decision, err := c.cipher.DecideIn(ctx, dbtx, params.OrganizationID, UseCase)
	if err != nil {
		return repo.SlackDirectoryConnection{}, fmt.Errorf("decide Slack workspace token state: %w", err)
	}

	for range maxWriteAttempts {
		copies, err := c.cipher.Seal(ctx, decision, Columns, plaintext)
		if errors.Is(err, orgencryption.ErrDecisionExpired) {
			decision, err = c.cipher.RedecideIn(ctx, dbtx, decision)
			if err != nil {
				return repo.SlackDirectoryConnection{}, fmt.Errorf("decide Slack workspace token state again: %w", err)
			}
			continue
		}
		if err != nil {
			return repo.SlackDirectoryConnection{}, fmt.Errorf("seal Slack workspace tokens: %w", err)
		}

		row, err := q.SetSlackDirectoryCredentials(ctx, repo.SetSlackDirectoryCredentialsParams{
			PlatformCopy:      copies.Platform,
			OrgCopy:           copies.Org,
			OrganizationID:    params.OrganizationID,
			ID:                params.ConnectionID,
			Generation:        params.Generation,
			DecidedGeneration: decision.Generation,
		})
		switch {
		case err == nil:
			return row, nil
		case !errors.Is(err, pgx.ErrNoRows):
			return repo.SlackDirectoryConnection{}, fmt.Errorf("store Slack workspace tokens: %w", err)
		}

		fresh, err := c.cipher.RedecideIn(ctx, dbtx, decision)
		if err != nil {
			return repo.SlackDirectoryConnection{}, fmt.Errorf("decide Slack workspace token state again: %w", err)
		}
		if fresh.Generation == decision.Generation {
			return repo.SlackDirectoryConnection{}, ErrConnectionSuperseded
		}

		c.logger.InfoContext(ctx, "Slack workspace token write fenced by a transition, sealing again",
			attr.SlogOrganizationID(params.OrganizationID), attr.SlogOrgEncryptionUseCase(UseCase))
		decision = fresh
	}

	return repo.SlackDirectoryConnection{}, fmt.Errorf("store Slack workspace tokens: %w", orgencryption.ErrFenced)
}
