package orgencryption

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/singleflight"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
)

const (
	// meterFirstWriteStarts counts organization keys made ready on an
	// organization's first write in a process, by use case, outcome and the
	// state the use case is in. A failure means the write that asked for it
	// failed too.
	meterFirstWriteStarts = "gram.orgencryption.first_write.starts"

	// firstWriteStartTimeout bounds how long a first write waits for the
	// shared provisioning. Minting the organization's key takes a few
	// seconds, and creating its configuration runs under its own longer bound
	// (configCreateTimeout) so a write that gives up does not abandon a
	// half-minted key. The wait stays well under the database's 60 second
	// idle-in-transaction timeout, because a writer can hold its transaction
	// open while it waits.
	firstWriteStartTimeout = 20 * time.Second
)

// ErrNotStarted means a write could not make the organization's key ready for
// a use case that provisions on first write. The write fails instead of
// storing anything. It is a key problem: the organization's key could not be
// made ready.
var ErrNotStarted = errors.New("orgencryption: organization key could not be made ready before its first write")

// provisionsOnFirstWrite reports whether a cipher with a
// FirstWriteProvisioner creates the organization's key and the use case's
// data key before the organization's first write of a value for it. These use
// cases are always in org_kms, so a value can only ever be sealed under the
// organization's key.
func (u UseCase) provisionsOnFirstWrite() bool {
	return u == UseCaseOAuthClientSecrets || u == UseCaseOAuthSessionTokens || u == UseCaseTailscaleOAuthClients
}

// firstWriteKey names one organization and use case a FirstWriteProvisioner
// has made ready.
type firstWriteKey struct {
	// organizationID is the organization the key belongs to.
	organizationID string

	// useCase is the use case whose data key exists.
	useCase UseCase
}

// FirstWriteProvisioner creates an organization's key and a use case's data
// key the first time a process writes a value of a use case that provisions
// on first write (UseCase.provisionsOnFirstWrite) for the organization. Once
// it succeeds it remembers the pair, so later writes in the process take no
// extra database read. A failure fails the write: nothing falls back to the
// platform key. One FirstWriteProvisioner serves a process, so concurrent
// first writes share one provisioning.
type FirstWriteProvisioner struct {
	// logger reports provisioning and its failures.
	logger *slog.Logger

	// provisioner creates keys. It has an audit logger.
	provisioner *Provisioner

	// transitions records the org_kms transition row. It has an audit logger,
	// and is the one the cipher decides from, so its cache sees the new row.
	transitions *Transitions

	// flights shares one provisioning between concurrent first writes for an
	// organization and use case.
	flights *singleflight.Group

	// mu guards provisioned.
	mu sync.RWMutex

	// provisioned holds the pairs whose data key exists.
	provisioned map[firstWriteKey]struct{}

	// starts counts provisioning; nil when the metric could not be created.
	starts metric.Int64Counter
}

// NewFirstWriteProvisioner builds a FirstWriteProvisioner over provisioner and
// transitions, which must have an audit logger.
func NewFirstWriteProvisioner(logger *slog.Logger, provisioner *Provisioner, transitions *Transitions, meterProvider metric.MeterProvider) *FirstWriteProvisioner {
	logger = logger.With(attr.SlogComponent("orgencryption.firstwrite"))

	meter := meterProvider.Meter("github.com/speakeasy-api/gram/server/internal/orgencryption")
	starts, err := meter.Int64Counter(meterFirstWriteStarts,
		metric.WithDescription("Organization keys made ready on an organization's first write, by use case, outcome and state."),
		metric.WithUnit("{start}"))
	if err != nil {
		logger.ErrorContext(context.Background(), "create metric", attr.SlogMetricName(meterFirstWriteStarts), attr.SlogError(err))
		starts = nil
	}

	return &FirstWriteProvisioner{
		logger:      logger,
		provisioner: provisioner,
		transitions: transitions,
		flights:     &singleflight.Group{},
		mu:          sync.RWMutex{},
		provisioned: make(map[firstWriteKey]struct{}),
		starts:      starts,
	}
}

// provision makes the organization's key and the use case's data key ready.
// It returns at once for a pair it made ready before. A failure wraps
// ErrNotStarted.
func (p *FirstWriteProvisioner) provision(ctx context.Context, organizationID string, useCase UseCase) error {
	key := firstWriteKey{organizationID: organizationID, useCase: useCase}
	if p.remembered(key) {
		return nil
	}

	flight := p.flights.DoChan(organizationID+associatedDataSeparator+string(useCase), func() (any, error) {
		// Callers still waiting on the flight get its result even when the
		// one that started it gives up. firstWriteStartTimeout bounds it.
		flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), firstWriteStartTimeout)
		defer cancel()

		return nil, p.provisionOnce(flightCtx, key)
	})

	select {
	case <-ctx.Done():
		return fmt.Errorf("%w: wait for %s key: %w", ErrNotStarted, useCase, ctx.Err())
	case result := <-flight:
		return result.Err
	}
}

func (p *FirstWriteProvisioner) provisionOnce(ctx context.Context, key firstWriteKey) error {
	err := p.provisioner.EnsureUseCase(ctx, key.organizationID, key.useCase, SystemActor())
	if err == nil {
		err = p.transitions.recordOrgKMSOnFirstWrite(ctx, key.organizationID, key.useCase, SystemActor())
	}
	p.record(ctx, key.useCase, err)
	if err != nil {
		p.logger.ErrorContext(ctx, "provision organization key on first write",
			attr.SlogOrganizationID(key.organizationID), attr.SlogOrgEncryptionUseCase(key.useCase), attr.SlogError(err))
		return fmt.Errorf("%w: %s: %w", ErrNotStarted, key.useCase, err)
	}

	p.remember(key)

	return nil
}

// provisionIn is provision for a writer inside a transaction. It first looks
// for the data key and the transition row through db, so an organization that
// is already set up takes no second pooled connection while the caller holds
// one.
func (p *FirstWriteProvisioner) provisionIn(ctx context.Context, db repo.DBTX, organizationID string, useCase UseCase) error {
	key := firstWriteKey{organizationID: organizationID, useCase: useCase}
	if p.remembered(key) {
		return nil
	}

	ready, err := p.ready(ctx, db, key)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrNotStarted, useCase, err)
	}
	if ready {
		p.remember(key)
		return nil
	}

	return p.provision(ctx, organizationID, useCase)
}

// ready reports whether the pair has both a data key and a transition row.
func (p *FirstWriteProvisioner) ready(ctx context.Context, db repo.DBTX, key firstWriteKey) (bool, error) {
	q := repo.New(db)

	_, err := q.GetActiveDataEncryptionKey(ctx, repo.GetActiveDataEncryptionKeyParams{OrganizationID: key.organizationID, UseCase: string(key.useCase)})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("load active data encryption key: %w", err)
	}

	transition, err := p.transitions.GetFreshIn(ctx, db, key.organizationID, key.useCase)
	if err != nil {
		return false, err
	}

	return transition.Generation != 0, nil
}

func (p *FirstWriteProvisioner) remembered(key firstWriteKey) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()

	_, ok := p.provisioned[key]
	return ok
}

func (p *FirstWriteProvisioner) remember(key firstWriteKey) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.provisioned[key] = struct{}{}
}

// forget drops a remembered pair when err shows its data key is missing after
// all, so the next write provisions again.
func (p *FirstWriteProvisioner) forget(organizationID string, useCase UseCase, err error) {
	if !errors.Is(err, ErrNotProvisioned) {
		return
	}

	p.mu.Lock()
	delete(p.provisioned, firstWriteKey{organizationID: organizationID, useCase: useCase})
	p.mu.Unlock()
}

func (p *FirstWriteProvisioner) record(ctx context.Context, useCase UseCase, err error) {
	if p.starts == nil {
		return
	}

	p.starts.Add(ctx, 1, metric.WithAttributes(
		attr.OrgEncryptionUseCase(useCase),
		attr.OrgEncryptionTransitionState(TransitionStateOrgKMS),
		attr.Outcome(o11y.OutcomeFromError(err)),
	))
}
