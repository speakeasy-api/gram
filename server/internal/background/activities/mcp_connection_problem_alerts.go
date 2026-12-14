package activities

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problemalerts"
)

// MCPConnectionProblemAlerts logs the listed suspected connection problems for staff alerting.
type MCPConnectionProblemAlerts struct {
	sweeper *problemalerts.Sweeper
}

func NewMCPConnectionProblemAlerts(logger *slog.Logger, db *pgxpool.Pool, chConn clickhouse.Conn, logsEnabled func(context.Context, string) (bool, error)) *MCPConnectionProblemAlerts {
	return &MCPConnectionProblemAlerts{sweeper: problemalerts.NewSweeper(logger, chConn, db, logsEnabled)}
}

func (m *MCPConnectionProblemAlerts) Do(ctx context.Context) (*problemalerts.Result, error) {
	stop := startActivityHeartbeat(ctx)
	defer stop()

	res, err := m.sweeper.Run(ctx, time.Now().UTC())
	if err != nil {
		return nil, fmt.Errorf("report suspected connection problems: %w", err)
	}
	return &res, nil
}
