package activities_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/transcriptstoretest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// encryptTitleChat moves the chat's messages to encrypted mode.
func encryptTitleChat(t *testing.T, c titleTestChat) *transcriptstore.Transcripts {
	t.Helper()
	store := transcriptstoretest.NewStore(t, c.conn, c.orgID)
	messages, err := transcriptstore.NewTranscripts(store).ListLatestGenerationChatMessages(t.Context(), c.conn, c.projectID, c.chatID)
	require.NoError(t, err)
	ids := make([]uuid.UUID, len(messages))
	for i, m := range messages {
		ids[i] = m.ID
	}
	return transcriptstoretest.EncryptExisting(t, c.conn, store, c.orgID, c.projectID, c.chatID, ids)
}

// Title generation reads the conversation through the transcripts, so an
// encrypted project is titled from the same prompt as a plaintext one.
func TestGenerateChatTitle_EncryptedModeSendsTheSamePrompt(t *testing.T) {
	t.Parallel()

	titled := func(encrypted bool) string {
		tc := newTitleTestChat(t, "generatetitle_encrypted", chat.DefaultChatTitle)
		tc.addMessage(t, "user", "we need to rotate the signing key for the staging tenant")
		tc.addMessage(t, "assistant", "Rotate it in the key manager, then redeploy the auth service.")
		var transcripts *transcriptstore.Transcripts
		if encrypted {
			transcripts = encryptTitleChat(t, tc)
		}
		stub := &titleCompletionStub{title: "Staging Signing Key Rotation"}
		act := activities.NewGenerateChatTitle(testenv.NewLogger(t), tc.conn, stub, transcripts)
		require.NoError(t, act.Do(t.Context(), activities.GenerateChatTitleArgs{
			ChatID: tc.chatID.String(), OrgID: tc.orgID, ProjectID: tc.projectID.String(),
		}))
		require.Equal(t, "Staging Signing Key Rotation", tc.get(t).Title.String)
		prompt := stub.prompt.Load()
		require.NotNil(t, prompt)
		return *prompt
	}

	plain := titled(false)
	require.Contains(t, plain, "rotate the signing key")
	require.Equal(t, plain, titled(true))
}
