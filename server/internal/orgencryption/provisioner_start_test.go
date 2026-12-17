package orgencryption_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
)

func TestStartWithKey_CreatesTheConfigurationOnTheCustomerKey(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	customer := orgencryptiontest.CreateCustomerKey(t, ti.conn, ti.orgID, "customer-kek")
	createsBefore, err := audittest.AuditLogCountByAction(t.Context(), ti.conn, audit.ActionOrganizationEncryptionConfigCreate)
	require.NoError(t, err)

	config, err := ti.fixture.Provisioner.StartWithKey(t.Context(), ti.orgID, customer, orgencryption.SystemActor())
	require.NoError(t, err)
	require.Equal(t, string(orgencryption.ModeCustomerManaged), config.Mode)
	require.Equal(t, string(orgencryption.ConfigStateActive), config.State)
	require.Equal(t, customer, config.KekExternalKeyID)
	require.False(t, config.PreviousKekExternalKeyID.Valid)

	createsAfter, err := audittest.AuditLogCountByAction(t.Context(), ti.conn, audit.ActionOrganizationEncryptionConfigCreate)
	require.NoError(t, err)
	require.Equal(t, createsBefore+1, createsAfter)

	// Lazy provisioning uses the configuration as is: the data key is wrapped
	// under the customer key and no managed key is minted.
	ti.provision(t)
	require.Equal(t, config, ti.config(t))
	require.Equal(t, 1, ti.wrapsUnder(t, customer))

	keys, err := repo.New(ti.conn).ListEncryptionExternalKeys(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Len(t, keys, 1, "no managed key was minted")

	ciphertext, err := ti.encryptor(t).Encrypt(t.Context(), column, []byte("secret"))
	require.NoError(t, err)
	plaintext, err := ti.freshDecrypt(t, ciphertext)
	require.NoError(t, err)
	require.Equal(t, "secret", string(plaintext))
}

func TestStartWithKey_FirstOAuthWriteUsesTheCustomerKey(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	customer := orgencryptiontest.CreateCustomerKey(t, ti.conn, ti.orgID, "customer-kek")
	config, err := ti.fixture.Provisioner.StartWithKey(t.Context(), ti.orgID, customer, orgencryption.SystemActor())
	require.NoError(t, err)

	_, err = ti.provisioningCipher(t).DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	ti.requireDataKey(t, ti.orgID, oauthColumns.UseCase)

	q := repo.New(ti.conn)
	after, err := q.GetOrganizationEncryptionConfig(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Equal(t, config, after, "the write keeps the customer's configuration")

	keys, err := q.ListEncryptionExternalKeys(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Len(t, keys, 1, "no managed key was minted")
}

func TestStartWithKey_RefusesAnOrganizationWithAConfiguration(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.provision(t)
	before := ti.config(t)

	customer := orgencryptiontest.CreateCustomerKey(t, ti.conn, ti.orgID, "customer-kek")
	_, err := ti.fixture.Provisioner.StartWithKey(t.Context(), ti.orgID, customer, orgencryption.SystemActor())
	require.ErrorIs(t, err, orgencryption.ErrAlreadyProvisioned)
	require.Equal(t, before, ti.config(t))
}

func TestStartWithKey_RefusesAKeyThatCannotEncrypt(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	customer := orgencryptiontest.CreateCustomerKey(t, ti.conn, ti.orgID, "disabled-kek")
	require.NoError(t, ti.fixture.KMS.DisableEncryptionKey(t.Context(), orgencryptiontest.CustomerKeyName("disabled-kek")))

	_, err := ti.fixture.Provisioner.StartWithKey(t.Context(), ti.orgID, customer, orgencryption.SystemActor())
	require.ErrorIs(t, err, orgencryption.ErrInvalidKey)

	_, err = repo.New(ti.conn).GetOrganizationEncryptionConfig(t.Context(), ti.orgID)
	require.Error(t, err, "no configuration is created")
}

func TestStartWithKey_RefusesAnotherOrganizationsKey(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	otherOrg := createOrganization(t, ti.conn)
	foreign := orgencryptiontest.CreateCustomerKey(t, ti.conn, otherOrg, "foreign-kek")

	_, err := ti.fixture.Provisioner.StartWithKey(t.Context(), ti.orgID, foreign, orgencryption.SystemActor())
	require.ErrorIs(t, err, orgencryption.ErrInvalidKey)
}

func TestCheck_SuspendsAStartedKeyThatStoppedWorkingBeforeAnyDataKey(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	customer := orgencryptiontest.CreateCustomerKey(t, ti.conn, ti.orgID, "customer-kek")
	_, err := ti.fixture.Provisioner.StartWithKey(t.Context(), ti.orgID, customer, orgencryption.SystemActor())
	require.NoError(t, err)
	require.NoError(t, ti.fixture.Provisioner.Check(t.Context(), ti.orgID), "a working key with no data keys passes")

	require.NoError(t, ti.fixture.KMS.DisableEncryptionKey(t.Context(), orgencryptiontest.CustomerKeyName("customer-kek")))
	require.ErrorIs(t, ti.fixture.Provisioner.Check(t.Context(), ti.orgID), orgencryption.ErrInvalidKey)

	config := ti.config(t)
	require.Equal(t, string(orgencryption.ConfigStateSuspended), config.State)
	require.True(t, config.LastKekCheckError.Valid)
}

// startThenSwitch starts on one customer key and switches to another before
// any feature encrypted, so the switch has no data keys to prove either key.
func (ti *testInstance) startThenSwitch(t *testing.T) {
	t.Helper()

	first := orgencryptiontest.CreateCustomerKey(t, ti.conn, ti.orgID, "first-kek")
	_, err := ti.fixture.Provisioner.StartWithKey(t.Context(), ti.orgID, first, orgencryption.SystemActor())
	require.NoError(t, err)

	second := orgencryptiontest.CreateCustomerKey(t, ti.conn, ti.orgID, "second-kek")
	_, err = ti.fixture.Provisioner.SwitchKey(t.Context(), ti.orgID, second, orgencryption.SystemActor())
	require.NoError(t, err)
}

func TestCompleteSwitch_RefusesAnUnusableKeyWithNoDataKeys(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.startThenSwitch(t)
	require.NoError(t, ti.fixture.KMS.DisableEncryptionKey(t.Context(), orgencryptiontest.CustomerKeyName("second-kek")))

	_, err := ti.fixture.Provisioner.CompleteSwitch(t.Context(), ti.orgID, orgencryption.SystemActor())
	require.ErrorIs(t, err, orgencryption.ErrInvalidKey)
	require.Equal(t, string(orgencryption.ConfigStateSwitching), ti.config(t).State, "the switch stays in flight")
}

func TestRollbackSwitch_RefusesAnUnusableKeyWithNoDataKeys(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.startThenSwitch(t)
	require.NoError(t, ti.fixture.KMS.DisableEncryptionKey(t.Context(), orgencryptiontest.CustomerKeyName("first-kek")))

	_, err := ti.fixture.Provisioner.RollbackSwitch(t.Context(), ti.orgID, orgencryption.SystemActor())
	require.ErrorIs(t, err, orgencryption.ErrInvalidKey)
	require.Equal(t, string(orgencryption.ConfigStateSwitching), ti.config(t).State, "the switch stays in flight")
}

func TestCompleteSwitch_CompletesOntoAUsableKeyWithNoDataKeys(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ti.startThenSwitch(t)

	completed, err := ti.fixture.Provisioner.CompleteSwitch(t.Context(), ti.orgID, orgencryption.SystemActor())
	require.NoError(t, err)
	require.Equal(t, string(orgencryption.ConfigStateActive), completed.State)
}
