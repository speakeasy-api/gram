// Package clientsecrets seals, opens, stores and erases the client secrets of
// outbound session clients, the OAuth clients Speakeasy uses upstream.
//
// The secret of a client that belongs to an organization is stored only in
// client_secret_org_encrypted, sealed under the organization's key: the
// oauth-client-secrets use case is always in org_kms
// (orgencryption.UseCase.AlwaysOrgKMS). A global client, which has neither a
// project nor an organization, stores its secret only in
// client_secret_encrypted under the platform key. Global clients are expected
// to go away, and the platform key with them. A project client stored without
// its organization is refused with ErrUnattributed. Every reader and writer
// goes through Secrets, so they all follow the same rules, and every
// statement that writes either column lives in clientsecret_queries.sql in
// package remotesessions.
//
// client_secret_generation is the secret's revision. It increases with every
// new, replaced or removed secret, and stays the same when the same secret is
// sealed again. Anything that needs to know the secret changed reads it
// instead of comparing ciphertexts, which change on every seal.
//
// Secrets also seals and opens the static header values of authorization
// servers (issuerheaders.go), only ever under the organization's key.
//
// In a process with organization encryption, RequireUsable and Set create the
// organization's key and data key before its first write
// (orgencryption.FirstWriteProvisioner), and fail when they cannot rather
// than writing under the platform key. That provisioning locks the
// organization row on its own connection, so a caller must not hold a lock on
// that row when it calls either one inside a transaction. A process without
// organization encryption fails closed for organization clients.
//
// The organization key's configuration and data key are loaded from the
// process's pool on a cache miss, so a writer holding a transaction can
// briefly need a second pooled connection.
package clientsecrets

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
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

// Columns names the secret's columns: OrgColumn for organization clients and
// PlatformColumn for global clients. OrgColumn is bound into every
// organization-key ciphertext, so it must never change.
var Columns = orgencryption.CopyColumns{
	UseCase:        orgencryption.UseCaseOAuthClientSecrets,
	PlatformColumn: "remote_session_clients.client_secret_encrypted",
	OrgColumn:      "remote_session_clients.client_secret_org_encrypted",
}

var (
	// ErrClientNotFound means the client to write does not exist, is deleted,
	// or belongs to another organization.
	ErrClientNotFound = errors.New("clientsecrets: outbound session client not found")

	// ErrUnattributed means a project client is stored without its
	// organization, so there is no key to seal or open its secret with.
	ErrUnattributed = errors.New("clientsecrets: project client is stored without its organization")
)

// Owner is who a client belongs to, which decides the key its secret is
// sealed with.
type Owner struct {
	// OrganizationID is the owning organization, NULL for a global client.
	OrganizationID pgtype.Text

	// ProjectID is the owning project, NULL for an organization or global
	// client.
	ProjectID uuid.NullUUID
}

// OwnerOf returns the owner of a client row's organization and project
// columns.
func OwnerOf(organizationID pgtype.Text, projectID uuid.NullUUID) Owner {
	return Owner{OrganizationID: organizationID, ProjectID: projectID}
}

// unattributed reports whether the client row carries no organization.
func (o Owner) unattributed() bool {
	return !o.OrganizationID.Valid || o.OrganizationID.String == ""
}

// global reports whether the client belongs to neither an organization nor a
// project, so its secret is sealed under the platform key.
func (o Owner) global() bool {
	return o.unattributed() && !o.ProjectID.Valid
}

// Stored returns the copies a client row stores.
func Stored(platform, org pgtype.Text) orgencryption.Copies {
	return orgencryption.Copies{Platform: platform, Org: org}
}

// Has reports whether a client row stores a secret in either column. A
// secret of the empty string is still a stored secret.
func Has(stored orgencryption.Copies) bool {
	return stored.Platform.Valid || stored.Org.Valid
}

// Secrets is the one seam for client secrets.
type Secrets struct {
	logger   *slog.Logger
	cipher   *orgencryption.Cipher
	platform *encryption.Client
}

// New builds Secrets over the process's cipher and platform key.
func New(logger *slog.Logger, cipher *orgencryption.Cipher, platform *encryption.Client) *Secrets {
	return &Secrets{
		logger:   logger.With(attr.SlogComponent("clientsecrets")),
		cipher:   cipher,
		platform: platform,
	}
}

// WithoutOrganizationEncryption builds Secrets for a process without
// organization encryption: global clients work, and organization clients
// fail closed. A process with organization encryption builds Secrets with New
// over its shared cipher instead.
func WithoutOrganizationEncryption(logger *slog.Logger, db *pgxpool.Pool, platform *encryption.Client) *Secrets {
	transitions := orgencryption.NewTransitions(logger, db, nil, nil, orgencryption.TransitionsConfig{ClearSettleDelay: 0})

	return New(logger, orgencryption.NewCipher(logger, platform, nil, transitions), platform)
}

// Open decrypts the owner's secret: the platform-key copy of a global
// client, the organization-key copy otherwise. db is whatever the caller
// already holds (a connection or a transaction); a cache miss reads
// transition state through it. A nil db reads through the process's pool, for
// callers that hold no connection.
func (s *Secrets) Open(ctx context.Context, db repo.DBTX, owner Owner, stored orgencryption.Copies) (string, error) {
	if owner.global() {
		if !stored.Platform.Valid {
			return "", orgencryption.ErrMissing
		}

		plaintext, err := s.platform.Decrypt(stored.Platform.String)
		if err != nil {
			return "", fmt.Errorf("%w: %w", orgencryption.ErrUnreadable, err)
		}

		return plaintext, nil
	}
	if owner.unattributed() {
		return "", ErrUnattributed
	}

	decision, err := s.decide(ctx, db, owner.OrganizationID.String)
	if err != nil {
		return "", err
	}

	plaintext, err := s.cipher.Open(ctx, decision, Columns, stored)
	if err != nil {
		return "", fmt.Errorf("open client secret: %w", err)
	}

	return string(plaintext), nil
}

// RequireUsable checks that a secret could be sealed for the owner now,
// creating the owner's organization key when this is its first write.
// Callers run it before an irreversible call to a provider whose secret must
// then be stored, such as a dynamic client registration, and skip the call
// when it fails. db is whatever the caller already holds, or nil.
func (s *Secrets) RequireUsable(ctx context.Context, db repo.DBTX, owner Owner) error {
	if owner.global() {
		return nil
	}
	if owner.unattributed() {
		return ErrUnattributed
	}

	decision, err := s.decideToWrite(ctx, db, owner.OrganizationID.String)
	if err != nil {
		return err
	}

	if err := s.cipher.RequireUsable(ctx, decision); err != nil {
		return fmt.Errorf("client secret key: %w", err)
	}

	return nil
}

// decide returns the decision for the organization, reading through
// db on a cache miss, or through the process's pool when db is nil.
func (s *Secrets) decide(ctx context.Context, db repo.DBTX, organizationID string) (orgencryption.Decision, error) {
	var decision orgencryption.Decision
	var err error
	if db == nil {
		decision, err = s.cipher.Decide(ctx, organizationID, orgencryption.UseCaseOAuthClientSecrets)
	} else {
		decision, err = s.cipher.DecideIn(ctx, db, organizationID, orgencryption.UseCaseOAuthClientSecrets)
	}
	if err != nil {
		return orgencryption.Decision{}, fmt.Errorf("decide client secret state: %w", err)
	}

	return decision, nil
}

// decideToWrite is decide for a writer: it creates the organization's
// key first when this is its first write.
func (s *Secrets) decideToWrite(ctx context.Context, db repo.DBTX, organizationID string) (orgencryption.Decision, error) {
	var decision orgencryption.Decision
	var err error
	if db == nil {
		decision, err = s.cipher.DecideToWrite(ctx, organizationID, orgencryption.UseCaseOAuthClientSecrets)
	} else {
		decision, err = s.cipher.DecideToWriteIn(ctx, db, organizationID, orgencryption.UseCaseOAuthClientSecrets)
	}
	if err != nil {
		return orgencryption.Decision{}, fmt.Errorf("decide client secret state: %w", err)
	}

	return decision, nil
}

// Set stores plaintext as the client's new or replaced secret, with the
// expiry the issuer reported for it, and returns the updated row. It counts a
// new revision and clears the client's upstream rejection marker. Run it in
// the same transaction as the write that created or changed the client.
func (s *Secrets) Set(ctx context.Context, dbtx repo.DBTX, clientID uuid.UUID, owner Owner, plaintext []byte, expiresAt pgtype.Timestamptz) (repo.RemoteSessionClient, error) {
	none := pgtype.Text{String: "", Valid: false}

	var platformCopy, orgCopy pgtype.Text
	switch {
	case owner.global():
		platform, err := s.platform.Encrypt(plaintext)
		if err != nil {
			return repo.RemoteSessionClient{}, fmt.Errorf("encrypt client secret with platform key: %w", err)
		}
		platformCopy, orgCopy = conv.ToPGText(platform), none
	case owner.unattributed():
		return repo.RemoteSessionClient{}, ErrUnattributed
	default:
		sealed, err := s.sealOrg(ctx, dbtx, owner.OrganizationID.String, Columns, plaintext)
		if err != nil {
			return repo.RemoteSessionClient{}, err
		}
		platformCopy, orgCopy = none, sealed
	}

	row, err := repo.New(dbtx).SetRemoteSessionClientSecret(ctx, repo.SetRemoteSessionClientSecretParams{
		PlatformCopy:          platformCopy,
		OrgCopy:               orgCopy,
		ClientSecretExpiresAt: expiresAt,
		ID:                    clientID,
		OrganizationID:        owner.OrganizationID,
		ProjectID:             owner.ProjectID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return repo.RemoteSessionClient{}, ErrClientNotFound
	}
	if err != nil {
		return repo.RemoteSessionClient{}, fmt.Errorf("store client secret: %w", err)
	}

	return row, nil
}

// sealOrg seals plaintext for columns under the organization's key. It refuses a
// sealed result carrying a platform-key copy, so an organization's secret is
// never stored under the platform key.
func (s *Secrets) sealOrg(ctx context.Context, dbtx repo.DBTX, organizationID string, columns orgencryption.CopyColumns, plaintext []byte) (pgtype.Text, error) {
	none := pgtype.Text{String: "", Valid: false}

	decision, err := s.decideToWrite(ctx, dbtx, organizationID)
	if err != nil {
		return none, err
	}

	copies, err := s.cipher.Seal(ctx, decision, columns, plaintext)
	if errors.Is(err, orgencryption.ErrDecisionExpired) {
		decision, err = s.cipher.RedecideIn(ctx, dbtx, decision)
		if err != nil {
			return none, fmt.Errorf("decide client secret state again: %w", err)
		}
		copies, err = s.cipher.Seal(ctx, decision, columns, plaintext)
	}
	if err != nil {
		return none, fmt.Errorf("seal client secret: %w", err)
	}
	if copies.Platform.Valid || !copies.Org.Valid {
		return none, fmt.Errorf("seal client secret: %w: %s sealed outside the organization key", orgencryption.ErrInvalidState, decision.State)
	}

	return copies.Org, nil
}

// Clear removes the client's secret from both columns and returns the
// updated row. It counts a new revision.
func (s *Secrets) Clear(ctx context.Context, dbtx repo.DBTX, clientID uuid.UUID, owner Owner) (repo.RemoteSessionClient, error) {
	row, err := repo.New(dbtx).ClearRemoteSessionClientSecret(ctx, repo.ClearRemoteSessionClientSecretParams{
		ID:             clientID,
		OrganizationID: owner.OrganizationID,
		ProjectID:      owner.ProjectID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return repo.RemoteSessionClient{}, ErrClientNotFound
	}
	if err != nil {
		return repo.RemoteSessionClient{}, fmt.Errorf("clear client secret: %w", err)
	}

	return row, nil
}

// Copy stores the secret of the source client as the target client's
// secret, opening it with the source's key and sealing it for the target's.
// A ciphertext is bound to its organization and column, so a copy between
// clients is always opened and sealed again, never copied as stored. Copy
// does nothing when the source has no secret.
func (s *Secrets) Copy(ctx context.Context, dbtx repo.DBTX, source Owner, stored orgencryption.Copies, targetID uuid.UUID, target Owner, expiresAt pgtype.Timestamptz) (repo.RemoteSessionClient, bool, error) {
	var none repo.RemoteSessionClient
	if !Has(stored) {
		return none, false, nil
	}

	plaintext, err := s.Open(ctx, dbtx, source, stored)
	if err != nil {
		return none, false, fmt.Errorf("open source client secret: %w", err)
	}

	row, err := s.Set(ctx, dbtx, targetID, target, []byte(plaintext), expiresAt)
	if err != nil {
		return none, false, err
	}

	return row, true, nil
}
