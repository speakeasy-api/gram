package posthog

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	posthoggo "github.com/posthog/posthog-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/feature"
)

type evaluationClient struct {
	posthoggo.Client
	result         *posthoggo.FeatureFlagResult
	err            error
	definitions    []posthoggo.FeatureFlag
	definitionsErr error
	called         bool
	payload        posthoggo.FeatureFlagPayload
}

func (c *evaluationClient) GetFeatureFlagResult(payload posthoggo.FeatureFlagPayload) (*posthoggo.FeatureFlagResult, error) {
	c.called = true
	c.payload = payload
	return c.result, c.err
}

func (c *evaluationClient) GetFeatureFlags() ([]posthoggo.FeatureFlag, error) {
	return c.definitions, c.definitionsErr
}

const testFeatureFlag feature.Flag = "test-feature"

func TestPosthogEvaluateFlag(t *testing.T) {
	t.Parallel()

	definitions := []posthoggo.FeatureFlag{{Key: string(testFeatureFlag)}}

	tests := []struct {
		name            string
		result          *posthoggo.FeatureFlagResult
		err             error
		definitions     []posthoggo.FeatureFlag
		definitionsErr  error
		localEvaluation bool
		want            feature.Evaluation
		wantCalled      bool
		isErr           bool
	}{
		{name: "enabled", result: &posthoggo.FeatureFlagResult{Enabled: true}, want: feature.EvaluationEnabled, wantCalled: true},
		{name: "disabled", result: &posthoggo.FeatureFlagResult{Enabled: false}, want: feature.EvaluationDisabled, wantCalled: true},
		{name: "missing", err: fmt.Errorf("lookup: %w", posthoggo.ErrFlagNotFound), want: feature.EvaluationIndeterminate, wantCalled: true},
		{name: "nil result", want: feature.EvaluationIndeterminate, wantCalled: true},
		{name: "variant", result: &posthoggo.FeatureFlagResult{Enabled: true, Variant: new("control")}, want: feature.EvaluationIndeterminate, wantCalled: true},
		{name: "provider failure", err: errors.New("unavailable"), want: feature.EvaluationIndeterminate, wantCalled: true, isErr: true},
		{name: "local enabled", localEvaluation: true, definitions: definitions, result: &posthoggo.FeatureFlagResult{Enabled: true}, want: feature.EvaluationEnabled, wantCalled: true},
		{name: "local disabled", localEvaluation: true, definitions: definitions, result: &posthoggo.FeatureFlagResult{Enabled: false}, want: feature.EvaluationDisabled, wantCalled: true},
		{name: "local variant", localEvaluation: true, definitions: definitions, result: &posthoggo.FeatureFlagResult{Enabled: true, Variant: new("control")}, want: feature.EvaluationIndeterminate, wantCalled: true},
		// A flag absent from the cached definitions is indeterminate without a
		// remote round trip, rather than the SDK's coerced false.
		{name: "local undefined", localEvaluation: true, definitions: nil, result: &posthoggo.FeatureFlagResult{Enabled: false}, want: feature.EvaluationIndeterminate, wantCalled: false},
		{name: "local undefined among other flags", localEvaluation: true, definitions: []posthoggo.FeatureFlag{{Key: "other-feature"}}, result: &posthoggo.FeatureFlagResult{Enabled: false}, want: feature.EvaluationIndeterminate, wantCalled: false},
		// A flag deleted between polls is still in the cached definitions, so
		// the SDK's not-found result is what keeps it indeterminate.
		{name: "local deleted between polls", localEvaluation: true, definitions: definitions, err: fmt.Errorf("lookup: %w", posthoggo.ErrFlagNotFound), want: feature.EvaluationIndeterminate, wantCalled: true},
		// Without definitions the flag cannot be verified, so the evaluation
		// fails closed instead of trusting the SDK's remote fallback.
		{name: "local definitions unavailable", localEvaluation: true, definitionsErr: errors.New("flags were not successfully fetched yet"), result: &posthoggo.FeatureFlagResult{Enabled: true}, want: feature.EvaluationIndeterminate, wantCalled: false, isErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			client := &evaluationClient{result: test.result, err: test.err, definitions: test.definitions, definitionsErr: test.definitionsErr}
			provider := &Posthog{
				client:          client,
				localEvaluation: test.localEvaluation,
				logger:          slog.New(slog.DiscardHandler), //nolint:forbidigo // importing testenv would create an import cycle through thirdparty/posthog
			}

			got, err := provider.EvaluateFlag(
				t.Context(),
				testFeatureFlag,
				"organization-id",
				map[string]string{"organization": "organization-slug"},
			)

			if test.isErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, test.want, got)
			require.Equal(t, test.wantCalled, client.called)
			if test.wantCalled {
				require.Equal(t, string(testFeatureFlag), client.payload.Key)
				require.Equal(t, "organization-id", client.payload.DistinctId)
				require.Equal(t, posthoggo.Groups{"organization": "organization-slug"}, client.payload.Groups)
				require.False(t, *client.payload.SendFeatureFlagEvents)
			}
		})
	}
}

func TestPosthogHasFlagDefinition(t *testing.T) {
	t.Parallel()

	confirmedAt := time.Now().Add(-time.Minute)
	installed := &definitionsSnapshot{confirmedAt: confirmedAt, keys: map[string]struct{}{"other-feature": {}, string(testFeatureFlag): {}}, installing: false}
	withoutFlag := &definitionsSnapshot{confirmedAt: confirmedAt, keys: map[string]struct{}{"other-feature": {}}, installing: false}
	installing := &definitionsSnapshot{confirmedAt: confirmedAt, keys: map[string]struct{}{"other-feature": {}}, installing: true}

	tests := []struct {
		name            string
		snapshot        *definitionsSnapshot
		localEvaluation bool
		want            bool
		isErr           bool
	}{
		{name: "defined", localEvaluation: true, snapshot: installed, want: true},
		{name: "not defined", localEvaluation: true, snapshot: withoutFlag, want: false},
		{name: "definitions not confirmed", localEvaluation: true, snapshot: nil, isErr: true},
		// The SDK may already evaluate newer definitions than these keys.
		{name: "newer definitions installing", localEvaluation: true, snapshot: installing, isErr: true},
		// Remote evaluation reports an unknown flag and a transient failure
		// alike, so absence cannot be confirmed without local definitions.
		{name: "remote only", localEvaluation: false, snapshot: installed, isErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			definitions := &atomic.Pointer[definitionsSnapshot]{}
			definitions.Store(test.snapshot)
			provider := &Posthog{
				client:          &evaluationClient{},
				localEvaluation: test.localEvaluation,
				logger:          slog.New(slog.DiscardHandler), //nolint:forbidigo // importing testenv would create an import cycle through thirdparty/posthog
				definitions:     definitions,
			}

			definition, err := provider.HasFlagDefinition(t.Context(), testFeatureFlag)
			if test.isErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, test.want, definition.Defined)
			require.Equal(t, confirmedAt, definition.ConfirmedAt, "the confirmation comes from the same snapshot as the keys")
		})
	}

	var nilProvider *Posthog
	_, err := nilProvider.HasFlagDefinition(t.Context(), testFeatureFlag)
	require.Error(t, err)
}

// A nil provider is the shape callers hold before wiring completes; resolving a
// variant on it must yield "no variant", not a nil-pointer panic on the logger.
func TestPosthogFlagVariantNilProvider(t *testing.T) {
	t.Parallel()

	var p *Posthog
	variant, err := p.FlagVariant(t.Context(), feature.FlagPlatformMCPDiscoveryMode, "org-test", nil)
	require.NoError(t, err)
	require.Empty(t, variant)
}

func TestPosthogEvaluateFlagLocal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		result          *posthoggo.FeatureFlagResult
		err             error
		localEvaluation bool
		want            feature.Evaluation
		wantCalled      bool
		isErr           bool
	}{
		{name: "enabled", localEvaluation: true, result: &posthoggo.FeatureFlagResult{Enabled: true}, want: feature.EvaluationEnabled, wantCalled: true},
		{name: "disabled", localEvaluation: true, result: &posthoggo.FeatureFlagResult{Enabled: false}, want: feature.EvaluationDisabled, wantCalled: true},
		{name: "nil result", localEvaluation: true, want: feature.EvaluationDisabled, wantCalled: true},
		{name: "missing", localEvaluation: true, err: fmt.Errorf("lookup: %w", posthoggo.ErrFlagNotFound), want: feature.EvaluationIndeterminate, wantCalled: true},
		{name: "inconclusive", localEvaluation: true, err: &posthoggo.InconclusiveMatchError{}, want: feature.EvaluationIndeterminate, wantCalled: true},
		{name: "provider failure", localEvaluation: true, err: errors.New("unavailable"), want: feature.EvaluationIndeterminate, wantCalled: true, isErr: true},
		{name: "remote only", localEvaluation: false, result: &posthoggo.FeatureFlagResult{Enabled: true}, want: feature.EvaluationDisabled, wantCalled: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			client := &evaluationClient{result: test.result, err: test.err}
			provider := &Posthog{
				client:          client,
				localEvaluation: test.localEvaluation,
				logger:          slog.New(slog.DiscardHandler), //nolint:forbidigo // importing testenv would create an import cycle through thirdparty/posthog
			}

			got, err := provider.EvaluateFlagLocal(t.Context(), testFeatureFlag, "organization-id", map[string]string{"organization": "organization-slug"}, nil)

			if test.isErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, test.want, got)
			require.Equal(t, test.wantCalled, client.called)
			if test.wantCalled {
				require.True(t, client.payload.OnlyEvaluateLocally)
				require.False(t, *client.payload.SendFeatureFlagEvents)
				require.Equal(t, posthoggo.Groups{"organization": "organization-slug"}, client.payload.Groups)
			}
		})
	}

	var nilProvider *Posthog
	evaluation, err := nilProvider.EvaluateFlagLocal(t.Context(), testFeatureFlag, "organization-id", nil, nil)
	require.NoError(t, err)
	require.Equal(t, feature.EvaluationDisabled, evaluation)
}

func TestPosthogFlagVariantLocal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		result          *posthoggo.FeatureFlagResult
		err             error
		localEvaluation bool
		want            feature.Variant
		wantCalled      bool
		isErr           bool
	}{
		{name: "variant", localEvaluation: true, result: &posthoggo.FeatureFlagResult{Enabled: true, Variant: new("code_mode")}, want: "code_mode", wantCalled: true},
		{name: "disabled", localEvaluation: true, result: &posthoggo.FeatureFlagResult{Enabled: false, Variant: new("code_mode")}, want: "", wantCalled: true},
		{name: "boolean flag", localEvaluation: true, result: &posthoggo.FeatureFlagResult{Enabled: true}, want: "", wantCalled: true},
		{name: "nil result", localEvaluation: true, want: "", wantCalled: true},
		{name: "missing", localEvaluation: true, err: fmt.Errorf("lookup: %w", posthoggo.ErrFlagNotFound), want: "", wantCalled: true},
		{name: "inconclusive", localEvaluation: true, err: &posthoggo.InconclusiveMatchError{}, want: "", wantCalled: true},
		{name: "provider failure", localEvaluation: true, err: errors.New("unavailable"), want: "", wantCalled: true, isErr: true},
		// Without local evaluation every lookup would call PostHog, so the
		// hot path answers "no variant" instead.
		{name: "remote only", localEvaluation: false, result: &posthoggo.FeatureFlagResult{Enabled: true, Variant: new("code_mode")}, want: "", wantCalled: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			client := &evaluationClient{result: test.result, err: test.err}
			provider := &Posthog{
				client:          client,
				localEvaluation: test.localEvaluation,
				logger:          slog.New(slog.DiscardHandler), //nolint:forbidigo // importing testenv would create an import cycle through thirdparty/posthog
			}

			got, err := provider.FlagVariantLocal(t.Context(), testFeatureFlag, "organization-id", nil, map[string]string{"harness": "codex"})

			if test.isErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, test.want, got)
			require.Equal(t, test.wantCalled, client.called)
			if test.wantCalled {
				require.True(t, client.payload.OnlyEvaluateLocally)
				require.False(t, *client.payload.SendFeatureFlagEvents)
				require.Equal(t, "codex", client.payload.PersonProperties["harness"])
			}
		})
	}

	var nilProvider *Posthog
	variant, err := nilProvider.FlagVariantLocal(t.Context(), testFeatureFlag, "organization-id", nil, nil)
	require.NoError(t, err)
	require.Empty(t, variant)
}

func TestPosthogFlagsSwitchedOff(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler) //nolint:forbidigo // importing testenv would create an import cycle through thirdparty/posthog
	require.True(t, New(t.Context(), logger, "", "https://posthog.invalid", "").FlagsSwitchedOff(), "no API key")
	require.True(t, New(t.Context(), logger, "key", "", "").FlagsSwitchedOff(), "no endpoint")
	require.True(t, feature.FlagsSwitchedOff(New(t.Context(), logger, "", "", "")))
	require.False(t, NewWithClient(logger, &evaluationClient{}).FlagsSwitchedOff(), "a configured client")
	require.False(t, feature.FlagsSwitchedOff(NewWithClient(logger, &evaluationClient{})))
}

// EvaluateFlagPayload reports the evaluation and payload from one lookup, so a
// failed lookup is indeterminate rather than a flag with no payload.
func TestPosthogEvaluateFlagPayload(t *testing.T) {
	t.Parallel()

	payload := `{"rollout_at":"2026-12-17T00:00:00Z"}`
	tests := []struct {
		name            string
		result          *posthoggo.FeatureFlagResult
		err             error
		localEvaluation bool
		definitions     []posthoggo.FeatureFlag
		want            feature.Evaluation
		wantPayload     []byte
		isErr           bool
	}{
		{name: "enabled with payload", result: &posthoggo.FeatureFlagResult{Enabled: true, RawPayload: &payload}, want: feature.EvaluationEnabled, wantPayload: []byte(payload)},
		{name: "enabled without payload", result: &posthoggo.FeatureFlagResult{Enabled: true}, want: feature.EvaluationEnabled},
		{name: "disabled hides payload", result: &posthoggo.FeatureFlagResult{Enabled: false, RawPayload: &payload}, want: feature.EvaluationDisabled},
		{name: "missing", err: fmt.Errorf("lookup: %w", posthoggo.ErrFlagNotFound), want: feature.EvaluationIndeterminate},
		{name: "provider failure", err: errors.New("unavailable"), want: feature.EvaluationIndeterminate, isErr: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			provider := &Posthog{
				client:          &evaluationClient{result: test.result, err: test.err, definitions: test.definitions},
				localEvaluation: test.localEvaluation,
				logger:          slog.New(slog.DiscardHandler), //nolint:forbidigo // importing testenv would create an import cycle through thirdparty/posthog
			}
			got, gotPayload, err := provider.EvaluateFlagPayload(t.Context(), testFeatureFlag, "gram-server", nil)
			if test.isErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, test.want, got)
			require.Equal(t, test.wantPayload, gotPayload)
		})
	}
}

// Turning a flag off is a rollback only if the SDK keeps the deactivated flag
// in its local definitions and evaluates it as disabled, rather than dropping
// it or reporting it not found (which reads as undecided and keeps the last
// value). This runs the real SDK against a definitions endpoint and refuses
// remote evaluation, so a fallback cannot mask a change in that behaviour.
func TestPosthogEvaluateFlagPayloadDeactivatedFlagIsDisabled(t *testing.T) {
	t.Parallel()

	active := `{"flags":[{"id":1,"key":"test-feature","active":true,"filters":{"groups":[{"properties":[],"rollout_percentage":100}],"payloads":{"true":"{\"rollout_at\":\"2026-12-17T00:00:00Z\"}"}}}]}`
	inactive := `{"flags":[{"id":1,"key":"test-feature","active":false,"filters":{"groups":[{"properties":[],"rollout_percentage":100}],"payloads":{"true":"{\"rollout_at\":\"2026-12-17T00:00:00Z\"}"}}}]}`
	body := atomic.Pointer[string]{}
	body.Store(&active)
	remoteEvaluations := atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimSuffix(r.URL.Path, "/")
		switch {
		case path == "/api/feature_flag/local_evaluation":
			_, _ = w.Write([]byte(*body.Load()))
		case strings.HasPrefix(path, "/flags") || strings.HasPrefix(path, "/decide"):
			remoteEvaluations.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(server.Close)

	logger := slog.New(slog.DiscardHandler) //nolint:forbidigo // importing testenv would create an import cycle through thirdparty/posthog
	provider := New(t.Context(), logger, "test-project-key", server.URL, "test-personal-key")
	require.False(t, provider.disabled)
	t.Cleanup(func() { _ = provider.client.Close() })

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		evaluation, payload, err := provider.EvaluateFlagPayload(t.Context(), testFeatureFlag, "gram-server", nil)
		require.NoError(c, err)
		require.Equal(c, feature.EvaluationEnabled, evaluation)
		require.JSONEq(c, `{"rollout_at":"2026-12-17T00:00:00Z"}`, string(payload))
	}, 5*time.Second, 10*time.Millisecond, "an active flag is enabled with its payload")

	body.Store(&inactive)
	require.NoError(t, provider.client.ReloadFeatureFlags())
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		evaluation, payload, err := provider.EvaluateFlagPayload(t.Context(), testFeatureFlag, "gram-server", nil)
		require.NoError(c, err)
		require.Equal(c, feature.EvaluationDisabled, evaluation)
		require.Nil(c, payload)
	}, 5*time.Second, 10*time.Millisecond, "once a poll installs the deactivated flag, it evaluates as disabled")

	require.Zero(t, remoteEvaluations.Load(), "every evaluation was decided from local definitions")
}
