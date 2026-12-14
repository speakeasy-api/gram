package environments_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/environments"
	"github.com/speakeasy-api/gram/server/internal/environments/repo"
)

// systemEnvFixture is a toolset with one source, each able to link its own
// environment.
type systemEnvFixture struct {
	ti             *testInstance
	organizationID string
	projectID      uuid.UUID
	toolsetID      uuid.UUID
	source         environments.SystemSource
}

func newSystemEnvFixture(t *testing.T, ctx context.Context, ti *testInstance) systemEnvFixture {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok, "auth context not found")
	owner := callerTenant(t, ctx, ti)

	return systemEnvFixture{
		ti:             ti,
		organizationID: authCtx.ActiveOrganizationID,
		projectID:      owner.projectID,
		toolsetID:      owner.toolsetID,
		source:         environments.SystemSource{Kind: "http", Slug: "source-" + uuid.NewString()[:8]},
	}
}

// environment creates an empty environment in the fixture's project.
func (f systemEnvFixture) environment(t *testing.T, ctx context.Context) uuid.UUID {
	t.Helper()

	slug := "system-env-" + uuid.NewString()[:8]
	env, err := repo.New(f.ti.conn).CreateEnvironment(ctx, repo.CreateEnvironmentParams{
		OrganizationID: f.organizationID, ProjectID: f.projectID, Name: slug, Slug: slug,
	})
	require.NoError(t, err)
	return env.ID
}

// set writes one entry, sealing it when secret is true.
func (f systemEnvFixture) set(t *testing.T, ctx context.Context, environmentID uuid.UUID, name string, value string, secret bool) {
	t.Helper()

	require.NoError(t, f.ti.entries.UpdateEnvironmentEntry(ctx, repo.UpsertEnvironmentEntryParams{
		Name: name, Value: value, IsSecret: secret, EnvironmentID: environmentID, ProjectID: f.projectID,
	}))
}

func (f systemEnvFixture) linkSource(t *testing.T, ctx context.Context, environmentID uuid.UUID) {
	t.Helper()

	_, err := repo.New(f.ti.conn).SetSourceEnvironment(ctx, repo.SetSourceEnvironmentParams{
		SourceKind: f.source.Kind, SourceSlug: f.source.Slug, ProjectID: f.projectID, EnvironmentID: environmentID,
	})
	require.NoError(t, err)
}

func (f systemEnvFixture) linkToolset(t *testing.T, ctx context.Context, environmentID uuid.UUID) {
	t.Helper()

	_, err := repo.New(f.ti.conn).SetToolsetEnvironment(ctx, repo.SetToolsetEnvironmentParams{
		ToolsetID: f.toolsetID, ProjectID: f.projectID, EnvironmentID: environmentID,
	})
	require.NoError(t, err)
}

// requireSecretsInUse loads the environment a call would run with and
// requires that it marks exactly the wanted stored secrets, and that the
// names-only reader reports the same ones without decrypting.
func (f systemEnvFixture) requireSecretsInUse(t *testing.T, ctx context.Context, want ...string) {
	t.Helper()

	loaded, err := f.ti.entries.LoadSystemEnv(ctx, f.projectID, f.toolsetID, f.source.Kind, f.source.Slug)
	require.NoError(t, err)
	require.ElementsMatch(t, want, loaded.StoredSecretNames())

	names, err := environments.LoadSystemEnvEntryNames(ctx, f.ti.conn, f.projectID, f.toolsetID, []environments.SystemSource{f.source})
	require.NoError(t, err)
	require.Len(t, names, 1)
	require.ElementsMatch(t, want, environments.StoredSecretNames(names[0]))
}

// A later layer replaces an entry of the same name, ignoring case. Whether a
// call uses a stored secret is decided by the entry that wins.
func TestLoadSystemEnv_WinningEntryDecidesStoredSecretUse(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestEnvironmentService(t)
	f := newSystemEnvFixture(t, ctx, ti)

	sourceEnv := f.environment(t, ctx)
	f.set(t, ctx, sourceEnv, "API_KEY", "source-secret", true)
	f.linkSource(t, ctx, sourceEnv)
	f.requireSecretsInUse(t, ctx, "API_KEY")

	// The toolset's environment overrides it with a plain value.
	toolsetEnv := f.environment(t, ctx)
	f.set(t, ctx, toolsetEnv, "api_key", "toolset-plain", false)
	f.linkToolset(t, ctx, toolsetEnv)
	f.requireSecretsInUse(t, ctx)

	loaded, err := ti.entries.LoadSystemEnv(ctx, f.projectID, f.toolsetID, f.source.Kind, f.source.Slug)
	require.NoError(t, err)
	require.Equal(t, "toolset-plain", loaded.Get("API_KEY"))

	// The override becomes a secret, so the call uses a stored secret again.
	f.set(t, ctx, toolsetEnv, "api_key", "toolset-secret", true)
	f.requireSecretsInUse(t, ctx, "api_key")

	// Another source does not see this source's environment, only the
	// toolset's.
	other, err := ti.entries.LoadSystemEnv(ctx, f.projectID, f.toolsetID, "http", "source-"+uuid.NewString()[:8])
	require.NoError(t, err)
	require.Equal(t, "toolset-secret", other.Get("API_KEY"))
}

// One environment can hold two names that differ only by case. The call uses
// one of them, and it must be the same one every time: the environment a call
// runs with and the names-only reader both say whether it is the secret.
func TestLoadSystemEnv_CaseVariantNamesResolveOneWay(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestEnvironmentService(t)
	f := newSystemEnvFixture(t, ctx, ti)

	env := f.environment(t, ctx)
	f.set(t, ctx, env, "API_KEY", "sealed-value", true)
	f.set(t, ctx, env, "api_key", "plain-value", false)
	f.set(t, ctx, env, "Api_Key", "other-plain-value", false)
	f.linkToolset(t, ctx, env)

	first, err := ti.entries.LoadSystemEnv(ctx, f.projectID, f.toolsetID, f.source.Kind, f.source.Slug)
	require.NoError(t, err)
	usesSecret := first.Get("api_key") == "sealed-value"
	if usesSecret {
		f.requireSecretsInUse(t, ctx, "API_KEY")
	} else {
		f.requireSecretsInUse(t, ctx)
	}

	for range 20 {
		again, err := ti.entries.LoadSystemEnv(ctx, f.projectID, f.toolsetID, f.source.Kind, f.source.Slug)
		require.NoError(t, err)
		require.Equal(t, first.Get("api_key"), again.Get("api_key"))
		require.Equal(t, first.StoredSecretNames(), again.StoredSecretNames())
	}
}

// An empty secret carries nothing, so a call that declares it does not count
// as using a stored secret.
func TestLoadSystemEnv_EmptySecretIsNotInUse(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestEnvironmentService(t)
	f := newSystemEnvFixture(t, ctx, ti)

	env := f.environment(t, ctx)
	f.set(t, ctx, env, "API_KEY", "", true)
	f.linkToolset(t, ctx, env)
	f.requireSecretsInUse(t, ctx)

	loaded, err := ti.entries.LoadSystemEnv(ctx, f.projectID, f.toolsetID, f.source.Kind, f.source.Slug)
	require.NoError(t, err)
	require.True(t, loaded.Has("API_KEY"))
}
