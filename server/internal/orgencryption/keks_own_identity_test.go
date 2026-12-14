package orgencryption_test

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/gcp/gcpauth"
)

// recordingResolver is the stub resolver, recording every credential a token
// source is built for.
type recordingResolver struct {
	*gcpauth.StubResolver

	mu    sync.Mutex
	creds []gcpauth.Credential
}

func (r *recordingResolver) TokenSource(ctx context.Context, cred gcpauth.Credential) (oauth2.TokenSource, error) {
	r.mu.Lock()
	r.creds = append(r.creds, cred)
	r.mu.Unlock()

	return r.StubResolver.TokenSource(ctx, cred) //nolint:wrapcheck // the stub is transparent
}

func (r *recordingResolver) recorded() []gcpauth.Credential {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]gcpauth.Credential(nil), r.creds...)
}

// ownIdentityService is a Service opening managed KEKs as its own identity,
// with the resolver it authenticates through.
func (ti *testInstance) ownIdentityService(t *testing.T) (*orgencryption.Service, *recordingResolver) {
	t.Helper()

	resolver := &recordingResolver{StubResolver: gcpauth.NewStubResolver(), mu: sync.Mutex{}, creds: nil}
	keys := ti.fixture.Keys
	keys.OpenManagedKeysAsOwnIdentity = true
	service, err := orgencryption.NewService(testenv.NewLogger(t), ti.conn, gcpauth.NewIdentity(resolver), ti.fixture.KMS.Clients, keys)
	require.NoError(t, err)

	return service, resolver
}

// A process granted decrypt on one organization's managed KEK opens it as
// itself, never by impersonating the platform service account that reaches
// every organization's KEK.
func TestService_OpensManagedKeysAsOwnIdentity(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.provision(t)
	ciphertext, err := ti.encryptor(t).Encrypt(t.Context(), column, []byte("secret"))
	require.NoError(t, err)

	service, resolver := ti.ownIdentityService(t)
	encryptor, err := service.For(ti.orgID, useCase)
	require.NoError(t, err)
	plaintext, err := encryptor.Decrypt(t.Context(), column, ciphertext)
	require.NoError(t, err)
	require.Equal(t, "secret", string(plaintext))

	creds := resolver.recorded()
	require.NotEmpty(t, creds)
	for _, cred := range creds {
		require.Empty(t, cred.ImpersonateServiceAccount, "the process authenticates as itself")
	}
}

// Customers grant their KEKs to the platform service account, so a process
// that never impersonates it refuses them rather than suspending the
// organization.
func TestService_OwnIdentityRefusesCustomerKeys(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.provision(t)
	managed := ti.config(t).KekExternalKeyID
	ciphertext, err := ti.encryptor(t).Encrypt(t.Context(), column, []byte("secret"))
	require.NoError(t, err)

	customer := orgencryptiontest.CreateCustomerKey(t, ti.conn, ti.orgID, "customer-kek")
	_, err = ti.fixture.Provisioner.SwitchKey(t.Context(), ti.orgID, customer, orgencryption.SystemActor())
	require.NoError(t, err)
	require.NoError(t, ti.fixture.KMS.DisableEncryptionKey(t.Context(), ti.keyResource(t, managed)))

	service, resolver := ti.ownIdentityService(t)
	encryptor, err := service.For(ti.orgID, useCase)
	require.NoError(t, err)
	_, err = encryptor.Decrypt(t.Context(), column, ciphertext)
	require.ErrorIs(t, err, orgencryption.ErrPlatformCredentialUnusable)
	for _, cred := range resolver.recorded() {
		require.Empty(t, cred.ImpersonateServiceAccount, "the process never impersonates")
	}

	plaintext, err := ti.freshDecrypt(t, ciphertext)
	require.NoError(t, err, "a process with the platform credential still reaches the customer key")
	require.Equal(t, "secret", string(plaintext))
	require.Equal(t, string(orgencryption.ConfigStateSwitching), ti.config(t).State, "the refusal does not suspend the organization")
}

func TestNewProvisioner_RefusesOwnIdentityKeys(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	keys := ti.fixture.Keys
	keys.OpenManagedKeysAsOwnIdentity = true
	identity := gcpauth.NewIdentity(gcpauth.NewStubResolver())

	_, err := orgencryption.NewProvisioner(testenv.NewLogger(t), ti.conn, identity, ti.fixture.KMS.Clients, ti.fixture.KMS.ProvisioningClients, audit.NewLogger(), ti.fixture.Service, orgencryption.ProvisionerConfig{
		Keys:                keys,
		SwitchGracePeriod:   0,
		ManagedKeyRetention: 0,
	})
	require.Error(t, err)
}
