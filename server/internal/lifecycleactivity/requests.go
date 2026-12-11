package lifecycleactivity

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrRequestLogsUnavailable means the existing HTTP response logs have no
// configured reader. It must not be interpreted as an empty activity history.
var ErrRequestLogsUnavailable = errors.New("authenticated request log reader unavailable")

const RequestLogLimit = 1000

// RequestActor is a classification established by trusted server-side log
// attributes or a verified support-session correlation, never by client headers.
type RequestActor uint8

const (
	RequestActorUnknown RequestActor = iota
	RequestActorCustomer
	RequestActorStaffSupport
	RequestActorPlatform
)

// RequestLog is a minimal projection of an existing HTTP response log. Admitted
// means authentication and the relevant admission checks succeeded, independent
// of the eventual HTTP response status. OrganizationID must come from the
// authenticated server context, not the requested organization/project selector.
// No user/project filter, HTTP method filter, or response success filter applies.
type RequestLog struct {
	OrganizationID string
	ObservedAt     time.Time
	Admitted       bool
	Actor          RequestActor
}

// RequestLogPage is a bounded projection, not a new activity store. Complete
// means the bounded query exhausted its available source, matching Observation.
// It does not establish historical coverage, retention, or absence of sampling.
// Truncation or uncertain attribution means false; retention is documented
// separately for each backend.
// A backend can return verified rows together with an error.
type RequestLogPage struct {
	Logs     []RequestLog
	Complete bool
}

// RequestLogBackend queries existing server HTTP response logs. Implementations
// must enforce the exact organization and [From, To) bounds at the backend,
// project only the fields above, honor cancellation, and return at most limit
// rows. They must not infer admission from status codes or tenant fields alone,
// or classify a human as a customer merely because support metadata is absent.
// Newest-first queries are recommended; a truncated result is always incomplete.
// There is deliberately no default backend: see requests.md for the access and
// staff-attribution blockers in the current repository infrastructure.
type RequestLogBackend interface {
	ReadRequestLogs(context.Context, Window, int) (RequestLogPage, error)
}

// AuthenticatedRequests adapts an existing-log reader. Its zero value explicitly
// reports unavailable when explicitly selected for a broader scan. It is not
// a required recurring source. This does not collect new signals or implement
// the mandatory final pre-demotion scan gate.
type AuthenticatedRequests struct {
	Backend RequestLogBackend
}

func (AuthenticatedRequests) Name() string { return "authenticated_requests" }

func (s AuthenticatedRequests) Read(ctx context.Context, window Window) (Observation, error) {
	if !window.valid() {
		return Observation{}, errors.New("invalid request log observation window")
	}
	if err := ctx.Err(); err != nil {
		return Observation{}, fmt.Errorf("request log read canceled: %w", err)
	}
	if nilInterface(s.Backend) {
		return Observation{}, ErrRequestLogsUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, SourceTimeout)
	defer cancel()

	page, err := s.Backend.ReadRequestLogs(ctx, window, RequestLogLimit)
	observation := Observation{Latest: time.Time{}, StaffSupportLatest: time.Time{}, UnclassifiedLatest: time.Time{}, Complete: page.Complete && err == nil && ctx.Err() == nil}
	if len(page.Logs) > RequestLogLimit {
		page.Logs = page.Logs[:RequestLogLimit]
		observation.Complete = false
	}
	for _, log := range page.Logs {
		if log.OrganizationID != window.OrganizationID {
			observation.Complete = false
			continue
		}
		if log.ObservedAt.IsZero() || log.ObservedAt.Before(window.From) || !log.ObservedAt.Before(window.To) {
			observation.Complete = false
			continue
		}
		if !log.Admitted || log.Actor == RequestActorPlatform {
			continue
		}
		latest := &observation.Latest
		switch log.Actor {
		case RequestActorCustomer:
		case RequestActorStaffSupport:
			latest = &observation.StaffSupportLatest
		default:
			latest = &observation.UnclassifiedLatest
			observation.Complete = false
		}
		if log.ObservedAt.After(*latest) {
			*latest = log.ObservedAt.UTC()
		}
	}
	if err != nil {
		return observation, fmt.Errorf("read authenticated request logs: %w", err)
	}
	return observation, nil
}
