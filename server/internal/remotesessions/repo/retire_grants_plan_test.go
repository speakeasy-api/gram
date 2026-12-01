package repo_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

type retireGrantsPlanCapture struct {
	repo.DBTX
	sql  string
	args []any
}

func (c *retireGrantsPlanCapture) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.sql, c.args = sql, args
	rows, err := c.DBTX.Query(ctx, sql, args...) //nolint:glint // notestingrawsql: wrapper forwards the SQLc-generated statement while capturing it for EXPLAIN
	if err != nil {
		return nil, fmt.Errorf("execute captured retire grants query: %w", err)
	}
	return rows, nil
}

type retireGrantsPlanNode struct {
	NodeType     string                 `json:"Node Type"`
	RelationName string                 `json:"Relation Name"`
	IndexName    string                 `json:"Index Name"`
	Plans        []retireGrantsPlanNode `json:"Plans"`
}

func collectUserSessionsScans(node retireGrantsPlanNode, out *[]retireGrantsPlanNode) {
	if node.RelationName == "user_sessions" {
		*out = append(*out, node)
	}
	for _, child := range node.Plans {
		collectUserSessionsScans(child, out)
	}
}

// Retiring an issuer's grants must look up live downstream sessions through a
// live-row partial index, not by scanning user_sessions once per grant.
func TestRetireOrphanedGrantsForDeletedIssuerUsesLiveSessionIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	container, clone, err := testenv.NewTestPostgres(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, container.Terminate(context.Background())) })
	pool, err := clone(t, "retire_grants_plan")
	require.NoError(t, err)

	tx, err := pool.Begin(ctx) //nolint:glint // notestingrawsql: SET LOCAL planner control must share the EXPLAIN transaction
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })

	capture := &retireGrantsPlanCapture{DBTX: tx}
	_, err = repo.New(capture).RetireOrphanedGrantsForDeletedIssuer(ctx, repo.RetireOrphanedGrantsForDeletedIssuerParams{
		UserSessionIssuerID: uuid.New(),
		ProjectID:           uuid.New(),
		OrganizationID:      "org_retire_grants_plan",
	})
	require.NoError(t, err)
	require.NotEmpty(t, capture.sql)

	// Rule out sequential scans so the plan shows which indexes the predicates can use.
	_, err = tx.Exec(ctx, "SET LOCAL enable_seqscan = off") //nolint:glint // notestingrawsql: planner control for this transaction's EXPLAIN
	require.NoError(t, err)
	var raw []byte
	err = tx.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+capture.sql, capture.args...).Scan(&raw) //nolint:glint // notestingrawsql: EXPLAIN of the SQLc-generated statement
	require.NoError(t, err)

	var plan []struct {
		Plan retireGrantsPlanNode `json:"Plan"`
	}
	require.NoError(t, json.Unmarshal(raw, &plan))
	require.Len(t, plan, 1)

	var scans []retireGrantsPlanNode
	collectUserSessionsScans(plan[0].Plan, &scans)
	require.NotEmpty(t, scans, "plan: %s", raw)
	liveSessionIndexes := []string{"user_sessions_subject_idx", "user_sessions_user_session_issuer_id_jti_idx"}
	for _, scan := range scans {
		require.Contains(t, liveSessionIndexes, scan.IndexName, "plan: %s", raw)
	}
}
