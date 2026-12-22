package activities

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problemalerts"
)

// MCPConnectionProblemAlerts logs the listed suspected connection problems for staff alerting.
type MCPConnectionProblemAlerts struct {
	reader *problemalerts.Reader
}

func NewMCPConnectionProblemAlerts(logger *slog.Logger, db *pgxpool.Pool, chConn clickhouse.Conn, logsEnabled func(context.Context, string) (bool, error)) *MCPConnectionProblemAlerts {
	return &MCPConnectionProblemAlerts{reader: problemalerts.NewReader(logger.With(attr.SlogComponent("mcp_connection_problem_alerts")), chConn, db, logsEnabled)}
}

func (m *MCPConnectionProblemAlerts) Do(ctx context.Context) (*problemalerts.Result, error) {
	stop := startActivityHeartbeat(ctx)
	defer stop()

	res, err := m.reader.Run(ctx, time.Now().UTC())
	if err != nil {
		return nil, fmt.Errorf("report suspected connection problems: %w", err)
	}
	return &res, nil
}
