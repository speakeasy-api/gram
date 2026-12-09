package chrepo

import (
	"context"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/Masterminds/squirrel"
)

// sq is the squirrel statement builder pre-configured for ClickHouse (uses ?
// placeholders).
var sq = squirrel.StatementBuilder.PlaceholderFormat(squirrel.Question)

// chWriterInsertContext configures the async insert used by the agent_events
// writers: the server may batch concurrent inserts, but the call waits for the
// flush so the Pub/Sub batch handler only acks durably accepted rows. Failed
// inserts are returned to the handler, which nacks the batch for redelivery.
func chWriterInsertContext(ctx context.Context) context.Context {
	return clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
		"async_insert":          1,
		"wait_for_async_insert": 1,
	}))
}
