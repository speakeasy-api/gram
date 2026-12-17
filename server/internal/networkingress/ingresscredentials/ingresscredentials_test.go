package ingresscredentials_test

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/networkingress/ingresscredentials"
	"github.com/speakeasy-api/gram/server/internal/networkingress/repo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
)

// credentialColumns are the bare column names of both copies.
var credentialColumns = []string{"credentials_encrypted", "credentials_org_encrypted"}

// credentialQueriesPath is the only queries file allowed to write either
// copy, relative to this package.
const credentialQueriesPath = "../credential_queries.sql"

// document is a credential document as the service stores it.
var document = []byte(`{"client_id":"client-id","client_secret":"client-secret"}`)

func TestCredentialQueriesFenceEveryCopyWrite(t *testing.T) {
	t.Parallel()

	queries, err := os.ReadFile(credentialQueriesPath)
	require.NoError(t, err)

	orgencryptiontest.RequireFencedWrites(t, string(queries), credentialColumns...)
}

func TestSetCreatesTheOrganizationKeyOnItsFirstWrite(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ingress := ti.createIngress(t)

	row, err := ti.credentials.Set(t.Context(), ti.conn, ingress.ID, ti.orgID, document)
	require.NoError(t, err)
	require.False(t, row.CredentialsEncrypted.Valid, "nothing is sealed under the platform key")
	require.True(t, row.CredentialsOrgEncrypted.Valid)
	require.Equal(t, "pending", row.Status)
	ti.requireKeyAndOrgKMS(t)

	opened, err := ti.credentials.Open(t.Context(), ti.conn, ti.orgID, ingresscredentials.Stored(row))
	require.NoError(t, err)
	require.JSONEq(t, string(document), string(opened))
}

func TestSetReplacesTheOrganizationCopy(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ingress := ti.createIngress(t)

	first, err := ti.credentials.Set(t.Context(), ti.conn, ingress.ID, ti.orgID, document)
	require.NoError(t, err)

	rotated := []byte(`{"client_id":"client-id","client_secret":"rotated-secret"}`)
	row, err := ti.credentials.Set(t.Context(), ti.conn, ingress.ID, ti.orgID, rotated)
	require.NoError(t, err)
	require.False(t, row.CredentialsEncrypted.Valid)
	require.NotEqual(t, first.CredentialsOrgEncrypted, row.CredentialsOrgEncrypted)

	opened, err := ti.credentials.Open(t.Context(), ti.conn, ti.orgID, ingresscredentials.Stored(row))
	require.NoError(t, err)
	require.JSONEq(t, string(rotated), string(opened))
}

func TestSetRefusesAnotherOrganizationsIngress(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ingress := ti.createIngress(t)

	other := ti.createOrganization(t)

	_, err := ti.credentials.Set(t.Context(), ti.conn, ingress.ID, other, document)
	require.ErrorIs(t, err, ingresscredentials.ErrIngressNotFound)
}

func TestSetFailsClosedWhenTheOrganizationKeyIsSuspended(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ingress := ti.createIngress(t)
	stored, err := ti.credentials.Set(t.Context(), ti.conn, ingress.ID, ti.orgID, document)
	require.NoError(t, err)
	require.NoError(t, ti.fixture.Provisioner.Suspend(t.Context(), ti.orgID, "customer disabled the key", orgencryption.SystemActor()))

	_, err = ti.credentials.Set(t.Context(), ti.conn, ingress.ID, ti.orgID, []byte(`{"client_id":"other","client_secret":"other"}`))
	require.Error(t, err)
	require.True(t, orgencryption.IsKeyProblem(err), "a suspended key is a key problem: %v", err)
	row := ti.stored(t, ingress.ID)
	require.False(t, row.CredentialsEncrypted.Valid, "nothing falls back to the platform key")
	require.Equal(t, stored.CredentialsOrgEncrypted, row.CredentialsOrgEncrypted, "the saved credentials are unchanged")
}

func TestCredentialsWithoutAFirstWriteProvisionerFailClosed(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ingress := ti.createIngress(t)

	_, err := ti.withoutFirstWriteProvisioner(t).Set(t.Context(), ti.conn, ingress.ID, ti.orgID, document)
	require.ErrorIs(t, err, orgencryption.ErrNotProvisioned, "nothing falls back to the platform key")
	require.False(t, ingresscredentials.Has(ingresscredentials.Stored(ti.stored(t, ingress.ID))))
}

func TestCredentialsWithoutOrganizationEncryptionFailClosed(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ingress := ti.createIngress(t)

	_, err := ti.withoutOrganizationEncryption(t).Set(t.Context(), ti.conn, ingress.ID, ti.orgID, document)
	require.ErrorIs(t, err, orgencryption.ErrOrganizationEncryptionUnavailable)
	require.False(t, ingresscredentials.Has(ingresscredentials.Stored(ti.stored(t, ingress.ID))))
}

func TestOpenRefusesAPlatformOnlyCopy(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ingress := ti.createIngress(t)
	_, err := ti.credentials.Set(t.Context(), ti.conn, ingress.ID, ti.orgID, document)
	require.NoError(t, err)

	platform, err := ti.platform.Encrypt(document)
	require.NoError(t, err)
	row, err := repo.New(ti.conn).SetNetworkIngressCredentialCopiesFixture(t.Context(), repo.SetNetworkIngressCredentialCopiesFixtureParams{
		PlatformCopy: pgtype.Text{String: platform, Valid: true}, OrgCopy: pgtype.Text{String: "", Valid: false}, ID: ingress.ID, OrganizationID: ti.orgID,
	})
	require.NoError(t, err)

	_, err = ti.credentials.Open(t.Context(), ti.conn, ti.orgID, ingresscredentials.Stored(row))
	require.True(t, orgencryption.IsUnreadable(err), "the platform-key copy is never read: %v", err)
}
