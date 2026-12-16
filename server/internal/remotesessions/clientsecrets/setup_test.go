package clientsecrets_test

import (
	"context"
	"log"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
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
	conn      *pgxpool.Pool
	orgID     string
	projectID uuid.UUID
	issuerID  uuid.UUID
	fixture   *orgencryptiontest.Fixture
	platform  *encryption.Client
	secrets   *clientsecrets.Secrets
}

func newTestInstance(t *testing.T) *testInstance {
	t.Helper()

	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	orgID := "org_" + uuid.NewString()
	_, err = orgrepo.New(conn).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Client Secrets Test Org",
		Slug:        "client-secrets-" + uuid.NewString(),
		WorkosID:    conv.ToPGText(orgID),
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)

	project, err := projectsrepo.New(conn).CreateProject(t.Context(), projectsrepo.CreateProjectParams{
		Name:           "Client Secrets Test Project",
		Slug:           "client-secrets-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)

	issuer, err := repo.New(conn).CreateRemoteSessionIssuer(t.Context(), repo.CreateRemoteSessionIssuerParams{
		ProjectID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Slug:      "client-secrets-" + uuid.NewString()[:8],
		Issuer:    "https://issuer.example.test/" + uuid.NewString(),

		ScopesSupported:                           []string{},
		GrantTypesSupported:                       []string{},
		AuthorizationGrantProfilesSupported:       []string{},
		ResponseTypesSupported:                    []string{},
		TokenEndpointAuthMethodsSupported:         []string{},
		CodeChallengeMethodsSupported:             []string{},
		IntrospectionEndpointAuthMethodsSupported: []string{},
		IDTokenSigningAlgValuesSupported:          []string{},
		ClaimsSupported:                           []string{},
	})
	require.NoError(t, err)

	platform := testenv.NewEncryptionClient(t)

	return &testInstance{
		conn:      conn,
		orgID:     orgID,
		projectID: project.ID,
		issuerID:  issuer.ID,
		fixture:   orgencryptiontest.Shared(t, conn),
		platform:  platform,
		secrets:   clientsecrets.New(testenv.NewLogger(t), orgencryptiontest.Cipher(t, conn, platform), platform),
	}
}

// createClient creates a client with no secret, owned by owner.
func (ti *testInstance) createClient(t *testing.T, owner clientsecrets.Owner) repo.RemoteSessionClient {
	t.Helper()

	client, err := repo.New(ti.conn).CreateRemoteSessionClient(t.Context(), repo.CreateRemoteSessionClientParams{
		ProjectID:               owner.ProjectID,
		OrganizationID:          owner.OrganizationID,
		RemoteSessionIssuerID:   ti.issuerID,
		ClientID:                "client-" + uuid.NewString(),
		TokenEndpointAuthMethod: conv.ToPGText("client_secret_basic"),
	})
	require.NoError(t, err)

	return client
}

// projectOwner owns a client through the test project and its organization.
func (ti *testInstance) projectOwner() clientsecrets.Owner {
	return clientsecrets.OwnerOf(conv.ToPGText(ti.orgID), uuid.NullUUID{UUID: ti.projectID, Valid: true})
}

// organizationOwner owns a client through the test organization alone.
func (ti *testInstance) organizationOwner() clientsecrets.Owner {
	return clientsecrets.OwnerOf(conv.ToPGText(ti.orgID), uuid.NullUUID{UUID: uuid.Nil, Valid: false})
}

// globalOwner owns a client through neither an organization nor a project.
func globalOwner() clientsecrets.Owner {
	return clientsecrets.OwnerOf(pgtype.Text{String: "", Valid: false}, uuid.NullUUID{UUID: uuid.Nil, Valid: false})
}

// unattributedOwner owns a client through the test project without its
// organization.
func (ti *testInstance) unattributedOwner() clientsecrets.Owner {
	return clientsecrets.OwnerOf(pgtype.Text{String: "", Valid: false}, uuid.NullUUID{UUID: ti.projectID, Valid: true})
}

// createOrganization creates another organization and returns its id.
func (ti *testInstance) createOrganization(t *testing.T) string {
	t.Helper()

	orgID := "org_" + uuid.NewString()
	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Client Secrets Other Org",
		Slug:        "client-secrets-" + uuid.NewString(),
		WorkosID:    conv.ToPGText(orgID),
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)

	return orgID
}

// requireNoSecret asserts the client stores no secret in either column.
func (ti *testInstance) requireNoSecret(t *testing.T, clientID uuid.UUID) {
	t.Helper()

	stored := ti.stored(t, clientID)
	require.False(t, stored.ClientSecretEncrypted.Valid, "no platform-key copy is stored")
	require.False(t, stored.ClientSecretOrgEncrypted.Valid, "no organization-key copy is stored")
}

// stored reads the client's copies and revision back from the database.
func (ti *testInstance) stored(t *testing.T, clientID uuid.UUID) repo.RemoteSessionClient {
	t.Helper()

	client, err := repo.New(ti.conn).GetRemoteSessionClientRowFixture(t.Context(), clientID)
	require.NoError(t, err)

	return client
}
