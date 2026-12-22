package authclientbackfill

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

const (
	secretValue  = "enc:v1:not-a-real-secret"
	rotatedValue = "enc:v1:rotated-not-a-real-secret"
)

func (f *fixture) source() uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	require.NoError(f.t, f.q.SeedRemoteMCPServerFixture(f.t.Context(), SeedRemoteMCPServerFixtureParams{ID: id, ProjectID: f.projectID, Url: "https://mcp.example.com/" + id.String()[:8]}))
	return id
}

func (f *fixture) serverOn(sourceID uuid.UUID) uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	require.NoError(f.t, f.q.SeedMCPServerFixture(f.t.Context(), SeedMCPServerFixtureParams{
		ID:                id,
		ProjectID:         f.projectID,
		Slug:              pgtype.Text{String: "s-" + id.String()[:8], Valid: true},
		RemoteMcpServerID: uuid.NullUUID{UUID: sourceID, Valid: true},
	}))
	return id
}

func (f *fixture) header(sourceID uuid.UUID, name string, secret bool, value, forwarded string) uuid.UUID {
	f.t.Helper()
	id, err := f.q.SeedRemoteHeaderFixture(f.t.Context(), SeedRemoteHeaderFixtureParams{
		RemoteMcpServerID:      sourceID,
		Name:                   name,
		IsSecret:               secret,
		Value:                  pgtype.Text{String: value, Valid: value != ""},
		ValueFromRequestHeader: pgtype.Text{String: forwarded, Valid: forwarded != ""},
	})
	require.NoError(f.t, err)
	return id
}

func (f *fixture) staticHeader(sourceID uuid.UUID, name string) uuid.UUID {
	return f.header(sourceID, name, true, secretValue, "")
}

func (f *fixture) summaries() []ListAuthClientSummariesFixtureRow {
	f.t.Helper()
	rows, err := f.q.ListAuthClientSummariesFixture(f.t.Context(), f.orgID)
	require.NoError(f.t, err)
	return rows
}

func (f *fixture) live(clientType string) []ListAuthClientSummariesFixtureRow {
	f.t.Helper()
	var out []ListAuthClientSummariesFixtureRow
	for _, c := range f.summaries() {
		if c.ClientType == clientType && !c.Deleted {
			out = append(out, c)
		}
	}
	return out
}

func (f *fixture) headers(clientID uuid.UUID) []ListAuthClientHeadersFixtureRow {
	f.t.Helper()
	rows, err := f.q.ListAuthClientHeadersFixture(f.t.Context(), clientID)
	require.NoError(f.t, err)
	return rows
}

func (f *fixture) userSessionIssuer() uuid.UUID {
	f.t.Helper()
	id := uuid.New()
	require.NoError(f.t, f.q.SeedUserSessionIssuerFixture(f.t.Context(), SeedUserSessionIssuerFixtureParams{
		ID:        id,
		ProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true},
		Slug:      "usi-" + id.String()[:8],
	}))
	return id
}

// emaClient seeds a confidential client and its issuer for an EMA upstream.
func (f *fixture) emaClient() (clientID, issuerID uuid.UUID) {
	f.t.Helper()
	ctx := f.t.Context()
	issuerID, clientID = uuid.New(), uuid.New()
	require.NoError(f.t, f.q.SeedRemoteSessionIssuerFixture(ctx, SeedRemoteSessionIssuerFixtureParams{
		ID:        issuerID,
		ProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true},
		Slug:      "rsi-" + issuerID.String()[:8],
		Issuer:    "https://auth.vendor.example.com/" + issuerID.String()[:8],
		Name:      pgtype.Text{String: "Vendor", Valid: true},
	}))
	require.NoError(f.t, f.q.SeedRemoteSessionClientFixture(ctx, SeedRemoteSessionClientFixtureParams{
		ID:                      clientID,
		ProjectID:               uuid.NullUUID{UUID: f.projectID, Valid: true},
		OrganizationID:          pgtype.Text{String: f.orgID, Valid: true},
		RemoteSessionIssuerID:   issuerID,
		ClientID:                "cid-" + clientID.String()[:8],
		CredentialOwner:         "self",
		TokenEndpointAuthMethod: pgtype.Text{String: "client_secret_basic", Valid: true},
	}))
	return clientID, issuerID
}

func (f *fixture) serverAt(url string, usi uuid.UUID) uuid.UUID {
	f.t.Helper()
	sourceID := uuid.New()
	require.NoError(f.t, f.q.SeedRemoteMCPServerFixture(f.t.Context(), SeedRemoteMCPServerFixtureParams{ID: sourceID, ProjectID: f.projectID, Url: url}))
	serverID := f.serverOn(sourceID)
	require.NoError(f.t, f.q.SetServerUserSessionIssuerFixture(f.t.Context(), SetServerUserSessionIssuerFixtureParams{UserSessionIssuerID: uuid.NullUUID{UUID: usi, Valid: true}, ID: serverID}))
	return serverID
}

func (f *fixture) binding(usi, issuerID, clientID uuid.UUID, resource string, scopes []string) uuid.UUID {
	f.t.Helper()
	id, err := f.q.SeedEMABindingFixture(f.t.Context(), SeedEMABindingFixtureParams{
		ProjectID:             f.projectID,
		OrganizationID:        f.orgID,
		UserSessionIssuerID:   usi,
		RemoteSessionIssuerID: issuerID,
		Resource:              resource,
		RemoteSessionClientID: uuid.NullUUID{UUID: clientID, Valid: true},
		RequestedScopes:       scopes,
	})
	require.NoError(f.t, err)
	return id
}

func results(report Report, kind Kind, outcome Outcome) []Result {
	var out []Result
	for _, r := range report.Results {
		if r.Kind == kind && r.Outcome == outcome {
			out = append(out, r)
		}
	}
	return out
}

// emaSourceAt is a remote source at url and one server on it the user
// session issuer signs in to.
func (f *fixture) emaSourceAt(url string, usi uuid.UUID) (sourceID, serverID uuid.UUID) {
	f.t.Helper()
	sourceID = uuid.New()
	require.NoError(f.t, f.q.SeedRemoteMCPServerFixture(f.t.Context(), SeedRemoteMCPServerFixtureParams{ID: sourceID, ProjectID: f.projectID, Url: url}))
	serverID = f.serverOn(sourceID)
	require.NoError(f.t, f.q.SetServerUserSessionIssuerFixture(f.t.Context(), SetServerUserSessionIssuerFixtureParams{UserSessionIssuerID: uuid.NullUUID{UUID: usi, Valid: true}, ID: serverID}))
	return sourceID, serverID
}

// Retiring an OAuth client whose association is gone retires its header
// copies with it, so none stays live on a client nothing reaches.
func TestRun_RetiredOAuthClientRetiresItsHeaderCopies(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	source := f.source()
	server := f.serverOn(source)
	association := f.associate(server, f.client("subject"))
	f.run(true)
	oauthID := f.live(TypeRemoteSession)[0].ID
	f.headerCopy(oauthID, "X-Api-Key")

	require.NoError(t, f.q.SoftDeleteAssociationFixture(t.Context(), association))
	report := f.run(true)
	require.Equal(t, 1, report.ClientsRetired)
	require.Empty(t, f.headers(oauthID), "the retired client's copies retire with it")
}

func TestRun_EMABindingsAcrossServersAreOneClient(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	usi, otherUSI := f.userSessionIssuer(), f.userSessionIssuer()
	clientID, issuerID := f.emaClient()
	resource := "https://mcp.vendor.example.com/mcp"
	first := f.serverAt(resource, usi)
	second := f.serverAt(resource, otherUSI)
	f.binding(usi, issuerID, clientID, resource, []string{"read", "write"})
	f.binding(otherUSI, issuerID, clientID, resource, []string{"write", "read"})

	dry := f.run(false)
	applied := f.run(true)
	require.Equal(t, dry.Outcomes, applied.Outcomes, "dry run matches apply")
	created := results(applied, KindEMA, OutcomeCreated)
	require.Len(t, created, 1)
	require.Len(t, created[0].BindingIDs, 2)

	ema := f.live(TypeEMA)
	require.Len(t, ema, 1, "bindings for one upstream become one client")
	details, err := f.q.GetEMAFixture(t.Context(), ema[0].ID)
	require.NoError(t, err)
	require.Equal(t, issuerID, details.RemoteSessionIssuerID)
	require.Equal(t, clientID, details.RemoteSessionClientID)
	require.Equal(t, resource, details.Resource)
	require.Equal(t, []string{"read", "write"}, details.RequestedScopes)
	require.Contains(t, f.links(first), ema[0].ID)
	require.Contains(t, f.links(second), ema[0].ID)
	for _, link := range results(applied, KindEMA, OutcomeAssociated) {
		require.Equal(t, f.projectID, link.ProjectID, "a link names its server's project")
	}

	again := f.run(true)
	require.Zero(t, again.ClientsWritten)
	require.Zero(t, again.LinksWritten)
}

func TestRun_EMABindingsThatDisagreeAreAmbiguous(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	clientID, issuerID := f.emaClient()
	resource := "https://mcp.vendor.example.com/mcp"

	usi, otherUSI := f.userSessionIssuer(), f.userSessionIssuer()
	f.serverAt(resource, usi)
	f.binding(usi, issuerID, clientID, resource, []string{"read"})
	f.binding(otherUSI, issuerID, clientID, resource, []string{"read", "write"})
	report := f.run(true)
	ambiguous := results(report, KindEMA, OutcomeAmbiguous)
	require.Len(t, ambiguous, 1)
	require.Equal(t, ReasonConflictingScopes, ambiguous[0].Reason)
	require.Len(t, ambiguous[0].BindingIDs, 2, "every binding in the group is listed")
	require.Empty(t, f.live(TypeEMA))
}

// A binding that starts to disagree decides nothing new, but the client
// already recorded for the group keeps serving with its links.
func TestRun_EMADisagreeingBindingKeepsTheRecordedClient(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	clientID, issuerID := f.emaClient()
	resource := "https://mcp.vendor.example.com/mcp"

	usi, otherUSI := f.userSessionIssuer(), f.userSessionIssuer()
	server := f.serverAt(resource, usi)
	f.binding(usi, issuerID, clientID, resource, []string{"read"})
	f.run(true)
	emaID := f.live(TypeEMA)[0].ID

	f.binding(otherUSI, issuerID, clientID, resource, []string{"read", "write"})
	report := f.run(true)
	require.Len(t, results(report, KindEMA, OutcomeAmbiguous), 1)
	require.Zero(t, report.ClientsRetired)
	require.Zero(t, report.LinksRetired)
	live := f.live(TypeEMA)
	require.Len(t, live, 1)
	require.Equal(t, emaID, live[0].ID)
	require.Contains(t, f.links(server), emaID)
}

// Scopes compare bytewise in Go and in the database, so a scope set whose
// order depends on letter case is recorded and then left unchanged.
func TestRun_EMAMixedCaseScopesAreRecorded(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	usi := f.userSessionIssuer()
	clientID, issuerID := f.emaClient()
	resource := "https://mcp.vendor.example.com/mcp"
	server := f.serverAt(resource, usi)
	f.binding(usi, issuerID, clientID, resource, []string{"offline_access", "User.Read", "files:read", "files.write"})

	applied := f.run(true)
	require.Len(t, results(applied, KindEMA, OutcomeCreated), 1)
	live := f.live(TypeEMA)
	require.Len(t, live, 1)
	require.Contains(t, f.links(server), live[0].ID)

	rerun := f.run(true)
	require.Empty(t, results(rerun, KindEMA, OutcomeUpdated))
	require.Empty(t, results(rerun, KindEMA, OutcomeSkippedRace))
}

func TestRun_EMAResourceVariantsStayDistinct(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	clientID, issuerID := f.emaClient()
	resource := "https://mcp.vendor.example.com/mcp"
	usi, otherUSI := f.userSessionIssuer(), f.userSessionIssuer()
	server := f.serverAt(resource, usi)
	otherServer := f.serverAt(resource+"/", otherUSI)
	f.binding(usi, issuerID, clientID, resource, []string{})
	f.binding(otherUSI, issuerID, clientID, resource+"/", []string{})

	report := f.run(true)
	require.Empty(t, results(report, KindEMA, OutcomeAmbiguous))
	require.Len(t, f.live(TypeEMA), 2)
	require.Equal(t, []uuid.UUID{EMAClientID(f.orgID, issuerID, clientID, resource)}, f.links(server))
	require.Equal(t, []uuid.UUID{EMAClientID(f.orgID, issuerID, clientID, resource+"/")}, f.links(otherServer))
}

func TestRun_EMABindingReachingNoServerIsNotMatched(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	usi := f.userSessionIssuer()
	clientID, issuerID := f.emaClient()
	f.binding(usi, issuerID, clientID, "https://unreached.example.com/mcp", []string{})

	report := f.run(true)
	ambiguous := results(report, KindEMA, OutcomeAmbiguous)
	require.Len(t, ambiguous, 1)
	require.Equal(t, ReasonResourceNotMatched, ambiguous[0].Reason)
	require.Empty(t, f.live(TypeEMA))
}

func TestRun_EMAMatchesAPersistedProtectedResource(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	usi := f.userSessionIssuer()
	clientID, issuerID := f.emaClient()
	server := f.serverAt("https://mcp.vendor.example.com/sse", usi)
	resource := "https://mcp.vendor.example.com/"
	f.validProtectedResource(resource, "https://mcp.vendor.example.com/.well-known/oauth-protected-resource/sse", nil)
	f.binding(usi, issuerID, clientID, resource, []string{})

	f.run(true)
	ema := f.live(TypeEMA)
	require.Len(t, ema, 1)
	require.Equal(t, []uuid.UUID{ema[0].ID}, f.links(server))
}

func TestRun_EMAMatchesATunneledServerByItsAssociationProvider(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	usi := f.userSessionIssuer()
	clientID, issuerID := f.emaClient()
	resource := "https://tunnel.vendor.example.com/mcp"
	sourceID, serverID := uuid.New(), uuid.New()
	require.NoError(t, f.q.SeedTunneledSourceFixture(t.Context(), SeedTunneledSourceFixtureParams{
		ID: sourceID, ProjectID: f.projectID, Name: "t-" + sourceID.String()[:8], KeyHash: "h-" + sourceID.String(),
		ResourceIdentifier: pgtype.Text{String: resource, Valid: true},
	}))
	require.NoError(t, f.q.SeedTunneledMCPServerFixture(t.Context(), SeedTunneledMCPServerFixtureParams{
		ID: serverID, ProjectID: f.projectID, Slug: pgtype.Text{String: "s-" + serverID.String()[:8], Valid: true},
		TunneledMcpServerID: uuid.NullUUID{UUID: sourceID, Valid: true},
	}))
	require.NoError(t, f.q.SetServerUserSessionIssuerFixture(t.Context(), SetServerUserSessionIssuerFixtureParams{UserSessionIssuerID: uuid.NullUUID{UUID: usi, Valid: true}, ID: serverID}))
	f.binding(usi, issuerID, clientID, resource, []string{})

	// Without an association naming the binding's provider the tunneled
	// server is not reached, whatever its column says.
	report := f.run(false)
	require.Len(t, results(report, KindEMA, OutcomeAmbiguous), 1)
	require.NoError(t, f.q.SetServerRemoteSessionIssuerFixture(t.Context(), SetServerRemoteSessionIssuerFixtureParams{RemoteSessionIssuerID: uuid.NullUUID{UUID: issuerID, Valid: true}, ID: serverID}))
	report = f.run(false)
	require.Len(t, results(report, KindEMA, OutcomeAmbiguous), 1)

	// The association also backfills the server's own OAuth client beside
	// the EMA client.
	f.associate(serverID, clientID)
	f.run(true)
	ema := f.live(TypeEMA)
	require.Len(t, ema, 1)
	require.Contains(t, f.links(serverID), ema[0].ID)
}

func TestRun_EMAScopesFollowTheBindings(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	usi := f.userSessionIssuer()
	clientID, issuerID := f.emaClient()
	resource := "https://mcp.vendor.example.com/mcp"
	f.serverAt(resource, usi)
	f.binding(usi, issuerID, clientID, resource, []string{"read"})
	f.run(true)
	emaID := f.live(TypeEMA)[0].ID
	require.NoError(t, f.q.SetEMAStoredScopesFixture(t.Context(), SetEMAStoredScopesFixtureParams{RequestedScopes: []string{"stale"}, AuthClientID: emaID}))

	dry := f.run(false)
	require.Equal(t, 1, dry.ByKind[KindEMA].PendingHeaders)
	applied := f.run(true)
	require.Len(t, results(applied, KindEMA, OutcomeUpdated), 1)
	details, err := f.q.GetEMAFixture(t.Context(), emaID)
	require.NoError(t, err)
	require.Equal(t, []string{"read"}, details.RequestedScopes)
}

func TestRun_EMAClientsArePerOrganization(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	other := newFixtureIn(t, f.pool)
	resource := "https://mcp.vendor.example.com/mcp"
	for _, fx := range []*fixture{f, other} {
		usi := fx.userSessionIssuer()
		clientID, issuerID := fx.emaClient()
		fx.serverAt(resource, usi)
		fx.binding(usi, issuerID, clientID, resource, []string{})
	}
	f.run(true)
	other.run(true)
	require.Len(t, f.live(TypeEMA), 1)
	require.Len(t, other.live(TypeEMA), 1)
}

func TestRun_RemovedBindingRetiresTheEMAClient(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	usi := f.userSessionIssuer()
	clientID, issuerID := f.emaClient()
	resource := "https://mcp.vendor.example.com/mcp"
	server := f.serverAt(resource, usi)
	binding := f.binding(usi, issuerID, clientID, resource, []string{})
	f.run(true)
	emaID := f.live(TypeEMA)[0].ID
	require.NoError(t, f.q.DeleteEMABindingFixture(t.Context(), binding))

	report := f.run(true)
	require.Equal(t, 1, report.ClientsRetired)
	require.Equal(t, 1, report.LinksRetired)
	require.Empty(t, f.links(server))
	deleted, err := f.q.GetEMADeletedFixture(t.Context(), emaID)
	require.NoError(t, err)
	require.True(t, deleted, "the EMA details retire with their client")

	// The upstream comes back: its client is revived under the same id.
	f.binding(usi, issuerID, clientID, resource, []string{})
	require.Equal(t, 1, f.run(true).ClientsWritten)
	live := f.live(TypeEMA)
	require.Len(t, live, 1)
	require.Equal(t, emaID, live[0].ID, "the returning upstream keeps its client's id")
	require.Contains(t, f.links(server), emaID)
}

// An OAuth client retired when its last association went away returns under
// the same id when the registration is associated again.
func TestRun_ReassociatedOAuthClientKeepsItsID(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	source := f.source()
	server := f.serverOn(source)
	client := f.client("subject")
	association := f.associate(server, client)
	f.run(true)
	original := f.live(TypeRemoteSession)[0].ID

	require.NoError(t, f.q.SoftDeleteAssociationFixture(t.Context(), association))
	require.Equal(t, 1, f.run(true).ClientsRetired)
	require.Empty(t, f.live(TypeRemoteSession))

	f.associate(server, client)
	f.run(true)
	live := f.live(TypeRemoteSession)
	require.Len(t, live, 1)
	require.Equal(t, original, live[0].ID)
	require.Contains(t, f.links(server), original)
}

// A binding restored after the EMA phase decided its client was no longer
// configured keeps the client: retirement rechecks the configuration.
func TestRun_ConfigurationRestoredMidRunIsNotRetired(t *testing.T) { //nolint:paralleltest // swaps a package seam
	f := newFixture(t)
	usi := f.userSessionIssuer()
	clientID, issuerID := f.emaClient()
	resource := "https://mcp.vendor.example.com/mcp"
	server := f.serverAt(resource, usi)
	binding := f.binding(usi, issuerID, clientID, resource, []string{})
	f.run(true)
	emaID := f.live(TypeEMA)[0].ID

	require.NoError(t, f.q.DeleteEMABindingFixture(t.Context(), binding))
	original := beforePhase
	beforePhase = func(name string) error {
		if name == PhaseReconcile {
			f.binding(usi, issuerID, clientID, resource, []string{})
		}
		return nil
	}
	t.Cleanup(func() { beforePhase = original })

	report := f.run(true)
	require.Zero(t, report.ClientsRetired)
	require.Zero(t, report.LinksRetired)
	live := f.live(TypeEMA)
	require.Len(t, live, 1)
	require.Equal(t, emaID, live[0].ID)
	require.Contains(t, f.links(server), emaID)
}

func TestRun_HoldsTheOrganizationLock(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	tx, err := f.pool.Begin(t.Context()) //nolint:glint // notestingrawsql: transaction boundary only; the lock uses a generated SQLc method.
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	require.NoError(t, New(tx).LockOrganizationBackfill(t.Context(), f.orgID))

	for _, apply := range []bool{false, true} {
		start := time.Now()
		_, err = Run(t.Context(), f.pool, Options{OrganizationID: f.orgID, Apply: apply, PageSize: 0})
		require.ErrorIs(t, err, ErrRunInProgress, "a run never waits for a concurrent one")
		require.Less(t, time.Since(start), 5*time.Second)
	}
	// A run that found the lock taken leaves the holder's lock in place.
	other, err := f.pool.Acquire(t.Context())
	require.NoError(t, err)
	stillHeld, err := New(other).TryLockOrganizationBackfill(t.Context(), f.orgID)
	other.Release()
	require.NoError(t, err)
	require.False(t, stillHeld.Locked)

	require.NoError(t, tx.Rollback(t.Context()))
	_, err = Run(t.Context(), f.pool, Options{OrganizationID: f.orgID, Apply: false, PageSize: 0})
	require.NoError(t, err)
}

// TestRun_AFailedPhaseLeavesTheOthers is not parallel: it swaps beforePhase.
func TestRun_AFailedPhaseLeavesTheOthers(t *testing.T) { //nolint:paralleltest // swaps a package seam
	f := newFixture(t)
	usi := f.userSessionIssuer()
	clientID, issuerID := f.emaClient()
	resource := "https://mcp.vendor.example.com/mcp"
	server := f.serverAt(resource, usi)
	f.binding(usi, issuerID, clientID, resource, []string{})
	f.associate(server, f.client("subject"))
	f.run(true)
	emaID := f.live(TypeEMA)[0].ID

	original := beforePhase
	beforePhase = func(name string) error {
		if name == PhaseEMA {
			return errors.New("injected")
		}
		return nil
	}
	t.Cleanup(func() { beforePhase = original })

	report := f.run(true)
	require.Contains(t, report.PhaseErrors, PhaseEMA)
	require.NotContains(t, report.PhaseErrors, PhaseOAuth)
	require.Equal(t, emaID, f.live(TypeEMA)[0].ID, "a failed phase's records are not retired")
	require.Contains(t, f.links(server), emaID)
}

func TestRun_EMASameOriginServerItCannotConfirmIsAWarning(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	usi := f.userSessionIssuer()
	clientID, issuerID := f.emaClient()
	resource := "https://mcp.vendor.example.com/mcp"
	exact := f.serverAt(resource, usi)
	child := f.serverAt("https://mcp.vendor.example.com/mcp-s23", usi)
	f.serverAt("https://other.example.com/mcp", usi)
	f.binding(usi, issuerID, clientID, resource, []string{})

	report := f.run(true)
	emaID := f.live(TypeEMA)[0].ID
	require.Equal(t, []uuid.UUID{emaID}, f.links(exact))
	require.Empty(t, f.links(child), "never linked on an unconfirmed parent resource")
	require.Empty(t, results(report, KindEMA, OutcomeAmbiguous))
	warnings := results(report, KindEMA, OutcomeWarning)
	require.Len(t, warnings, 1, "only the same-origin server is reported")
	require.Equal(t, ReasonServerNotMatched, warnings[0].Reason)
	require.Equal(t, child, warnings[0].MCPServerID)
	require.Len(t, warnings[0].BindingIDs, 1)
	require.Zero(t, report.Gaps, "a warning never holds the run back")
	require.Equal(t, 1, report.ByKind[KindEMA].Warnings)
	require.Zero(t, report.ByKind[KindEMA].Unresolved)
	dry := f.run(false)
	require.Zero(t, dry.PendingClients+dry.PendingLinks+dry.PendingHeaders+dry.PendingRetiredClients+dry.PendingRetiredLinks)
}

// sourceAt seeds a remote source at url with one server signed in through usi.
func (f *fixture) sourceAt(url string, usi uuid.UUID) (sourceID, serverID uuid.UUID) {
	f.t.Helper()
	sourceID = uuid.New()
	require.NoError(f.t, f.q.SeedRemoteMCPServerFixture(f.t.Context(), SeedRemoteMCPServerFixtureParams{ID: sourceID, ProjectID: f.projectID, Url: url}))
	serverID = f.serverOn(sourceID)
	require.NoError(f.t, f.q.SetServerUserSessionIssuerFixture(f.t.Context(), SetServerUserSessionIssuerFixtureParams{UserSessionIssuerID: uuid.NullUUID{UUID: usi, Valid: true}, ID: serverID}))
	return sourceID, serverID
}

func (f *fixture) validProtectedResource(resource, metadataURL string, authorizationServers []string) {
	f.t.Helper()
	require.NoError(f.t, f.q.SeedValidProtectedResourceFixture(f.t.Context(), SeedValidProtectedResourceFixtureParams{
		ProjectID:            f.projectID,
		OrganizationID:       f.orgID,
		ResourceIdentifier:   resource,
		MetadataUrl:          pgtype.Text{String: metadataURL, Valid: true},
		AuthorizationServers: authorizationServers,
	}))
}

func issuerURL(issuerID uuid.UUID) string {
	return "https://auth.vendor.example.com/" + issuerID.String()[:8]
}

func TestReconcileDerived_KeepsARacedClientsLinks(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	usi := f.userSessionIssuer()
	registration, issuerID := f.emaClient()
	resource := "https://mcp.vendor.example.com/mcp"
	server := f.serverAt(resource, usi)
	f.binding(usi, issuerID, registration, resource, []string{})
	f.run(true)
	clientID := f.live(TypeEMA)[0].ID

	startedAt, err := testrepo.New(f.pool).CurrentDatabaseTime(t.Context())
	require.NoError(t, err)
	want := newExpected()
	want.race(clientID)
	report := newReport(true)
	require.NoError(t, reconcileDerived(t.Context(), f.q, Options{OrganizationID: f.orgID, Apply: true, PageSize: 0}, &report, want, make(map[Kind]bool), startedAt))
	require.Zero(t, report.ClientsRetired+report.LinksRetired+report.PendingRetiredLinks)
	require.Equal(t, []uuid.UUID{clientID}, f.links(server), "a race never retires the client's links")

	report = newReport(true)
	require.NoError(t, reconcileDerived(t.Context(), f.q, Options{OrganizationID: f.orgID, Apply: true, PageSize: 0}, &report, newExpected(), make(map[Kind]bool), startedAt))
	require.Equal(t, 1, report.LinksRetired, "without the race the link is retired")
}

func TestRun_EMAServerNotMatchedSkipsServersCoveredOtherwise(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	usi := f.userSessionIssuer()
	resource := "https://mcp.vendor.example.com/mcp"
	f.serverAt(resource, usi)
	_, associated := f.sourceAt("https://mcp.vendor.example.com/associated", usi)
	f.associate(associated, f.client("subject"))
	_, elsewhere := f.sourceAt("https://mcp.vendor.example.com/elsewhere", usi)
	f.validProtectedResource("https://mcp.vendor.example.com/elsewhere", "https://mcp.vendor.example.com/.well-known/oauth-protected-resource/elsewhere", nil)
	_, unconfirmed := f.sourceAt("https://mcp.vendor.example.com/unconfirmed", usi)
	// Two upstreams at the origin still warn once per server.
	for range 2 {
		clientID, issuerID := f.emaClient()
		f.binding(usi, issuerID, clientID, resource, []string{})
	}

	report := f.run(true)
	warnings := results(report, KindEMA, OutcomeWarning)
	require.Len(t, warnings, 1)
	require.Equal(t, unconfirmed, warnings[0].MCPServerID)
	for _, w := range warnings {
		require.NotEqual(t, associated, w.MCPServerID, "a server with an OAuth client is covered")
		require.NotEqual(t, elsewhere, w.MCPServerID, "a server whose record names another resource is not a candidate")
	}
}

func TestRun_EMAHonorsThePersistedProtectedResource(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	usi := f.userSessionIssuer()

	// The record lists other authorization servers only.
	clientID, issuerID := f.emaClient()
	refused := f.serverAt("https://mcp.vendor.example.com/sse", usi)
	f.validProtectedResource("https://mcp.vendor.example.com/sse", "https://mcp.vendor.example.com/.well-known/oauth-protected-resource/sse", []string{"https://other-auth.example.com"})
	f.binding(usi, issuerID, clientID, "https://mcp.vendor.example.com/sse", []string{})

	// The record names another resource than the server's URL.
	otherClient, otherIssuer := f.emaClient()
	renamed := f.serverAt("https://api.vendor.example.com/mcp", usi)
	f.validProtectedResource("https://api.vendor.example.com/", "https://api.vendor.example.com/.well-known/oauth-protected-resource/mcp", []string{issuerURL(otherIssuer)})
	f.binding(usi, otherIssuer, otherClient, "https://api.vendor.example.com/mcp", []string{})

	report := f.run(true)
	require.Empty(t, f.live(TypeEMA))
	require.Empty(t, f.links(refused))
	require.Empty(t, f.links(renamed))
	reasons := make(map[Reason]uuid.UUID)
	for _, r := range results(report, KindEMA, OutcomeAmbiguous) {
		reasons[r.Reason] = r.MCPServerID
	}
	require.Equal(t, refused, reasons[ReasonIssuerNotAllowed])
	require.Contains(t, reasons, ReasonResourceNotMatched, "the URL fallback never overrides a valid record")

	// Listing the issuer lets the first upstream through.
	allowedClient, allowedIssuer := f.emaClient()
	allowed := f.serverAt("https://mcp2.vendor.example.com/sse", usi)
	f.validProtectedResource("https://mcp2.vendor.example.com/sse", "https://mcp2.vendor.example.com/.well-known/oauth-protected-resource/sse", []string{issuerURL(allowedIssuer) + "/"})
	f.binding(usi, allowedIssuer, allowedClient, "https://mcp2.vendor.example.com/sse", []string{})
	f.run(true)
	require.Len(t, f.live(TypeEMA), 1)
	require.Len(t, f.links(allowed), 1)
}

// TestRun_AFailedPhaseKeepsNoCounts is not parallel: it swaps afterPhase.
func TestRun_AFailedPhaseKeepsNoCounts(t *testing.T) { //nolint:paralleltest // swaps a package seam
	f := newFixture(t)
	usi := f.userSessionIssuer()
	clientID, issuerID := f.emaClient()
	resource := "https://mcp.vendor.example.com/mcp"
	f.serverAt(resource, usi)
	f.binding(usi, issuerID, clientID, resource, []string{})

	original := afterPhase
	afterPhase = func(name string) error {
		if name == PhaseEMA {
			return errors.New("injected")
		}
		return nil
	}
	t.Cleanup(func() { afterPhase = original })

	report := f.run(true)
	require.Contains(t, report.PhaseErrors, PhaseEMA)
	require.Zero(t, report.ClientsWritten+report.LinksWritten+report.HeadersWritten, "a rolled-back phase reports no writes")
	require.Zero(t, report.ByKind[KindEMA].Written+report.ByKind[KindEMA].PendingClients+report.ByKind[KindEMA].Decided)
	require.Empty(t, results(report, KindEMA, OutcomeCreated))
	require.Empty(t, f.summaries(), "the phase's writes rolled back")
}

func TestRun_EMABindingWithADeletedRegistrationOrIssuerIsOutOfReach(t *testing.T) {
	t.Parallel()
	for name, remove := range map[string]func(f *fixture, clientID uuid.UUID){
		"registration": func(f *fixture, clientID uuid.UUID) {
			require.NoError(f.t, f.q.SoftDeleteRemoteSessionClientFixture(f.t.Context(), clientID))
		},
		"issuer": func(f *fixture, clientID uuid.UUID) {
			require.NoError(f.t, f.q.SoftDeleteIssuerOfClientFixture(f.t.Context(), clientID))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			usi := f.userSessionIssuer()
			clientID, issuerID := f.emaClient()
			resource := "https://mcp.vendor.example.com/mcp"
			server := f.serverAt(resource, usi)
			f.binding(usi, issuerID, clientID, resource, []string{})
			f.run(true)
			require.Len(t, f.live(TypeEMA), 1)

			remove(f, clientID)
			report := f.run(true)
			ambiguous := results(report, KindEMA, OutcomeAmbiguous)
			require.Len(t, ambiguous, 1)
			require.Equal(t, ReasonRegistrationOutOfReach, ambiguous[0].Reason)
			require.Empty(t, f.live(TypeEMA), "a client backed by a deleted outbound identity is retired")
			require.Empty(t, f.links(server))
		})
	}
}

// TestRun_HoldsTheLockAcrossPhases is not parallel: it swaps beforePhase.
func TestRun_HoldsTheLockAcrossPhases(t *testing.T) { //nolint:paralleltest // swaps a package seam
	f := newFixture(t)
	var lockedElsewhere *bool
	original := beforePhase
	beforePhase = func(name string) error {
		if name != PhaseReconcile {
			return nil
		}
		conn, err := f.pool.Acquire(t.Context())
		if err != nil {
			return fmt.Errorf("acquire: %w", err)
		}
		defer conn.Release()
		lock, err := New(conn).TryLockOrganizationBackfill(t.Context(), f.orgID)
		if err != nil {
			return fmt.Errorf("try lock: %w", err)
		}
		got := lock.Locked
		if got {
			_ = New(conn).UnlockOrganizationBackfill(t.Context(), f.orgID)
		}
		lockedElsewhere = &got
		return nil
	}
	t.Cleanup(func() { beforePhase = original })

	f.run(true)
	require.NotNil(t, lockedElsewhere)
	require.False(t, *lockedElsewhere, "another run cannot take the lock between phases")

	// The run released its lock: another session can take it.
	conn, err := f.pool.Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	free, err := New(conn).TryLockOrganizationBackfill(t.Context(), f.orgID)
	require.NoError(t, err)
	require.True(t, free.Locked)
	require.NoError(t, New(conn).UnlockOrganizationBackfill(t.Context(), f.orgID))
}
