package activities

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.temporal.io/sdk/activity"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/background/activities/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
)

// CollectOpenRouterDailySpendArgs selects a half-open range of completed UTC
// days. The scheduled workflow overlaps recent runs so upstream restatements
// replace previously collected values.
type CollectOpenRouterDailySpendArgs struct {
	// StartDay is the first UTC day to collect.
	StartDay time.Time

	// EndDay is the exclusive UTC day boundary.
	EndDay time.Time
}

// CollectOpenRouterDailySpendResult identifies organizations whose billable
// key spend is fresh and gap-free for every known invoice source day.
type CollectOpenRouterDailySpendResult struct {
	ReadyOrganizationIDs         []string
	BillableKeyPolicyFingerprint string
}

// CollectOpenRouterDailySpend stores billing-grade daily spend for every live
// platform-managed OpenRouter key.
type CollectOpenRouterDailySpend struct {
	logger      *slog.Logger
	db          *pgxpool.Pool
	spendClient openrouter.SpendClient
}

func NewCollectOpenRouterDailySpend(
	logger *slog.Logger,
	db *pgxpool.Pool,
	spendClient openrouter.SpendClient,
) *CollectOpenRouterDailySpend {
	return &CollectOpenRouterDailySpend{
		logger:      logger.With(attr.SlogComponent("collect_openrouter_daily_spend")),
		db:          db,
		spendClient: spendClient,
	}
}

func (c *CollectOpenRouterDailySpend) Do(ctx context.Context, args CollectOpenRouterDailySpendArgs) error {
	_, err := c.DoWithResult(ctx, args)
	return err
}

func (c *CollectOpenRouterDailySpend) DoWithResult(ctx context.Context, args CollectOpenRouterDailySpendArgs) (CollectOpenRouterDailySpendResult, error) {
	startDay, err := exactUTCDay(args.StartDay)
	if err != nil {
		return CollectOpenRouterDailySpendResult{}, fmt.Errorf("validate openrouter spend start day: %w", err)
	}
	endDay, err := exactUTCDay(args.EndDay)
	if err != nil {
		return CollectOpenRouterDailySpendResult{}, fmt.Errorf("validate openrouter spend end day: %w", err)
	}
	if !startDay.Before(endDay) {
		return CollectOpenRouterDailySpendResult{}, errors.New("validate openrouter spend range: start day must precede end day")
	}

	queries := repo.New(c.db)
	targets, err := queries.ListOpenRouterDailySpendTargets(ctx)
	if err != nil {
		return CollectOpenRouterDailySpendResult{}, fmt.Errorf("list openrouter daily spend targets: %w", err)
	}

	ledgerCutover, err := c.ledgerCutover(ctx, queries, endDay)
	if err != nil {
		return CollectOpenRouterDailySpendResult{}, err
	}

	var failures []error
	billableTargets := make(map[string]int)
	readyBillableTargets := make(map[string]int)
	for _, target := range targets {
		if openrouter.KeyType(target.KeyType).IsBillable() {
			billableTargets[target.OrganizationID]++
		}
	}
	for i, target := range targets {
		keyType := openrouter.KeyType(target.KeyType).OrDefault()
		canonicalKeyType := string(keyType)
		isBillable := keyType.IsBillable()
		if err := keyType.Validate(); err != nil {
			failures = append(failures, fmt.Errorf("collect spend for organization %s: %w", target.OrganizationID, err))
			c.recordHeartbeat(ctx, i+1, len(targets))
			continue
		}

		targetStart := startDay
		createdDay := startOfUTCDay(target.CreatedAt.Time)
		if createdDay.After(targetStart) {
			targetStart = createdDay
		}
		if isBillable {
			recoveryStart, err := queries.GetOpenRouterDailySpendRecoveryStartDay(ctx, repo.GetOpenRouterDailySpendRecoveryStartDayParams{
				TargetKeyType:        canonicalKeyType,
				TargetOrganizationID: pgtype.Text{String: target.OrganizationID, Valid: true},
				TargetEarliestDay:    pgtype.Date{Time: createdDay, InfinityModifier: pgtype.Finite, Valid: true},
				TargetEndDay:         pgtype.Date{Time: endDay, InfinityModifier: pgtype.Finite, Valid: true},
			})
			if err != nil {
				failures = append(failures, fmt.Errorf("find spend recovery start for organization %s: %w", target.OrganizationID, err))
				c.recordHeartbeat(ctx, i+1, len(targets))
				continue
			}
			if recoveryStart.Valid && recoveryStart.Time.Before(targetStart) {
				targetStart = startOfUTCDay(recoveryStart.Time)
			}
		}
		if !targetStart.Before(endDay) {
			if isBillable {
				readyBillableTargets[target.OrganizationID]++
			}
			c.recordHeartbeat(ctx, i+1, len(targets))
			continue
		}

		// Network access intentionally finishes before the transaction begins.
		// A slow management API must not hold a database connection or locks.
		spendByDay, err := c.targetSpend(ctx, queries, target.OrganizationID, canonicalKeyType, target.KeyHash, targetStart, endDay, ledgerCutover)
		if err != nil {
			wrapped := fmt.Errorf("collect spend for organization %s key type %s: %w", target.OrganizationID, canonicalKeyType, err)
			failures = append(failures, wrapped)
			c.logger.ErrorContext(ctx, "collect openrouter daily spend",
				attr.SlogOrganizationID(target.OrganizationID),
				attr.SlogOpenRouterKeyType(canonicalKeyType),
				attr.SlogError(err),
			)
			c.recordHeartbeat(ctx, i+1, len(targets))
			continue
		}

		if err := c.storeTargetDays(ctx, target.OrganizationID, canonicalKeyType, targetStart, endDay, spendByDay); err != nil {
			failures = append(failures, fmt.Errorf("store spend for organization %s key type %s: %w", target.OrganizationID, canonicalKeyType, err))
			c.logger.ErrorContext(ctx, "store openrouter daily spend",
				attr.SlogOrganizationID(target.OrganizationID),
				attr.SlogOpenRouterKeyType(canonicalKeyType),
				attr.SlogError(err),
			)
			c.recordHeartbeat(ctx, i+1, len(targets))
			continue
		}
		if isBillable {
			missing, err := queries.CountOpenRouterInvoiceSpendGaps(ctx, repo.CountOpenRouterInvoiceSpendGapsParams{
				TargetKeyType:        canonicalKeyType,
				TargetOrganizationID: pgtype.Text{String: target.OrganizationID, Valid: true},
				TargetEarliestDay:    pgtype.Date{Time: createdDay, InfinityModifier: pgtype.Finite, Valid: true},
				TargetEndDay:         pgtype.Date{Time: endDay, InfinityModifier: pgtype.Finite, Valid: true},
			})
			if err != nil {
				failures = append(failures, fmt.Errorf("check invoice spend gaps for organization %s: %w", target.OrganizationID, err))
			} else if missing > 0 {
				failures = append(failures, fmt.Errorf("organization %s has %d unresolved invoice spend gaps", target.OrganizationID, missing))
			} else {
				readyBillableTargets[target.OrganizationID]++
			}
		}
		c.recordHeartbeat(ctx, i+1, len(targets))
	}

	result := CollectOpenRouterDailySpendResult{
		ReadyOrganizationIDs:         make([]string, 0, len(billableTargets)),
		BillableKeyPolicyFingerprint: openrouter.BillableKeyPolicyFingerprint(),
	}
	for _, target := range targets {
		required, seen := billableTargets[target.OrganizationID]
		if seen && readyBillableTargets[target.OrganizationID] == required {
			result.ReadyOrganizationIDs = append(result.ReadyOrganizationIDs, target.OrganizationID)
			delete(billableTargets, target.OrganizationID)
		}
	}

	if len(failures) > 0 {
		c.logger.WarnContext(ctx, "some OpenRouter daily spend targets were not ready",
			attr.SlogError(errors.Join(failures...)))
	}
	return result, nil
}

// ledgerCutover returns the first UTC day the usage ledger is complete for:
// the day after it first recorded anything, since that first day is partial.
// Spend for an organization's own key comes from the ledger only from then
// on, so earlier spend OpenRouter reported is never replaced with the
// ledger's absence of it. With no ledger, it is endDay.
func (c *CollectOpenRouterDailySpend) ledgerCutover(ctx context.Context, queries *repo.Queries, endDay time.Time) (time.Time, error) {
	firstDay, err := queries.GetOpenRouterUsageLedgerFirstDay(ctx)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return endDay, nil
	case err != nil:
		return time.Time{}, fmt.Errorf("read first usage ledger day: %w", err)
	}
	return startOfUTCDay(firstDay.Time).AddDate(0, 0, 1), nil
}

// targetSpend returns a key's daily spend over [startDay, endDay), keyed by
// UTC date. It comes from the usage ledger, which meters every generation
// whichever credential sent it. Only for an organization key's days before
// ledgerCutover, which the ledger does not cover, does it come from
// OpenRouter's record of that key.
func (c *CollectOpenRouterDailySpend) targetSpend(
	ctx context.Context,
	queries *repo.Queries,
	organizationID string,
	keyType string,
	keyHash pgtype.Text,
	startDay time.Time,
	endDay time.Time,
	ledgerCutover time.Time,
) (map[string]pgtype.Numeric, error) {
	ledgerStart := startDay
	if keyHash.Valid && ledgerCutover.After(ledgerStart) {
		ledgerStart = ledgerCutover
	}
	if ledgerStart.After(endDay) {
		ledgerStart = endDay
	}

	spendByDay := make(map[string]pgtype.Numeric)
	if startDay.Before(ledgerStart) {
		result, err := c.spendClient.GetDailySpend(ctx, keyHash.String, startDay, ledgerStart)
		if err != nil {
			return nil, fmt.Errorf("read openrouter spend: %w", err)
		}
		upstream, err := validateDailySpendResult(result, startDay, ledgerStart)
		if err != nil {
			return nil, fmt.Errorf("validate spend: %w", err)
		}
		maps.Copy(spendByDay, upstream)

		// OpenRouter's record of the organization's own key never includes
		// what it sent with federated access tokens, which the ledger did
		// meter on these days (the ledger's partial first day in particular).
		if err := c.addFederatedSpend(ctx, queries, organizationID, keyType, startDay, ledgerStart, spendByDay); err != nil {
			return nil, err
		}
	}

	if ledgerStart.Before(endDay) {
		days, err := queries.ListOpenRouterUsageDays(ctx, repo.ListOpenRouterUsageDaysParams{
			OrganizationID: organizationID,
			KeyType:        keyType,
			StartDay:       pgtype.Date{Time: ledgerStart, InfinityModifier: pgtype.Finite, Valid: true},
			EndDay:         pgtype.Date{Time: endDay, InfinityModifier: pgtype.Finite, Valid: true},
		})
		if err != nil {
			return nil, fmt.Errorf("read metered daily usage: %w", err)
		}
		for _, day := range days {
			if err := validateDailySpendNumeric(day.SpendUsd); err != nil {
				return nil, fmt.Errorf("metered usage for %s: %w", day.Day.Time.Format(time.DateOnly), err)
			}
			spendByDay[startOfUTCDay(day.Day.Time).Format(time.DateOnly)] = day.SpendUsd
		}
	}

	return spendByDay, nil
}

// addFederatedSpend adds the ledger's federated usage over [startDay, endDay)
// to spendByDay, rounded to the six fractional digits it is stored with.
func (c *CollectOpenRouterDailySpend) addFederatedSpend(
	ctx context.Context,
	queries *repo.Queries,
	organizationID string,
	keyType string,
	startDay time.Time,
	endDay time.Time,
	spendByDay map[string]pgtype.Numeric,
) error {
	days, err := queries.ListOpenRouterFederatedUsageDays(ctx, repo.ListOpenRouterFederatedUsageDaysParams{
		OrganizationID: organizationID,
		KeyType:        keyType,
		StartDay:       pgtype.Date{Time: startDay, InfinityModifier: pgtype.Finite, Valid: true},
		EndDay:         pgtype.Date{Time: endDay, InfinityModifier: pgtype.Finite, Valid: true},
	})
	if err != nil {
		return fmt.Errorf("read federated daily usage: %w", err)
	}

	for _, day := range days {
		dayKey := startOfUTCDay(day.Day.Time).Format(time.DateOnly)
		total, ok := new(big.Rat).SetString(day.SpendUsd)
		if !ok {
			return fmt.Errorf("parse federated usage for %s", dayKey)
		}
		if existing, ok := spendByDay[dayKey]; ok {
			value, err := existing.Value()
			if err != nil {
				return fmt.Errorf("read spend for %s: %w", dayKey, err)
			}
			text, _ := value.(string)
			upstream, ok := new(big.Rat).SetString(text)
			if !ok {
				return fmt.Errorf("parse spend for %s", dayKey)
			}
			total.Add(total, upstream)
		}

		var combined pgtype.Numeric
		if err := combined.Scan(total.FloatString(6)); err != nil {
			return fmt.Errorf("represent spend for %s: %w", dayKey, err)
		}
		if err := validateDailySpendNumeric(combined); err != nil {
			return fmt.Errorf("spend for %s: %w", dayKey, err)
		}
		spendByDay[dayKey] = combined
	}
	return nil
}

func (c *CollectOpenRouterDailySpend) storeTargetDays(
	ctx context.Context,
	organizationID string,
	keyType string,
	startDay time.Time,
	endDay time.Time,
	spendByDay map[string]pgtype.Numeric,
) error {
	tx, err := c.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin daily spend transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	txQueries := repo.New(tx)
	for day := startDay; day.Before(endDay); day = day.AddDate(0, 0, 1) {
		spend, ok := spendByDay[day.Format(time.DateOnly)]
		if !ok {
			spend = pgtype.Numeric{Int: nil, Exp: 0, NaN: false, InfinityModifier: pgtype.Finite, Valid: true}
			if err := spend.Scan("0"); err != nil {
				return fmt.Errorf("represent zero daily spend: %w", err)
			}
		}
		if err := txQueries.UpsertOpenRouterDailySpend(ctx, repo.UpsertOpenRouterDailySpendParams{
			TargetOrganizationID: organizationID,
			TargetKeyType:        keyType,
			TargetDay:            pgtype.Date{Time: day, InfinityModifier: pgtype.Finite, Valid: true},
			TargetSpendUsd:       spend,
		}); err != nil {
			return fmt.Errorf("upsert daily spend for %s: %w", day.Format(time.DateOnly), err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit daily spend transaction: %w", err)
	}
	return nil
}

func validateDailySpendResult(result openrouter.DailySpendResult, startDay, endDay time.Time) (map[string]pgtype.Numeric, error) {
	if result.Source != openrouter.DailySpendSourceAnalytics && result.Source != openrouter.DailySpendSourceActivity {
		return nil, fmt.Errorf("unknown spend source %q", result.Source)
	}

	spendByDay := make(map[string]pgtype.Numeric, len(result.Days))
	for _, row := range result.Days {
		day, err := exactUTCDay(row.Day)
		if err != nil {
			return nil, fmt.Errorf("validate result day: %w", err)
		}
		if day.Before(startDay) || !day.Before(endDay) {
			return nil, fmt.Errorf("result day %s is outside requested range", day.Format(time.DateOnly))
		}
		dayKey := day.Format(time.DateOnly)
		if _, exists := spendByDay[dayKey]; exists {
			return nil, fmt.Errorf("result contains duplicate day %s", dayKey)
		}

		var spend pgtype.Numeric
		if err := spend.Scan(strings.TrimSpace(row.SpendUSD)); err != nil || !spend.Valid || spend.NaN || spend.InfinityModifier != pgtype.Finite || spend.Int == nil {
			return nil, fmt.Errorf("result day %s has invalid spend %q", dayKey, row.SpendUSD)
		}
		if spend.Int.Sign() < 0 {
			return nil, fmt.Errorf("result day %s has negative spend", dayKey)
		}
		if err := validateDailySpendNumeric(spend); err != nil {
			return nil, fmt.Errorf("result day %s: %w", dayKey, err)
		}
		spendByDay[dayKey] = spend
	}
	return spendByDay, nil
}

// validateDailySpendNumeric ensures PostgreSQL NUMERIC(14,6) can persist the
// upstream decimal without rounding or overflowing. Multiplying by 10^6 must
// produce an integer no larger than the column's 14-digit scaled maximum.
func validateDailySpendNumeric(spend pgtype.Numeric) error {
	scaled := new(big.Int).Set(spend.Int)
	scaledExponent := int64(spend.Exp) + 6
	if scaledExponent >= 0 {
		scaled.Mul(scaled, new(big.Int).Exp(big.NewInt(10), big.NewInt(scaledExponent), nil))
	} else {
		divisor := new(big.Int).Exp(big.NewInt(10), big.NewInt(-scaledExponent), nil)
		quotient, remainder := new(big.Int), new(big.Int)
		quotient.QuoRem(scaled, divisor, remainder)
		if remainder.Sign() != 0 {
			return errors.New("spend has more than 6 non-zero fractional digits")
		}
		scaled = quotient
	}

	maxScaled := new(big.Int).Sub(new(big.Int).Exp(big.NewInt(10), big.NewInt(14), nil), big.NewInt(1))
	if scaled.Cmp(maxScaled) > 0 {
		return errors.New("spend exceeds NUMERIC(14,6) precision")
	}
	return nil
}

func exactUTCDay(value time.Time) (time.Time, error) {
	day := startOfUTCDay(value)
	if !value.Equal(day) {
		return time.Time{}, fmt.Errorf("%s is not a UTC midnight", value.Format(time.RFC3339))
	}
	return day, nil
}

func startOfUTCDay(value time.Time) time.Time {
	value = value.UTC()
	return time.Date(value.Year(), value.Month(), value.Day(), 0, 0, 0, 0, time.UTC)
}

func (c *CollectOpenRouterDailySpend) recordHeartbeat(ctx context.Context, processed, total int) {
	if activity.IsActivity(ctx) {
		activity.RecordHeartbeat(ctx, map[string]int{"processed": processed, "total": total})
	}
}
