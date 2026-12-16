// Package orgencryptiontest builds organization encryption against the local
// KMS stand-in, for tests in this package and in consumers.
package orgencryptiontest

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	extcredrepo "github.com/speakeasy-api/gram/server/internal/externalcredentials/repo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/gcp/gcpauth"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/gcp/gcpkms"
)

// KeyRing is the Speakeasy-owned ring fixture managed KEKs are minted in.
const KeyRing = "projects/gram-stub/locations/global/keyRings/org-encryption"

// CustomerKeyRing is the ring fixture customer KEKs live in.
const CustomerKeyRing = "projects/customer-stub/locations/global/keyRings/customer"

// PlatformServiceAccount is the platform credential's target, in the stub
// resolver's own project so screening accepts it.
func PlatformServiceAccount() string {
	_, domain, _ := strings.Cut(gcpauth.StubResolverPrincipal, "@")
	return "org-encryption@" + domain
}

// KMS is the local stand-in every fixture client shares, with a count of
// decrypt calls so tests can prove the DEK cache works.
type KMS struct {
	*gcpkms.LocalEncryptionClient

	mu       sync.Mutex
	decrypts int
}

// Decrypts counts Decrypt calls made through the fixture.
func (k *KMS) Decrypts() int {
	k.mu.Lock()
	defer k.mu.Unlock()

	return k.decrypts
}

// Decrypt counts the call and delegates to the stand-in.
func (k *KMS) Decrypt(ctx context.Context, keyName string, ciphertext, aad []byte) ([]byte, error) {
	k.mu.Lock()
	k.decrypts++
	k.mu.Unlock()

	return k.LocalEncryptionClient.Decrypt(ctx, keyName, ciphertext, aad) //nolint:wrapcheck // the fixture is transparent
}

// Clients is the EncryptionClientFactory over the shared stand-in.
func (k *KMS) Clients(_ context.Context, _ oauth2.TokenSource) (gcpkms.EncryptionClient, error) {
	return k, nil
}

// ProvisioningClients is the EncryptionProvisioningClientFactory over the
// shared stand-in.
func (k *KMS) ProvisioningClients(_ context.Context, _ oauth2.TokenSource) (gcpkms.EncryptionProvisioningClient, error) {
	return k, nil
}

// Fixture is organization encryption wired over one test database.
type Fixture struct {
	// Service encrypts and decrypts.
	Service *orgencryption.Service

	// Provisioner manages keys; it drops Service's caches after each change.
	Provisioner *orgencryption.Provisioner

	// KMS is the local stand-in behind both.
	KMS *KMS

	// Keys is the configuration both were built with.
	Keys orgencryption.KeyConfig
}

// New wires a Service and Provisioner over conn, creating the platform
// credential they depend on.
func New(t *testing.T, conn *pgxpool.Pool) *Fixture {
	t.Helper()

	return NewWithConfig(t, conn, orgencryption.ProvisionerConfig{
		Keys:                orgencryption.KeyConfig{KeyRing: "", PlatformCredentialID: uuid.Nil, PlatformServiceAccount: "", OpenManagedKeysAsOwnIdentity: false},
		SwitchGracePeriod:   0,
		ManagedKeyRetention: 0,
	})
}

// shared holds the fixture each test database's helpers share, so values one
// helper seals another can open.
var shared = struct {
	mu       sync.Mutex
	fixtures map[*pgxpool.Pool]*sharedFixture
}{mu: sync.Mutex{}, fixtures: make(map[*pgxpool.Pool]*sharedFixture)}

// sharedFixture is one database's shared fixture.
type sharedFixture struct {
	// once creates the fixture outside shared.mu, so parallel tests do not
	// wait on each other's database setup.
	once sync.Once

	fixture *Fixture
}

// Shared returns the fixture for conn, creating it on first use. Every
// helper that seals or opens organization-key values over conn in a test
// shares it: fixtures do not share their KMS stand-in, so a value one
// fixture sealed does not open under another. The fixture lives as long as the
// test process, because parallel subtests share conn and the one that created
// the fixture can finish first.
func Shared(t *testing.T, conn *pgxpool.Pool) *Fixture {
	t.Helper()

	shared.mu.Lock()
	entry, ok := shared.fixtures[conn]
	if !ok {
		entry = &sharedFixture{once: sync.Once{}, fixture: nil}
		shared.fixtures[conn] = entry
	}
	shared.mu.Unlock()

	entry.once.Do(func() { entry.fixture = New(t, conn) })
	require.NotNil(t, entry.fixture, "the shared fixture failed to build")

	return entry.fixture
}

// Cipher builds a cipher over conn's shared fixture that creates an
// organization's key on its first write of a use case that provisions on
// first write, as a process with organization encryption does.
func Cipher(t *testing.T, conn *pgxpool.Pool, platform *encryption.Client) *orgencryption.Cipher {
	t.Helper()

	fixture := Shared(t, conn)
	transitions := orgencryption.NewTransitions(testenv.NewLogger(t), conn, audit.NewLogger(), fixture.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: 0})

	return orgencryption.NewCipher(testenv.NewLogger(t), platform, fixture.Service, transitions).
		WithFirstWriteProvisioner(orgencryption.NewFirstWriteProvisioner(testenv.NewLogger(t), fixture.Provisioner, transitions, testenv.NewMeterProvider(t)))
}

// NewWithConfig is New with provisioner settings; Keys is filled in.
func NewWithConfig(t *testing.T, conn *pgxpool.Pool, cfg orgencryption.ProvisionerConfig) *Fixture {
	t.Helper()

	local, err := gcpkms.NewLocalEncryptionClient()
	require.NoError(t, err)
	kms := &KMS{LocalEncryptionClient: local, mu: sync.Mutex{}, decrypts: 0}

	cfg.Keys = orgencryption.KeyConfig{
		KeyRing:                      KeyRing,
		PlatformCredentialID:         CreatePlatformCredential(t, conn),
		PlatformServiceAccount:       PlatformServiceAccount(),
		OpenManagedKeysAsOwnIdentity: false,
	}

	identity := gcpauth.NewIdentity(gcpauth.NewStubResolver())

	service, err := orgencryption.NewService(testenv.NewLogger(t), conn, identity, kms.Clients, cfg.Keys)
	require.NoError(t, err)

	provisioner, err := orgencryption.NewProvisioner(testenv.NewLogger(t), conn, identity, kms.Clients, kms.ProvisioningClients, audit.NewLogger(), service, cfg)
	require.NoError(t, err)

	return &Fixture{Service: service, Provisioner: provisioner, KMS: kms, Keys: cfg.Keys}
}

// CreatePlatformCredential writes the platform-tier gcp_iam credential managed
// KEKs are reached with and returns its id.
func CreatePlatformCredential(t *testing.T, conn *pgxpool.Pool) uuid.UUID {
	t.Helper()

	return createGcpIamCredential(t, conn, pgtype.Text{String: "", Valid: false}, PlatformServiceAccount(), true)
}

// CreateCustomerKey writes a customer-managed KEK for the organization, with a
// credential of its own, and returns the external key id.
func CreateCustomerKey(t *testing.T, conn *pgxpool.Pool, organizationID string, keyID string) uuid.UUID {
	t.Helper()

	// A customer's own service account, outside Speakeasy's project, so the
	// credential goes through ordinary screening rather than the own-project
	// exemption only the platform credential carries.
	credentialID := createGcpIamCredential(t, conn, conv.ToPGText(organizationID), "customer-kek@customer-stub.iam.gserviceaccount.com", false)

	q := repo.New(conn)
	key, err := q.CreateEncryptionExternalKey(t.Context(), repo.CreateEncryptionExternalKeyParams{
		OrganizationID:       conv.ToPGText(organizationID),
		ExternalCredentialID: credentialID,
		Algorithm:            gcpkms.SymmetricAlgorithm,
		Name:                 "customer key " + keyID,
	})
	require.NoError(t, err)

	_, err = q.CreateEncryptionGcpKmsKey(t.Context(), repo.CreateEncryptionGcpKmsKeyParams{
		ResourceName:   CustomerKeyName(keyID),
		ExternalKeyID:  key.ID,
		OrganizationID: organizationID,
	})
	require.NoError(t, err)

	return key.ID
}

// CustomerKeyName is the KMS resource name CreateCustomerKey records.
func CustomerKeyName(keyID string) string {
	return CustomerKeyRing + "/cryptoKeys/" + keyID
}

// createGcpIamCredential stores a GCP IAM credential. exempt sets the
// own-project exemption, which only the platform credential may carry.
func createGcpIamCredential(t *testing.T, conn *pgxpool.Pool, organizationID pgtype.Text, serviceAccount string, exempt bool) uuid.UUID {
	t.Helper()

	q := extcredrepo.New(conn)
	ec, err := q.CreateExternalCredential(t.Context(), extcredrepo.CreateExternalCredentialParams{
		OrganizationID: organizationID,
		Provider:       "gcp_iam",
		Name:           "org-encryption-" + uuid.NewString(),
	})
	require.NoError(t, err)

	_, err = q.CreateGcpIamCredential(t.Context(), extcredrepo.CreateGcpIamCredentialParams{
		ExternalCredentialID:      ec.ID,
		ImpersonateServiceAccount: conv.ToPGText(serviceAccount),
		WifPoolID:                 pgtype.Text{String: "", Valid: false},
		WifProviderID:             pgtype.Text{String: "", Valid: false},
		WifProjectNumber:          pgtype.Text{String: "", Valid: false},
		SkipProjectVerification:   exempt,
	})
	require.NoError(t, err)

	return ec.ID
}
