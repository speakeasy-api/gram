package aiproviderkeys_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/aiproviderkeys"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestQueriesFenceEveryKeyWrite(t *testing.T) {
	t.Parallel()

	for _, check := range []struct {
		path    string
		columns []string
	}{
		{path: "../aiintegrations/queries.sql", columns: []string{"api_key_encrypted", "api_key_org_encrypted"}},
	} {
		queries, err := os.ReadFile(check.path)
		require.NoError(t, err)
		orgencryptiontest.RequireFencedWrites(t, string(queries), check.columns...)
	}
}

func TestErrorMapsKeyProblemsToAPICodes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err  error
		want oops.Code
	}{
		{err: fmt.Errorf("open: %w", orgencryption.ErrSuspended), want: oops.CodeFailedPrecondition},
		{err: fmt.Errorf("open: %w", orgencryption.ErrInvalidKey), want: oops.CodeFailedPrecondition},
		{err: fmt.Errorf("open: %w", orgencryption.ErrKeyUnavailable), want: oops.CodeUnavailable},
		{err: fmt.Errorf("open: %w", orgencryption.ErrUnreadable), want: oops.CodeUnexpected},
		{err: errors.New("connection reset"), want: oops.CodeUnexpected},
	} {
		require.Equal(t, tc.want, aiproviderkeys.Error(tc.err, "store key").Code, "%v", tc.err)
	}
}

func TestAIIntegrationStoreCreatesItsOwnKeyAndWritesOnlyTheOrganizationCopy(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	id := ti.createConfig(t)
	old := ti.plantConfigPlatformKey(t, id, "sk-old")

	var generations []int64
	require.NoError(t, ti.keys.Store(t.Context(), ti.conn, ti.orgID, aiproviderkeys.AIIntegrationConfigs, []byte("sk-new"), ti.setConfigKey(id, &generations)))

	require.True(t, ti.hasDataKey(t, orgencryption.UseCaseAIIntegrationKeys), "the first write created the organization's key")
	require.False(t, ti.hasDataKey(t, orgencryption.UseCaseAIProviderKeys), "no data key for model provider or OpenRouter keys")

	stored := ti.configCopies(t, id)
	require.Equal(t, old.Platform, stored.Platform, "the earlier platform-key copy stays as it was")
	require.True(t, stored.Org.Valid)

	opened, err := ti.keys.Open(t.Context(), nil, ti.orgID, aiproviderkeys.AIIntegrationConfigs, stored)
	require.NoError(t, err)
	require.Equal(t, "sk-new", string(opened))
}

func TestAIIntegrationKeyHeldOnlyUnderThePlatformKeyIsUnreadable(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	stored := ti.plantConfigPlatformKey(t, ti.createConfig(t), "sk-old")

	_, err := ti.keys.Open(t.Context(), ti.conn, ti.orgID, aiproviderkeys.AIIntegrationConfigs, stored)
	require.ErrorIs(t, err, orgencryption.ErrUnreadable)
	require.True(t, aiproviderkeys.IsUnreadable(err), "%v", err)
	require.False(t, ti.hasDataKey(t, orgencryption.UseCaseAIIntegrationKeys), "a read never creates a key")
}

func TestAIIntegrationKeysIgnoreAIProviderKeysTransitions(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.enroll(t)
	inference := ti.insertConfig(t, "anthropic_inference")

	var generations []int64
	writes := map[uuid.UUID]aiproviderkeys.Write{}
	apiKey := ti.createConfig(t)
	writes[apiKey] = ti.setConfigKey(apiKey, &generations)
	writes[inference.ID] = ti.updateInferenceConfig(inference, &generations)

	for id, write := range writes {
		generations = nil
		require.NoError(t, ti.keys.Store(t.Context(), ti.conn, ti.orgID, aiproviderkeys.AIIntegrationConfigs, []byte("sk-new"), write))
		require.Equal(t, []int64{0}, generations, "fenced on the ai-integration-keys generation, not ai-provider-keys")

		stored := ti.configCopies(t, id)
		require.False(t, stored.Platform.Valid, "no platform-key copy, even while ai-provider-keys is in dual_write")
		require.True(t, stored.Org.Valid)
	}
}

// fakeProvisioner reports success without creating anything, as a check
// against a data key that is later found missing would.
type fakeProvisioner struct {
	calls atomic.Int32
}

func (p *fakeProvisioner) EnsureUseCase(context.Context, string, orgencryption.UseCase, orgencryption.Actor) error {
	p.calls.Add(1)
	return nil
}

func TestAMissingDataKeyIsCheckedAgainOnTheNextWrite(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	provisioner := &fakeProvisioner{calls: atomic.Int32{}}
	keys := aiproviderkeys.New(testenv.NewLogger(t), ti.cipher).WithProvisioner(provisioner)
	id := ti.createConfig(t)

	require.ErrorIs(t, keys.RequireUsableFor(t.Context(), nil, ti.orgID, aiproviderkeys.AIIntegrationConfigs), orgencryption.ErrNotProvisioned)
	require.Equal(t, int32(1), provisioner.calls.Load())

	var generations []int64
	err := keys.Store(t.Context(), ti.conn, ti.orgID, aiproviderkeys.AIIntegrationConfigs, []byte("sk-new"), ti.setConfigKey(id, &generations))
	require.ErrorIs(t, err, orgencryption.ErrNotProvisioned)
	require.Equal(t, int32(2), provisioner.calls.Load(), "a check that found no data key is not remembered")
	require.Empty(t, generations)

	require.NoError(t, ti.fixture.Provisioner.EnsureUseCase(t.Context(), ti.orgID, orgencryption.UseCaseAIIntegrationKeys, orgencryption.SystemActor()))
	require.NoError(t, keys.Store(t.Context(), ti.conn, ti.orgID, aiproviderkeys.AIIntegrationConfigs, []byte("sk-new"), ti.setConfigKey(id, &generations)))
	require.NoError(t, keys.RequireUsableFor(t.Context(), nil, ti.orgID, aiproviderkeys.AIIntegrationConfigs))
	require.Equal(t, int32(3), provisioner.calls.Load(), "a check that found the data key is remembered")
}

func TestWithoutOrganizationEncryptionFailsClosedForAIIntegrationKeys(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	id := ti.createConfig(t)
	planted := ti.plantConfigPlatformKey(t, id, "sk-old")
	keys := aiproviderkeys.WithoutOrganizationEncryption(testenv.NewLogger(t), ti.conn, ti.platform)

	_, err := keys.Open(t.Context(), ti.conn, ti.orgID, aiproviderkeys.AIIntegrationConfigs, planted)
	require.ErrorIs(t, err, orgencryption.ErrOrganizationEncryptionUnavailable)
	require.ErrorIs(t, keys.RequireUsableFor(t.Context(), ti.conn, ti.orgID, aiproviderkeys.AIIntegrationConfigs), orgencryption.ErrOrganizationEncryptionUnavailable)
	var generations []int64
	err = keys.Store(t.Context(), ti.conn, ti.orgID, aiproviderkeys.AIIntegrationConfigs, []byte("sk-new"), ti.setConfigKey(id, &generations))
	require.ErrorIs(t, err, orgencryption.ErrOrganizationEncryptionUnavailable)
	require.Empty(t, generations, "nothing is written")
	require.Equal(t, planted, ti.configCopies(t, id))
}

func TestAIIntegrationStoreWithoutAProvisionerNeedsAnExistingKey(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	id := ti.createConfig(t)
	keys := aiproviderkeys.New(testenv.NewLogger(t), ti.cipher)

	var generations []int64
	err := keys.Store(t.Context(), ti.conn, ti.orgID, aiproviderkeys.AIIntegrationConfigs, []byte("sk-new"), ti.setConfigKey(id, &generations))
	require.ErrorIs(t, err, orgencryption.ErrNotProvisioned)
	require.Empty(t, generations, "nothing is written")

	require.NoError(t, ti.fixture.Provisioner.EnsureUseCase(t.Context(), ti.orgID, orgencryption.UseCaseAIIntegrationKeys, orgencryption.SystemActor()))
	require.NoError(t, keys.Store(t.Context(), ti.conn, ti.orgID, aiproviderkeys.AIIntegrationConfigs, []byte("sk-new"), ti.setConfigKey(id, &generations)))
	require.True(t, ti.configCopies(t, id).Org.Valid)
}

// countingProvisioner counts provisioning calls and holds each one until
// release is closed, so concurrent callers overlap.
type countingProvisioner struct {
	inner   aiproviderkeys.Provisioner
	calls   atomic.Int32
	release chan struct{}
}

func (p *countingProvisioner) EnsureUseCase(ctx context.Context, organizationID string, useCase orgencryption.UseCase, actor orgencryption.Actor) error {
	p.calls.Add(1)
	select {
	case <-p.release:
	case <-ctx.Done():
		return fmt.Errorf("wait for release: %w", ctx.Err())
	}
	if err := p.inner.EnsureUseCase(ctx, organizationID, useCase, actor); err != nil {
		return fmt.Errorf("ensure use case: %w", err)
	}
	return nil
}

func TestConcurrentFirstAIIntegrationWritesCreateTheKeyOnce(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	provisioner := &countingProvisioner{inner: ti.fixture.Provisioner, calls: atomic.Int32{}, release: make(chan struct{})}
	keys := aiproviderkeys.New(testenv.NewLogger(t), ti.cipher).WithProvisioner(provisioner)

	const writers = 8
	errs := make(chan error, writers)
	for range writers {
		go func() {
			errs <- keys.RequireUsableFor(t.Context(), nil, ti.orgID, aiproviderkeys.AIIntegrationConfigs)
		}()
	}
	require.Eventually(t, func() bool { return provisioner.calls.Load() > 0 }, 5*time.Second, time.Millisecond)
	close(provisioner.release)
	for range writers {
		require.NoError(t, <-errs)
	}
	require.Equal(t, int32(1), provisioner.calls.Load(), "concurrent first writes share one creation")

	var generations []int64
	require.NoError(t, keys.Store(t.Context(), ti.conn, ti.orgID, aiproviderkeys.AIIntegrationConfigs, []byte("sk-new"), ti.setConfigKey(ti.createConfig(t), &generations)))
	require.Equal(t, int32(1), provisioner.calls.Load(), "later writes do not check again")
}
