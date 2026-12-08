package attemptlog_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/attemptlog"
)

// Excluded servers travel as an external table: tens of thousands of ids keep the query small,
// each query sends its own table, and no ids means no table.
func TestFilters_ExcludeServersThroughAnExternalTable(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	start := f.now.Add(-2 * time.Hour)
	for _, server := range []uuid.UUID{f.server, f.other} {
		a := f.attempt(f.org, f.project, server, start)
		f.row(a, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderUnavailable, true, time.Second, person("u1"))
	}
	f.insert()
	s := f.scope()
	s.IssuerServerIDs = []string{f.server.String(), f.other.String()}

	excluded := make([]string, 0, 20_001)
	for range 20_000 {
		excluded = append(excluded, uuid.NewString())
	}
	excluded = append(excluded, f.other.String())

	for _, tc := range []struct {
		name    string
		exclude []string
		want    uint64
	}{
		{"no ids, no table", nil, 2},
		{"20,001 ids", excluded, 1},
	} {
		filters := attemptlog.Filters{ExcludeServerIDs: tc.exclude}
		var reasons []attemptlog.FacetValue
		var buckets []attemptlog.TimeCount
		eg, ctx := errgroup.WithContext(t.Context())
		eg.Go(func() error {
			var err error
			if reasons, err = attemptlog.CountByReason(ctx, f.ch, s, filters, f.now); err != nil {
				return fmt.Errorf("count by reason: %w", err)
			}
			return nil
		})
		eg.Go(func() error {
			var err error
			if buckets, err = attemptlog.CountOver(ctx, f.ch, s, filters, 10*time.Minute, f.now); err != nil {
				return fmt.Errorf("count over time: %w", err)
			}
			return nil
		})
		require.NoError(t, eg.Wait(), tc.name)
		require.Len(t, reasons, 1, tc.name)
		require.Equal(t, tc.want, reasons[0].Attempts, tc.name)
		var chart uint64
		for _, b := range buckets {
			chart += b.Attempts
		}
		require.Equal(t, tc.want, chart, tc.name)
		require.Len(t, list(t, f, s, filters), int(tc.want), tc.name)
		counts, err := attemptlog.Count(t.Context(), f.ch, s, filters, f.now)
		require.NoError(t, err)
		require.Equal(t, tc.want, counts.Total, tc.name)
	}
}
