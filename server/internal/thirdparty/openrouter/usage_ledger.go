package openrouter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
)

const meterUnmeteredGenerations = "gram.openrouter.usage.unmetered_generations"

var (
	usageInstrumentsOnce sync.Once
	unmeteredGenerations metric.Int64Counter
)

// countUnmeteredGeneration counts a platform-billed generation that could not
// be metered because OpenRouter reported no cost for it. Each one is spend
// the ledger undercounts.
func countUnmeteredGeneration(ctx context.Context, api UsageAPI) {
	usageInstrumentsOnce.Do(func() {
		meter := otel.GetMeterProvider().Meter("github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter")
		if c, err := meter.Int64Counter(meterUnmeteredGenerations, metric.WithDescription("Platform-billed OpenRouter generations missing from the usage ledger because no cost was reported."), metric.WithUnit("{generation}")); err == nil {
			unmeteredGenerations = c
		}
	})
	if unmeteredGenerations != nil {
		unmeteredGenerations.Add(ctx, 1, metric.WithAttributes(attr.OpenRouterUsageAPI(string(api))))
	}
}

// UsageAPI names the OpenRouter API that served a metered generation.
type UsageAPI string

const (
	UsageAPICompletion UsageAPI = "completion"
	UsageAPIEmbedding  UsageAPI = "embedding"
	UsageAPIDecision   UsageAPI = "decision"
)

// UsageCredential names how a metered generation authenticated.
type UsageCredential string

const (
	// UsageCredentialOrganizationKey is the organization's own OpenRouter key.
	// OpenRouter also meters this traffic per key, which makes it the
	// reference the ledger is checked against.
	UsageCredentialOrganizationKey UsageCredential = "organization_key"

	// UsageCredentialFederated is a federated access token acting as a
	// shared key. The ledger is the only per-organization record of it.
	UsageCredentialFederated UsageCredential = "federated"
)

// UsageRecord is one platform-billed OpenRouter generation.
type UsageRecord struct {
	// GenerationID is OpenRouter's id for the generation. When empty, a
	// local id is generated, and the record cannot be deduplicated.
	GenerationID string

	OrgID   string
	KeyType KeyType
	API     UsageAPI

	// UsageSource is the product surface that made the request, when known.
	UsageSource string

	// CostUSD is the cost OpenRouter reported for the generation.
	CostUSD float64

	// CompletedAt selects the UTC day the cost is attributed to.
	CompletedAt time.Time
}

// UsageRecorder meters platform-billed OpenRouter usage per organization.
type UsageRecorder interface {
	// RecordUsage adds one generation to the organization's usage. Recording
	// a generation id that is already recorded is a no-op.
	RecordUsage(ctx context.Context, record UsageRecord) error
}

// usageWriteTimeout bounds one background ledger write, connection-pool
// acquisition included, so a saturated database cannot keep metering
// goroutines alive indefinitely.
const usageWriteTimeout = 10 * time.Second

// MeterPlatformUsage records a platform-billed generation in the background,
// so the inference caller never waits on the database. cost is what
// OpenRouter reported; a nil cost cannot be metered, so it is counted in
// gram.openrouter.usage.unmetered_generations and logged instead. Failures are
// logged: the generation has already been served and billed upstream.
func MeterPlatformUsage(ctx context.Context, logger *slog.Logger, recorder UsageRecorder, record UsageRecord, cost *float64) {
	ctx = context.WithoutCancel(ctx)
	if cost == nil || math.IsNaN(*cost) || math.IsInf(*cost, 0) || *cost < 0 {
		countUnmeteredGeneration(ctx, record.API)
		logger.WarnContext(ctx, "openrouter generation reported no usable cost; it is not metered",
			attr.SlogOrganizationID(record.OrgID), attr.SlogGenAIResponseID(record.GenerationID), attr.SlogOpenRouterUsageAPI(string(record.API)))
		return
	}
	record.CostUSD = *cost

	go func() {
		writeCtx, cancel := context.WithTimeout(ctx, usageWriteTimeout)
		defer cancel()
		if err := recorder.RecordUsage(writeCtx, record); err != nil {
			logger.ErrorContext(writeCtx, "failed to meter openrouter usage", attr.SlogError(err),
				attr.SlogOrganizationID(record.OrgID), attr.SlogGenAIResponseID(record.GenerationID))
		}
	}()
}

// usageCredential reports how this process authenticates inference of the
// given key type. Federation is configured per process, so every request of
// that key type takes the same path.
func (o *OpenRouter) usageCredential(keyType KeyType) UsageCredential {
	if o.federation.Configured(inferenceIdentity(keyType)) {
		return UsageCredentialFederated
	}
	return UsageCredentialOrganizationKey
}

// RecordUsage writes record to the usage ledger and adds it to the
// organization's daily total.
func (o *OpenRouter) RecordUsage(ctx context.Context, record UsageRecord) error {
	keyType := record.KeyType.OrDefault()
	if err := keyType.Validate(); err != nil {
		return fmt.Errorf("record openrouter usage: %w", err)
	}

	params, err := usageRecordParams(record, keyType, o.usageCredential(keyType))
	if err != nil {
		return fmt.Errorf("record openrouter usage: %w", err)
	}

	if _, err := o.repo.RecordOpenRouterUsage(ctx, params); err != nil {
		return fmt.Errorf("record openrouter usage: %w", err)
	}

	return nil
}

// usageRecordParams validates record and converts it to query parameters.
func usageRecordParams(record UsageRecord, keyType KeyType, credential UsageCredential) (repo.RecordOpenRouterUsageParams, error) {
	if record.OrgID == "" {
		return repo.RecordOpenRouterUsageParams{}, errors.New("organization id is required")
	}
	switch record.API {
	case UsageAPICompletion, UsageAPIEmbedding, UsageAPIDecision:
	default:
		return repo.RecordOpenRouterUsageParams{}, fmt.Errorf("unknown usage api %q", record.API)
	}
	if math.IsNaN(record.CostUSD) || math.IsInf(record.CostUSD, 0) || record.CostUSD < 0 {
		return repo.RecordOpenRouterUsageParams{}, fmt.Errorf("invalid cost %v", record.CostUSD)
	}
	if record.CompletedAt.IsZero() {
		return repo.RecordOpenRouterUsageParams{}, errors.New("completion time is required")
	}

	id := strings.TrimSpace(record.GenerationID)
	if id == "" {
		id = "local-" + uuid.NewString()
	}

	var cost pgtype.Numeric
	if err := cost.Scan(strconv.FormatFloat(record.CostUSD, 'f', -1, 64)); err != nil {
		return repo.RecordOpenRouterUsageParams{}, fmt.Errorf("convert cost: %w", err)
	}

	completed := record.CompletedAt.UTC()
	day := time.Date(completed.Year(), completed.Month(), completed.Day(), 0, 0, 0, 0, time.UTC)

	return repo.RecordOpenRouterUsageParams{
		ID:             id,
		OrganizationID: record.OrgID,
		KeyType:        string(keyType),
		Credential:     string(credential),
		Api:            string(record.API),
		UsageSource:    usageSourceText(record.UsageSource),
		Day:            pgtype.Date{Time: day, InfinityModifier: pgtype.Finite, Valid: true},
		CostUsd:        cost,
	}, nil
}

// usageSourceText binds the optional usage source. It can be caller-supplied
// text, so invalid UTF-8 and NUL bytes, which PostgreSQL rejects in text, are
// removed: a malformed label must not stop the charge from being recorded.
func usageSourceText(source string) pgtype.Text {
	source = strings.ReplaceAll(strings.ToValidUTF8(source, ""), "\x00", "")
	return pgtype.Text{String: source, Valid: source != ""}
}

// meteredMonthUsage returns the organization's metered usage of keyType in
// the UTC calendar month containing now: the same window as OpenRouter's
// monthly limit reset.
func (o *OpenRouter) meteredMonthUsage(ctx context.Context, orgID string, keyType KeyType, now time.Time) (float64, error) {
	now = now.UTC()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	used, err := o.repo.SumOpenRouterUsage(ctx, repo.SumOpenRouterUsageParams{
		OrganizationID: orgID,
		KeyType:        string(keyType.OrDefault()),
		StartDay:       pgtype.Date{Time: start, InfinityModifier: pgtype.Finite, Valid: true},
		EndDay:         pgtype.Date{Time: start.AddDate(0, 1, 0), InfinityModifier: pgtype.Finite, Valid: true},
	})
	if err != nil {
		return 0, fmt.Errorf("sum metered openrouter usage: %w", err)
	}
	return used, nil
}
