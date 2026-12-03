package aivendors

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// LoadWithRemovedCap reads the catalog keeping at most removedCap removed documents.
func LoadWithRemovedCap(ctx context.Context, db *pgxpool.Pool, validate func(*Snapshot) error, removedCap int64) (*Snapshot, []error, error) {
	return load(ctx, db, validate, removedCap)
}

// RefreshWithRemovedCap refreshes the store keeping at most removedCap removed documents.
func (s *Store) RefreshWithRemovedCap(ctx context.Context, db *pgxpool.Pool, logger *slog.Logger, validate func(*Snapshot) error, removedCap int64) error {
	return s.refresh(ctx, db, logger, validate, removedCap)
}

// RemovedTruncatedGauge collects the ai_catalog.removed_documents.truncated gauge once.
func (s *Store) RemovedTruncatedGauge(logger *slog.Logger) (int64, error) {
	reader := sdkmetric.NewManualReader()
	_, stop := s.refreshMetrics(logger, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	defer stop()
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &collected); err != nil {
		return 0, fmt.Errorf("collect metrics: %w", err)
	}
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			if data, ok := m.Data.(metricdata.Gauge[int64]); ok && m.Name == meterRemovedTruncated {
				return data.DataPoints[0].Value, nil
			}
		}
	}
	return -1, nil
}
