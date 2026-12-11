package orgencryption

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/singleflight"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/o11y"
)

const (
	// meterFirstWriteStarts counts first transitions recorded on an
	// organization's first write, by use case, outcome and the state
	// recorded. A failure means the write that asked for it failed too.
	meterFirstWriteStarts = "gram.orgencryption.first_write.starts"

	// firstWriteStartTimeout bounds how long a first write waits for the
	// shared start, and the start's own statements. Minting the
	// organization's key takes a few seconds, and creating its configuration
	// runs under its own longer bound (configCreateTimeout) so a write that
	// gives up does not abandon a half-minted key. The wait stays well under
	// the database's 60 second idle-in-transaction timeout, because a writer
	// can hold its transaction open while it waits.
	firstWriteStartTimeout = 20 * time.Second

	// firstWriteFlightSeparator joins the organization and use case of a
	// shared start's key. NUL cannot appear in either.
	firstWriteFlightSeparator = "\x00"
)

// ErrNotStarted means a write for an organization without a transition row
// could not record the use case's first transition, or reached a cipher that
// records it on first writes with a decision that was never started. The
// write would have stored a platform-key copy, so it fails instead. It is a
// key problem: the organization's key could not be made ready.
var ErrNotStarted = errors.New("orgencryption: use case was not started in org_kms before its first write")

// startsInOrgKMSOnFirstWrite reports whether an organization without a
// transition row records the use case's first transition on its first write,
// in a process whose cipher has a FirstWriteStarter. Every organization that
// held values for these use cases has been moved to org_kms, so one without a
// row normally holds none and starts directly in org_kms.
func (u UseCase) startsInOrgKMSOnFirstWrite() bool {
	return u == UseCaseOAuthClientSecrets || u == UseCaseOAuthSessionTokens
}

// FirstWriteStarter records an organization's first transition for a use case
// the first time the organization writes a value for it. It provisions the
// organization's key and the use case's data key, then records org_kms with
// the platform-key copies marked cleared, because there never were any, or
// dual_write when the organization already holds values
// (Transitions.StartOnFirstWrite). A failure fails the write: nothing falls
// back to the platform key. One FirstWriteStarter serves a process, so
// concurrent first writes share one start.
type FirstWriteStarter struct {
	// logger reports starts and their failures.
	logger *slog.Logger

	// transitions records the transition. It has a provisioner and an audit
	// logger.
	transitions *Transitions

	// stores reach every value of each use case that starts on first write,
	// to tell an organization that already holds values.
	stores map[UseCase][]CopyStore

	// flights shares one start between concurrent first writes for an
	// organization and use case.
	flights *singleflight.Group

	// starts counts first transitions; nil when the metric could not be
	// created.
	starts metric.Int64Counter
}

// NewFirstWriteStarter builds a FirstWriteStarter over transitions, which must
// have a provisioner and an audit logger. moves must include the copy stores
// of every use case that starts on first write.
func NewFirstWriteStarter(logger *slog.Logger, transitions *Transitions, moves []UseCaseStores, meterProvider metric.MeterProvider) (*FirstWriteStarter, error) {
	logger = logger.With(attr.SlogComponent("orgencryption.firstwrite"))

	stores := make(map[UseCase][]CopyStore, len(moves))
	for _, move := range moves {
		stores[move.UseCase] = move.Stores
	}
	for _, useCase := range registeredUseCases {
		if !useCase.startsInOrgKMSOnFirstWrite() {
			continue
		}
		if err := requireStores(useCase, stores[useCase]); err != nil {
			return nil, fmt.Errorf("first write stores for %s: %w", useCase, err)
		}
	}

	meter := meterProvider.Meter("github.com/speakeasy-api/gram/server/internal/orgencryption")
	starts, err := meter.Int64Counter(meterFirstWriteStarts,
		metric.WithDescription("First transitions recorded on an organization's first write, by use case, outcome and state."),
		metric.WithUnit("{start}"))
	if err != nil {
		logger.ErrorContext(context.Background(), "create metric", attr.SlogMetricName(meterFirstWriteStarts), attr.SlogError(err))
		starts = nil
	}

	return &FirstWriteStarter{logger: logger, transitions: transitions, stores: stores, flights: &singleflight.Group{}, starts: starts}, nil
}

// start records the organization's first transition for the use case. It
// succeeds when another writer, here or in another process, recorded one
// first, or when the organization gained a transition row some other way: the
// caller reads the transition again either way. A failure wraps ErrNotStarted.
func (s *FirstWriteStarter) start(ctx context.Context, organizationID string, useCase UseCase) error {
	flight := s.flights.DoChan(organizationID+firstWriteFlightSeparator+string(useCase), func() (any, error) {
		// Callers still waiting on the flight get its result even when the
		// one that started it gives up. firstWriteStartTimeout bounds it.
		flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), firstWriteStartTimeout)
		defer cancel()

		return nil, s.startOnce(flightCtx, organizationID, useCase)
	})

	select {
	case <-ctx.Done():
		return fmt.Errorf("%w: wait for %s to start: %w", ErrNotStarted, useCase, ctx.Err())
	case result := <-flight:
		return result.Err
	}
}

func (s *FirstWriteStarter) startOnce(ctx context.Context, organizationID string, useCase UseCase) error {
	logger := s.logger.With(attr.SlogOrganizationID(organizationID), attr.SlogOrgEncryptionUseCase(useCase))

	transition, err := s.transitions.StartOnFirstWrite(ctx, organizationID, useCase, s.stores[useCase], SystemActor())
	switch {
	case errors.Is(err, ErrTransitionNotAllowed):
		// The organization has a transition row now. The caller decides
		// again from it.
		return nil
	case err != nil:
		logger.ErrorContext(ctx, "record first transition on first write", attr.SlogError(err))
		s.record(ctx, useCase, "", err)
		return fmt.Errorf("%w: %s: %w", ErrNotStarted, useCase, err)
	}

	if transition.State == TransitionStateDualWrite {
		// Values were written under the platform key before the
		// organization had a transition row, such as by a server that did
		// not start organizations on first write. They need a backfill and
		// a finalize like any enrolled organization.
		logger.WarnContext(ctx, "organization held values without a transition; enrolled in dual_write on first write")
	} else {
		logger.InfoContext(ctx, "started use case in org_kms on first write")
	}
	s.record(ctx, useCase, transition.State, nil)

	return nil
}

func (s *FirstWriteStarter) record(ctx context.Context, useCase UseCase, state TransitionState, err error) {
	if s.starts == nil {
		return
	}

	s.starts.Add(ctx, 1, metric.WithAttributes(
		attr.OrgEncryptionUseCase(useCase),
		attr.OrgEncryptionTransitionState(state),
		attr.Outcome(o11y.OutcomeFromError(err)),
	))
}
