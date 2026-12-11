package triggers

import (
	"context"
	"encoding/json"
	"fmt"
	"math/bits"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/robfig/cron"

	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

const (
	// MaxTriggersPerProject bounds the triggers a project holds. Each cron
	// trigger owns a Temporal schedule and each webhook trigger a public
	// ingress URL; 100 leaves room for many assistants and integrations in one
	// project while bounding the schedules and endpoints a project can create.
	MaxTriggersPerProject = 100

	// MinCronInterval is the shortest gap allowed between two firings of a
	// cron schedule when it is set. Every firing starts a Temporal workflow,
	// so a one-minute schedule costs about 43,200 starts a month; five minutes
	// matches the shortest interval the platform's own sweeps use.
	MinCronInterval = 5 * time.Minute
)

// ErrTriggerLimitReached reports that a project holds MaxTriggersPerProject
// triggers, so a new one is refused.
var ErrTriggerLimitReached = fmt.Errorf("project has reached the limit of %d triggers", MaxTriggersPerProject)

// requireTriggerCapacity serializes trigger creation for a project and refuses
// a new trigger once the project holds MaxTriggersPerProject. Callers run it
// first in the creating transaction: the lock is held until that transaction
// ends, so the count and the insert that follows cannot interleave with a
// concurrent create.
func requireTriggerCapacity(ctx context.Context, tx pgx.Tx, projectID uuid.UUID) error {
	queries := triggerrepo.New(tx)
	if err := queries.LockProjectTriggerCreation(ctx, projectID); err != nil {
		return fmt.Errorf("lock project trigger creation: %w", err)
	}

	count, err := queries.CountProjectTriggerInstances(ctx, projectID)
	if err != nil {
		return fmt.Errorf("count project triggers: %w", err)
	}
	if count >= MaxTriggersPerProject {
		return fmt.Errorf("%w: %w; delete a trigger before creating another", ErrBadRequest, ErrTriggerLimitReached)
	}
	return nil
}

// requireChangedCronInterval applies requireCronInterval to a cron schedule
// that differs from previousSchedule. A trigger saved with a shorter interval
// keeps that schedule and stays editable until its schedule changes.
func requireChangedCronInterval(definition Definition, config Config, previousSchedule string) error {
	if definition.Slug != DefinitionSlugCron {
		return nil
	}

	schedule, err := definition.ExtractSchedule(config)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBadRequest, err)
	}
	if schedule == previousSchedule {
		return nil
	}
	return requireCronInterval(schedule)
}

// storedCronSchedule returns the schedule saved in a cron trigger's config, or
// an empty string when the config holds none.
func storedCronSchedule(configJSON []byte) string {
	var stored cronTriggerConfig
	if err := json.Unmarshal(configJSON, &stored); err != nil {
		return ""
	}
	return stored.Schedule
}

// requireCronInterval refuses a cron schedule whose consecutive firings can
// fall less than MinCronInterval apart.
func requireCronInterval(schedule string) error {
	gap, err := shortestCronGap(schedule)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBadRequest, err)
	}
	if gap < MinCronInterval {
		return fmt.Errorf("%w: schedule %q fires %s apart; cron schedules must fire at least %s apart", ErrBadRequest, schedule, gap, MinCronInterval)
	}
	return nil
}

const (
	// minutesPerHour and hoursPerDay bound the minute and hour fields of a
	// standard cron expression.
	minutesPerHour = 60
	hoursPerDay    = 24

	// cronFieldMask keeps the value bits of a parsed cron field. The parser
	// sets the top bit to mark a field written as "*", which is not a value.
	cronFieldMask = 1<<63 - 1
)

// shortestCronGap returns the shortest time between two consecutive firings
// of a standard cron expression. It reads the parsed minute and hour fields
// rather than sampling upcoming firings, so a close pair that occurs once a
// day or once a year is found as reliably as one that occurs every hour.
//
// Gaps of an hour or more are reported as at least time.Hour. The gap from
// the last firing at 23:00 to the first at 00:00 counts only when the day,
// month and weekday fields select two consecutive dates.
func shortestCronGap(schedule string) (time.Duration, error) {
	parsed, err := cron.ParseStandard(schedule)
	if err != nil {
		return 0, fmt.Errorf("parse schedule: %w", err)
	}

	switch spec := parsed.(type) {
	case cron.ConstantDelaySchedule:
		return spec.Delay, nil
	case *cron.SpecSchedule:
		return shortestSpecGap(spec)
	default:
		return 0, fmt.Errorf("unsupported schedule %q", schedule)
	}
}

func shortestSpecGap(spec *cron.SpecSchedule) (time.Duration, error) {
	minuteBits := spec.Minute & cronFieldMask
	hourBits := spec.Hour & cronFieldMask
	if minuteBits == 0 || hourBits == 0 {
		return 0, fmt.Errorf("schedule selects no minute or hour")
	}

	shortest := time.Hour
	first := bits.TrailingZeros64(minuteBits)
	last := first
	for minute := first + 1; minute < minutesPerHour; minute++ {
		if minuteBits&(1<<minute) == 0 {
			continue
		}
		shortest = min(shortest, time.Duration(minute-last)*time.Minute)
		last = minute
	}

	// The last firing of one hour and the first of the next are this far
	// apart whenever two adjacent hours are selected: within one day, or 23
	// and 0 on two consecutive selected dates.
	// The calendar scan runs last and only when the wraparound gap could
	// lower the result.
	wraparound := time.Duration(minutesPerHour-last+first) * time.Minute
	if wraparound >= shortest {
		return shortest, nil
	}
	withinDay := hourBits&(hourBits>>1) != 0
	midnightHours := hourBits&(1<<(hoursPerDay-1)) != 0 && hourBits&1 != 0
	if withinDay || (midnightHours && selectsConsecutiveDates(spec)) {
		shortest = wraparound
	}
	return shortest, nil
}

// gregorianCycleYears is the length of the Gregorian calendar cycle: after
// 400 years both weekdays and leap years repeat, so a date pattern found in
// one cycle recurs in every cycle.
const gregorianCycleYears = 400

// selectsConsecutiveDates reports whether the schedule's day-of-month, month
// and day-of-week fields select two consecutive dates anywhere in one
// Gregorian cycle.
func selectsConsecutiveDates(spec *cron.SpecSchedule) bool {
	day := time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC)
	end := day.AddDate(gregorianCycleYears, 0, 1)
	previous := false
	for ; day.Before(end); day = day.AddDate(0, 0, 1) {
		current := specSelectsDate(spec, day)
		if previous && current {
			return true
		}
		previous = current
	}
	return false
}

// specSelectsDate reports whether a schedule fires on a date under
// Temporal's rule, which runs the stored expression: the month, day-of-month
// and day-of-week fields must all match. A "*" field sets every value bit, so
// it matches any date.
func specSelectsDate(spec *cron.SpecSchedule, date time.Time) bool {
	return spec.Month&(1<<uint(date.Month())) != 0 &&
		spec.Dom&(1<<uint(date.Day())) != 0 &&
		spec.Dow&(1<<uint(date.Weekday())) != 0
}
