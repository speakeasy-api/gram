// Package aiproviderkeys seals and opens the AI provider and model keys
// Speakeasy holds: AI integration API keys and Anthropic inference webhook
// signing secrets, customer model provider (BYOK) keys, and provisioned
// OpenRouter keys.
//
// Each row has two columns for its key: one for a copy under the platform key
// and one for a copy under the owning organization's key. Every reader and
// writer goes through Keys, and every statement that writes either column
// fences on the transition generation of the table's use case.
//
// Model provider keys and OpenRouter keys belong to the ai-provider-keys use
// case: which copies are written and read follows the organization's
// transition state for it (package orgencryption).
//
// AI integration keys belong to the ai-integration-keys use case, which is
// always in org_kms (orgencryption.UseCase.AlwaysOrgKMS). They are written and
// read only under the organization's key. A copy stored under the platform
// key before stays in its column, unread: nothing copies, clears or
// overwrites it, and a key held only there reads as unreadable until it is
// entered again. When Keys can provision, the first write of such a key
// creates the organization's key and data key, and concurrent first writes
// share that work.
//
// Every row belongs to one organization, so nothing here is unattributed.
package aiproviderkeys

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/singleflight"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	orgrepo "github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
)

// The copy columns of each table. OrgColumn is bound into every
// organization-key ciphertext, so it must never change.
var (
	AIIntegrationConfigs = orgencryption.CopyColumns{
		UseCase:        orgencryption.UseCaseAIIntegrationKeys,
		PlatformColumn: "ai_integration_configs.api_key_encrypted",
		OrgColumn:      "ai_integration_configs.api_key_org_encrypted",
	}
	ModelProviderKeys = orgencryption.CopyColumns{
		UseCase:        orgencryption.UseCaseAIProviderKeys,
		PlatformColumn: "model_provider_keys.api_key_encrypted",
		OrgColumn:      "model_provider_keys.api_key_org_encrypted",
	}
	OpenRouterAPIKeys = orgencryption.CopyColumns{
		UseCase:        orgencryption.UseCaseAIProviderKeys,
		PlatformColumn: "openrouter_api_keys.key_encrypted",
		OrgColumn:      "openrouter_api_keys.key_org_encrypted",
	}
)

// maxWriteAttempts bounds how often a write decides, seals and writes again
// after the transition moved under it. An organization changes state a
// handful of times in its life, so a third consecutive move means something
// is wrong.
const maxWriteAttempts = 3

// ErrNotStored means a write matched no row while the transition stayed at
// the generation it was sealed under: the row is gone or failed the write's
// own conditions.
var ErrNotStored = errors.New("aiproviderkeys: no row matched the write")

// Stored returns the copies a row stores.
func Stored(platform, org pgtype.Text) orgencryption.Copies {
	return orgencryption.Copies{Platform: platform, Org: org}
}

// Has reports whether a row stores a key in either copy.
func Has(stored orgencryption.Copies) bool {
	return stored.Platform.Valid || stored.Org.Valid
}

// IsUnreadable reports whether err from Open means the stored key is missing
// or does not decrypt, so retrying cannot help and the key must be entered
// again. Every other error, including an unreachable, suspended or revoked
// organization key, may clear on its own: callers treat it as retryable and
// never ask an admin to re-enter a key because of it.
func IsUnreadable(err error) bool {
	return errors.Is(err, orgencryption.ErrUnreadable) || errors.Is(err, orgencryption.ErrMissing)
}

// IsCustomerKeyProblem reports whether err is caused by the organization's
// key being suspended or invalid, which needs someone to fix the key rather
// than a retry.
func IsCustomerKeyProblem(err error) bool {
	return errors.Is(err, orgencryption.ErrSuspended) || errors.Is(err, orgencryption.ErrInvalidKey)
}

// Error converts an error from Open, Store or RequireUsable into an API
// error. msg is the public message for errors that are not about the key.
func Error(err error, msg string) *oops.ShareableError {
	switch {
	case IsCustomerKeyProblem(err):
		return oops.E(oops.CodeFailedPrecondition, err, "This organization's encryption key is suspended or invalid, so the key can't be used until it is fixed.")
	case orgencryption.IsKeyProblem(err):
		return oops.E(oops.CodeUnavailable, err, "Encryption is temporarily unavailable. Try again shortly.")
	default:
		return oops.E(oops.CodeUnexpected, err, "%s", msg)
	}
}

// Keys is the one seam for AI provider and model keys.
type Keys struct {
	logger      *slog.Logger
	cipher      *orgencryption.Cipher
	provisioner Provisioner

	// provisioned holds the organization and use case pairs whose key and
	// data key this Keys has seen exist. A data key, once created, stays
	// active: rotation replaces it in the same transaction. So a later write
	// skips the check. An entry is dropped if a seal still finds no data key.
	provisioned *sync.Map
	// flights shares one provisioning call between concurrent first writes
	// for an organization and use case, so a burst creates at most one key.
	flights *singleflight.Group
}

// Provisioner makes sure an organization has its key and a data key for a
// use case. *orgencryption.Provisioner implements it.
type Provisioner interface {
	EnsureUseCase(ctx context.Context, organizationID string, useCase orgencryption.UseCase, actor orgencryption.Actor) error
}

// provisionTimeout bounds a shared provisioning call, which outlives any one
// caller's cancellation.
const provisionTimeout = time.Minute

// New builds Keys over the process's shared cipher.
func New(logger *slog.Logger, cipher *orgencryption.Cipher) *Keys {
	return &Keys{logger: logger.With(attr.SlogComponent("aiproviderkeys")), cipher: cipher, provisioner: nil, provisioned: &sync.Map{}, flights: &singleflight.Group{}}
}

// WithProvisioner returns Keys that create the organization's key and data
// key, when missing, before storing a key of a use case that is always in
// org_kms (today AI integration keys) or checking that one can be stored.
// Without it such a write fails until something else creates them. Model
// provider and OpenRouter keys never provision: they follow ai-provider-keys
// transitions.
func (k *Keys) WithProvisioner(provisioner Provisioner) *Keys {
	return &Keys{logger: k.logger, cipher: k.cipher, provisioner: provisioner, provisioned: &sync.Map{}, flights: &singleflight.Group{}}
}

// WithoutOrganizationEncryption builds Keys for a process without
// organization encryption: model provider and OpenRouter keys of
// organizations in platform_key work, and any other transition state fails
// closed. AI integration keys always fail closed, with
// orgencryption.ErrOrganizationEncryptionUnavailable: they are only ever
// stored under organization keys.
func WithoutOrganizationEncryption(logger *slog.Logger, db *pgxpool.Pool, platform *encryption.Client) *Keys {
	transitions := orgencryption.NewTransitions(logger, db, nil, nil, orgencryption.TransitionsConfig{ClearSettleDelay: 0})

	return New(logger, orgencryption.NewCipher(logger, platform, nil, transitions))
}

// decide returns the organization's decision for useCase, reading transition
// state through db on a cache miss, or through the process's pool when db is
// nil.
func (k *Keys) decide(ctx context.Context, db orgrepo.DBTX, organizationID string, useCase orgencryption.UseCase) (orgencryption.Decision, error) {
	var decision orgencryption.Decision
	var err error
	if db == nil {
		decision, err = k.cipher.Decide(ctx, organizationID, useCase)
	} else {
		decision, err = k.cipher.DecideIn(ctx, db, organizationID, useCase)
	}
	if err != nil {
		return orgencryption.Decision{}, fmt.Errorf("decide %s state: %w", useCase, err)
	}

	return decision, nil
}

// provision creates the organization's key and its data key for useCase when
// they are missing, the use case is always in org_kms and Keys can. Once they
// exist it returns without a database read, so a write inside a caller's
// transaction takes no second connection. Callers that hold a transaction
// call RequireUsableFor before they begin it, so creating a key never runs
// inside one.
func (k *Keys) provision(ctx context.Context, organizationID string, useCase orgencryption.UseCase) error {
	if k.provisioner == nil || !useCase.AlwaysOrgKMS() {
		return nil
	}
	key := organizationID + "\x00" + string(useCase)
	if _, ok := k.provisioned.Load(key); ok {
		return nil
	}

	flight := k.flights.DoChan(key, func() (any, error) {
		// Callers still waiting on the flight get its result even when the
		// one that started it gives up. provisionTimeout bounds it.
		flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), provisionTimeout)
		defer cancel()

		if err := k.provisioner.EnsureUseCase(flightCtx, organizationID, useCase, orgencryption.SystemActor()); err != nil {
			return nil, fmt.Errorf("provision %s key: %w", useCase, err)
		}
		k.provisioned.Store(key, struct{}{})

		return nil, nil
	})

	select {
	case <-ctx.Done():
		return fmt.Errorf("wait for %s key: %w", useCase, ctx.Err())
	case result := <-flight:
		return result.Err
	}
}

// forgetProvisioned drops the remembered pair when err shows the data key is
// missing after all, so the next write checks again.
func (k *Keys) forgetProvisioned(organizationID string, useCase orgencryption.UseCase, err error) {
	if errors.Is(err, orgencryption.ErrNotProvisioned) {
		k.provisioned.Delete(organizationID + "\x00" + string(useCase))
	}
}

// Open decrypts the copy the organization's transition state reads. db is
// whatever the caller already holds, or nil. It never creates a key.
func (k *Keys) Open(ctx context.Context, db orgrepo.DBTX, organizationID string, columns orgencryption.CopyColumns, stored orgencryption.Copies) ([]byte, error) {
	decision, err := k.decide(ctx, db, organizationID, columns.UseCase)
	if err != nil {
		return nil, err
	}

	plaintext, err := k.cipher.Open(ctx, decision, columns, stored)
	if err != nil {
		return nil, fmt.Errorf("open ai provider key: %w", err)
	}

	return plaintext, nil
}

// RequireUsable checks that an ai-provider-keys key could be sealed for the
// organization now. Callers run it before an irreversible provider call whose
// result must then be stored, such as minting an upstream OpenRouter key, and
// skip the call when it fails.
func (k *Keys) RequireUsable(ctx context.Context, db orgrepo.DBTX, organizationID string) error {
	return k.requireUsable(ctx, db, organizationID, orgencryption.UseCaseAIProviderKeys)
}

// RequireUsableFor checks that a key for columns could be sealed for the
// organization now, first creating the organization's key when the columns'
// use case is always in org_kms and Keys can. Callers that store such a key
// inside a transaction run it before they begin the transaction.
func (k *Keys) RequireUsableFor(ctx context.Context, db orgrepo.DBTX, organizationID string, columns orgencryption.CopyColumns) error {
	if err := k.provision(ctx, organizationID, columns.UseCase); err != nil {
		return err
	}

	return k.requireUsable(ctx, db, organizationID, columns.UseCase)
}

func (k *Keys) requireUsable(ctx context.Context, db orgrepo.DBTX, organizationID string, useCase orgencryption.UseCase) error {
	decision, err := k.decide(ctx, db, organizationID, useCase)
	if err != nil {
		return err
	}

	if err := k.cipher.RequireUsable(ctx, decision); err != nil {
		k.forgetProvisioned(organizationID, useCase, err)
		return fmt.Errorf("%s key: %w", useCase, err)
	}

	return nil
}

// Write runs one fenced statement that stores copies sealed under
// generation, and reports whether it matched a row.
type Write func(ctx context.Context, copies orgencryption.Copies, generation int64) (bool, error)

// Store seals plaintext for the organization and stores it with write. When
// write matches no row because the transition moved, Store decides again,
// seals the same plaintext again and retries; it never asks the caller to
// repeat whatever produced the key. When write matches no row and the
// transition did not move, Store returns ErrNotStored. db is whatever the
// caller already holds, or nil. For a use case always in org_kms, Store first
// creates the organization's key when it has none and Keys can.
func (k *Keys) Store(ctx context.Context, db orgrepo.DBTX, organizationID string, columns orgencryption.CopyColumns, plaintext []byte, write Write) error {
	if err := k.provision(ctx, organizationID, columns.UseCase); err != nil {
		return err
	}

	decision, err := k.decide(ctx, db, organizationID, columns.UseCase)
	if err != nil {
		return err
	}

	for range maxWriteAttempts {
		copies, err := k.cipher.Seal(ctx, decision, columns, plaintext)
		if errors.Is(err, orgencryption.ErrDecisionExpired) {
			if decision, err = k.redecide(ctx, db, decision); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			k.forgetProvisioned(organizationID, columns.UseCase, err)
			return fmt.Errorf("seal ai provider key: %w", err)
		}
		if columns.UseCase.AlwaysOrgKMS() && (copies.Platform.Valid || !copies.Org.Valid) {
			return fmt.Errorf("seal ai provider key: %s must store only an organization-key copy", columns.UseCase)
		}

		landed, err := write(ctx, copies, decision.Generation)
		if err != nil {
			return fmt.Errorf("store ai provider key: %w", err)
		}
		if landed {
			return nil
		}

		fresh, err := k.redecide(ctx, db, decision)
		if err != nil {
			return err
		}
		if fresh.Generation == decision.Generation {
			return ErrNotStored
		}

		k.logger.InfoContext(ctx, "ai provider key write fenced by a transition, sealing again",
			attr.SlogOrganizationID(organizationID), attr.SlogOrgEncryptionUseCase(decision.UseCase))
		decision = fresh
	}

	return fmt.Errorf("store ai provider key: %w", orgencryption.ErrFenced)
}

func (k *Keys) redecide(ctx context.Context, db orgrepo.DBTX, stale orgencryption.Decision) (orgencryption.Decision, error) {
	var decision orgencryption.Decision
	var err error
	if db == nil {
		decision, err = k.cipher.Redecide(ctx, stale)
	} else {
		decision, err = k.cipher.RedecideIn(ctx, db, stale)
	}
	if err != nil {
		return orgencryption.Decision{}, fmt.Errorf("decide %s state again: %w", stale.UseCase, err)
	}

	return decision, nil
}

// DBTX is a connection or transaction that sqlc queries run on.
type DBTX = orgrepo.DBTX
