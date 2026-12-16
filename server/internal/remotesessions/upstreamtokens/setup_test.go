package upstreamtokens_test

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

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens/upstreamtokenstest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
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
	conn              *pgxpool.Pool
	orgID             string
	projectID         uuid.UUID
	remoteIssuerID    uuid.UUID
	userSessionIssuer uuid.UUID
	fixture           *orgencryptiontest.Fixture
	platform          *encryption.Client
	tokens            *upstreamtokens.Tokens
}

func newTestInstance(t *testing.T) *testInstance {
	t.Helper()

	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	orgID := "org_" + uuid.NewString()
	_, err = orgrepo.New(conn).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Session Tokens Test Org",
		Slug:        "session-tokens-" + uuid.NewString(),
		WorkosID:    conv.ToPGText(orgID),
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)

	project, err := projectsrepo.New(conn).CreateProject(t.Context(), projectsrepo.CreateProjectParams{
		Name:           "Session Tokens Test Project",
		Slug:           "session-tokens-" + uuid.NewString()[:8],
		OrganizationID: orgID,
	})
	require.NoError(t, err)

	remoteIssuer, err := repo.New(conn).CreateRemoteSessionIssuer(t.Context(), repo.CreateRemoteSessionIssuerParams{
		ProjectID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Slug:      "session-tokens-" + uuid.NewString()[:8],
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

	userSessionIssuer, err := usersessionsrepo.New(conn).CreateUserSessionIssuer(t.Context(), usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          project.ID,
		Slug:               "session-tokens-" + uuid.NewString()[:8],
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: int64(time.Hour / time.Microsecond), Days: 0, Months: 0, Valid: true},
	})
	require.NoError(t, err)

	platform := testenv.NewEncryptionClient(t)

	return &testInstance{
		conn:              conn,
		orgID:             orgID,
		projectID:         project.ID,
		remoteIssuerID:    remoteIssuer.ID,
		userSessionIssuer: userSessionIssuer.ID,
		fixture:           orgencryptiontest.Shared(t, conn),
		platform:          platform,
		tokens:            upstreamtokenstest.New(t, conn, platform),
	}
}

// org is the test organization as a row's organization_id.
func (ti *testInstance) org() pgtype.Text {
	return conv.ToPGText(ti.orgID)
}

// nullText is a NULL column value.
func nullText() pgtype.Text {
	return pgtype.Text{String: "", Valid: false}
}

// createClient creates a client in the test project.
func (ti *testInstance) createClient(t *testing.T) repo.RemoteSessionClient {
	t.Helper()

	client, err := repo.New(ti.conn).CreateRemoteSessionClient(t.Context(), repo.CreateRemoteSessionClientParams{
		ProjectID:               uuid.NullUUID{UUID: ti.projectID, Valid: true},
		OrganizationID:          ti.org(),
		RemoteSessionIssuerID:   ti.remoteIssuerID,
		ClientID:                "client-" + uuid.NewString(),
		TokenEndpointAuthMethod: conv.ToPGText("none"),
	})
	require.NoError(t, err)

	return client
}

// createSession creates a session with no tokens under a new client of the
// test project, so its organization is the test organization.
func (ti *testInstance) createSession(t *testing.T) repo.RemoteSession {
	t.Helper()

	session, err := repo.New(ti.conn).CreateRemoteSessionFixture(t.Context(), repo.CreateRemoteSessionFixtureParams{
		SubjectUrn:            urn.NewUserSubject("user_" + uuid.NewString()),
		UserSessionIssuerID:   ti.userSessionIssuer,
		RemoteSessionClientID: ti.createClient(t).ID,
	})
	require.NoError(t, err)
	require.Equal(t, ti.org(), session.OrganizationID)

	return session
}

// createUnattributedSession creates a session with no tokens under a global
// client, which belongs to no organization, so the session has none either.
func (ti *testInstance) createUnattributedSession(t *testing.T) repo.RemoteSession {
	t.Helper()

	client, err := repo.New(ti.conn).CreateRemoteSessionClient(t.Context(), repo.CreateRemoteSessionClientParams{
		ProjectID:               uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		OrganizationID:          nullText(),
		RemoteSessionIssuerID:   ti.remoteIssuerID,
		ClientID:                "client-" + uuid.NewString(),
		TokenEndpointAuthMethod: conv.ToPGText("none"),
	})
	require.NoError(t, err)

	session, err := repo.New(ti.conn).CreateRemoteSessionFixture(t.Context(), repo.CreateRemoteSessionFixtureParams{
		SubjectUrn:            urn.NewUserSubject("user_" + uuid.NewString()),
		UserSessionIssuerID:   ti.userSessionIssuer,
		RemoteSessionClientID: client.ID,
	})
	require.NoError(t, err)
	require.False(t, session.OrganizationID.Valid)

	return session
}

// createTrustedIssuerSession creates a trusted issuer session of the test
// organization with no values.
func (ti *testInstance) createTrustedIssuerSession(t *testing.T) repo.TrustedIssuerSession {
	t.Helper()

	session, err := repo.New(ti.conn).CreateTrustedIssuerSessionFixture(t.Context(), repo.CreateTrustedIssuerSessionFixtureParams{
		OrganizationID:        ti.orgID,
		RemoteSessionClientID: ti.createClient(t).ID,
		SubjectUrn:            "user:" + uuid.NewString(),
	})
	require.NoError(t, err)

	return session
}

// plantEMACredential plants an EMA credential slot with no access token,
// written at updatedAt. A slot without organization_id has no project either.
func (ti *testInstance) plantEMACredential(t *testing.T, organizationID pgtype.Text, retired bool, updatedAt time.Time) uuid.UUID {
	t.Helper()

	id, err := repo.New(ti.conn).PlantEMACredentialFixture(t.Context(), repo.PlantEMACredentialFixtureParams{
		OrganizationID:          organizationID,
		ProjectID:               uuid.NullUUID{UUID: ti.projectID, Valid: organizationID.Valid},
		UserSessionIssuerID:     uuid.NullUUID{UUID: ti.userSessionIssuer, Valid: true},
		RemoteSessionIssuerID:   uuid.NullUUID{UUID: ti.remoteIssuerID, Valid: true},
		RemoteSessionClientID:   uuid.NullUUID{UUID: ti.createClient(t).ID, Valid: true},
		Resource:                "https://resource.example.test",
		SubjectUrn:              urn.NewUserSubject("user_" + uuid.NewString()).String(),
		BindingGeneration:       pgtype.Int8{Int64: 0, Valid: false},
		EmaProvider:             "external",
		InternalSessionIssuerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TrustedIssuerSessionID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Retired:                 retired,
		UpdatedAt:               pgtype.Timestamptz{Time: updatedAt, InfinityModifier: pgtype.Finite, Valid: true},
	})
	require.NoError(t, err)

	return id
}

// createOrganization creates another organization and returns its id.
func (ti *testInstance) createOrganization(t *testing.T) string {
	t.Helper()

	orgID := "org_" + uuid.NewString()
	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Session Tokens Other Org",
		Slug:        "session-tokens-" + uuid.NewString(),
		WorkosID:    conv.ToPGText(orgID),
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)

	return orgID
}

// stored reads the session row back from the database.
func (ti *testInstance) stored(t *testing.T, sessionID uuid.UUID) repo.RemoteSession {
	t.Helper()

	session, err := repo.New(ti.conn).GetRemoteSessionRowFixture(t.Context(), sessionID)
	require.NoError(t, err)

	return session
}

// open opens a session's stored access and refresh tokens.
func (ti *testInstance) open(t *testing.T, session repo.RemoteSession) (string, string) {
	t.Helper()

	access, err := ti.tokens.Open(t.Context(), ti.conn, session.OrganizationID, upstreamtokens.RemoteSessionAccessToken, upstreamtokens.Stored(session.AccessTokenOrgEncrypted))
	require.NoError(t, err)

	refresh, err := ti.tokens.Open(t.Context(), ti.conn, session.OrganizationID, upstreamtokens.RemoteSessionRefreshToken, upstreamtokens.Stored(session.RefreshTokenOrgEncrypted))
	require.NoError(t, err)

	return access, refresh
}

// requireSealedUnderTheOrganizationKey asserts a stored value is an
// organization-key ciphertext, which the platform key cannot open.
func (ti *testInstance) requireSealedUnderTheOrganizationKey(t *testing.T, stored pgtype.Text) {
	t.Helper()

	require.True(t, stored.Valid)
	_, err := ti.platform.Decrypt(stored.String)
	require.Error(t, err, "the value is not sealed under the platform key")
}
