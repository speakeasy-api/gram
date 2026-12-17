package orgencryption

import (
	"errors"
	"fmt"
)

// Mode says who controls an organization's KEK. Stored in
// organization_encryption_configs.mode.
type Mode string

const (
	// ModeSpeakeasyManaged means Speakeasy minted the KEK in its own key ring.
	ModeSpeakeasyManaged Mode = "speakeasy_managed"

	// ModeCustomerManaged means the KEK lives in the customer's KMS.
	ModeCustomerManaged Mode = "customer_managed"
)

// ConfigState is the lifecycle state of an organization's configuration.
// Stored in organization_encryption_configs.state.
type ConfigState string

const (
	// ConfigStateActive means one KEK wraps every DEK.
	ConfigStateActive ConfigState = "active"

	// ConfigStateSwitching means DEKs are wrapped by both the current and the
	// previous KEK until the switch completes or rolls back.
	ConfigStateSwitching ConfigState = "switching"

	// ConfigStateSuspended means the KEK became unusable; every encrypt and
	// decrypt fails until the health probe or an operator resumes it.
	ConfigStateSuspended ConfigState = "suspended"
)

// DataKeyState is the lifecycle state of a DEK. Stored in
// data_encryption_keys.state.
type DataKeyState string

const (
	// DataKeyStateActive encrypts new values for its use case.
	DataKeyStateActive DataKeyState = "active"

	// DataKeyStateDecryptOnly still decrypts values sealed before a rotation.
	DataKeyStateDecryptOnly DataKeyState = "decrypt_only"

	// DataKeyStateRevoked never decrypts again. No operation revokes a DEK
	// yet; the queries already treat it as unreadable.
	DataKeyStateRevoked DataKeyState = "revoked"
)

const (
	// externalKeyPurposeEncrypt is external_keys.purpose for KEKs.
	externalKeyPurposeEncrypt = "encrypt"

	// externalKeyProviderGcpKms is the only provider KEKs support.
	externalKeyProviderGcpKms = "gcp_kms"
)

var (
	// ErrUnknownUseCase means the use case is not registered.
	ErrUnknownUseCase = errors.New("orgencryption: unknown use case")

	// ErrNotProvisioned means the organization has no configuration or no DEK
	// for the use case yet. Callers on a server or worker path provision with
	// Provisioner.EnsureUseCase.
	ErrNotProvisioned = errors.New("orgencryption: organization encryption is not provisioned for this use case")

	// ErrKMSUnavailable means a key could not be checked because its KMS was
	// unreachable, rate limited or timed out. Nothing changed; the caller can
	// retry the same request.
	ErrKMSUnavailable = errors.New("orgencryption: key management service unavailable")

	// ErrKeyCheckFailed means a key check failed in a way that is neither the
	// customer's key or access nor an outage, such as a round trip whose
	// decrypted payload did not match or an unexpected provider error.
	ErrKeyCheckFailed = errors.New("orgencryption: key check failed unexpectedly")

	// ErrAlreadyProvisioned means the organization already has a
	// configuration, so it cannot start on a key. Callers switch keys
	// instead.
	ErrAlreadyProvisioned = errors.New("orgencryption: organization encryption is already provisioned")

	// ErrSuspended means the organization's KEK is unusable, typically because
	// the customer disabled it or removed Speakeasy's access.
	ErrSuspended = errors.New("orgencryption: organization encryption is suspended")

	// ErrKeyNotWarm means a transaction-bound Encryptor needed a DEK that the
	// process cache does not hold. Such an Encryptor never calls KMS while
	// its transaction is open: call Service.Warm before opening it.
	ErrKeyNotWarm = errors.New("orgencryption: data encryption key is not warm; warm it before opening the transaction")

	// ErrKeyUnavailable means a KEK could not unwrap or wrap a DEK. It wraps
	// the provider error, which carries the gRPC status.
	ErrKeyUnavailable = errors.New("orgencryption: key encryption key unavailable")

	// ErrInvalidCiphertext means a value is not an envelope this package
	// produced for the organization, use case and column it was read from.
	ErrInvalidCiphertext = errors.New("orgencryption: ciphertext does not belong to this organization, use case and column")

	// ErrInvalidKey means a key cannot serve as a KEK: wrong purpose or
	// provider, deleted, or missing its credential.
	ErrInvalidKey = errors.New("orgencryption: key cannot be used as a key encryption key")

	// ErrInvalidState means the configuration is not in a state that allows
	// the operation, such as completing a switch that is not in flight.
	ErrInvalidState = errors.New("orgencryption: operation not allowed in the configuration's current state")

	// ErrConcurrentChange means the configuration changed while an operation
	// ran its KMS calls. Retrying is safe.
	ErrConcurrentChange = errors.New("orgencryption: configuration changed concurrently, retry")

	// ErrPlatformCredentialUnusable means the platform credential managed
	// KEKs depend on is missing or misconfigured.
	ErrPlatformCredentialUnusable = errors.New("orgencryption: platform encryption credential unusable")

	// ErrTransitionNotAllowed means a transition does not start from the use
	// case's current transition state, such as rolling back from org_kms.
	ErrTransitionNotAllowed = errors.New("orgencryption: transition not allowed from the current transition state")

	// ErrFinalizeBlocked means a finalize precondition does not hold yet. The
	// wrapped message says which one.
	ErrFinalizeBlocked = errors.New("orgencryption: finalize preconditions not met")

	// ErrFenced means a write was refused because the transition state moved
	// to a newer generation after the writer decided. The writer decides
	// again and seals the same plaintext again; it never repeats a call to a
	// provider.
	ErrFenced = errors.New("orgencryption: transition state changed since the decision, decide again")

	// ErrUnreadableCountChanged means finalize was asked to expect a number of
	// unreadable values that differs from the count under the state row lock.
	// Nothing changed; the caller shows the new count and asks again.
	ErrUnreadableCountChanged = errors.New("orgencryption: unreadable value count changed since it was acknowledged")

	// ErrClearRunning means another call is already clearing the
	// organization's platform-key copies for the use case. Nothing changed;
	// that clear records completion when it finishes.
	ErrClearRunning = errors.New("orgencryption: platform-key copies are already being cleared for this organization and use case")

	// ErrBackfillRunning means another backfill run holds the claim for the
	// organization and use case. Nothing changed; try again once it ends.
	ErrBackfillRunning = errors.New("orgencryption: a backfill run is already in progress for this organization and use case")

	// ErrNoCopyStores means a Migrator has no copy stores for the use case,
	// so it cannot reach the use case's values.
	ErrNoCopyStores = errors.New("orgencryption: no copy stores for this use case")

	// ErrDecisionExpired means a Decision was held longer than MaxDecisionHold
	// before sealing. The writer decides again and seals the same plaintext.
	ErrDecisionExpired = errors.New("orgencryption: transition decision expired, decide again")

	// ErrOrganizationEncryptionUnavailable means the use case is past
	// platform_key but this process has no organization encryption, so it
	// can neither seal nor open the organization-key copy.
	ErrOrganizationEncryptionUnavailable = errors.New("orgencryption: organization encryption is not configured in this process")

	// ErrUnreadable means a stored value does not decrypt: it is corrupt,
	// sealed for another organization, use case or column, or only its
	// platform-key copy remains after the use case stopped reading it.
	// Retrying cannot help. Every other error from Cipher.Open, such as
	// ErrKeyUnavailable or ErrSuspended, may clear on its own.
	ErrUnreadable = errors.New("orgencryption: stored value does not decrypt")

	// ErrMissing means the row holds no copy of the value.
	ErrMissing = errors.New("orgencryption: stored value is not set")
)

// keyProblems are the errors that mean an organization key could not be used:
// an unreachable, revoked, suspended, disabled or misconfigured key, a process
// without organization encryption serving an enrolled organization, a
// transaction whose key was not warmed first, transition state that kept
// moving under a write, or a first write whose key could not be made ready.
var keyProblems = []error{
	ErrKeyUnavailable,
	ErrSuspended,
	ErrNotProvisioned,
	ErrInvalidKey,
	ErrInvalidState,
	ErrPlatformCredentialUnusable,
	ErrOrganizationEncryptionUnavailable,
	ErrKMSUnavailable,
	ErrKeyCheckFailed,
	ErrConcurrentChange,
	ErrFenced,
	ErrDecisionExpired,
	ErrKeyNotWarm,
	ErrNotStarted,
}

// IsUnreadable reports whether err from opening a value means the stored
// value itself is missing or does not decrypt, so retrying cannot help and
// the value must be replaced. Every other error from opening one, including
// key problems and database failures, may clear on its own: callers treat it
// as retryable and never as a reason to replace the value or sign in again.
func IsUnreadable(err error) bool {
	return errors.Is(err, ErrUnreadable) || errors.Is(err, ErrMissing)
}

// IsKeyProblem reports whether err from opening, sealing or storing a value,
// or from a usability check, is a problem with the organization key rather
// than with the value or the database. Callers use it to say so in their
// messages; deciding whether an error is retryable is IsUnreadable's job.
func IsKeyProblem(err error) bool {
	for _, problem := range keyProblems {
		if errors.Is(err, problem) {
			return true
		}
	}

	return false
}

// requireUsableState fails closed unless a configuration in state may encrypt
// and decrypt: active and switching may, suspended may not, and any other
// value is refused rather than trusted.
func requireUsableState(state string) error {
	switch ConfigState(state) {
	case ConfigStateActive, ConfigStateSwitching:
		return nil
	case ConfigStateSuspended:
		return ErrSuspended
	default:
		return fmt.Errorf("%w: unknown configuration state %q", ErrInvalidState, state)
	}
}
