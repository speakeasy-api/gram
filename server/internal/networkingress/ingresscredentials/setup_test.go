package ingresscredentials_test

import (
	"context"
	"log"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/k8s"
	"github.com/speakeasy-api/gram/server/internal/networkingress/ingresscredentials"
	"github.com/speakeasy-api/gram/server/internal/networkingress/repo"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	orgencryptionrepo "github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true})
	if err != nil {
		log.Fatalf("launch test infrastructure: %v", err)
		os.Exit(1)
	}

	infra = res

	code := m.Run()

	if err := cleanup(); err != nil {
		log.Fatalf("cleanup test infrastructure: %v", err)
		os.Exit(1)
	}

	os.Exit(code)
}

type testInstance struct {
	conn        *pgxpool.Pool
	orgID       string
	fixture     *orgencryptiontest.Fixture
	platform    *encryption.Client
	transitions *orgencryption.Transitions
	cipher      *orgencryption.Cipher
	credentials *ingresscredentials.Credentials
}

func newTestInstance(t *testing.T) *testInstance {
	t.Helper()

	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	orgID := createOrganization(t, conn)

	fixture := orgencryptiontest.New(t, conn)
	platform := testenv.NewEncryptionClient(t)
	transitions := orgencryption.NewTransitions(testenv.NewLogger(t), conn, audit.NewLogger(), fixture.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: time.Millisecond})
	cipher := orgencryption.NewCipher(testenv.NewLogger(t), platform, fixture.Service, transitions).
		WithFirstWriteProvisioner(orgencryption.NewFirstWriteProvisioner(testenv.NewLogger(t), fixture.Provisioner, transitions, testenv.NewMeterProvider(t)))

	return &testInstance{
		conn:        conn,
		orgID:       orgID,
		fixture:     fixture,
		platform:    platform,
		transitions: transitions,
		cipher:      cipher,
		credentials: ingresscredentials.New(testenv.NewLogger(t), cipher),
	}
}

// createOrganization creates an organization and returns its ID.
func createOrganization(t *testing.T, conn *pgxpool.Pool) string {
	t.Helper()

	orgID := "org_" + uuid.NewString()
	_, err := orgrepo.New(conn).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Ingress Credentials Test Org",
		Slug:        "ingress-credentials-" + uuid.NewString(),
		WorkosID:    conv.ToPGText(orgID),
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)

	return orgID
}

// createOrganization creates another organization and returns its ID.
func (ti *testInstance) createOrganization(t *testing.T) string {
	t.Helper()

	return createOrganization(t, ti.conn)
}

// createIngress creates an ingress for the test organization with no
// credentials.
func (ti *testInstance) createIngress(t *testing.T) repo.NetworkIngress {
	t.Helper()

	id := uuid.New()
	names, err := k8s.NewNetworkIngressResourceNames(id)
	require.NoError(t, err)
	resources, err := names.Marshal()
	require.NoError(t, err)

	row, err := repo.New(ti.conn).CreateNetworkIngress(t.Context(), repo.CreateNetworkIngressParams{
		ID: id, OrganizationID: ti.orgID, Provider: "tailscale", Hostname: "private-" + uuid.NewString()[:8],
		EndpointNamespaceKind: "platform", CustomDomainID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Enabled: true, IdentityRequired: false,
		AttestorNamespace: names.Namespace, AttestorServiceAccount: names.AttestorServiceAccount, ProviderResources: resources,
		Runtime: pgtype.Text{String: "gateway", Valid: true},
	})
	require.NoError(t, err)

	return row
}

// stored reads the ingress row back from the database.
func (ti *testInstance) stored(t *testing.T, id uuid.UUID) repo.NetworkIngress {
	t.Helper()

	row, err := repo.New(ti.conn).GetNetworkIngressByID(t.Context(), repo.GetNetworkIngressByIDParams{ID: id, OrganizationID: ti.orgID})
	require.NoError(t, err)

	return row
}

// withoutFirstWriteProvisioner returns Credentials over a cipher with
// organization encryption but no FirstWriteProvisioner, so nothing creates
// the organization's key on its first write.
func (ti *testInstance) withoutFirstWriteProvisioner(t *testing.T) *ingresscredentials.Credentials {
	t.Helper()

	return ingresscredentials.New(testenv.NewLogger(t), orgencryption.NewCipher(testenv.NewLogger(t), ti.platform, ti.fixture.Service, ti.transitions))
}

// withoutOrganizationEncryption returns Credentials of a process without
// organization encryption.
func (ti *testInstance) withoutOrganizationEncryption(t *testing.T) *ingresscredentials.Credentials {
	t.Helper()

	return ingresscredentials.New(testenv.NewLogger(t), orgencryption.NewCipher(testenv.NewLogger(t), ti.platform, nil, ti.transitions))
}

// requireKeyAndOrgKMS asserts the test organization has a data key for the
// credentials and an org_kms transition row for them.
func (ti *testInstance) requireKeyAndOrgKMS(t *testing.T) {
	t.Helper()

	q := orgencryptionrepo.New(ti.conn)
	_, err := q.GetActiveDataEncryptionKey(t.Context(), orgencryptionrepo.GetActiveDataEncryptionKeyParams{OrganizationID: ti.orgID, UseCase: string(ingresscredentials.UseCase)})
	require.NoError(t, err, "the organization's data key exists")

	row, err := q.GetEncryptionTransition(t.Context(), orgencryptionrepo.GetEncryptionTransitionParams{OrganizationID: ti.orgID, UseCase: string(ingresscredentials.UseCase)})
	require.NoError(t, err)
	require.Equal(t, string(orgencryption.TransitionStateOrgKMS), row.State)
}
