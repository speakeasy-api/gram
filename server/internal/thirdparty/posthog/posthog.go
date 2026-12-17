package posthog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/posthog/posthog-go"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/feature"
)

type Posthog struct {
	client          posthog.Client
	disabled        bool
	localEvaluation bool
	logger          *slog.Logger
	// definitions holds the flag definitions the SDK last installed and when
	// they were last confirmed current; nil until a fetch succeeds.
	definitions *atomic.Pointer[definitionsSnapshot]
}

// definitionsSnapshot is one set of flag definitions the SDK installed: the
// flag keys it holds and when it was last confirmed current. Callers read
// both from one snapshot, so a key list is never paired with the
// confirmation of another response.
type definitionsSnapshot struct {
	confirmedAt time.Time
	keys        map[string]struct{}
	// installing reports that the SDK is installing newer definitions, so
	// what it evaluates may no longer match keys.
	installing bool
	// generation counts the definitions the SDK installed; a 304 keeps it.
	generation uint64
}

func New(ctx context.Context, logger *slog.Logger, posthogAPIKey string, posthogEndpoint string, posthogPersonalAPIKey string) *Posthog {
	logger = logger.With(attr.SlogComponent("posthog"))

	if posthogAPIKey == "" {
		logger.InfoContext(ctx, "posthog API key not found, disabling posthog")
		return &Posthog{
			disabled:        true,
			localEvaluation: false,
			logger:          logger,
			client:          nil,
			definitions:     nil,
		}
	}

	if posthogEndpoint == "" {
		logger.InfoContext(ctx, "posthog endpoint not found, disabling posthog")
		return &Posthog{
			disabled:        true,
			localEvaluation: false,
			logger:          logger,
			client:          nil,
			definitions:     nil,
		}
	}

	definitions := &atomic.Pointer[definitionsSnapshot]{}
	client, err := posthog.NewWithConfig(
		posthogAPIKey,
		newSDKConfig(logger, posthogEndpoint, posthogPersonalAPIKey, definitions),
	)
	if err != nil {
		logger.ErrorContext(ctx, "failed to instantiate posthog client", attr.SlogError(err))
		return &Posthog{
			disabled:        true,
			localEvaluation: false,
			logger:          logger,
			client:          nil,
			definitions:     nil,
		}
	}

	return &Posthog{
		client:          client,
		disabled:        false,
		localEvaluation: posthogPersonalAPIKey != "",
		logger:          logger,
		definitions:     definitions,
	}
}

// NewWithClient wraps an existing SDK client.
func NewWithClient(logger *slog.Logger, client posthog.Client) *Posthog {
	return &Posthog{
		client:          client,
		disabled:        false,
		localEvaluation: false,
		logger:          logger.With(attr.SlogComponent("posthog")),
		definitions:     nil,
	}
}

// newSDKConfig builds the PostHog client configuration. SDK diagnostics are
// routed through logger so they carry its attributes. A personal API key
// turns on local flag evaluation, with the SDK polling flag definitions every
// minute and each successful poll recorded in definitions.
func newSDKConfig(logger *slog.Logger, endpoint string, personalAPIKey string, definitions *atomic.Pointer[definitionsSnapshot]) posthog.Config {
	config := posthog.Config{
		Endpoint: endpoint,
		Logger:   &sdkLogger{logger: logger},
	}
	if personalAPIKey != "" {
		config.PersonalApiKey = personalAPIKey
		config.DefaultFeatureFlagsPollingInterval = 1 * time.Minute
		base, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			// Without the hook, definitions never read as fresh and fail-closed
			// callers such as the issuer pause switch stay paused.
			logger.ErrorContext(context.Background(), "http.DefaultTransport is not an *http.Transport; flag definition freshness is not tracked and issuer signing stays paused")
			return config
		}
		// The SDK tunes its own transport only when none is given.
		tuned := base.Clone()
		tuned.MaxIdleConns = posthog.DefaultIdleConns
		tuned.MaxIdleConnsPerHost = posthog.DefaultIdleConnsPerHost
		config.Transport = &definitionsTransport{base: tuned, definitions: definitions, installs: atomic.Uint64{}}
	}
	return config
}

// maxDefinitionsBytes caps a buffered definitions response; a larger one is
// refused and the cached definitions keep aging.
const maxDefinitionsBytes = 16 << 20

// definitionsTransport mirrors the flag definitions the SDK installs, and
// records when they were last confirmed current: a 304, or a 200 whose body
// decodes the way the SDK decodes it before installing it. A new key list is
// published only once the SDK closes the body, which it does after it
// installs the definitions; until then the snapshot reads as installing, so
// the keys are never paired with definitions the SDK does not yet evaluate.
// Where the SDK drops or empties its definitions, on a 402 quota response or
// a 200 without a flags list, or where a definition has no key or no explicit
// boolean active, the snapshot is cleared, so nothing reads as confirmed.
type definitionsTransport struct {
	base        http.RoundTripper
	definitions *atomic.Pointer[definitionsSnapshot]
	// installs numbers each install. It outlives a cleared snapshot, so a
	// generation is never reused.
	installs atomic.Uint64
}

func (t *definitionsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.base.RoundTrip(req)
	if err != nil || !strings.HasSuffix(strings.TrimSuffix(req.URL.Path, "/"), "/feature_flag/local_evaluation") {
		return res, err //nolint:wrapcheck // A transport passes its base's errors through.
	}
	switch res.StatusCode {
	case http.StatusNotModified:
		// The SDK polls one request at a time, so nothing installs between
		// this load and store.
		if current := t.definitions.Load(); current != nil {
			t.definitions.Store(&definitionsSnapshot{confirmedAt: time.Now(), keys: current.keys, installing: false, generation: current.generation})
		}
	case http.StatusPaymentRequired:
		t.definitions.Store(nil)
	case http.StatusOK:
		// Only definitions the SDK can load count, so a malformed body
		// leaves the cached definitions aging.
		body, readErr := io.ReadAll(io.LimitReader(res.Body, maxDefinitionsBytes+1))
		_ = res.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read feature flag definitions: %w", readErr)
		}
		if len(body) > maxDefinitionsBytes {
			return nil, fmt.Errorf("feature flag definitions exceed %d bytes", maxDefinitionsBytes)
		}
		res.Body = io.NopCloser(bytes.NewReader(body))
		var definitions posthog.FeatureFlagsResponse
		if json.Unmarshal(body, &definitions) != nil {
			return res, nil
		}
		if definitions.Flags == nil {
			t.definitions.Store(nil)
			return res, nil
		}
		// The SDK decodes a missing or null active as false, so such a
		// definition would read as a confirmed "off". Only an explicit
		// boolean counts.
		var states struct {
			Flags []struct {
				Active *bool `json:"active"`
			} `json:"flags"`
		}
		if json.Unmarshal(body, &states) != nil || len(states.Flags) != len(definitions.Flags) {
			t.definitions.Store(nil)
			return res, nil
		}
		keys := make(map[string]struct{}, len(definitions.Flags))
		for i, definition := range definitions.Flags {
			if definition.Key == "" || states.Flags[i].Active == nil {
				t.definitions.Store(nil)
				return res, nil
			}
			keys[definition.Key] = struct{}{}
		}
		if current := t.definitions.Load(); current != nil {
			t.definitions.Store(&definitionsSnapshot{confirmedAt: current.confirmedAt, keys: current.keys, installing: true, generation: current.generation})
		}
		installed := &definitionsSnapshot{confirmedAt: time.Now(), keys: keys, installing: false, generation: t.installs.Add(1)}
		res.Body = &installedBody{Reader: bytes.NewReader(body), once: sync.Once{}, installed: func() { t.definitions.Store(installed) }}
	}
	return res, nil
}

// installedBody runs installed when the SDK closes it, after the SDK has
// installed the definitions it read.
type installedBody struct {
	*bytes.Reader
	once      sync.Once
	installed func()
}

func (b *installedBody) Close() error {
	b.once.Do(b.installed)
	return nil
}

// FlagDefinitionsConfirmedAt reports when the flag definitions behind
// EvaluateFlag were last confirmed current. Remote evaluation fetches the
// decision on every call, so it is always current.
func (p *Posthog) FlagDefinitionsConfirmedAt() (time.Time, bool) {
	switch {
	case p == nil || p.disabled || p.client == nil:
		return time.Time{}, false
	case !p.localEvaluation:
		return time.Now(), true
	case p.definitions == nil:
		return time.Time{}, false
	}
	snapshot := p.definitions.Load()
	if snapshot == nil {
		return time.Time{}, false
	}
	return snapshot.confirmedAt, true
}

// FlagsSwitchedOff reports PostHog switched off by configuration: no API key
// or endpoint, or a client that failed to start.
func (p *Posthog) FlagsSwitchedOff() bool {
	return p == nil || p.disabled || p.client == nil
}

func (p *Posthog) IsFlagEnabled(ctx context.Context, flag feature.Flag, distinctID string, groups map[string]string) (bool, error) {
	// If posthog is disabled, we return true so we don't block the user from using the product
	if p.disabled {
		p.logger.InfoContext(ctx, "posthog is disabled, returning false")
		return false, nil
	}

	// Forward group memberships so group-targeted flag releases evaluate the
	// same way they do for the dashboard (posthog-js registers these groups).
	var phGroups posthog.Groups
	if len(groups) > 0 {
		phGroups = posthog.NewGroups()
		for groupType, groupKey := range groups {
			phGroups.Set(groupType, groupKey)
		}
	}

	flagState, err := p.client.IsFeatureEnabled(
		posthog.FeatureFlagPayload{
			Key:        string(flag),
			DistinctId: distinctID,
			Groups:     phGroups,
		})
	if err != nil {
		return false, fmt.Errorf("failed to check feature flag: %w", err)
	}

	// The posthog client returns interface{} for some reason so we need to convert it to a bool
	j, err := json.Marshal(flagState)
	if err != nil {
		return false, fmt.Errorf("failed to unmarshal feature flag: %w", err)
	}

	// Convert JSON string to bool
	return string(j) == "true", nil
}

// EvaluateFlag resolves a boolean flag to an authoritative enabled/disabled
// result, or indeterminate when PostHog cannot decide. With a personal API key
// the SDK evaluates against its cached definitions first and only falls back
// to a remote request for flags it cannot decide locally.
func (p *Posthog) EvaluateFlag(ctx context.Context, flag feature.Flag, distinctID string, groups map[string]string) (feature.Evaluation, error) {
	evaluation, _, err := p.evaluateFlagResult(flag, distinctID, groups)
	return evaluation, err
}

// EvaluateFlagPayload is EvaluateFlag plus the payload of the matched release,
// from the same evaluation, so a failed lookup is never mistaken for a flag
// with no payload. The payload is nil unless the flag is enabled.
func (p *Posthog) EvaluateFlagPayload(ctx context.Context, flag feature.Flag, distinctID string, groups map[string]string) (feature.Evaluation, []byte, error) {
	evaluation, result, err := p.evaluateFlagResult(flag, distinctID, groups)
	if err != nil || evaluation != feature.EvaluationEnabled || result == nil || result.RawPayload == nil {
		return evaluation, nil, err
	}
	return evaluation, []byte(*result.RawPayload), nil
}

func (p *Posthog) evaluateFlagResult(flag feature.Flag, distinctID string, groups map[string]string) (feature.Evaluation, *posthog.FeatureFlagResult, error) {
	if p == nil || p.disabled || p.client == nil {
		return feature.EvaluationIndeterminate, nil, nil
	}

	if p.localEvaluation {
		// A flag that does not exist (deleted or misspelled) must resolve to
		// indeterminate, not disabled, so that fail-closed callers treat it as
		// unavailable rather than explicitly off. The SDK does not make that
		// distinction: it reports a flag missing from both the cached
		// definitions and the remote response as false. Checking the cached
		// definitions here catches the missing case before the SDK call. When
		// the definitions are unavailable because every fetch has failed (the
		// SDK logs each failure at error level), the flag cannot be verified
		// and the evaluation is indeterminate with an error, so callers fail
		// closed rather than trusting the SDK's remote fallback.
		definitions, err := p.client.GetFeatureFlags()
		if err != nil {
			return feature.EvaluationIndeterminate, nil, fmt.Errorf("load feature flag definitions: %w", err)
		}
		if !slices.ContainsFunc(definitions, func(definition posthog.FeatureFlag) bool {
			return definition.Key == string(flag)
		}) {
			return feature.EvaluationIndeterminate, nil, nil
		}
	}

	// Server-side rollout gates sit on request paths; the per-user
	// $feature_flag_called event is dashboard analytics noise here.
	sendFeatureFlagEvents := false
	result, err := p.client.GetFeatureFlagResult(posthog.FeatureFlagPayload{
		Key:                   string(flag),
		DistinctId:            distinctID,
		Groups:                posthogGroups(groups),
		SendFeatureFlagEvents: &sendFeatureFlagEvents,
	})
	if errors.Is(err, posthog.ErrFlagNotFound) {
		return feature.EvaluationIndeterminate, nil, nil
	}
	if err != nil {
		return feature.EvaluationIndeterminate, nil, fmt.Errorf("evaluate feature flag: %w", err)
	}
	if result == nil || result.Variant != nil {
		return feature.EvaluationIndeterminate, nil, nil
	}
	if result.Enabled {
		return feature.EvaluationEnabled, result, nil
	}
	return feature.EvaluationDisabled, result, nil
}

// errNoLocalDefinitions reports a provider that holds no flag definitions to
// read: PostHog is disabled, or it evaluates flags remotely because it has no
// personal API key.
var errNoLocalDefinitions = errors.New("no local feature flag definitions")

// errDefinitionsNotConfirmed reports local evaluation whose definitions were
// never confirmed, or were dropped since.
var errDefinitionsNotConfirmed = errors.New("feature flag definitions are not confirmed")

// errDefinitionsInstalling reports that the SDK is installing newer
// definitions, so the cached keys may not match what it evaluates.
var errDefinitionsInstalling = errors.New("feature flag definitions are being installed")

// HasFlagDefinition reports whether flag is in the last definitions the SDK
// installed, when those definitions were last confirmed current and which
// install they came from. It never calls out. Without local evaluation,
// without confirmed definitions, or while newer ones are being installed, it
// returns an error rather than guess.
func (p *Posthog) HasFlagDefinition(_ context.Context, flag feature.Flag) (feature.FlagDefinition, error) {
	if p == nil || p.disabled || p.client == nil || !p.localEvaluation || p.definitions == nil {
		return feature.FlagDefinition{}, errNoLocalDefinitions
	}
	snapshot := p.definitions.Load()
	if snapshot == nil {
		return feature.FlagDefinition{}, errDefinitionsNotConfirmed
	}
	if snapshot.installing {
		return feature.FlagDefinition{}, errDefinitionsInstalling
	}
	_, defined := snapshot.keys[string(flag)]
	return feature.FlagDefinition{Defined: defined, ConfirmedAt: snapshot.confirmedAt, Generation: snapshot.generation}, nil
}

// FlagVariant returns the variant key a multivariate flag resolves to for
// distinctID, or "" when posthog is disabled, the flag is off, the flag does
// not exist, or it is a boolean flag (no variant). Callers map "" to their own
// fail-safe default.
func (p *Posthog) FlagVariant(ctx context.Context, flag feature.Flag, distinctID string, groups map[string]string) (feature.Variant, error) {
	// No disabled-log here, unlike IsFlagEnabled: New already logs the reason
	// once at startup, and this sits on the managed assistant's per-request
	// path, where a line per call is noise rather than a diagnostic.
	if p == nil || p.disabled || p.client == nil {
		return "", nil
	}

	result, err := p.client.GetFeatureFlagResult(posthog.FeatureFlagPayload{
		Key:        string(flag),
		DistinctId: distinctID,
		Groups:     posthogGroups(groups),
	})
	if errors.Is(err, posthog.ErrFlagNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get feature flag variant: %w", err)
	}
	if result == nil || !result.Enabled || result.Variant == nil {
		return "", nil
	}

	return feature.Variant(*result.Variant), nil
}

// FlagVariantLocal resolves a multivariate flag's variant from the cached
// definitions only, with caller-supplied person properties. It returns "" when
// posthog is disabled, local evaluation is off, the flag is missing or off, or
// the definitions cannot decide without a remote call.
func (p *Posthog) FlagVariantLocal(ctx context.Context, flag feature.Flag, distinctID string, groups, personProperties map[string]string) (feature.Variant, error) {
	if p == nil || p.disabled || p.client == nil || !p.localEvaluation {
		return "", nil
	}

	result, err := p.client.GetFeatureFlagResult(localFlagPayload(flag, distinctID, groups, personProperties))
	if err != nil {
		if localFlagUndecided(err) {
			return "", nil
		}
		return "", fmt.Errorf("locally get feature flag variant: %w", err)
	}
	if result == nil || !result.Enabled || result.Variant == nil {
		return "", nil
	}
	return feature.Variant(*result.Variant), nil
}

// localFlagPayload asks for a decision from the cached definitions only, with
// caller-supplied person properties and no $feature_flag_called event.
func localFlagPayload(flag feature.Flag, distinctID string, groups, personProperties map[string]string) posthog.FeatureFlagPayload {
	var phPersonProperties posthog.Properties
	if len(personProperties) > 0 {
		phPersonProperties = posthog.NewProperties()
		for key, value := range personProperties {
			phPersonProperties.Set(key, value)
		}
	}
	sendFeatureFlagEvents := false
	return posthog.FeatureFlagPayload{
		Key:                   string(flag),
		DistinctId:            distinctID,
		Groups:                posthogGroups(groups),
		PersonProperties:      phPersonProperties,
		OnlyEvaluateLocally:   true,
		SendFeatureFlagEvents: &sendFeatureFlagEvents,
	}
}

// localFlagUndecided reports a local evaluation the cached definitions cannot
// decide, or one naming a missing flag; both read as no decision.
func localFlagUndecided(err error) bool {
	var inconclusive *posthog.InconclusiveMatchError
	return errors.As(err, &inconclusive) || errors.Is(err, posthog.ErrFlagNotFound)
}

// EvaluateFlagLocal evaluates a boolean flag from the cached definitions
// only. A flag missing from the definitions, or one they cannot decide
// without a remote call, is indeterminate rather than disabled. PostHog being
// disabled, or local evaluation being off, is a deployment setting rather
// than a passing failure, so it reads as disabled.
func (p *Posthog) EvaluateFlagLocal(ctx context.Context, flag feature.Flag, distinctID string, groups, personProperties map[string]string) (feature.Evaluation, error) {
	if p == nil || p.disabled || p.client == nil || !p.localEvaluation {
		return feature.EvaluationDisabled, nil
	}

	result, err := p.client.GetFeatureFlagResult(localFlagPayload(flag, distinctID, groups, personProperties))
	if err != nil {
		if localFlagUndecided(err) {
			return feature.EvaluationIndeterminate, nil
		}
		return feature.EvaluationIndeterminate, fmt.Errorf("locally evaluate feature flag: %w", err)
	}
	if result != nil && result.Enabled {
		return feature.EvaluationEnabled, nil
	}
	return feature.EvaluationDisabled, nil
}

func (p *Posthog) IsFlagEnabledLocal(ctx context.Context, flag feature.Flag, distinctID string, groups, personProperties map[string]string) (bool, error) {
	if p.disabled {
		p.logger.DebugContext(ctx, "posthog is disabled, returning false")
		return false, nil
	}
	if !p.localEvaluation {
		return false, nil
	}

	flagState, err := p.client.IsFeatureEnabled(localFlagPayload(flag, distinctID, groups, personProperties))
	if err != nil {
		if localFlagUndecided(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to locally check feature flag: %w", err)
	}

	j, err := json.Marshal(flagState)
	if err != nil {
		return false, fmt.Errorf("failed to unmarshal feature flag: %w", err)
	}
	return string(j) == "true", nil
}

func (p *Posthog) FlagPayload(ctx context.Context, flag feature.Flag, distinctID string, groups map[string]string) ([]byte, error) {
	// When posthog is disabled we have no clearance data. Return nil so callers
	// fall back to their fail-closed default (e.g. carry the current version).
	if p.disabled {
		return nil, nil
	}

	var phGroups posthog.Groups
	if len(groups) > 0 {
		phGroups = posthog.NewGroups()
		for groupType, groupKey := range groups {
			phGroups.Set(groupType, groupKey)
		}
	}

	// GetFeatureFlagPayload returns the JSON payload attached to the matched
	// release as a string, or "" when the flag is off / has no payload / does
	// not exist. Treat "" as "no clearance".
	payload, err := p.client.GetFeatureFlagPayload(posthog.FeatureFlagPayload{
		Key:        string(flag),
		DistinctId: distinctID,
		Groups:     phGroups,
	})
	if err != nil {
		return nil, fmt.Errorf("get feature flag payload: %w", err)
	}
	if payload == "" {
		return nil, nil
	}

	return []byte(payload), nil
}

func posthogGroups(groups map[string]string) posthog.Groups {
	var phGroups posthog.Groups
	if len(groups) > 0 {
		phGroups = posthog.NewGroups()
		for groupType, groupKey := range groups {
			phGroups.Set(groupType, groupKey)
		}
	}
	return phGroups
}

func (p *Posthog) IdentifyUser(ctx context.Context, distinctID string, personProperties map[string]any) error {
	if p.disabled {
		p.logger.InfoContext(ctx, "posthog is disabled, dropping identify")
		return nil
	}

	properties := posthog.NewProperties()
	for k, v := range personProperties {
		properties.Set(k, v)
	}

	if err := p.client.Enqueue(posthog.Identify{
		DistinctId: distinctID,
		Properties: properties,
	}); err != nil {
		return fmt.Errorf("failed to enqueue identify: %w", err)
	}

	return nil
}

// GroupIdentify sets properties on a PostHog group (e.g. the "organization"
// group), enabling group-based cohorts and dashboards. Last write wins per
// property, so callers can refresh values idempotently. The group key must
// match the convention the capture paths use — the organization group is
// keyed by org SLUG (see CaptureEvent), so a mismatched key would fork the
// group into two identities.
func (p *Posthog) GroupIdentify(ctx context.Context, groupType string, groupKey string, groupProperties map[string]any) error {
	if p.disabled {
		p.logger.InfoContext(ctx, "posthog is disabled, dropping group identify")
		return nil
	}

	properties := posthog.NewProperties()
	for k, v := range groupProperties {
		properties.Set(k, v)
	}

	if err := p.client.Enqueue(posthog.GroupIdentify{
		Type:       groupType,
		Key:        groupKey,
		Properties: properties,
	}); err != nil {
		return fmt.Errorf("failed to enqueue group identify: %w", err)
	}

	return nil
}

// CaptureGroupEvent captures an event with explicit group memberships, for
// server-initiated events emitted outside any request auth context (e.g.
// background workers reporting per-organization metrics). No person profile
// is created for the distinct id — these events describe the group, not a
// user.
func (p *Posthog) CaptureGroupEvent(ctx context.Context, eventName string, distinctID string, groups map[string]string, eventProperties map[string]any) error {
	if p.disabled {
		p.logger.InfoContext(ctx, "posthog is disabled, dropping event")
		return nil
	}

	phGroups := map[string]any{}
	for groupType, groupKey := range groups {
		phGroups[groupType] = groupKey
	}

	properties := posthog.NewProperties().
		Set("is_gram", true).
		Set("$process_person_profile", false)
	for k, v := range eventProperties {
		properties.Set(k, v)
	}

	if err := p.client.Enqueue(posthog.Capture{
		DistinctId: distinctID,
		Event:      eventName,
		Properties: properties,
		Groups:     phGroups,
	}); err != nil {
		return fmt.Errorf("failed to enqueue event: %w", err)
	}

	return nil
}

func (p *Posthog) CaptureEvent(ctx context.Context, eventName string, distinctID string, eventProperties map[string]any) error {
	// If posthog is disabled, we return true so we don't block the user from using the product
	if p.disabled {
		p.logger.InfoContext(ctx, "posthog is disabled, dropping event")
		return nil
	}

	authCtx, _ := contextvalues.GetAuthContext(ctx)

	groups := map[string]any{}
	properties := posthog.NewProperties().
		Set("start_time", time.Now()).
		Set("is_gram", true)

	// Add auth context properties if available
	if authCtx != nil {
		if authCtx.ActiveOrganizationID != "" {
			properties.Set("organization_id", authCtx.ActiveOrganizationID)
		}
		if authCtx.OrganizationSlug != "" {
			groups["organization"] = authCtx.OrganizationSlug
			properties.Set("organization_slug", authCtx.OrganizationSlug)
		}
		if authCtx.ProjectSlug != nil {
			properties.Set("project_slug", *authCtx.ProjectSlug)
			if authCtx.OrganizationSlug != "" {
				groups["slug"] = authCtx.OrganizationSlug + "/" + *authCtx.ProjectSlug
			}
		}
		if authCtx.Email != nil {
			properties.Set("email", *authCtx.Email)
		}
		if authCtx.ExternalUserID != "" {
			properties.Set("external_user_id", authCtx.ExternalUserID)
		}
	}

	// Add custom event properties
	for k, v := range eventProperties {
		properties.Set(k, v)
	}

	if err := p.client.Enqueue(posthog.Capture{
		DistinctId: distinctID,
		Event:      eventName,
		Properties: properties,
		Groups:     groups,
	}); err != nil {
		return fmt.Errorf("failed to enqueue event: %w", err)
	}

	return nil
}
