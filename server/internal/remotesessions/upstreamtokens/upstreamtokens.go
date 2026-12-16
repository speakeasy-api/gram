// Package upstreamtokens seals, opens, stores and erases the outbound OAuth
// tokens and related values Speakeasy stores for outbound sessions, trusted
// issuer sessions and EMA credentials.
//
// Each value is stored only in its *_org_encrypted column, sealed under the
// owning organization's key: the oauth-session-tokens use case is always in
// org_kms (orgencryption.UseCase.AlwaysOrgKMS). A row without an organization
// has no key to seal or open its values with, so every operation on it fails
// with ErrUnattributed. Every reader and writer goes through Tokens, so they
// all follow the same rules, and every statement that writes a value lives in
// upstreamtoken_queries.sql in package remotesessions. Statements elsewhere
// only erase a value, by setting its column to NULL.
//
// In a process with organization encryption, RequireUsable and every write
// create the organization's key and data key before its first write
// (orgencryption.FirstWriteProvisioner), and fail when they cannot. That
// provisioning locks the organization row on its own connection, so a caller
// holding a lock on that row, such as LockOrganizationForRemoteSessionWrite's,
// must call RequireUsable before taking it. A process without organization
// encryption fails closed.
//
// The organization key's configuration and data key are loaded from the
// process's pool on a cache miss, so a writer holding a transaction can
// briefly need a second pooled connection. Writers that call a provider first
// run RequireUsable, which also warms that cache, so the write itself rarely
// calls KMS.
package upstreamtokens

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
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

// The columns of the stored values. OrgColumn is bound into every
// organization-key ciphertext, so it must never change. PlatformColumn names
// the retired platform-key column, which nothing reads or writes.
var (
	// RemoteSessionAccessToken is an outbound session's outbound access token.
	RemoteSessionAccessToken = orgencryption.CopyColumns{
		UseCase:        orgencryption.UseCaseOAuthSessionTokens,
		PlatformColumn: "remote_sessions.access_token_encrypted",
		OrgColumn:      "remote_sessions.access_token_org_encrypted",
	}

	// RemoteSessionRefreshToken is an outbound session's outbound refresh token.
	RemoteSessionRefreshToken = orgencryption.CopyColumns{
		UseCase:        orgencryption.UseCaseOAuthSessionTokens,
		PlatformColumn: "remote_sessions.refresh_token_encrypted",
		OrgColumn:      "remote_sessions.refresh_token_org_encrypted",
	}

	// EMACredentialAccessToken is the access token an EMA credential holds.
	EMACredentialAccessToken = orgencryption.CopyColumns{
		UseCase:        orgencryption.UseCaseOAuthSessionTokens,
		PlatformColumn: "remote_session_ema_credentials.access_token_encrypted",
		OrgColumn:      "remote_session_ema_credentials.access_token_org_encrypted",
	}

	// TrustedIssuerSessionIdentityAssertion is a trusted issuer session's identity assertion.
	TrustedIssuerSessionIdentityAssertion = orgencryption.CopyColumns{
		UseCase:        orgencryption.UseCaseOAuthSessionTokens,
		PlatformColumn: "trusted_issuer_sessions.identity_assertion_encrypted",
		OrgColumn:      "trusted_issuer_sessions.identity_assertion_org_encrypted",
	}

	// TrustedIssuerSessionRefreshToken is a trusted issuer session's refresh token.
	TrustedIssuerSessionRefreshToken = orgencryption.CopyColumns{
		UseCase:        orgencryption.UseCaseOAuthSessionTokens,
		PlatformColumn: "trusted_issuer_sessions.refresh_token_encrypted",
		OrgColumn:      "trusted_issuer_sessions.refresh_token_org_encrypted",
	}

	// TrustedIssuerSessionUpstreamSubject is a trusted issuer session's identity provider subject.
	TrustedIssuerSessionUpstreamSubject = orgencryption.CopyColumns{
		UseCase:        orgencryption.UseCaseOAuthSessionTokens,
		PlatformColumn: "trusted_issuer_sessions.upstream_subject_encrypted",
		OrgColumn:      "trusted_issuer_sessions.upstream_subject_org_encrypted",
	}

	// TrustedIssuerSessionNonce is a trusted issuer session's nonce.
	TrustedIssuerSessionNonce = orgencryption.CopyColumns{
		UseCase:        orgencryption.UseCaseOAuthSessionTokens,
		PlatformColumn: "trusted_issuer_sessions.nonce_encrypted",
		OrgColumn:      "trusted_issuer_sessions.nonce_org_encrypted",
	}
)

// ErrSessionNotFound means the outbound session to write does not exist, is
// deleted, or belongs to another organization.
var ErrSessionNotFound = errors.New("upstreamtokens: outbound session not found")

// ErrTrustedIssuerSessionNotFound means the trusted issuer session to write
// does not exist, is deleted, or belongs to another organization.
var ErrTrustedIssuerSessionNotFound = errors.New("upstreamtokens: trusted issuer session not found")

// ErrEMACredentialNotFound means the EMA credential to write does not exist,
// is retired, or belongs to another organization.
var ErrEMACredentialNotFound = errors.New("upstreamtokens: EMA credential not found")

// ErrUnattributed means the row has no organization, so there is no key to
// seal or open its values with.
var ErrUnattributed = errors.New("upstreamtokens: row is stored without its organization")

// Stored returns the copies a row stores for one value: its
// organization-key column.
func Stored(org pgtype.Text) orgencryption.Copies {
	return orgencryption.Copies{Platform: pgtype.Text{String: "", Valid: false}, Org: org}
}

// Has reports whether a row stores the value. An empty ciphertext stores
// nothing.
func Has(stored orgencryption.Copies) bool {
	return stored.Org.Valid && stored.Org.String != ""
}

// Tokens is the one seam for stored outbound OAuth tokens.
type Tokens struct {
	logger *slog.Logger
	cipher *orgencryption.Cipher
}

// New builds Tokens over the process's cipher.
func New(logger *slog.Logger, cipher *orgencryption.Cipher) *Tokens {
	return &Tokens{
		logger: logger.With(attr.SlogComponent("upstreamtokens")),
		cipher: cipher,
	}
}

// WithoutOrganizationEncryption builds Tokens for a process without
// organization encryption, which fails closed for every organization. A
// process with organization encryption builds Tokens with New over its shared
// cipher instead.
func WithoutOrganizationEncryption(logger *slog.Logger, db *pgxpool.Pool, platform *encryption.Client) *Tokens {
	transitions := orgencryption.NewTransitions(logger, db, nil, nil, orgencryption.TransitionsConfig{ClearSettleDelay: 0})

	return New(logger, orgencryption.NewCipher(logger, platform, nil, transitions))
}

// decide returns the decision for a row's organization, reading transition
// state through db on a cache miss, or through the process's pool when db is
// nil. A writer passes forWrite, which creates the organization's key first
// when this is its first write.
func (t *Tokens) decide(ctx context.Context, db repo.DBTX, organizationID pgtype.Text, forWrite bool) (orgencryption.Decision, error) {
	if !organizationID.Valid || organizationID.String == "" {
		return orgencryption.Decision{}, ErrUnattributed
	}

	var d orgencryption.Decision
	var err error
	switch {
	case forWrite && db == nil:
		d, err = t.cipher.DecideToWrite(ctx, organizationID.String, orgencryption.UseCaseOAuthSessionTokens)
	case forWrite:
		d, err = t.cipher.DecideToWriteIn(ctx, db, organizationID.String, orgencryption.UseCaseOAuthSessionTokens)
	case db == nil:
		d, err = t.cipher.Decide(ctx, organizationID.String, orgencryption.UseCaseOAuthSessionTokens)
	default:
		d, err = t.cipher.DecideIn(ctx, db, organizationID.String, orgencryption.UseCaseOAuthSessionTokens)
	}
	if err != nil {
		return orgencryption.Decision{}, fmt.Errorf("decide session token state: %w", err)
	}

	return d, nil
}

// Open decrypts one value. db is whatever the caller already holds (a
// connection or a transaction); a cache miss reads transition state through
// it. A nil db reads through the process's pool, for callers that hold no
// connection.
//
// orgencryption.IsUnreadable reports a value that is missing or does not
// decrypt; every other error, such as an unusable organization key, may clear
// on its own and is never a reason to sign in again.
func (t *Tokens) Open(ctx context.Context, db repo.DBTX, organizationID pgtype.Text, columns orgencryption.CopyColumns, stored orgencryption.Copies) (string, error) {
	// An empty ciphertext stores nothing, so it reads as missing rather than
	// failing to decrypt.
	if stored.Org.String == "" {
		stored.Org = pgtype.Text{String: "", Valid: false}
	}
	stored.Platform = pgtype.Text{String: "", Valid: false}

	d, err := t.decide(ctx, db, organizationID, false)
	if err != nil {
		return "", err
	}

	plaintext, err := t.cipher.Open(ctx, d, columns, stored)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", columns.OrgColumn, err)
	}

	return string(plaintext), nil
}

// RequireUsable checks that a value could be sealed for the organization now,
// creating the organization's key when this is its first write. Callers run
// it before an irreversible call to a provider whose result must then be
// stored, such as a refresh that may rotate the refresh token, and skip the
// call when it fails. db is whatever the caller already holds, or nil.
//
// It reads cached state, so a key revoked within the cache periods can still
// pass, and a write after the provider call can still fail. Then the
// provider's result is lost, and a rotated refresh token with it.
func (t *Tokens) RequireUsable(ctx context.Context, db repo.DBTX, organizationID pgtype.Text) error {
	d, err := t.decide(ctx, db, organizationID, true)
	if err != nil {
		return err
	}

	if err := t.cipher.RequireUsable(ctx, d); err != nil {
		return fmt.Errorf("session token key: %w", err)
	}

	return nil
}

// seal encrypts plaintext under the organization's key. It refuses a sealed
// result carrying a platform-key copy, so no value is ever stored under the
// platform key.
func (t *Tokens) seal(ctx context.Context, d orgencryption.Decision, columns orgencryption.CopyColumns, plaintext string) (pgtype.Text, error) {
	none := pgtype.Text{String: "", Valid: false}

	copies, err := t.cipher.Seal(ctx, d, columns, []byte(plaintext))
	if err != nil {
		return none, fmt.Errorf("seal %s: %w", columns.OrgColumn, err)
	}
	if copies.Platform.Valid || !copies.Org.Valid {
		return none, fmt.Errorf("seal %s: %w: %s sealed outside the organization key", columns.OrgColumn, orgencryption.ErrInvalidState, d.State)
	}

	return copies.Org, nil
}

// write decides, then runs attempt, which seals under the decision and runs
// one statement. attempt reports whether the statement matched a row; when it
// did not, the row is missing and write returns notFound. A decision that
// expired while attempt sealed is made again once.
func (t *Tokens) write(ctx context.Context, dbtx repo.DBTX, organizationID pgtype.Text, notFound error, attempt func(orgencryption.Decision) (bool, error)) error {
	d, err := t.decide(ctx, dbtx, organizationID, true)
	if err != nil {
		return err
	}

	landed, err := attempt(d)
	if errors.Is(err, orgencryption.ErrDecisionExpired) {
		d, err = t.cipher.RedecideIn(ctx, dbtx, d)
		if err != nil {
			return fmt.Errorf("decide session token state again: %w", err)
		}
		landed, err = attempt(d)
	}
	if err != nil {
		return err
	}
	if !landed {
		return notFound
	}

	return nil
}

// RemoteSessionTokens are the tokens a sign-in or refresh stores for a remote
// session.
type RemoteSessionTokens struct {
	// AccessToken is the access token. It is always stored, even when empty.
	AccessToken string

	// RefreshToken is the refresh token; empty stores none.
	RefreshToken string

	// KeepRefreshToken leaves the stored refresh token as it is,
	// for a refresh whose provider echoed the same refresh token. RefreshToken
	// is ignored when it is set.
	KeepRefreshToken bool
}

// SetRemoteSession stores an outbound session's tokens and returns the updated
// row. Run it in the transaction of the statement that created or changed the
// session, which owns every other column, including updated_at.
// organizationID is the row's organization_id as that statement returned it.
func (t *Tokens) SetRemoteSession(ctx context.Context, dbtx repo.DBTX, sessionID uuid.UUID, organizationID pgtype.Text, tokens RemoteSessionTokens) (repo.RemoteSession, error) {
	var row repo.RemoteSession
	err := t.write(ctx, dbtx, organizationID, ErrSessionNotFound, func(d orgencryption.Decision) (bool, error) {
		access, err := t.seal(ctx, d, RemoteSessionAccessToken, tokens.AccessToken)
		if err != nil {
			return false, err
		}

		refresh := pgtype.Text{String: "", Valid: false}
		if !tokens.KeepRefreshToken && tokens.RefreshToken != "" {
			refresh, err = t.seal(ctx, d, RemoteSessionRefreshToken, tokens.RefreshToken)
			if err != nil {
				return false, err
			}
		}

		row, err = repo.New(dbtx).SetRemoteSessionTokens(ctx, repo.SetRemoteSessionTokensParams{
			AccessOrgCopy:       access,
			ReplaceRefreshToken: !tokens.KeepRefreshToken,
			RefreshOrgCopy:      refresh,
			ID:                  sessionID,
			OrganizationID:      organizationID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("store outbound session tokens: %w", err)
		default:
			return true, nil
		}
	})
	if err != nil {
		return repo.RemoteSession{}, err
	}

	return row, nil
}

// SetEMACredential stores an EMA credential's access token and returns the
// stored value. Run it in the transaction of the statement that published
// the slot, which owns every other column, including updated_at.
// organizationID is the slot's organization_id as that statement returned it.
func (t *Tokens) SetEMACredential(ctx context.Context, dbtx repo.DBTX, credentialID uuid.UUID, organizationID pgtype.Text, accessToken string) (repo.SetEMACredentialAccessTokenRow, error) {
	var row repo.SetEMACredentialAccessTokenRow
	err := t.write(ctx, dbtx, organizationID, ErrEMACredentialNotFound, func(d orgencryption.Decision) (bool, error) {
		access, err := t.seal(ctx, d, EMACredentialAccessToken, accessToken)
		if err != nil {
			return false, err
		}

		row, err = repo.New(dbtx).SetEMACredentialAccessToken(ctx, repo.SetEMACredentialAccessTokenParams{
			OrgCopy:        access,
			ID:             credentialID,
			OrganizationID: organizationID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("store EMA credential access token: %w", err)
		default:
			return true, nil
		}
	})
	if err != nil {
		return repo.SetEMACredentialAccessTokenRow{}, err
	}

	return row, nil
}

// TrustedIssuerSessionValues are the values a trusted issuer session write
// stores. A nil value keeps the stored value as it is; an empty one erases
// it.
type TrustedIssuerSessionValues struct {
	// IdentityAssertion is the identity assertion (ID token).
	IdentityAssertion *string

	// RefreshToken is the refresh token.
	RefreshToken *string

	// UpstreamSubject is the identity provider subject identifier.
	UpstreamSubject *string

	// Nonce is the sign-in nonce the refresh family is bound to.
	Nonce *string
}

// sealedValue is one value of a write: whether it replaces the stored value,
// and the ciphertext that replaces it.
type sealedValue struct {
	// replace reports whether the write replaces the stored value.
	replace bool

	// sealed is the replacing ciphertext; NULL erases the value.
	sealed pgtype.Text
}

// sealValue seals a value of a write: nil keeps the stored value, an empty
// value erases it.
func (t *Tokens) sealValue(ctx context.Context, d orgencryption.Decision, columns orgencryption.CopyColumns, value *string) (sealedValue, error) {
	none := pgtype.Text{String: "", Valid: false}
	switch {
	case value == nil:
		return sealedValue{replace: false, sealed: none}, nil
	case *value == "":
		return sealedValue{replace: true, sealed: none}, nil
	}

	sealed, err := t.seal(ctx, d, columns, *value)
	if err != nil {
		return sealedValue{}, err
	}

	return sealedValue{replace: true, sealed: sealed}, nil
}

// SetTrustedIssuerSession stores, keeps or erases each value of a trusted
// issuer session and returns the updated row. Run it in the transaction of
// the statement that changed the session, which owns every other column,
// including updated_at. organizationID is the row's organization_id.
func (t *Tokens) SetTrustedIssuerSession(ctx context.Context, dbtx repo.DBTX, sessionID uuid.UUID, organizationID pgtype.Text, values TrustedIssuerSessionValues) (repo.TrustedIssuerSession, error) {
	var row repo.TrustedIssuerSession
	err := t.write(ctx, dbtx, organizationID, ErrTrustedIssuerSessionNotFound, func(d orgencryption.Decision) (bool, error) {
		assertion, err := t.sealValue(ctx, d, TrustedIssuerSessionIdentityAssertion, values.IdentityAssertion)
		if err != nil {
			return false, err
		}
		refresh, err := t.sealValue(ctx, d, TrustedIssuerSessionRefreshToken, values.RefreshToken)
		if err != nil {
			return false, err
		}
		subject, err := t.sealValue(ctx, d, TrustedIssuerSessionUpstreamSubject, values.UpstreamSubject)
		if err != nil {
			return false, err
		}
		nonce, err := t.sealValue(ctx, d, TrustedIssuerSessionNonce, values.Nonce)
		if err != nil {
			return false, err
		}

		row, err = repo.New(dbtx).SetTrustedIssuerSessionTokens(ctx, repo.SetTrustedIssuerSessionTokensParams{
			ReplaceIdentityAssertion: assertion.replace,
			IdentityAssertionOrgCopy: assertion.sealed,
			ReplaceRefreshToken:      refresh.replace,
			RefreshTokenOrgCopy:      refresh.sealed,
			ReplaceUpstreamSubject:   subject.replace,
			UpstreamSubjectOrgCopy:   subject.sealed,
			ReplaceNonce:             nonce.replace,
			NonceOrgCopy:             nonce.sealed,
			ID:                       sessionID,
			OrganizationID:           organizationID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("store trusted issuer session tokens: %w", err)
		default:
			return true, nil
		}
	})
	if err != nil {
		return repo.TrustedIssuerSession{}, err
	}

	return row, nil
}
