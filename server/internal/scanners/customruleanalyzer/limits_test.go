package customruleanalyzer_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	meteringv1 "github.com/speakeasy-api/gram/infra/gen/gram/metering/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/speakeasy-api/gram/server/internal/celeval"
	"github.com/speakeasy-api/gram/server/internal/metering"
	"github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/scanners/customruleanalyzer"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func costExceedingRiskExpr() string {
	parts := make([]string, 250)
	for i := range parts {
		parts[i] = fmt.Sprintf("%d", i)
	}
	list := "[" + strings.Join(parts, ",") + "]"
	return fmt.Sprintf(`%s.exists(a, %s.exists(b, a + b == -1))`, list, list)
}

func TestScan_StoredCostlyRuleFailsWithoutStoppingOtherRules(t *testing.T) {
	t.Parallel()

	conn := cloneDB(t)
	p := seedProject(t, conn)
	seedCustomRule(t, conn, p, "custom.aa_expensive", costExceedingRiskExpr())
	seedCustomRule(t, conn, p, "custom.zz_secret", `content.matchRegex("secret")`)

	scanner := newTestScanner(t, conn)
	req := scanReq(p, "here is a secret value", "custom.aa_expensive", "custom.zz_secret")

	result, err := scanner.Scan(t.Context(), req)
	require.ErrorIs(t, err, celeval.ErrCostLimit)
	require.False(t, result.Completed)
	require.Len(t, result.Findings, 1, "healthy rules must continue running when one stored rule exceeds the cost limit")
	require.Equal(t, "custom.zz_secret", result.Findings[0].RuleID)
}

func TestHandle_StoredCostlyRulePublishesHealthyRuleFindings(t *testing.T) {
	t.Parallel()

	conn := cloneDB(t)
	p := seedProject(t, conn)
	seedCustomRule(t, conn, p, "custom.aa_expensive", costExceedingRiskExpr())
	seedCustomRule(t, conn, p, "custom.ab_nested", `[1,2,3].exists(a, [1,2,3].exists(b, [1,2,3].exists(c, a + b + c == -1)))`)
	seedCustomRule(t, conn, p, "custom.zz_secret", `content.matchRegex("secret")`)

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	scanner, err := customruleanalyzer.NewScanner(logger, conn)
	require.NoError(t, err)
	pub, published := capturingPub(t)
	h := customruleanalyzer.NewHandler(logger, scanner, pub, metering.NewRiskRecorder(gcp.NewNoopPublisher[*meteringv1.MeterReading]()))

	req := newRequest(p, "here is a secret value", "custom.aa_expensive", "custom.ab_nested", "custom.zz_secret")
	require.NoError(t, h.Handle(t.Context(), req, gcp.MessageMetadata{}))
	require.Len(t, *published, 1, "healthy rule findings must be published")
	require.Equal(t, "custom.zz_secret", (*published)[0].GetRuleId())
	require.Contains(t, logBuf.String(), "custom.aa_expensive")
	require.Contains(t, logBuf.String(), "custom.ab_nested")
}

type cancelOnCloseRows struct {
	pgx.Rows
	onClose func()
}

func (r cancelOnCloseRows) Close() {
	r.Rows.Close()
	r.onClose()
}

type cancelAfterRuleLoadDB struct {
	repo.DBTX
	onLoaded func()
}

func (d cancelAfterRuleLoadDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := d.DBTX.Query(ctx, sql, args...) //nolint:glint // notestingrawsql: DBTX wrapper forwards SQLc queries to cancel after rule load.
	if err != nil {
		return nil, fmt.Errorf("forward query: %w", err)
	}
	return cancelOnCloseRows{Rows: rows, onClose: d.onLoaded}, nil
}

func TestHandle_CanceledSubscriberContextRetries(t *testing.T) {
	t.Parallel()

	conn := cloneDB(t)
	p := seedProject(t, conn)
	seedCustomRule(t, conn, p, "custom.secret", `content.matchRegex("secret")`)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// Cancel the subscriber context right after rules finish loading so the
	// handler exercises post-load evaluation cancellation rather than a DB load error.
	scanner, err := customruleanalyzer.NewScanner(testenv.NewLogger(t), cancelAfterRuleLoadDB{
		DBTX:     conn,
		onLoaded: cancel,
	})
	require.NoError(t, err)
	pub, published := capturingPub(t)
	h := customruleanalyzer.NewHandler(testenv.NewLogger(t), scanner, pub, metering.NewRiskRecorder(gcp.NewNoopPublisher[*meteringv1.MeterReading]()))

	req := newRequest(p, "here is a secret value", "custom.secret")
	err = h.Handle(ctx, req, gcp.MessageMetadata{})
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, "interrupted")
	require.Empty(t, *published)
}
