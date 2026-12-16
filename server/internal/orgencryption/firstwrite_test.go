package orgencryption_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// oauthColumns is a column pair of a use case that provisions on first write.
var oauthColumns = orgencryption.CopyColumns{
	UseCase:        orgencryption.UseCaseOAuthClientSecrets,
	PlatformColumn: "example_table.secret_encrypted",
	OrgColumn:      "example_table.secret_org_encrypted",
}

// provisioningCipher returns the instance's cipher with a
// FirstWriteProvisioner.
func (ti *transitionInstance) provisioningCipher(t *testing.T) *orgencryption.Cipher {
	t.Helper()

	return ti.cipher.WithFirstWriteProvisioner(orgencryption.NewFirstWriteProvisioner(testenv.NewLogger(t), ti.fixture.Provisioner, ti.transitions, testenv.NewMeterProvider(t)))
}

// requireDataKey asserts the organization has an active data key for the use
// case.
func (ti *transitionInstance) requireDataKey(t *testing.T, organizationID string, useCase orgencryption.UseCase) {
	t.Helper()

	_, err := repo.New(ti.conn).GetActiveDataEncryptionKey(t.Context(), repo.GetActiveDataEncryptionKeyParams{OrganizationID: organizationID, UseCase: string(useCase)})
	require.NoError(t, err)
}

func TestFirstWrite_ProvisionsTheOrganizationKeyAndRecordsOrgKMS(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	cipher := ti.provisioningCipher(t)

	d, err := cipher.DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStateOrgKMS, d.State)
	ti.requireDataKey(t, ti.orgID, oauthColumns.UseCase)

	row, err := repo.New(ti.conn).GetEncryptionTransition(t.Context(), repo.GetEncryptionTransitionParams{OrganizationID: ti.orgID, UseCase: string(oauthColumns.UseCase)})
	require.NoError(t, err, "a release that reads a missing row as platform_key needs the row")
	require.Equal(t, string(orgencryption.TransitionStateOrgKMS), row.State)
	require.True(t, row.PlatformCopiesClearedAt.Valid)
	require.Equal(t, row.Generation, d.Generation, "the decision fences on the recorded row")

	copies, err := cipher.Seal(t.Context(), d, oauthColumns, []byte("secret"))
	require.NoError(t, err)
	require.False(t, copies.Platform.Valid, "nothing is sealed under the platform key")
	require.True(t, copies.Org.Valid)

	plaintext, err := cipher.Open(t.Context(), d, oauthColumns, copies)
	require.NoError(t, err)
	require.Equal(t, "secret", string(plaintext))
}

func TestFirstWrite_ProvisionsEachUseCaseOnItsOwn(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	cipher := ti.provisioningCipher(t)

	_, err := cipher.DecideToWrite(t.Context(), ti.orgID, orgencryption.UseCaseOAuthClientSecrets)
	require.NoError(t, err)

	_, err = repo.New(ti.conn).GetActiveDataEncryptionKey(t.Context(), repo.GetActiveDataEncryptionKeyParams{OrganizationID: ti.orgID, UseCase: string(orgencryption.UseCaseOAuthSessionTokens)})
	require.ErrorIs(t, err, pgx.ErrNoRows, "only the use case written gets a data key")

	_, err = cipher.DecideToWrite(t.Context(), ti.orgID, orgencryption.UseCaseOAuthSessionTokens)
	require.NoError(t, err)
	ti.requireDataKey(t, ti.orgID, orgencryption.UseCaseOAuthSessionTokens)
}

func TestFirstWrite_ConcurrentFirstWritesProvisionOneKey(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	first := ti.provisioningCipher(t)
	// Its own provisioner stands in for another process.
	second := ti.provisioningCipher(t)

	const writers = 4
	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		cipher := first
		if i%2 == 1 {
			cipher = second
		}
		wg.Go(func() {
			d, err := cipher.DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
			if err == nil {
				_, err = cipher.Seal(t.Context(), d, oauthColumns, []byte("secret"))
			}
			errs[i] = err
		})
	}
	wg.Wait()

	for i := range writers {
		require.NoError(t, errs[i])
	}
	ti.requireDataKey(t, ti.orgID, oauthColumns.UseCase)
}

func TestFirstWrite_InATransactionTakesNoSecondConnectionOnceSetUp(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	_, err := ti.provisioningCipher(t).DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)

	// A process that has not written for the organization yet, whose only
	// pooled connection is the writer's transaction.
	config := ti.conn.Config()
	config.MaxConns = 1
	config.MinConns = 0
	config.MinIdleConns = 0
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	fixture := orgencryptiontest.New(t, pool)
	transitions := orgencryption.NewTransitions(testenv.NewLogger(t), pool, audit.NewLogger(), fixture.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: 0})
	cipher := orgencryption.NewCipher(testenv.NewLogger(t), ti.platform, fixture.Service, transitions).
		WithFirstWriteProvisioner(orgencryption.NewFirstWriteProvisioner(testenv.NewLogger(t), fixture.Provisioner, transitions, testenv.NewMeterProvider(t)))

	tx, err := pool.Begin(t.Context()) //nolint:glint // notestingrawsql: explicit transaction protocol under test
	require.NoError(t, err)
	defer o11y.NoLogDefer(func() error { return tx.Rollback(t.Context()) })

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	d, err := cipher.DecideToWriteIn(ctx, tx, ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err, "the write must not wait for a second connection")
	require.Equal(t, orgencryption.TransitionStateOrgKMS, d.State)
}

func TestFirstWrite_FailedProvisioningFailsTheWrite(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	cipher := ti.provisioningCipher(t)

	// Provisioning fails for an organization that does not exist.
	missing := "org_" + uuid.NewString()
	_, err := cipher.DecideToWrite(t.Context(), missing, oauthColumns.UseCase)
	require.ErrorIs(t, err, orgencryption.ErrNotStarted)
	require.True(t, orgencryption.IsKeyProblem(err), "a key that could not be made ready is a key problem")
}

func TestFirstWrite_IgnoresAPlatformKeyTransition(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	_, err := repo.New(ti.conn).CreateEncryptionTransition(t.Context(), repo.CreateEncryptionTransitionParams{
		OrganizationID:          ti.orgID,
		UseCase:                 string(oauthColumns.UseCase),
		State:                   string(orgencryption.TransitionStatePlatformKey),
		PlatformCopiesClearedAt: pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
	})
	require.NoError(t, err)
	cipher := ti.provisioningCipher(t)

	d, err := cipher.DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStateOrgKMS, d.State, "the use case is always in org_kms")

	copies, err := cipher.Seal(t.Context(), d, oauthColumns, []byte("secret"))
	require.NoError(t, err)
	require.False(t, copies.Platform.Valid)
	require.True(t, copies.Org.Valid)
}

func TestFirstWrite_LeavesOtherUseCasesAlone(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	cipher := ti.provisioningCipher(t)

	d, err := cipher.DecideToWrite(t.Context(), ti.orgID, useCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStatePlatformKey, d.State, "a use case that moves through transitions starts in platform_key")
}

func TestFirstWrite_CipherWithoutAProvisionerFailsClosed(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)

	d, err := ti.cipher.DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStateOrgKMS, d.State)

	_, err = ti.cipher.Seal(t.Context(), d, oauthColumns, []byte("secret"))
	require.ErrorIs(t, err, orgencryption.ErrNotProvisioned, "nothing falls back to the platform key")
}

func TestFirstWrite_OpenRefusesAPlatformKeyCopy(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	cipher := ti.provisioningCipher(t)

	ciphertext, err := ti.platform.Encrypt([]byte("secret"))
	require.NoError(t, err)

	d, err := cipher.Decide(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)

	_, err = cipher.Open(t.Context(), d, oauthColumns, orgencryption.Copies{Platform: conv.ToPGText(ciphertext), Org: pgtype.Text{String: "", Valid: false}})
	require.ErrorIs(t, err, orgencryption.ErrUnreadable, "a platform-key copy is never read")
}
