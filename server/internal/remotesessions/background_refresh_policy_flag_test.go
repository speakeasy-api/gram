package remotesessions

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

const testRolloutPayload = `{"rollout_at":"2026-12-17T00:00:00Z"}`

var testRolloutAt = time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)

// scriptedFlags answers every evaluation with the scripted result, like
// PostHog deciding the flag, failing, or leaving it undecided.
type scriptedFlags struct {
	feature.InMemory
	mu         sync.Mutex
	evaluation feature.Evaluation
	payload    []byte
	err        error
}

func (s *scriptedFlags) set(evaluation feature.Evaluation, payload string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evaluation, s.payload, s.err = evaluation, nil, err
	if payload != "" {
		s.payload = []byte(payload)
	}
}

func (s *scriptedFlags) EvaluateFlagPayload(context.Context, feature.Flag, string, map[string]string) (feature.Evaluation, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.evaluation, s.payload, s.err
}

// recordedErrors captures error-level log messages.
type recordedErrors struct {
	mu       sync.Mutex
	messages []string
}

func (r *recordedErrors) Enabled(context.Context, slog.Level) bool { return true }
func (r *recordedErrors) WithAttrs([]slog.Attr) slog.Handler       { return r }
func (r *recordedErrors) WithGroup(string) slog.Handler            { return r }
func (r *recordedErrors) Handle(_ context.Context, record slog.Record) error {
	if record.Level >= slog.LevelError {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.messages = append(r.messages, record.Message)
	}
	return nil
}

func (r *recordedErrors) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.messages)
}

func newScriptedPolicy(t *testing.T) (*FlagBackgroundRefreshPolicy, *scriptedFlags) {
	t.Helper()
	flags := &scriptedFlags{InMemory: feature.InMemory{}, mu: sync.Mutex{}, evaluation: feature.EvaluationIndeterminate, payload: nil, err: nil}
	return NewFlagBackgroundRefreshPolicy(testenv.NewLogger(t), flags, feature.FlagRemoteSessionMemberRefreshProd), flags
}

func TestFlagBackgroundRefreshPolicyOffWithoutProviderOrFlag(t *testing.T) {
	t.Parallel()
	flags := &scriptedFlags{InMemory: feature.InMemory{}, mu: sync.Mutex{}, evaluation: feature.EvaluationEnabled, payload: []byte(testRolloutPayload), err: nil}
	require.False(t, NewFlagBackgroundRefreshPolicy(testenv.NewLogger(t), nil, feature.FlagRemoteSessionMemberRefreshProd).Current(t.Context()).Enabled())
	require.False(t, NewFlagBackgroundRefreshPolicy(testenv.NewLogger(t), flags, "").Current(t.Context()).Enabled())
}

func TestFlagBackgroundRefreshPolicyFollowsTheFlag(t *testing.T) {
	t.Parallel()
	source, flags := newScriptedPolicy(t)
	require.False(t, source.Current(t.Context()).Enabled(), "an undecided flag before any read keeps the rule off")

	flags.set(feature.EvaluationEnabled, testRolloutPayload, nil)
	policy := source.Current(t.Context())
	require.True(t, policy.Enabled())
	require.Equal(t, testRolloutAt, policy.RolloutAt.UTC())

	flags.set(feature.EvaluationDisabled, "", nil)
	require.False(t, source.Current(t.Context()).Enabled(), "every read evaluates the flag, so turning it off applies at once")
}

// A failed or undecided evaluation neither starts nor stops the rule.
func TestFlagBackgroundRefreshPolicyKeepsLastPolicyWhenUndecided(t *testing.T) {
	t.Parallel()
	source, flags := newScriptedPolicy(t)
	flags.set(feature.EvaluationEnabled, testRolloutPayload, nil)
	require.True(t, source.Current(t.Context()).Enabled())

	flags.set(feature.EvaluationIndeterminate, "", errors.New("posthog unavailable"))
	require.True(t, source.Current(t.Context()).Enabled(), "a failed evaluation keeps the rule on")
	flags.set(feature.EvaluationIndeterminate, "", nil)
	require.True(t, source.Current(t.Context()).Enabled(), "an undecided evaluation keeps the rule on")

	flags.set(feature.EvaluationDisabled, "", nil)
	require.False(t, source.Current(t.Context()).Enabled())
	flags.set(feature.EvaluationIndeterminate, "", errors.New("posthog unavailable"))
	require.False(t, source.Current(t.Context()).Enabled(), "a failed evaluation keeps the rule off")
}

// An enabled flag whose payload lacks a usable rollout_at turns the rule off
// and says why.
func TestFlagBackgroundRefreshPolicyInvalidPayloadTurnsOffAndLogs(t *testing.T) {
	t.Parallel()
	for name, payload := range map[string]string{
		"no payload":       "",
		"not json":         `rollout_at`,
		"missing time":     `{}`,
		"null time":        `{"rollout_at":null}`,
		"blank time":       `{"rollout_at":" "}`,
		"not rfc 3339":     `{"rollout_at":"2026-12-17"}`,
		"the zero instant": `{"rollout_at":"0001-01-01T00:00:00Z"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			errorsLogged := &recordedErrors{mu: sync.Mutex{}, messages: nil}
			flags := &scriptedFlags{InMemory: feature.InMemory{}, mu: sync.Mutex{}, evaluation: feature.EvaluationEnabled, payload: []byte(testRolloutPayload), err: nil}
			source := NewFlagBackgroundRefreshPolicy(slog.New(errorsLogged), flags, feature.FlagRemoteSessionMemberRefreshProd)
			require.True(t, source.Current(t.Context()).Enabled())

			flags.set(feature.EvaluationEnabled, payload, nil)
			require.False(t, source.Current(t.Context()).Enabled())
			require.Equal(t, 1, errorsLogged.count())
		})
	}
}

func TestBackgroundRefreshFlagPerEnvironment(t *testing.T) {
	t.Parallel()
	require.Equal(t, feature.FlagRemoteSessionMemberRefreshDev, BackgroundRefreshFlag("dev"))
	require.Equal(t, feature.FlagRemoteSessionMemberRefreshProd, BackgroundRefreshFlag("prod"))
	for _, environment := range []string{"local", "test", "preview", ""} {
		require.Empty(t, BackgroundRefreshFlag(environment), environment)
	}
}

// Each environment reads only its own flag: the prod flag never turns the
// rule on in dev, and an environment with no flag stays off.
func TestFlagBackgroundRefreshPolicyReadsOnlyItsEnvironmentsFlag(t *testing.T) {
	t.Parallel()
	flags := &feature.InMemory{}
	flags.SetFlag(feature.FlagRemoteSessionMemberRefreshProd, backgroundRefreshFlagDistinctID, true)
	flags.SetFlagPayload(feature.FlagRemoteSessionMemberRefreshProd, backgroundRefreshFlagDistinctID, []byte(testRolloutPayload))
	flags.SetFlag(feature.FlagRemoteSessionMemberRefreshDev, backgroundRefreshFlagDistinctID, false)

	prod := NewFlagBackgroundRefreshPolicy(testenv.NewLogger(t), flags, BackgroundRefreshFlag("prod"))
	dev := NewFlagBackgroundRefreshPolicy(testenv.NewLogger(t), flags, BackgroundRefreshFlag("dev"))
	local := NewFlagBackgroundRefreshPolicy(testenv.NewLogger(t), flags, BackgroundRefreshFlag("local"))
	require.True(t, prod.Current(t.Context()).Enabled())
	require.False(t, dev.Current(t.Context()).Enabled())
	require.False(t, local.Current(t.Context()).Enabled())
}
