package assistants

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	tokenrepo "github.com/speakeasy-api/gram/server/internal/auth/assistanttokens/repo"
	"github.com/stretchr/testify/require"
)

func TestKitATEThreadIsolation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	core, conn, key, chat := kitSessionFixture(t)
	q := assistantrepo.New(conn)
	sibling := key
	var err error
	sibling.ThreadID, err = q.UpsertAssistantThread(ctx, assistantrepo.UpsertAssistantThreadParams{ProjectID: key.ProjectID, AssistantID: key.AssistantID, ChatID: chat, CorrelationID: "other", SourceKind: sourceKindSlack, SourceRefJson: []byte(`{}`)})
	require.NoError(t, err)
	// The fixture queues an event on the original thread only.
	key, sibling = sibling, key
	_, err = core.StoreKitRuntimeSession(ctx, key, "first")
	require.NoError(t, err)
	_, err = core.StoreKitRuntimeSession(ctx, sibling, "second")
	require.NoError(t, err)
	require.NoError(t, q.SetAssistantRuntimeBackendForTest(ctx, assistantrepo.SetAssistantRuntimeBackendForTestParams{RuntimeID: key.RuntimeID, ProjectID: key.ProjectID, Backend: runtimeBackendATE}))
	now := time.Now()
	issuer := uuid.New()
	actor := func(name string, until time.Time) kitATEThread {
		return kitATEThread{ActorName: name, ActorUID: uuid.NewString(), Configured: true, WarmUntil: until, Workload: &KitWorkloadBinding{IssuerID: issuer, Subject: "actor/test/" + name}}
	}
	idle := actor("first", now.Add(-time.Hour))
	busy := actor("second", now.Add(time.Hour))
	m := kitATEMetadata{RuntimeID: key.RuntimeID, ProjectID: key.ProjectID, AssistantID: key.AssistantID, Atespace: "test", Threads: map[string]kitATEThread{key.ThreadID.String(): idle, sibling.ThreadID.String(): busy}}
	save := func() []byte {
		raw, err := json.Marshal(m)
		require.NoError(t, err)
		require.NoError(t, q.UpdateAssistantRuntimeMetadata(ctx, assistantrepo.UpdateAssistantRuntimeMetadataParams{ProjectID: key.ProjectID, RuntimeID: key.RuntimeID, BackendMetadataJson: raw}))
		return raw
	}
	warm := pgtype.Timestamptz{Time: busy.WarmUntil, Valid: true, InfinityModifier: pgtype.Finite}
	require.True(t, kitCheckpointDue(runtimeBackendATE, warm, save(), now))
	eligible, err := q.ListIdleATEThreads(ctx, assistantrepo.ListIdleATEThreadsParams{ProjectID: key.ProjectID, AssistantID: key.AssistantID, IdleBefore: warm})
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{key.ThreadID}, eligible)
	tokens := tokenrepo.New(conn)
	params := tokenrepo.ListKitWorkloadBindingsParams{ProjectID: key.ProjectID, OrganizationID: "org-test", IssuerID: issuer.String(), Subject: idle.Workload.Subject, ActorUid: idle.ActorUID}
	rows, err := tokens.ListKitWorkloadBindings(ctx, params)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.True(t, rows[0].Active)
	for _, uid := range []string{"", busy.ActorUID} {
		mismatch := params
		mismatch.ActorUid = uid
		stale, err := tokens.ListKitWorkloadBindings(ctx, mismatch)
		require.NoError(t, err)
		require.Len(t, stale, 1)
		require.False(t, stale[0].Active)
	}
	binding, err := json.Marshal(idle.Workload)
	require.NoError(t, err)
	matches, err := tokens.ListKitInferenceSessionBindings(ctx, tokenrepo.ListKitInferenceSessionBindingsParams{ProjectID: uuid.NullUUID{UUID: key.ProjectID, Valid: true}, AssistantID: uuid.NullUUID{UUID: key.AssistantID, Valid: true}, RuntimeID: uuid.NullUUID{UUID: key.RuntimeID, Valid: true}, WorkloadBinding: binding})
	require.NoError(t, err)
	require.Len(t, matches, 1)
	require.Equal(t, key.ThreadID, matches[0].ThreadID)
	idle.Checkpointed = true
	idle.Configured = false
	m.Threads[key.ThreadID.String()] = idle
	require.False(t, kitCheckpointDue(runtimeBackendATE, warm, save(), now))
	rows, err = tokens.ListKitWorkloadBindings(ctx, params)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.False(t, rows[0].Active)
}
