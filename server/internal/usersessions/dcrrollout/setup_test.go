package dcrrollout_test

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

	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: false, ClickHouse: false})
	if err != nil {
		log.Fatalf("launch test infrastructure: %v", err)
	}
	infra = res

	code := m.Run()
	if err := cleanup(); err != nil {
		log.Fatalf("cleanup test infrastructure: %v", err)
	}
	os.Exit(code)
}

const (
	coveredURL = "https://covered.example.test/client.json"
	customURL  = "https://custom.example.test/client.json"
)

// testCatalog has a product with an enabled document, one whose only document
// is disabled, and one with no document.
func testCatalog() *aivendors.Snapshot {
	return aivendors.NewSnapshot([]aivendors.Product{
		{ID: "covered", VendorKey: "covered", DisplayName: "Covered Agent", ClientInfoNames: []string{"Covered Agent"}, Documents: []aivendors.Document{{URL: coveredURL, DisplayName: "Covered Agent", Enabled: true}}},
		{ID: "custom", VendorKey: "custom", DisplayName: "Custom Agent", ClientInfoNames: []string{"Custom Agent"}, Documents: []aivendors.Document{{URL: customURL, DisplayName: "Custom Agent", Enabled: false}}},
		{ID: "uncatalogued", VendorKey: "uncatalogued", DisplayName: "Uncatalogued Agent", ClientInfoNames: []string{"Uncatalogued Agent"}},
	})
}

// fixture is one organization with one project in an isolated database.
type fixture struct {
	conn           *pgxpool.Pool
	organizationID string
	projectID      uuid.UUID
	now            time.Time
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	conn, err := infra.CloneTestDatabase(t, "dcrrollout")
	require.NoError(t, err)
	organizationID := createOrganization(t, conn)
	return fixture{conn: conn, organizationID: organizationID, projectID: createProject(t, conn, organizationID), now: nowMicros()}
}

func createOrganization(t *testing.T, conn *pgxpool.Pool) string {
	t.Helper()
	organizationID := uuid.NewString()
	err := testrepo.New(conn).CreateOrganizationMetadataFixture(t.Context(), testrepo.CreateOrganizationMetadataFixtureParams{
		ID:                 organizationID,
		Name:               "DCR Rollout Target",
		Slug:               organizationID,
		GramAccountType:    "enterprise",
		WorkosID:           conv.PtrToPGText(nil),
		FreeTrialStartedAt: conv.ToPGTimestamptz(time.Now().UTC()),
		FreeTrialEndsAt:    conv.ToPGTimestamptz(time.Now().UTC().Add(14 * 24 * time.Hour)),
		DisabledAt:         conv.PtrToPGTimestamptz(nil),
	})
	require.NoError(t, err)
	return organizationID
}

func createProject(t *testing.T, conn *pgxpool.Pool, organizationID string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := testrepo.New(conn).CreateProjectFixture(t.Context(), testrepo.CreateProjectFixtureParams{ID: id, Name: "Project " + id.String()[:8], Slug: "project-" + id.String()[:8], OrganizationID: organizationID})
	require.NoError(t, err)
	return id
}

func (f fixture) projectIssuer(t *testing.T, projectID uuid.UUID, slug string) uuid.UUID {
	t.Helper()
	issuer, err := repo.New(f.conn).CreateUserSessionIssuer(t.Context(), repo.CreateUserSessionIssuerParams{
		ProjectID:          projectID,
		OrganizationID:     conv.ToPGText(f.organizationID),
		Slug:               slug,
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: (24 * time.Hour).Microseconds(), Valid: true},
	})
	require.NoError(t, err)
	return issuer.ID
}

func (f fixture) organizationIssuer(t *testing.T, slug string) uuid.UUID {
	t.Helper()
	id, err := testrepo.New(f.conn).InsertOrganizationTierUserSessionIssuerFixture(t.Context(), testrepo.InsertOrganizationTierUserSessionIssuerFixtureParams{
		OrganizationID:     conv.ToPGText(f.organizationID),
		Slug:               slug,
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: (24 * time.Hour).Microseconds(), Valid: true},
	})
	require.NoError(t, err)
	return id
}

func (f fixture) setDCRMode(t *testing.T, issuerID uuid.UUID, mode pgtype.Text) {
	t.Helper()
	require.NoError(t, testrepo.New(f.conn).SetUserSessionIssuerDCRAdmissionMode(t.Context(), testrepo.SetUserSessionIssuerDCRAdmissionModeParams{DynamicClientRegistrationAdmissionMode: mode, ID: issuerID}))
}

func (f fixture) setCIMDMode(t *testing.T, issuerID, projectID uuid.UUID, mode string) {
	t.Helper()
	require.NoError(t, testrepo.New(f.conn).SetUserSessionIssuerCIMDAdmissionMode(t.Context(), testrepo.SetUserSessionIssuerCIMDAdmissionModeParams{ClientIDMetadataAdmissionMode: conv.ToPGText(mode), ID: issuerID, ProjectID: projectID}))
}

// client registers a client the way /register does.
func (f fixture) client(t *testing.T, issuerID uuid.UUID, name string) uuid.UUID {
	t.Helper()
	return f.clientWithID(t, issuerID, "client_"+uuid.NewString(), name)
}

func (f fixture) clientWithID(t *testing.T, issuerID uuid.UUID, clientID, name string) uuid.UUID {
	t.Helper()
	client, err := repo.New(f.conn).CreateUserSessionClient(t.Context(), repo.CreateUserSessionClientParams{
		ClientID:                clientID,
		ClientName:              name,
		RedirectUris:            []string{"https://client.example.test/callback"},
		TokenEndpointAuthMethod: oauthwire.AuthMethodNone,
		UserSessionIssuerID:     issuerID,
	})
	require.NoError(t, err)
	return client.ID
}

// operatorClient creates a client with the audit entry the management API's
// operator create path writes.
func (f fixture) operatorClient(t *testing.T, issuerID, projectID uuid.UUID, name string) uuid.UUID {
	t.Helper()
	id := f.client(t, issuerID, name)
	require.NoError(t, audit.NewLogger().LogUserSessionClientCreate(t.Context(), f.conn, audit.LogUserSessionClientCreateEvent{
		OrganizationID:       f.organizationID,
		ProjectID:            projectID,
		Actor:                urn.NewPrincipal(urn.PrincipalTypeUser, "operator"),
		UserSessionClientURN: urn.NewUserSessionClient(id),
		ClientID:             "client_operator",
		ClientName:           name,
	}))
	return id
}

func (f fixture) cimdClient(t *testing.T, issuerID uuid.UUID, url, name string) uuid.UUID {
	t.Helper()
	client, err := repo.New(f.conn).UpsertUserSessionClientFromCIMD(t.Context(), repo.UpsertUserSessionClientFromCIMDParams{
		UserSessionIssuerID:     issuerID,
		ClientID:                url,
		ClientName:              name,
		RedirectUris:            []string{"https://client.example.test/callback"},
		CacheTtlSeconds:         60,
		TokenEndpointAuthMethod: oauthwire.AuthMethodNone,
	})
	require.NoError(t, err)
	return client.ID
}

func (f fixture) inspectClient(t *testing.T, issuerID uuid.UUID) uuid.UUID {
	t.Helper()
	return f.clientWithID(t, issuerID, usersessions.DashboardInspectClientID, "Speakeasy Dashboard Inspect")
}

func (f fixture) customCIMDURL(t *testing.T, issuerID, projectID uuid.UUID, url string) {
	t.Helper()
	_, err := repo.New(f.conn).CreateUserSessionIssuerCimdClient(t.Context(), repo.CreateUserSessionIssuerCimdClientParams{ClientIDMetadataUri: url, UserSessionIssuerID: issuerID, ProjectID: projectID})
	require.NoError(t, err)
}

// registeredAt backdates a client's registration and, when deleted, deletes it.
func (f fixture) registeredAt(t *testing.T, clientID uuid.UUID, at time.Time, deleted bool) {
	t.Helper()
	deletedAt := conv.PtrToPGTimestamptz(nil)
	if deleted {
		deletedAt = conv.ToPGTimestamptz(at)
	}
	require.NoError(t, testrepo.New(f.conn).SetUserSessionClientIssuedAtFixture(t.Context(), testrepo.SetUserSessionClientIssuedAtFixtureParams{IssuedAt: conv.ToPGTimestamptz(at), DeletedAt: deletedAt, ID: clientID}))
}

// session gives a client a session created at createdAt and, when usedAt is
// set, last used then.
func (f fixture) session(t *testing.T, clientID uuid.UUID, createdAt time.Time, usedAt *time.Time) {
	t.Helper()
	q := testrepo.New(f.conn)
	id, err := q.InsertUserSessionForClientFixture(t.Context(), testrepo.InsertUserSessionForClientFixtureParams{CreatedAt: conv.ToPGTimestamptz(createdAt), UserSessionClientID: clientID})
	require.NoError(t, err)
	if usedAt != nil {
		require.NoError(t, q.SetUserSessionLastUsedAtFixture(t.Context(), testrepo.SetUserSessionLastUsedAtFixtureParams{LastUsedAt: conv.ToPGTimestamptz(*usedAt), ID: id}))
	}
}

// nowMicros is the current time at Postgres timestamp precision, so a stored
// fixture time reads back equal on clocks finer than a microsecond.
func nowMicros() time.Time {
	return time.Now().UTC().Truncate(time.Microsecond)
}

func daysAgo(now time.Time, days int) time.Time {
	return now.Add(-time.Duration(days) * 24 * time.Hour)
}

func softDeleteProject(t *testing.T, f fixture, projectID uuid.UUID) {
	t.Helper()
	_, err := testrepo.New(f.conn).SoftDeleteAttachmentProjectFixture(t.Context(), projectID)
	require.NoError(t, err)
}
