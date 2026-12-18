package transcriptbackfill

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/redis/go-redis/v9"
)

const (
	// DefaultMessagesPerSecond is the speed limit until staff set one: the
	// most messages a run seals a second, all chunks at once together. Every
	// commit on the database waits until the write-ahead log is flushed up to
	// it, so the log a run writes delays the commits of user requests. At
	// 1,000 a second, production's commit p95 rose from 2 ms to about 900 ms
	// and hook latency doubled. 300 a second writes about a third of that
	// log. A sealed message takes about 8 KiB, so the disk grows about 9 GiB
	// an hour, which its automatic growth stays far ahead of.
	DefaultMessagesPerSecond = 300

	// SlowestMessagesPerSecond is the lowest speed limit staff can set. A
	// chunk waits for the limit inside its activity, which times out after 3
	// minutes. At 50 a second a full chunk waits 80 seconds, which leaves room
	// for the 60 seconds the database may take to seal it. To seal nothing,
	// pause the run instead.
	SlowestMessagesPerSecond = 50

	// FastestMessagesPerSecond is the highest speed limit staff can set. It is
	// three times the 1,000 a second that made every commit wait on the
	// write-ahead log flush, which leaves room for a quiet or larger database
	// but keeps a typo from flooding it.
	FastestMessagesPerSecond = 3000

	// speedLimitKey holds the speed limit in Redis. There is one run at a
	// time, so there is one key, and it never expires.
	speedLimitKey = "chat-transcript-backfill:max-messages-per-second"
)

// ErrSpeedLimitOutOfRange means a speed limit is below
// SlowestMessagesPerSecond or above FastestMessagesPerSecond.
var ErrSpeedLimitOutOfRange = fmt.Errorf("the speed limit must be from %d to %d messages a second", SlowestMessagesPerSecond, FastestMessagesPerSecond)

// SpeedLimitReader gives the speed limit in force, in messages a second.
type SpeedLimitReader interface {
	Get(ctx context.Context) (int, error)
}

// FixedSpeedLimit is a speed limit that never changes.
type FixedSpeedLimit int

// Get returns the limit.
func (f FixedSpeedLimit) Get(context.Context) (int, error) {
	return int(f), nil
}

// SpeedLimit keeps the speed limit in Redis, so staff can change it while a
// run seals. A run reads it again every few seconds while it paces a chunk.
type SpeedLimit struct {
	redis *redis.Client
}

// NewSpeedLimit returns the speed limit kept in the Redis of client.
func NewSpeedLimit(client *redis.Client) *SpeedLimit {
	return &SpeedLimit{redis: client}
}

// Get returns the speed limit, or DefaultMessagesPerSecond when none is set.
// A stored value out of range is an error.
func (l *SpeedLimit) Get(ctx context.Context) (int, error) {
	raw, err := l.redis.Get(ctx, speedLimitKey).Result()
	if errors.Is(err, redis.Nil) {
		return DefaultMessagesPerSecond, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read chat transcript backfill speed limit: %w", err)
	}

	limit, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("parse chat transcript backfill speed limit %q: %w", raw, err)
	}
	if err := checkSpeedLimit(limit); err != nil {
		return 0, err
	}
	return limit, nil
}

// Set stores the speed limit. It fails with ErrSpeedLimitOutOfRange when
// the limit is out of range.
func (l *SpeedLimit) Set(ctx context.Context, limit int) error {
	if err := checkSpeedLimit(limit); err != nil {
		return err
	}
	if err := l.redis.Set(ctx, speedLimitKey, limit, 0).Err(); err != nil {
		return fmt.Errorf("store chat transcript backfill speed limit: %w", err)
	}
	return nil
}

func checkSpeedLimit(limit int) error {
	if limit < SlowestMessagesPerSecond || limit > FastestMessagesPerSecond {
		return fmt.Errorf("%d messages a second: %w", limit, ErrSpeedLimitOutOfRange)
	}
	return nil
}
