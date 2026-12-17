package transcriptstore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/feature"
)

// encryptedRecheck is how long a project its flag puts in encrypted mode
// stays in shadow mode after a check found a message without a current
// transcript, before the next check.
const encryptedRecheck = time.Minute

// unsealedCheckTimeout bounds one check for unsealed messages. The check runs
// once for every caller waiting on it, so it does not stop when the request
// that started it ends.
const unsealedCheckTimeout = 30 * time.Second

// flagsLoadWait bounds how long reads and writes wait, after WithModeFlags,
// for the first flag definitions. Past it they use the lists alone.
const flagsLoadWait = 30 * time.Second

// flagsLoadPoll is how often the wait checks for loaded definitions.
const flagsLoadPoll = 100 * time.Millisecond

// WithModeFlags lets the PostHog rollout flags put projects in shadow or
// encrypted mode, besides the projects on the lists. Until the flag
// definitions first load, every mode lookup waits, up to flagsLoadWait, so a
// process that has just started does not read or write a flagged project in
// a lower mode. A process calls WaitForModeFlags before it serves, so that
// wait never spends a request's deadline. See Mode.
func (t *Transcripts) WithModeFlags(logger *slog.Logger, flags feature.Provider) *Transcripts {
	t.logger = logger
	t.flags = flags
	t.flagsLoaded = make(chan struct{})
	if flags == nil {
		close(t.flagsLoaded)
		return t
	}
	go t.awaitFlagDefinitions(flagsLoadWait)
	return t
}

// awaitFlagDefinitions closes flagsLoaded once the flags can be read, or
// once wait has passed.
func (t *Transcripts) awaitFlagDefinitions(wait time.Duration) {
	defer close(t.flagsLoaded)
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	poll := time.NewTicker(flagsLoadPoll)
	defer poll.Stop()
	for !t.flagDefinitionsLoaded() {
		select {
		case <-poll.C:
		case <-deadline.C:
			if t.logger != nil {
				t.logger.ErrorContext(context.Background(), "chat transcript rollout flags did not load; projects take their mode from the lists until they do")
			}
			return
		}
	}
}

// flagDefinitionsLoaded reports whether flag evaluations are decided: the
// definitions have loaded, or the provider evaluates nothing (PostHog off),
// so there is nothing to wait for.
func (t *Transcripts) flagDefinitionsLoaded() bool {
	if freshness, ok := t.flags.(feature.DefinitionsFreshness); ok {
		if _, loaded := freshness.FlagDefinitionsConfirmedAt(); loaded {
			return true
		}
	}
	evaluation, _ := feature.EvaluateFlagLocal(context.Background(), t.flags, feature.FlagChatTranscriptShadow, uuid.Nil.String(), nil, nil)
	return evaluation == feature.EvaluationDisabled
}

// WaitForModeFlags blocks until the first flag definitions load, or until
// flagsLoadWait has passed since WithModeFlags, or until ctx ends. Call it at
// startup, before serving requests or taking work, so mode lookups do not
// wait inside a request.
func (t *Transcripts) WaitForModeFlags(ctx context.Context) {
	if t == nil {
		return
	}
	t.awaitFlags(ctx)
}

// awaitFlags waits for the first flag definitions; see WithModeFlags.
func (t *Transcripts) awaitFlags(ctx context.Context) {
	if t.flagsLoaded == nil {
		return
	}
	select {
	case <-t.flagsLoaded:
	case <-ctx.Done():
	}
}

// WithProvisioner makes an organization's transcript key before the first
// seal for one of its projects. A process that writes chat messages sets it:
// a flag can turn on a project whose organization has no key yet.
func (t *Transcripts) WithProvisioner(provision func(ctx context.Context, organizationID string) error) *Transcripts {
	t.provision = provision
	return t
}

// Mode reports how the project stores protected fields: the highest of its
// mode on the lists, the mode its rollout flags give it, and the highest mode
// this process has already used for it. A project only moves forward, from
// plaintext to shadow to encrypted, so a flag turned off, or flag definitions
// this process has not loaded, never move it back. A process that starts
// before it can read the flags waits for them (see WithModeFlags); one whose
// flags never load sees only the lists, so keep a project that is encrypted
// on GRAM_CHAT_TRANSCRIPT_ENCRYPTED_PROJECT_IDS too.
//
// A flag moves a project to encrypted mode only once every message has a
// current transcript; until then it stays in shadow mode, checked again each
// encryptedRecheck. A process without a store cannot check, and trusts the
// flag: its reads fail closed.
func (t *Transcripts) Mode(ctx context.Context, projectID uuid.UUID) Mode {
	if t == nil || t.store == nil {
		return ModePlaintext
	}
	return t.knownMode(ctx, projectID)
}

// knownMode is Mode whether or not this process can open transcripts.
func (t *Transcripts) knownMode(ctx context.Context, projectID uuid.UUID) Mode {
	if t == nil {
		return ModePlaintext
	}
	mode := max(t.listedMode(projectID), t.reachedMode(projectID))
	if mode == ModeEncrypted {
		return mode
	}
	t.awaitFlags(ctx)
	flagged := t.flagMode(ctx, projectID)
	if flagged <= mode {
		return mode
	}
	if flagged == ModeEncrypted && !t.readyForEncrypted(ctx, projectID) {
		flagged = ModeShadow
	}
	return t.raise(projectID, max(mode, flagged))
}

// listedMode is the project's mode on the lists.
func (t *Transcripts) listedMode(projectID uuid.UUID) Mode {
	if _, ok := t.encrypted[projectID]; ok {
		return ModeEncrypted
	}
	if _, ok := t.projects[projectID]; ok {
		return ModeShadow
	}
	return ModePlaintext
}

func (t *Transcripts) reachedMode(projectID uuid.UUID) Mode {
	if reached, ok := t.reached.Load(projectID); ok {
		if mode, ok := reached.(Mode); ok {
			return mode
		}
	}
	return ModePlaintext
}

// raise records mode as reached unless the project already reached a higher
// one, and returns the project's mode. Concurrent callers never lower it.
func (t *Transcripts) raise(projectID uuid.UUID, mode Mode) Mode {
	if mode == ModePlaintext {
		return mode
	}
	for {
		current, loaded := t.reached.LoadOrStore(projectID, mode)
		if !loaded {
			return mode
		}
		reached, _ := current.(Mode)
		if reached >= mode {
			return reached
		}
		if t.reached.CompareAndSwap(projectID, current, mode) {
			return mode
		}
	}
}

// flagMode is the mode the rollout flags give the project, read from the
// flag definitions this process holds; it never calls PostHog. A flag that
// is off or cannot be decided gives plaintext, which Mode never moves a
// project back to.
func (t *Transcripts) flagMode(ctx context.Context, projectID uuid.UUID) Mode {
	mode, _ := t.evaluateFlagMode(ctx, projectID)
	return mode
}

// evaluateFlagMode is flagMode, and reports whether the flags decided it: a
// flag that could not be evaluated before the one that gave the mode makes
// the mode a guess.
func (t *Transcripts) evaluateFlagMode(ctx context.Context, projectID uuid.UUID) (mode Mode, decided bool) {
	if t.flags == nil {
		return ModePlaintext, true
	}
	decided = true
	id := projectID.String()
	properties := map[string]string{feature.PersonPropertyProjectID: id}
	for _, rollout := range []struct {
		flag feature.Flag
		mode Mode
	}{
		{flag: feature.FlagChatTranscriptEncrypted, mode: ModeEncrypted},
		{flag: feature.FlagChatTranscriptShadow, mode: ModeShadow},
	} {
		evaluation, err := feature.EvaluateFlagLocal(ctx, t.flags, rollout.flag, id, nil, properties)
		if err != nil && t.logger != nil {
			t.logger.WarnContext(ctx, "evaluate chat transcript rollout flag", attr.SlogError(err), attr.SlogProjectID(id))
		}
		if evaluation == feature.EvaluationEnabled {
			return rollout.mode, decided
		}
		if evaluation == feature.EvaluationIndeterminate {
			decided = false
		}
	}
	return ModePlaintext, decided
}

// ErrModeUndecided means a rollout flag could not be evaluated, so the
// project's mode is not known.
var ErrModeUndecided = errors.New("chat transcript rollout flags could not be evaluated")

// ConfirmedMode is Mode for a caller that keeps the answer, such as a
// backfill that plans which projects to seal: it fails with
// ErrModeUndecided instead of reading a flag it cannot evaluate as off. A
// project already in a transcript mode needs no flag to confirm it. The flags
// are evaluated before Mode reads them, so definitions that load in between
// cannot confirm an answer that was a guess.
func (t *Transcripts) ConfirmedMode(ctx context.Context, projectID uuid.UUID) (Mode, error) {
	if t == nil || t.store == nil {
		return ModePlaintext, nil
	}
	t.awaitFlags(ctx)
	_, decided := t.evaluateFlagMode(ctx, projectID)
	mode := t.Mode(ctx, projectID)
	if mode == ModePlaintext && !decided {
		return mode, ErrModeUndecided
	}
	return mode, nil
}

// readyForEncrypted reports whether every message of the project has a
// current transcript, which encrypted mode needs to serve them. A project
// that is not ready is asked again after encryptedRecheck; concurrent
// callers share one check.
func (t *Transcripts) readyForEncrypted(ctx context.Context, projectID uuid.UUID) bool {
	if t.store == nil {
		return true
	}
	if at, ok := t.unsealedAt.Load(projectID); ok {
		if checked, ok := at.(time.Time); ok && time.Since(checked) < encryptedRecheck {
			return false
		}
	}
	result, err, _ := t.checks.Do(projectID.String(), func() (any, error) {
		checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unsealedCheckTimeout)
		defer cancel()
		return t.store.HasUnsealedMessages(checkCtx, projectID)
	})
	unsealed, _ := result.(bool)
	if err == nil && !unsealed {
		t.unsealedAt.Delete(projectID)
		return true
	}
	t.unsealedAt.Store(projectID, time.Now())
	if t.logger == nil {
		return false
	}
	if err != nil {
		t.logger.WarnContext(ctx, "chat transcript project stays in shadow mode: check for unsealed messages failed", attr.SlogProjectID(projectID.String()), attr.SlogError(err))
		return false
	}
	t.logger.WarnContext(ctx, "chat transcript project stays in shadow mode: its flag asks for encrypted mode, but not every message has a current transcript; backfill it", attr.SlogProjectID(projectID.String()))
	return false
}

// provisionOnce makes the organization's transcript key the first time this
// process seals for it. Without a provisioner it does nothing: the key must
// already exist.
func (t *Transcripts) provisionOnce(ctx context.Context, organizationID string) error {
	if t.provision == nil {
		return nil
	}
	if _, ok := t.provisioned.Load(organizationID); ok {
		return nil
	}
	if err := t.provision(ctx, organizationID); err != nil {
		return fmt.Errorf("provision chat transcript encryption: %w", err)
	}
	t.provisioned.Store(organizationID, struct{}{})
	return nil
}
