package activities

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/background/activities/repo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
)

const (
	meterUsageUpstreamUSD     = "gram.openrouter.usage.upstream_usd"
	meterUsageMeteredUSD      = "gram.openrouter.usage.metered_usd"
	meterUsageMismatchedCount = "gram.openrouter.usage.mismatches"
)

// CompareOpenRouterUsageLedgerArgs selects the UTC day to compare.
type CompareOpenRouterUsageLedgerArgs struct {
	// Day is a UTC midnight. It should be old enough that OpenRouter no
	// longer restates its spend.
	Day time.Time
}

// UsageComparison is the ledger total beside OpenRouter's for one shared
// federated key on the compared day.
type UsageComparison struct {
	Credential  string
	KeyType     string
	UpstreamUSD float64
	MeteredUSD  float64
	// Mismatches is 1 when the totals differ by more than the tolerance.
	Mismatches int
}

// CompareOpenRouterUsageLedgerResult reports one day's comparison.
type CompareOpenRouterUsageLedgerResult struct {
	// Skipped is true when the ledger has no complete day to compare yet.
	Skipped     bool
	Comparisons []UsageComparison
}

// CompareOpenRouterUsageLedger checks the usage ledger against the spend
// OpenRouter reports, for one UTC day: per key type, the ledger's federated
// total against the spend of the shared key federated access tokens act as,
// when its hash is configured. The shared key is the only OpenRouter-side
// record of federated traffic, so this is what shows whether metering misses
// any. It reports through metrics and logs and changes no data.
type CompareOpenRouterUsageLedger struct {
	logger      *slog.Logger
	db          *pgxpool.Pool
	spendClient openrouter.SpendClient
}

func NewCompareOpenRouterUsageLedger(logger *slog.Logger, db *pgxpool.Pool, spendClient openrouter.SpendClient) *CompareOpenRouterUsageLedger {
	return &CompareOpenRouterUsageLedger{
		logger:      logger.With(attr.SlogComponent("compare_openrouter_usage_ledger")),
		db:          db,
		spendClient: spendClient,
	}
}

func (c *CompareOpenRouterUsageLedger) Do(ctx context.Context, args CompareOpenRouterUsageLedgerArgs) (CompareOpenRouterUsageLedgerResult, error) {
	day, err := exactUTCDay(args.Day)
	if err != nil {
		return CompareOpenRouterUsageLedgerResult{}, fmt.Errorf("validate usage comparison day: %w", err)
	}
	// Only configured shared keys are compared; with none there is nothing
	// to read the ledger for.
	sharedKeys := make(map[openrouter.KeyType]string, len(openrouter.AllKeyTypes))
	for _, keyType := range openrouter.AllKeyTypes {
		if hash, ok := c.spendClient.SharedKeyHash(keyType); ok {
			sharedKeys[keyType] = hash
		}
	}
	if len(sharedKeys) == 0 {
		return CompareOpenRouterUsageLedgerResult{Skipped: true, Comparisons: nil}, nil
	}

	queries := repo.New(c.db)

	firstDay, err := queries.GetOpenRouterUsageLedgerFirstDay(ctx)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// A shared key is configured but nothing has ever been metered.
		// Either there is no federated traffic, and OpenRouter reports none
		// either, or metering is failing: comparing against zero shows the
		// difference.
	case err != nil:
		return CompareOpenRouterUsageLedgerResult{}, fmt.Errorf("read first usage ledger day: %w", err)
	case !day.After(firstDay.Time):
		// The ledger's first day is partial: it started recording mid-day.
		return CompareOpenRouterUsageLedgerResult{Skipped: true, Comparisons: nil}, nil
	}

	comparisons, err := c.compareFederated(ctx, queries, day, sharedKeys)
	if err != nil {
		return CompareOpenRouterUsageLedgerResult{Skipped: false, Comparisons: comparisons}, err
	}

	return CompareOpenRouterUsageLedgerResult{Skipped: false, Comparisons: comparisons}, nil
}

// compareFederated compares the federated ledger total of each key type in
// sharedKeys with that shared key's spend.
func (c *CompareOpenRouterUsageLedger) compareFederated(ctx context.Context, queries *repo.Queries, day time.Time, sharedKeys map[openrouter.KeyType]string) ([]UsageComparison, error) {
	rows, err := queries.SumFederatedOpenRouterUsage(ctx, pgtype.Date{Time: day, InfinityModifier: pgtype.Finite, Valid: true})
	if err != nil {
		return nil, fmt.Errorf("sum federated usage: %w", err)
	}
	metered := make(map[string]string, len(rows))
	for _, row := range rows {
		metered[row.KeyType] = row.MeteredUsd
	}

	comparisons := make([]UsageComparison, 0, len(openrouter.AllKeyTypes))
	var failures []error
	for _, keyType := range openrouter.AllKeyTypes {
		hash, ok := sharedKeys[keyType]
		if !ok {
			continue
		}

		upstream, err := c.sharedKeySpend(ctx, hash, day)
		if err != nil {
			c.logger.ErrorContext(ctx, "read shared OpenRouter key spend", attr.SlogOpenRouterKeyType(string(keyType)), attr.SlogError(err))
			failures = append(failures, fmt.Errorf("read %s shared key spend: %w", keyType, err))
			continue
		}
		meteredRaw, ok := metered[string(keyType)]
		if !ok {
			meteredRaw = "0"
		}
		meteredUSD, ok := new(big.Rat).SetString(meteredRaw)
		if !ok {
			return nil, fmt.Errorf("parse metered %s usage %q", keyType, meteredRaw)
		}

		upstreamFloat, _ := upstream.Float64()
		meteredFloat, _ := meteredUSD.Float64()
		comparison := UsageComparison{
			Credential:  string(openrouter.UsageCredentialFederated),
			KeyType:     string(keyType),
			UpstreamUSD: upstreamFloat,
			MeteredUSD:  meteredFloat,
			Mismatches:  0,
		}
		if !usageWithinTolerance(upstream, meteredUSD) {
			comparison.Mismatches = 1
			drift, _ := new(big.Rat).Sub(meteredUSD, upstream).Float64()
			c.logger.WarnContext(ctx, "usage ledger differs from OpenRouter spend for a shared federated key",
				attr.SlogOpenRouterKeyType(string(keyType)),
				attr.SlogOpenRouterUsageDriftUSD(drift),
			)
		}
		comparisons = append(comparisons, comparison)
	}

	// The comparisons that did complete are reported either way. A
	// configured key whose spend could not be read fails the activity, so
	// Temporal retries it rather than the day going unchecked.
	for _, comparison := range comparisons {
		recordUsageComparison(ctx, comparison)
	}
	if len(failures) > 0 {
		return comparisons, errors.Join(failures...)
	}
	return comparisons, nil
}

// sharedKeySpend returns a shared key's exact spend on day. It checks the
// response's shape and that amounts are finite and nonnegative, but not the
// billing table's storage precision: nothing here is stored.
func (c *CompareOpenRouterUsageLedger) sharedKeySpend(ctx context.Context, hash string, day time.Time) (*big.Rat, error) {
	endDay := day.AddDate(0, 0, 1)
	result, err := c.spendClient.GetDailySpend(ctx, hash, day, endDay)
	if err != nil {
		return nil, fmt.Errorf("query spend: %w", err)
	}
	if result.Source != openrouter.DailySpendSourceAnalytics && result.Source != openrouter.DailySpendSourceActivity {
		return nil, fmt.Errorf("unknown spend source %q", result.Source)
	}

	total := new(big.Rat)
	for _, row := range result.Days {
		rowDay, err := exactUTCDay(row.Day)
		if err != nil {
			return nil, fmt.Errorf("validate result day: %w", err)
		}
		if !rowDay.Equal(day) {
			return nil, fmt.Errorf("result day %s is outside the requested day", rowDay.Format(time.DateOnly))
		}
		amount, ok := new(big.Rat).SetString(strings.TrimSpace(row.SpendUSD))
		if !ok || amount.Sign() < 0 {
			return nil, fmt.Errorf("result day %s has invalid spend %q", rowDay.Format(time.DateOnly), row.SpendUSD)
		}
		total.Add(total, amount)
	}
	return total, nil
}

// usageWithinTolerance reports whether metered is within the larger of one
// cent and one percent of upstream. It compares exact decimals, so a
// difference of exactly one cent is within tolerance.
func usageWithinTolerance(upstream, metered *big.Rat) bool {
	tolerance := new(big.Rat).Abs(upstream)
	tolerance.Mul(tolerance, big.NewRat(1, 100))
	if minimum := big.NewRat(1, 100); tolerance.Cmp(minimum) < 0 {
		tolerance = minimum
	}
	diff := new(big.Rat).Sub(metered, upstream)
	return diff.Abs(diff).Cmp(tolerance) <= 0
}

var (
	usageComparisonInstrumentsOnce sync.Once
	usageUpstreamGauge             metric.Float64Gauge
	usageMeteredGauge              metric.Float64Gauge
	usageMismatchGauge             metric.Int64Gauge
)

func recordUsageComparison(ctx context.Context, comparison UsageComparison) {
	usageComparisonInstrumentsOnce.Do(func() {
		meter := otel.GetMeterProvider().Meter("github.com/speakeasy-api/gram/server/internal/background/activities")
		if g, err := meter.Float64Gauge(meterUsageUpstreamUSD, metric.WithDescription("OpenRouter's reported spend for the compared UTC day. Recorded once per daily comparison, so monitors need a lookback longer than a day."), metric.WithUnit("USD")); err == nil {
			usageUpstreamGauge = g
		}
		if g, err := meter.Float64Gauge(meterUsageMeteredUSD, metric.WithDescription("Usage ledger total for the compared UTC day. Recorded once per daily comparison, so monitors need a lookback longer than a day."), metric.WithUnit("USD")); err == nil {
			usageMeteredGauge = g
		}
		if g, err := meter.Int64Gauge(meterUsageMismatchedCount, metric.WithDescription("Shared keys whose usage ledger total differed from OpenRouter's spend beyond tolerance on the compared UTC day. Recorded once per daily comparison, so monitors need a lookback longer than a day."), metric.WithUnit("{mismatch}")); err == nil {
			usageMismatchGauge = g
		}
	})

	attrs := metric.WithAttributes(attr.OpenRouterUsageCredential(comparison.Credential), attr.OpenRouterKeyType(comparison.KeyType))
	if usageUpstreamGauge != nil {
		usageUpstreamGauge.Record(ctx, comparison.UpstreamUSD, attrs)
	}
	if usageMeteredGauge != nil {
		usageMeteredGauge.Record(ctx, comparison.MeteredUSD, attrs)
	}
	if usageMismatchGauge != nil {
		usageMismatchGauge.Record(ctx, int64(comparison.Mismatches), attrs)
	}
}
