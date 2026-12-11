// Package lifecycleactivity reads existing organization-wide activity evidence.
// It does not classify inactivity or authorize lifecycle transitions.
package lifecycleactivity

import (
	"context"
	"fmt"
	"reflect"
	"time"
)

const (
	MaxWindow     = 90 * 24 * time.Hour
	SourceTimeout = 5 * time.Second
	MaxSources    = 16
)

// Window selects an exact organization and a half-open observation interval.
// It deliberately has no user or project selector.
type Window struct {
	OrganizationID string
	From           time.Time
	To             time.Time
}

func (w Window) valid() bool {
	return w.OrganizationID != "" && !w.From.IsZero() && !w.To.IsZero() && w.From.Before(w.To) && w.To.Sub(w.From) <= MaxWindow
}

// Observation contains only safe timestamps. Complete means the bounded read
// exhausted its source, not that the source retained every historical event.
// Adapters may return a positive timestamp alongside an error or truncated read.
type Observation struct {
	Latest             time.Time
	StaffSupportLatest time.Time
	// UnclassifiedLatest retains organization-attributed activity whose customer
	// versus staff provenance cannot be established. It is not customer evidence.
	UnclassifiedLatest time.Time
	Complete           bool
}

// Source reads an existing signal with trusted organization attribution. It must
// honor cancellation, use bounded reads, and exclude unauthenticated traffic and
// platform maintenance. Staff support is reported separately from customer use.
// MCP and customer-workload adapters can implement this without a common writer.
type Source interface {
	Name() string
	Read(context.Context, Window) (Observation, error)
}

type State string

const (
	Positive        State = "positive"
	SuccessfulEmpty State = "successful_empty"
	Unavailable     State = "unavailable"
)

// Result preserves positive evidence even when collection is incomplete. An
// unavailable result never establishes inactivity. Errors are deliberately not
// exposed: provider messages can contain credentials or customer payloads.
type Result struct {
	Source             string
	State              State
	Latest             time.Time
	StaffSupportLatest time.Time
	// UnclassifiedLatest retains organization-attributed activity whose customer
	// versus staff provenance cannot be established. It is not customer evidence.
	UnclassifiedLatest time.Time
	Complete           bool
}

type Report struct {
	Window  Window
	Sources []Result
}

// Read independently reads each configured source. Only invalid configuration
// fails the whole operation; one source failure cannot erase another's evidence.
// Callers choose the sources required for their assessment. Historical HTTP
// logs are not required for recurring checks. This report never authorizes
// demotion or substitutes for the mandatory final broad scan.
// This is an observational read, not a transaction or lifecycle admission lock.
func Read(ctx context.Context, window Window, sources ...Source) (Report, error) {
	report := Report{Window: window, Sources: nil}
	if !window.valid() {
		return report, fmt.Errorf("invalid activity observation window")
	}
	if len(sources) == 0 || len(sources) > MaxSources {
		return report, fmt.Errorf("activity source count must be between 1 and %d", MaxSources)
	}
	names := make(map[string]bool, len(sources))
	for _, source := range sources {
		if nilInterface(source) || source.Name() == "" || names[source.Name()] {
			return report, fmt.Errorf("activity sources require unique nonempty names")
		}
		names[source.Name()] = true
	}
	report.Sources = make([]Result, len(sources))
	for i, source := range sources {
		sourceCtx, cancel := context.WithTimeout(ctx, SourceTimeout)
		observation, err := source.Read(sourceCtx, window)
		complete := observation.Complete && err == nil && sourceCtx.Err() == nil
		cancel()
		latest, valid := boundedTime(observation.Latest, window)
		staff, staffValid := boundedTime(observation.StaffSupportLatest, window)
		unclassified, unclassifiedValid := boundedTime(observation.UnclassifiedLatest, window)
		complete = complete && valid && staffValid && unclassifiedValid && unclassified.IsZero()
		state := Unavailable
		if !latest.IsZero() {
			state = Positive
		} else if complete {
			state = SuccessfulEmpty
		}
		report.Sources[i] = Result{Source: source.Name(), State: state, Latest: latest, StaffSupportLatest: staff, UnclassifiedLatest: unclassified, Complete: complete}
	}
	return report, nil
}

func boundedTime(value time.Time, window Window) (time.Time, bool) {
	if value.IsZero() {
		return time.Time{}, true
	}
	if value.Before(window.From) || !value.Before(window.To) {
		return time.Time{}, false
	}
	return value.UTC(), true
}

// nilInterface also detects typed nil implementations before invoking methods.
func nilInterface(value any) bool {
	if value == nil {
		return true
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return reflected.IsNil()
	default:
		return false
	}
}
