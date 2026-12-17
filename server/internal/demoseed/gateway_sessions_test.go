//go:build demoseed_safety

package demoseed

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// Every seeded session sits on the one shared MCP sign-in, so a gateway's
// Connections tab tells them apart only by the endpoint each signed in for:
// it lists its own sessions and no other gateway's or server's.
func TestGatewayConnectionsListOnlyTheirOwnSessions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	spec := DefaultSpec()
	seedLocalPostgres(ctx, t, db, spec)

	serverURL, err := parseServerURL(testServerURL)
	require.NoError(t, err)
	s := &seeder{spec: spec, now: time.Now(), serverURL: serverURL}
	list := func(gateway uuid.UUID, slug string) []uuid.UUID {
		t.Helper()
		rows, err := usersessionsrepo.New(db).ListGatewaySessions(ctx, usersessionsrepo.ListGatewaySessionsParams{
			OrganizationID: spec.OrgID,
			IssuerIds:      []uuid.UUID{s.signIn()},
			Resources:      []string{s.endpointResource(slug)},
			Status:         "",
			Search:         "",
			CreatedAfter:   pgtype.Timestamptz{},
			CreatedBefore:  pgtype.Timestamptz{},
			ServerID:       uuid.NullUUID{},
			ProviderID:     uuid.NullUUID{},
			ProjectIds:     []uuid.UUID{s.projectID()},
			CursorID:       uuid.NullUUID{},
			Sort:           "",
			CursorTime:     pgtype.Timestamptz{},
			LimitValue:     500,
			GatewayID:      uuid.NullUUID{UUID: gateway, Valid: true},
		})
		require.NoError(t, err)
		ids := make([]uuid.UUID, len(rows))
		for i, row := range rows {
			ids[i] = row.ID
		}
		return ids
	}

	// The managed agent's session is issuer-wide, as the product mints it, so
	// it lists on every gateway.
	agent := s.det("managed-agent-session-1")
	require.ElementsMatch(t, []uuid.UUID{agent}, list(s.det("metamcp-code"), spec.OrgSlug+"-code-gateway"),
		"no one signed in to the Python Code Gateway")
	require.ElementsMatch(t,
		[]uuid.UUID{agent, s.det("user-session-10"), s.det("user-session-11")},
		list(s.det("metamcp-1"), spec.OrgSlug+"-gateway"),
		"the Multi-Server Gateway lists only the two sessions that signed in to it")
}
