package orgencryption_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// oauthColumns is a column pair of a use case that starts in org_kms on its
// first write.
var oauthColumns = orgencryption.CopyColumns{
	UseCase:        orgencryption.UseCaseOAuthClientSecrets,
	PlatformColumn: "example_table.secret_encrypted",
	OrgColumn:      "example_table.secret_org_encrypted",
}

// countedStore is a copy store of a use case that starts on first write. It
// reports fixed counts; its other CopyStore methods are not called by the
// starter.
type countedStore struct {
	orgencryption.CopyStore

	columns orgencryption.CopyColumns
	counts  orgencryption.CopyCounts
}

func (s countedStore) Columns() orgencryption.CopyColumns { return s.columns }

func (s countedStore) Count(context.Context, string) (orgencryption.CopyCounts, error) {
	return s.counts, nil
}

// firstWriteStores returns copy stores for both OAuth use cases that report
// counts for the client secrets use case and nothing for session tokens.
func firstWriteStores(secrets orgencryption.CopyCounts) []orgencryption.UseCaseStores {
	tokens := orgencryption.CopyColumns{
		UseCase:        orgencryption.UseCaseOAuthSessionTokens,
		PlatformColumn: "example_table.token_encrypted",
		OrgColumn:      "example_table.token_org_encrypted",
	}

	return []orgencryption.UseCaseStores{
		{UseCase: orgencryption.UseCaseOAuthClientSecrets, Stores: []orgencryption.CopyStore{countedStore{columns: oauthColumns, counts: secrets}}},
		{UseCase: orgencryption.UseCaseOAuthSessionTokens, Stores: []orgencryption.CopyStore{countedStore{columns: tokens}}},
	}
}

// newStarter returns a FirstWriteStarter over transitions whose organizations
// hold no OAuth values.
func newStarter(t *testing.T, transitions *orgencryption.Transitions) *orgencryption.FirstWriteStarter {
	t.Helper()

	starter, err := orgencryption.NewFirstWriteStarter(testenv.NewLogger(t), transitions, firstWriteStores(orgencryption.CopyCounts{}), testenv.NewMeterProvider(t))
	require.NoError(t, err)

	return starter
}

// startingCipher returns the instance's cipher with a FirstWriteStarter.
func (ti *transitionInstance) startingCipher(t *testing.T) *orgencryption.Cipher {
	t.Helper()

	return ti.cipher.WithFirstWriteStarter(newStarter(t, ti.transitions))
}

func TestFirstWrite_StartsAnOrganizationWithoutATransitionInOrgKMS(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	cipher := ti.startingCipher(t)

	d, err := cipher.DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStateOrgKMS, d.State)

	transition, err := ti.transitions.GetFresh(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStateOrgKMS, transition.State)
	require.NotNil(t, transition.PlatformCopiesClearedAt, "there never were platform-key copies")
	require.Equal(t, transition.Generation, d.Generation)

	copies, err := cipher.Seal(t.Context(), d, oauthColumns, []byte("secret"))
	require.NoError(t, err)
	require.False(t, copies.Platform.Valid, "org_kms writes no platform-key copy")
	require.True(t, copies.Org.Valid)

	plaintext, err := cipher.Open(t.Context(), d, oauthColumns, copies)
	require.NoError(t, err)
	require.Equal(t, "secret", string(plaintext))
}

func TestFirstWrite_StartsEachUseCaseOnItsOwn(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	cipher := ti.startingCipher(t)

	_, err := cipher.DecideToWrite(t.Context(), ti.orgID, orgencryption.UseCaseOAuthClientSecrets)
	require.NoError(t, err)

	tokens, err := ti.transitions.GetFresh(t.Context(), ti.orgID, orgencryption.UseCaseOAuthSessionTokens)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStatePlatformKey, tokens.State, "only the use case written moves")

	d, err := cipher.DecideToWrite(t.Context(), ti.orgID, orgencryption.UseCaseOAuthSessionTokens)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStateOrgKMS, d.State)
}

func TestFirstWrite_ConcurrentFirstWritesStartOnce(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	first := ti.startingCipher(t)

	// Its own transition state and starter stand in for another process.
	otherTransitions := orgencryption.NewTransitions(testenv.NewLogger(t), ti.conn, audit.NewLogger(), ti.fixture.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: 0})
	second := orgencryption.NewCipher(testenv.NewLogger(t), ti.platform, ti.fixture.Service, otherTransitions).
		WithFirstWriteStarter(newStarter(t, otherTransitions))

	const writers = 4
	decisions := make([]orgencryption.Decision, writers)
	errs := make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		cipher := first
		if i%2 == 1 {
			cipher = second
		}
		wg.Go(func() {
			decisions[i], errs[i] = cipher.DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
		})
	}
	wg.Wait()

	for i := range writers {
		require.NoError(t, errs[i])
		require.Equal(t, orgencryption.TransitionStateOrgKMS, decisions[i].State)
		require.Equal(t, decisions[0].Generation, decisions[i].Generation, "one transition row serves every writer")
	}
}

func TestFirstWrite_FailedStartFailsTheWrite(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	cipher := ti.startingCipher(t)

	// Provisioning fails for an organization that does not exist.
	missing := "org_" + uuid.NewString()
	_, err := cipher.DecideToWrite(t.Context(), missing, oauthColumns.UseCase)
	require.ErrorIs(t, err, orgencryption.ErrNotStarted)
	require.True(t, orgencryption.IsKeyProblem(err), "a key that could not be made ready is a key problem")

	transition, err := ti.transitions.GetFresh(t.Context(), missing, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStatePlatformKey, transition.State, "a failed start records nothing")
	require.Equal(t, uuid.Nil, transition.ID)
}

func TestFirstWrite_SealRefusesAPlatformKeyDecisionThatWasNotStarted(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	cipher := ti.startingCipher(t)

	d, err := cipher.Decide(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStatePlatformKey, d.State)

	_, err = cipher.Seal(t.Context(), d, oauthColumns, []byte("secret"))
	require.ErrorIs(t, err, orgencryption.ErrNotStarted)

	err = cipher.RequireUsable(t.Context(), d)
	require.ErrorIs(t, err, orgencryption.ErrNotStarted)
}

func TestFirstWrite_LeavesAnOrganizationWithAPlatformKeyTransitionAlone(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	cipher := ti.startingCipher(t)

	_, err := ti.transitions.Enroll(t.Context(), ti.orgID, oauthColumns.UseCase, orgencryption.SystemActor())
	require.NoError(t, err)
	rolledBack, err := ti.transitions.Rollback(t.Context(), ti.orgID, oauthColumns.UseCase, orgencryption.SystemActor())
	require.NoError(t, err)

	d, err := cipher.DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStatePlatformKey, d.State, "a row in platform_key keeps writing the platform-key copy")
	require.Equal(t, rolledBack.Generation, d.Generation)

	copies, err := cipher.Seal(t.Context(), d, oauthColumns, []byte("secret"))
	require.NoError(t, err)
	require.True(t, copies.Platform.Valid)
}

func TestFirstWrite_LeavesOtherUseCasesAlone(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	cipher := ti.startingCipher(t)

	d, err := cipher.DecideToWrite(t.Context(), ti.orgID, useCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStatePlatformKey, d.State)

	copies, err := cipher.Seal(t.Context(), d, fakeColumns, []byte("secret"))
	require.NoError(t, err)
	require.True(t, copies.Platform.Valid)
}

func TestFirstWrite_CipherWithoutAStarterWritesThePlatformKey(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)

	d, err := ti.cipher.DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStatePlatformKey, d.State)

	copies, err := ti.cipher.Seal(t.Context(), d, oauthColumns, []byte("secret"))
	require.NoError(t, err)
	require.True(t, copies.Platform.Valid)
	require.False(t, copies.Org.Valid)
}

func TestFirstWrite_OpenWithACachedPlatformKeyDecisionReadsTheStartedState(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)

	// Another process cached platform_key before this one started the use
	// case. Its own transition cache still holds the old state.
	otherTransitions := orgencryption.NewTransitions(testenv.NewLogger(t), ti.conn, nil, nil, orgencryption.TransitionsConfig{ClearSettleDelay: 0})
	other := orgencryption.NewCipher(testenv.NewLogger(t), ti.platform, ti.fixture.Service, otherTransitions)
	stale, err := other.Decide(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStatePlatformKey, stale.State)

	cipher := ti.startingCipher(t)
	d, err := cipher.DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	copies, err := cipher.Seal(t.Context(), d, oauthColumns, []byte("secret"))
	require.NoError(t, err)

	plaintext, err := other.Open(t.Context(), stale, oauthColumns, copies)
	require.NoError(t, err)
	require.Equal(t, "secret", string(plaintext))
}

func TestFirstWrite_EnrollsAnOrganizationThatAlreadyHoldsValuesInDualWrite(t *testing.T) {
	t.Parallel()

	for name, counts := range map[string]orgencryption.CopyCounts{
		"values":              {Values: 1},
		"unattributed values": {Unattributed: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ti := newTransitionInstance(t)
			starter, err := orgencryption.NewFirstWriteStarter(testenv.NewLogger(t), ti.transitions, firstWriteStores(counts), testenv.NewMeterProvider(t))
			require.NoError(t, err)
			cipher := ti.cipher.WithFirstWriteStarter(starter)

			d, err := cipher.DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
			require.NoError(t, err)
			require.Equal(t, orgencryption.TransitionStateDualWrite, d.State, "existing platform-key values must stay readable")

			transition, err := ti.transitions.GetFresh(t.Context(), ti.orgID, oauthColumns.UseCase)
			require.NoError(t, err)
			require.Equal(t, orgencryption.TransitionStateDualWrite, transition.State)
			require.Nil(t, transition.PlatformCopiesClearedAt)

			copies, err := cipher.Seal(t.Context(), d, oauthColumns, []byte("secret"))
			require.NoError(t, err)
			require.True(t, copies.Platform.Valid, "dual_write keeps writing the platform-key copy")
			require.True(t, copies.Org.Valid)
		})
	}
}

func TestFirstWrite_StaleDecisionAfterAnotherProcessStartedDecidesAgain(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)

	// This process caches platform_key, then another process starts the use
	// case before this one writes.
	otherTransitions := orgencryption.NewTransitions(testenv.NewLogger(t), ti.conn, audit.NewLogger(), ti.fixture.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: 0})
	stale := orgencryption.NewCipher(testenv.NewLogger(t), ti.platform, ti.fixture.Service, otherTransitions).
		WithFirstWriteStarter(newStarter(t, otherTransitions))
	cached, err := stale.Decide(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStatePlatformKey, cached.State)

	started, err := ti.startingCipher(t).DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStateOrgKMS, started.State)

	d, err := stale.DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStateOrgKMS, d.State)
	require.Equal(t, started.Generation, d.Generation, "the existing transition is used, not a second one")
}

func TestFirstWrite_OpenWithoutATransitionStillReportsAMissingPlatformCopy(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	d, err := ti.cipher.Decide(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStatePlatformKey, d.State)

	// An organization-key copy the organization has no transition for.
	stored := orgencryption.Copies{Platform: pgtype.Text{}, Org: pgtype.Text{String: "not-a-real-ciphertext", Valid: true}}
	_, err = ti.cipher.Open(t.Context(), d, oauthColumns, stored)
	require.ErrorIs(t, err, orgencryption.ErrMissing)
}

// uncountedStore fails if the starter counts it.
type uncountedStore struct {
	orgencryption.CopyStore

	columns orgencryption.CopyColumns
}

func (s uncountedStore) Columns() orgencryption.CopyColumns { return s.columns }

func (s uncountedStore) Count(context.Context, string) (orgencryption.CopyCounts, error) {
	return orgencryption.CopyCounts{}, errors.New("counted values for an organization that already has a transition")
}

func TestFirstWrite_StaleAbsenceOfATransitionStartsNothing(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)

	// This process caches that the organization has no transition row.
	staleTransitions := orgencryption.NewTransitions(testenv.NewLogger(t), ti.conn, audit.NewLogger(), ti.fixture.Provisioner, orgencryption.TransitionsConfig{ClearSettleDelay: 0})
	moves := firstWriteStores(orgencryption.CopyCounts{})
	moves[0].Stores = []orgencryption.CopyStore{uncountedStore{columns: oauthColumns}}
	starter, err := orgencryption.NewFirstWriteStarter(testenv.NewLogger(t), staleTransitions, moves, testenv.NewMeterProvider(t))
	require.NoError(t, err)
	stale := orgencryption.NewCipher(testenv.NewLogger(t), ti.platform, ti.fixture.Service, staleTransitions).WithFirstWriteStarter(starter)
	cached, err := stale.Decide(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Zero(t, cached.Generation)

	// Another process records an explicit platform_key row.
	_, err = ti.transitions.Enroll(t.Context(), ti.orgID, oauthColumns.UseCase, orgencryption.SystemActor())
	require.NoError(t, err)
	_, err = ti.transitions.Rollback(t.Context(), ti.orgID, oauthColumns.UseCase, orgencryption.SystemActor())
	require.NoError(t, err)

	d, err := stale.DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err, "the starter reads the row before counting or provisioning anything")
	require.Equal(t, orgencryption.TransitionStatePlatformKey, d.State)
	require.NotZero(t, d.Generation)
}

func TestFirstWrite_OpenWithACachedOrgKMSDecisionReadsAResetState(t *testing.T) {
	t.Parallel()

	ti := newTransitionInstance(t)
	cached, err := ti.startingCipher(t).DecideToWrite(t.Context(), ti.orgID, oauthColumns.UseCase)
	require.NoError(t, err)
	require.Equal(t, orgencryption.TransitionStateOrgKMS, cached.State)

	platformOnly := orgencryption.Copies{Platform: pgtype.Text{String: ti.platformCopy(t, "fixture"), Valid: true}, Org: pgtype.Text{}}
	_, err = ti.cipher.Open(t.Context(), cached, oauthColumns, platformOnly)
	require.ErrorIs(t, err, orgencryption.ErrUnreadable, "a platform-only copy is unreadable while the use case stays in org_kms")

	// The transition is reset to platform_key, as the demo seed does.
	_, err = repo.New(ti.conn).UpdateEncryptionTransitionState(t.Context(), repo.UpdateEncryptionTransitionStateParams{
		State:          string(orgencryption.TransitionStatePlatformKey),
		OrganizationID: ti.orgID,
		UseCase:        string(oauthColumns.UseCase),
		Generation:     cached.Generation,
	})
	require.NoError(t, err)

	plaintext, err := ti.cipher.Open(t.Context(), cached, oauthColumns, platformOnly)
	require.NoError(t, err)
	require.Equal(t, "fixture", string(plaintext))
}
