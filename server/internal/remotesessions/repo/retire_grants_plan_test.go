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

func collectRelationScans(node retireGrantsPlanNode, relation string, out *[]retireGrantsPlanNode) {
	if node.RelationName == relation {
		*out = append(*out, node)
	}
	for _, child := range node.Plans {
		collectRelationScans(child, relation, out)
	}
}

// A Bitmap Heap Scan names its indexes on the Bitmap Index Scan children.
func collectIndexNames(node retireGrantsPlanNode, out *[]string) {
	if node.IndexName != "" {
		*out = append(*out, node.IndexName)
	}
	for _, child := range node.Plans {
		collectIndexNames(child, out)
	}
}

// Retiring an issuer's grants must start from the subject's live sessions, not
// scan user_sessions or every selection in the project once per grant.
func TestRetireOrphanedGrantsForDeletedIssuerDrivesFromSubjectSessions(t *testing.T) {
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

	var version string
	require.NoError(t, tx.QueryRow(ctx, "SHOW server_version").Scan(&version)) //nolint:glint // notestingrawsql: report the PostgreSQL version that produced this plan
	t.Logf("PostgreSQL %s", version)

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
	collectRelationScans(plan[0].Plan, "user_sessions", &scans)
	require.NotEmpty(t, scans, "user_sessions missing from plan: %s", raw)
	for _, scan := range scans {
		require.NotEqual(t, "Seq Scan", scan.NodeType, "user_sessions is sequentially scanned: %s", raw)
		var indexes []string
		collectIndexNames(scan, &indexes)
		require.Contains(t, indexes, "user_sessions_subject_idx", "user_sessions is not looked up by subject: %s", raw)
	}
}
