package platformmcp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
)

// stubAgentNameLister serves the live agents among the requested IDs, as the
// query does, and records what was asked for.
type stubAgentNameLister struct {
	rows  []agentsrepo.ListAgentNamesByIDsRow
	orgs  []string
	ids   [][]uuid.UUID
	calls int
}

func (s *stubAgentNameLister) ListAgentNamesByIDs(_ context.Context, arg agentsrepo.ListAgentNamesByIDsParams) ([]agentsrepo.ListAgentNamesByIDsRow, error) {
	s.calls++
	s.orgs = append(s.orgs, arg.OrganizationID)
	s.ids = append(s.ids, arg.Ids)
	out := []agentsrepo.ListAgentNamesByIDsRow{}
	for _, row := range s.rows {
		for _, id := range arg.Ids {
			if row.ID == id {
				out = append(out, row)
			}
		}
	}
	return out, nil
}

// Without an authorization engine only the agents the caller owns, and is not
// awaiting reassignment of, are named. Someone else's agent and an agent the
// query does not return (deleted, or of another organization) get no name, and
// only the distinct agents on the page are looked up.
func TestReadableAgentNamesAppliesTheAgentVisibilityRule(t *testing.T) {
	t.Parallel()

	principal := Principal{UserID: "user-owner", OrganizationID: "org-1"}
	own, latched, foreign, deleted, offPage := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	lister := &stubAgentNameLister{rows: []agentsrepo.ListAgentNamesByIDsRow{
		{ID: own, Name: "Own agent", OwnerUserID: principal.UserID, OwnerReassignmentRequiredAt: pgtype.Timestamptz{}},
		{ID: latched, Name: "Latched agent", OwnerUserID: principal.UserID, OwnerReassignmentRequiredAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}},
		{ID: foreign, Name: "Someone else's agent", OwnerUserID: "user-other", OwnerReassignmentRequiredAt: pgtype.Timestamptz{}},
		{ID: offPage, Name: "Off page agent", OwnerUserID: principal.UserID, OwnerReassignmentRequiredAt: pgtype.Timestamptz{}},
	}}

	names, err := readableAgentNames(t.Context(), lister, nil, principal, []string{own.String(), latched.String(), foreign.String(), deleted.String(), own.String(), "not-a-uuid"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{own.String(): "Own agent"}, names)
	require.Equal(t, []string{"org-1"}, lister.orgs, "agents are read from the caller's organization only")
	require.Equal(t, [][]uuid.UUID{{own, latched, foreign, deleted}}, lister.ids, "only the distinct agents on the page are read")
}

func TestReadableAgentNamesSkipsTheLookupWithoutAgents(t *testing.T) {
	t.Parallel()

	lister := &stubAgentNameLister{}
	names, err := readableAgentNames(t.Context(), lister, nil, Principal{UserID: "u", OrganizationID: "o"}, []string{"", "not-a-uuid"})
	require.NoError(t, err)
	require.Empty(t, names)
	require.Zero(t, lister.calls)

	names, err = readableAgentNames(t.Context(), nil, nil, Principal{UserID: "u", OrganizationID: "o"}, []string{uuid.NewString()})
	require.NoError(t, err)
	require.Empty(t, names)
}

func TestParseAgentFilterAcceptsOnlyAnExactAgentUUID(t *testing.T) {
	t.Parallel()

	id := "1d2c3b4a-0000-4000-8000-0000000000a1"
	got, ok := parseAgentFilter("")
	require.True(t, ok)
	require.Empty(t, got, "an omitted filter selects nothing")
	got, ok = parseAgentFilter(strings.ToUpper(id))
	require.True(t, ok)
	require.Equal(t, id, got)
	for _, raw := range []string{" ", "\t", " " + id, id + " ", "\t" + id, " " + id + " ", "not-a-uuid", uuid.Nil.String()} {
		_, ok := parseAgentFilter(raw)
		require.False(t, ok, "agent_id %q", raw)
	}
}

func TestToolCallActorKind(t *testing.T) {
	t.Parallel()

	require.Equal(t, toolCallUserKindAgent, toolCallActorKind("agent_id", uuid.NewString()))
	require.Equal(t, toolCallUserKindPerson, toolCallActorKind("email", "person@example.test"))
	require.Equal(t, toolCallUserKindPerson, toolCallActorKind("external_user_id", "ext"))
	require.Equal(t, toolCallUserKindPerson, toolCallActorKind("user_id", "user"))
	require.Empty(t, toolCallActorKind("unknown", "Unknown"))
	require.Empty(t, toolCallActorKind("email", ""))
	require.Empty(t, toolCallAgentID("agent_id", "not-a-uuid"))
	require.Empty(t, toolCallAgentID("agent_id", uuid.Nil.String()))
	require.Empty(t, toolCallAgentID("email", uuid.NewString()))
}
