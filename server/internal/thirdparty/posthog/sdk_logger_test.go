package posthog

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/feature"
)

type capturedLog struct {
	Level     string `json:"level"`
	Msg       string `json:"msg"`
	Component string `json:"gram.component,omitempty"`
}

func newCapturingLogger(t *testing.T, level slog.Level) (*slog.Logger, *bytes.Buffer) {
	t.Helper()

	var buf bytes.Buffer
	return slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: level, AddSource: false, ReplaceAttr: nil})), &buf
}

func newCapturingSDKLogger(t *testing.T, level slog.Level) (*sdkLogger, *bytes.Buffer) {
	t.Helper()

	logger, buf := newCapturingLogger(t, level)
	return &sdkLogger{logger: logger}, buf
}

func decodeCapturedLogs(t *testing.T, buf *bytes.Buffer) []capturedLog {
	t.Helper()

	var logs []capturedLog
	decoder := json.NewDecoder(buf)
	for decoder.More() {
		var entry capturedLog
		require.NoError(t, decoder.Decode(&entry))
		logs = append(logs, entry)
	}
	return logs
}

func TestSDKLoggerLevels(t *testing.T) {
	t.Parallel()

	logger, buf := newCapturingSDKLogger(t, slog.LevelDebug)

	logger.Debugf("debug %s", "one")
	logger.Logf("info %s", "two")
	logger.Warnf("warn %s", "three")
	logger.Errorf("error %s", "four")

	require.Equal(t, []capturedLog{
		{Level: "DEBUG", Msg: "debug one"},
		{Level: "DEBUG", Msg: "info two"},
		{Level: "WARN", Msg: "warn three"},
		{Level: "ERROR", Msg: "error four"},
	}, decodeCapturedLogs(t, buf))
}

func TestSDKLoggerDemotesLocalEvaluationWarnings(t *testing.T) {
	t.Parallel()

	logger, buf := newCapturingSDKLogger(t, slog.LevelDebug)

	logger.Warnf("Unable to compute flag locally (%s) - %s", "some-flag", "Can't determine if feature flag is enabled or not with given properties")
	logger.Warnf("[FEATURE FLAGS] PostHog feature flags quota limited, resetting feature flag data.")

	require.Equal(t, []capturedLog{
		{Level: "DEBUG", Msg: "Unable to compute flag locally (some-flag) - Can't determine if feature flag is enabled or not with given properties"},
		{Level: "WARN", Msg: "[FEATURE FLAGS] PostHog feature flags quota limited, resetting feature flag data."},
	}, decodeCapturedLogs(t, buf))
}

func TestSDKLoggerKeepsFetchErrorsAtError(t *testing.T) {
	t.Parallel()

	logger, buf := newCapturingSDKLogger(t, slog.LevelDebug)

	logger.Errorf("Unable to fetch feature flags: %s", "connection refused")

	require.Equal(t, []capturedLog{
		{Level: "ERROR", Msg: "Unable to fetch feature flags: connection refused"},
	}, decodeCapturedLogs(t, buf))
}

// The SDK configuration must route diagnostics through the logger it is given
// rather than the SDK's default stderr logger, so entries keep the attributes
// (such as the component) that New attaches.
func TestNewSDKConfigRoutesSDKLogsThroughLogger(t *testing.T) {
	t.Parallel()

	logger, buf := newCapturingLogger(t, slog.LevelDebug)

	config := newSDKConfig(logger.With(attr.SlogComponent("posthog")), "https://posthog.example.test", "", nil)
	require.NotNil(t, config.Logger)
	require.Empty(t, config.PersonalApiKey)
	require.Zero(t, config.DefaultFeatureFlagsPollingInterval)

	config.Logger.Warnf("Unable to compute flag locally (%s) - %s", "some-flag", "reason")
	config.Logger.Errorf("Unable to fetch feature flags: %s", "connection refused")

	require.Equal(t, []capturedLog{
		{Level: "DEBUG", Msg: "Unable to compute flag locally (some-flag) - reason", Component: "posthog"},
		{Level: "ERROR", Msg: "Unable to fetch feature flags: connection refused", Component: "posthog"},
	}, decodeCapturedLogs(t, buf))
}

func TestNewSDKConfigEnablesLocalEvaluationWithPersonalAPIKey(t *testing.T) {
	t.Parallel()

	logger, _ := newCapturingLogger(t, slog.LevelDebug)

	config := newSDKConfig(logger, "https://posthog.example.test", "personal-api-key", &atomic.Pointer[definitionsSnapshot]{})
	require.Equal(t, "personal-api-key", config.PersonalApiKey)
	require.Equal(t, time.Minute, config.DefaultFeatureFlagsPollingInterval)
	require.NotNil(t, config.Logger)
}

// New tags its logger with the posthog component before handing it to the
// SDK, so every entry, including its own, is attributable in log aggregation.
func TestNewTagsLoggerWithComponent(t *testing.T) {
	t.Parallel()

	logger, buf := newCapturingLogger(t, slog.LevelDebug)

	provider := New(t.Context(), logger, "", "", "")
	require.True(t, provider.disabled)

	logs := decodeCapturedLogs(t, buf)
	require.Len(t, logs, 1)
	require.Equal(t, "posthog", logs[0].Component)
}

// Only a successful definitions fetch confirms the cached definitions; a
// failing poll leaves the last confirmation in place so its age grows.
func TestDefinitionsTransportRecordsSuccessfulDefinitionFetches(t *testing.T) {
	t.Parallel()

	status := atomic.Int32{}
	status.Store(http.StatusOK)
	body := atomic.Pointer[string]{}
	definitions, maintenance, incompatible := `{"flags":[]}`, `<html>maintenance</html>`, `{"flags":[{"key":"pause","active":"invalid"}]}`
	body.Store(&definitions)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte(*body.Load()))
	}))
	t.Cleanup(server.Close)

	snapshot := &atomic.Pointer[definitionsSnapshot]{}
	provider := &Posthog{client: &evaluationClient{}, disabled: false, localEvaluation: true, logger: nil, definitions: snapshot}
	transport := &definitionsTransport{base: http.DefaultTransport, definitions: snapshot}
	fetch := func(path string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
		require.NoError(t, err)
		res, err := transport.RoundTrip(req)
		require.NoError(t, err)
		require.NoError(t, res.Body.Close())
	}

	_, ok := provider.FlagDefinitionsConfirmedAt()
	require.False(t, ok, "definitions never fetched are not current")
	fetch("/flags/")
	_, ok = provider.FlagDefinitionsConfirmedAt()
	require.False(t, ok, "other endpoints confirm nothing")

	fetch("/api/feature_flag/local_evaluation")
	first, ok := provider.FlagDefinitionsConfirmedAt()
	require.True(t, ok)

	status.Store(http.StatusServiceUnavailable)
	fetch("/api/feature_flag/local_evaluation")
	after, ok := provider.FlagDefinitionsConfirmedAt()
	require.True(t, ok)
	require.Equal(t, first, after, "a failed poll never refreshes the confirmation")

	status.Store(http.StatusOK)
	body.Store(&maintenance)
	fetch("/api/feature_flag/local_evaluation")
	after, ok = provider.FlagDefinitionsConfirmedAt()
	require.True(t, ok)
	require.Equal(t, first, after, "a body the SDK can't load never refreshes the confirmation")

	body.Store(&incompatible)
	for range 3 {
		fetch("/api/feature_flag/local_evaluation")
	}
	after, ok = provider.FlagDefinitionsConfirmedAt()
	require.True(t, ok)
	require.Equal(t, first, after, "flags JSON the SDK's typed decode rejects never refreshes the confirmation, so it ages past the pause window")
	body.Store(&definitions)

	status.Store(http.StatusNotModified)
	fetch("/api/feature_flag/local_evaluation")
	refreshed, ok := provider.FlagDefinitionsConfirmedAt()
	require.True(t, ok)
	require.True(t, refreshed.After(first), "an unchanged response confirms the cached definitions")
}

func TestDefinitionsTransportRefusesOversizedDefinitions(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"flags":[],"pad":"`))
		_, _ = w.Write(bytes.Repeat([]byte("a"), maxDefinitionsBytes))
		_, _ = w.Write([]byte(`"}`))
	}))
	t.Cleanup(server.Close)
	snapshot := &atomic.Pointer[definitionsSnapshot]{}
	transport := &definitionsTransport{base: http.DefaultTransport, definitions: snapshot}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/feature_flag/local_evaluation", nil)
	require.NoError(t, err)
	res, err := transport.RoundTrip(req) //nolint:bodyclose // Refused before a body is returned.
	require.Error(t, err)
	require.Nil(t, res)
	require.Nil(t, snapshot.Load())
}

// The key list and its confirmation come from one response, and a response
// that makes the SDK drop or empty its definitions clears both, so a flag
// never reads as missing from definitions the SDK no longer trusts.
func TestDefinitionsTransportKeepsKeysAndConfirmationTogether(t *testing.T) {
	t.Parallel()

	status := atomic.Int32{}
	status.Store(http.StatusOK)
	body := atomic.Pointer[string]{}
	withSwitch, withoutFlags := `{"flags":[{"key":"test-feature","active":true}]}`, `{"group_type_mapping":{}}`
	body.Store(&withSwitch)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte(*body.Load()))
	}))
	t.Cleanup(server.Close)

	snapshot := &atomic.Pointer[definitionsSnapshot]{}
	provider := &Posthog{client: &evaluationClient{}, disabled: false, localEvaluation: true, logger: nil, definitions: snapshot}
	transport := &definitionsTransport{base: http.DefaultTransport, definitions: snapshot}
	fetch := func() {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/feature_flag/local_evaluation", nil)
		require.NoError(t, err)
		res, err := transport.RoundTrip(req)
		require.NoError(t, err)
		require.NoError(t, res.Body.Close())
	}
	requireDefined := func(want bool, msg string) feature.FlagDefinition {
		t.Helper()
		definition, err := provider.HasFlagDefinition(t.Context(), testFeatureFlag)
		require.NoError(t, err, msg)
		require.Equal(t, want, definition.Defined, msg)
		at, ok := provider.FlagDefinitionsConfirmedAt()
		require.True(t, ok, msg)
		require.Equal(t, at, definition.ConfirmedAt, msg)
		return definition
	}
	requireUnconfirmed := func(msg string) {
		t.Helper()
		_, err := provider.HasFlagDefinition(t.Context(), testFeatureFlag)
		require.Error(t, err, msg)
		_, ok := provider.FlagDefinitionsConfirmedAt()
		require.False(t, ok, msg)
	}

	requireUnconfirmed("nothing fetched yet")
	fetch()
	first := requireDefined(true, "a 200 installs its keys")

	status.Store(http.StatusNotModified)
	fetch()
	reconfirmed := requireDefined(true, "a 304 confirms the keys already installed")
	require.Equal(t, first.Generation, reconfirmed.Generation, "a 304 installs nothing new")

	status.Store(http.StatusPaymentRequired)
	fetch()
	requireUnconfirmed("a 402 makes the SDK drop its definitions")

	status.Store(http.StatusNotModified)
	fetch()
	requireUnconfirmed("a 304 confirms nothing once the definitions are gone")

	status.Store(http.StatusOK)
	fetch()
	recovered := requireDefined(true, "a later 200 installs keys again")
	require.NotEqual(t, first.Generation, recovered.Generation, "an install after a cleared snapshot never reuses a generation")

	body.Store(&withoutFlags)
	fetch()
	requireUnconfirmed("a 200 without a flags list makes the SDK install an empty list")

	body.Store(&withSwitch)
	fetch()
	requireDefined(true, "a later 200 installs keys again")
	keyless := `{"flags":[{}]}`
	body.Store(&keyless)
	fetch()
	requireUnconfirmed("a definition without a key confirms nothing")

	// The SDK reads a missing or null active as false, which must not pass
	// for a confirmed "off".
	for _, omitted := range []string{`{"flags":[{"key":"test-feature"}]}`, `{"flags":[{"key":"test-feature","active":null}]}`} {
		body.Store(&withSwitch)
		fetch()
		requireDefined(true, "a later 200 installs keys again")
		body.Store(&omitted)
		fetch()
		requireUnconfirmed("a definition without an explicit active confirms nothing: " + omitted)
	}
	explicitOff := `{"flags":[{"key":"test-feature","active":false}]}`
	body.Store(&explicitOff)
	fetch()
	requireDefined(true, "an explicit active false is a confirmed definition")

	empty := `{"flags":[]}`
	body.Store(&empty)
	fetch()
	emptied := requireDefined(false, "an explicit empty list is current definitions without the flag")

	// Until the SDK has read and closed a new response, it still evaluates
	// the old definitions, so neither generation's keys answer and the old
	// confirmation time stands.
	before, ok := provider.FlagDefinitionsConfirmedAt()
	require.True(t, ok)
	body.Store(&withSwitch)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/feature_flag/local_evaluation", nil)
	require.NoError(t, err)
	res, err := transport.RoundTrip(req)
	require.NoError(t, err)
	_, err = provider.HasFlagDefinition(t.Context(), testFeatureFlag)
	require.Error(t, err, "definitions mid-install answer nothing")
	during, ok := provider.FlagDefinitionsConfirmedAt()
	require.True(t, ok)
	require.Equal(t, before, during, "the definitions the SDK still serves keep their confirmation")
	require.NoError(t, res.Body.Close())
	installed := requireDefined(true, "closing the body publishes the installed definitions")
	require.NotEqual(t, emptied.Generation, installed.Generation, "an install is a new generation")
}

// A quota response after a good poll leaves the switch undecided through the
// real SDK: the SDK empties its definitions on a 402, so neither the key list
// nor the time of the last good poll may answer for them. The idle key sweep
// reads that as a dry run for every organization.
func TestQuotaResponseAfterAGoodPollLeavesDefinitionsUnconfirmed(t *testing.T) {
	t.Parallel()

	withSwitchOn := `{"flags":[{"id":1,"key":"test-feature","active":true,"filters":{"groups":[{"properties":[],"rollout_percentage":100}]}}]}`
	empty := `{"flags":[]}`
	status := atomic.Int32{}
	status.Store(http.StatusOK)
	body := atomic.Pointer[string]{}
	body.Store(&withSwitchOn)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSuffix(r.URL.Path, "/") != "/api/feature_flag/local_evaluation" {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte(*body.Load()))
	}))
	t.Cleanup(server.Close)

	logger := slog.New(slog.DiscardHandler) //nolint:forbidigo // importing testenv would create an import cycle through thirdparty/posthog
	provider := New(t.Context(), logger, "test-project-key", server.URL, "test-personal-key")
	require.False(t, provider.disabled)
	t.Cleanup(func() { _ = provider.client.Close() })

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		definition, err := provider.HasFlagDefinition(t.Context(), testFeatureFlag)
		require.NoError(c, err)
		require.True(c, definition.Defined)
	}, 5*time.Second, 10*time.Millisecond, "the first poll installs the switch")
	evaluation, err := provider.EvaluateFlagLocal(t.Context(), testFeatureFlag, "org-1", nil, nil)
	require.NoError(t, err)
	require.Equal(t, feature.EvaluationEnabled, evaluation, "the switch is on for every organization")

	status.Store(http.StatusPaymentRequired)
	require.NoError(t, provider.client.ReloadFeatureFlags())
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		flags, err := provider.client.GetFeatureFlags()
		require.NoError(c, err)
		require.Empty(c, flags)
	}, 5*time.Second, 10*time.Millisecond, "a 402 makes the SDK drop its definitions")
	_, err = provider.HasFlagDefinition(t.Context(), testFeatureFlag)
	require.Error(t, err, "a quota response never reads as the switch being absent")
	_, ok := provider.FlagDefinitionsConfirmedAt()
	require.False(t, ok, "the last good poll no longer vouches for the emptied definitions")

	status.Store(http.StatusOK)
	body.Store(&empty)
	require.NoError(t, provider.client.ReloadFeatureFlags())
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		definition, err := provider.HasFlagDefinition(t.Context(), testFeatureFlag)
		require.NoError(c, err)
		require.False(c, definition.Defined)
	}, 5*time.Second, 10*time.Millisecond, "an explicit empty list from a good poll confirms the switch is gone")
}
