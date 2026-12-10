package orgencryption_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestChannelsMessages_StorageMigrationUnavailable(t *testing.T) {
	t.Parallel()

	parsed, err := orgencryption.ParseUseCase("channels-messages")
	require.NoError(t, err)
	require.Equal(t, orgencryption.UseCaseChannelsMessages, parsed)

	// A zero-value manager proves refusals happen before touching storage,
	// provisioning keys, or publishing audit events.
	var transitions orgencryption.Transitions
	_, err = transitions.Get(t.Context(), "org_example", parsed)
	require.ErrorIs(t, err, orgencryption.ErrTransitionNotAllowed)
	_, err = transitions.Enroll(t.Context(), "org_example", parsed, orgencryption.SystemActor())
	require.ErrorIs(t, err, orgencryption.ErrTransitionNotAllowed)
	_, err = transitions.StartInOrgKMS(t.Context(), "org_example", parsed, orgencryption.SystemActor())
	require.ErrorIs(t, err, orgencryption.ErrTransitionNotAllowed)

	ti := newTestInstance(t)
	manager := orgencryption.NewTransitions(testenv.NewLogger(t), ti.conn, nil, nil, orgencryption.TransitionsConfig{})
	listed, err := manager.List(t.Context(), ti.orgID)
	require.NoError(t, err)
	for _, transition := range listed {
		require.NotEqual(t, parsed, transition.UseCase, "plaintext channels messages must not be reported as platform-key encrypted")
	}
}

func TestChannelsMessages_SealAndOpen(t *testing.T) {
	t.Parallel()

	ti := newTestInstance(t)
	ctx := t.Context()
	require.NoError(t, ti.fixture.Provisioner.EnsureUseCase(ctx, ti.orgID, orgencryption.UseCaseChannelsMessages, orgencryption.SystemActor()))

	encryptor, err := ti.fixture.Service.For(ti.orgID, orgencryption.UseCaseChannelsMessages)
	require.NoError(t, err)
	sealed, err := encryptor.Encrypt(ctx, "channels_messages.body_org_encrypted", []byte("handoff"))
	require.NoError(t, err)
	opened, err := encryptor.Decrypt(ctx, "channels_messages.body_org_encrypted", sealed)
	require.NoError(t, err)
	require.Equal(t, []byte("handoff"), opened)

	transcripts, err := ti.fixture.Service.For(ti.orgID, orgencryption.UseCaseChatTranscripts)
	require.NoError(t, err)
	_, err = transcripts.Decrypt(ctx, "channels_messages.body_org_encrypted", sealed)
	require.Error(t, err, "a channels message body opened under another use case")
}
