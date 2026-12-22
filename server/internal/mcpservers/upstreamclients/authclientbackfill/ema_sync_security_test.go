package authclientbackfill

import (
	"context"
	"testing"
	"time"

	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/require"
)

func TestSyncEMABinding_SerializesSharedRegistration(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	usi := f.userSessionIssuer()
	f.serverAt(gatewayResource, usi)
	client, issuer := f.emaClient()
	binding := f.binding(usi, issuer, client, gatewayResource, []string{"read"})
	first := testenv.BeginTx(t, t.Context(), f.pool)
	require.NoError(t, SyncEMABinding(t.Context(), first, f.orgID, binding))

	second := testenv.BeginTx(t, t.Context(), f.pool)
	firstPID := first.Conn().PgConn().PID()
	secondPID := second.Conn().PgConn().PID()
	bounded, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		err := SyncEMABinding(bounded, second, f.orgID, binding)
		if err == nil {
			err = second.Commit(bounded)
		}
		done <- err
	}()
	// Observe the second writer blocked by the first transaction, rather than
	// assuming it reached the preparation lock before a short deadline.
	require.Eventually(t, func() bool {
		var waiting bool
		err := f.pool.QueryRow(bounded, "SELECT $1::int = ANY(pg_blocking_pids($2::int))", firstPID, secondPID).Scan(&waiting) //nolint:glint // notestingrawsql: live backend lock instrumentation, not application data.
		return err == nil && waiting
	}, 5*time.Second, 10*time.Millisecond, "second preparation never blocked on the first writer")
	require.NoError(t, first.Commit(t.Context()))
	require.NoError(t, <-done)
	require.Len(t, f.live(TypeEMA), 1)
}
