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
	// definitionsConfirmedAt is the unix nanosecond time the SDK last fetched
	// flag definitions successfully; zero until it has.
	definitionsConfirmedAt *atomic.Int64
}

func New(ctx context.Context, logger *slog.Logger, posthogAPIKey string, posthogEndpoint string, posthogPersonalAPIKey string) *Posthog {
	logger = logger.With(attr.SlogComponent("posthog"))

	if posthogAPIKey == "" {
		logger.InfoContext(ctx, "posthog API key not found, disabling posthog")
		return &Posthog{
			disabled:               true,
			localEvaluation:        false,
			logger:                 logger,
			client:                 nil,
			definitionsConfirmedAt: nil,
		}
	}

	if posthogEndpoint == "" {
		logger.InfoContext(ctx, "posthog endpoint not found, disabling posthog")
		return &Posthog{
			disabled:               true,
			localEvaluation:        false,
			logger:                 logger,
			client:                 nil,
			definitionsConfirmedAt: nil,
		}
	}

	definitionsConfirmedAt := &atomic.Int64{}
	client, err := posthog.NewWithConfig(
		posthogAPIKey,
		newSDKConfig(logger, posthogEndpoint, posthogPersonalAPIKey, definitionsConfirmedAt),
	)
	if err != nil {
		logger.ErrorContext(ctx, "failed to instantiate posthog client", attr.SlogError(err))
		return &Posthog{
			disabled:               true,
			localEvaluation:        false,
			logger:                 logger,
			client:                 nil,
			definitionsConfirmedAt: nil,
		}
	}

	return &Posthog{
		client:                 client,
		disabled:               false,
		localEvaluation:        posthogPersonalAPIKey != "",
		logger:                 logger,
		definitionsConfirmedAt: definitionsConfirmedAt,
	}
}

// NewWithClient wraps an existing SDK client.
func NewWithClient(logger *slog.Logger, client posthog.Client) *Posthog {
	return &Posthog{
		client:                 client,
		disabled:               false,
		localEvaluation:        false,
		logger:                 logger.With(attr.SlogComponent("posthog")),
		definitionsConfirmedAt: nil,
	}
}

// newSDKConfig builds the PostHog client configuration. SDK diagnostics are
// routed through logger so they carry its attributes. A personal API key
// turns on local flag evaluation, with the SDK polling flag definitions every
// minute and each successful poll recorded in definitionsConfirmedAt.
func newSDKConfig(logger *slog.Logger, endpoint string, personalAPIKey string, definitionsConfirmedAt *atomic.Int64) posthog.Config {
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
		config.Transport = &definitionsTransport{base: tuned, confirmedAt: definitionsConfirmedAt}
	}
	return config
}

// maxDefinitionsBytes caps a buffered definitions response; a larger one is
// refused and the cached definitions keep aging.
const maxDefinitionsBytes = 16 << 20

// definitionsTransport records when the SDK last received current flag
// definitions: a 304, or a 200 whose body decodes the way the SDK decodes it
// before installing it.
type definitionsTransport struct {
	base        http.RoundTripper
	confirmedAt *atomic.Int64
}

func (t *definitionsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.base.RoundTrip(req)
	if err != nil || !strings.HasSuffix(strings.TrimSuffix(req.URL.Path, "/"), "/feature_flag/local_evaluation") {
		return res, err //nolint:wrapcheck // A transport passes its base's errors through.
	}
	switch res.StatusCode {
	case http.StatusNotModified:
		t.confirmedAt.Store(time.Now().UnixNano())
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
		if json.Unmarshal(body, &definitions) == nil && definitions.Flags != nil {
			t.confirmedAt.Store(time.Now().UnixNano())
		}
	}
	return res, nil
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
	case p.definitionsConfirmedAt == nil || p.definitionsConfirmedAt.Load() == 0:
		return time.Time{}, false
	}
	return time.Unix(0, p.definitionsConfirmedAt.Load()), true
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
	if p == nil || p.disabled || p.client == nil {
		return feature.EvaluationIndeterminate, nil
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
			return feature.EvaluationIndeterminate, fmt.Errorf("load feature flag definitions: %w", err)
		}
		if !slices.ContainsFunc(definitions, func(definition posthog.FeatureFlag) bool {
			return definition.Key == string(flag)
		}) {
			return feature.EvaluationIndeterminate, nil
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
		return feature.EvaluationIndeterminate, nil
	}
	if err != nil {
		return feature.EvaluationIndeterminate, fmt.Errorf("evaluate feature flag: %w", err)
	}
	if result == nil || result.Variant != nil {
		return feature.EvaluationIndeterminate, nil
	}
	if result.Enabled {
		return feature.EvaluationEnabled, nil
	}
	return feature.EvaluationDisabled, nil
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
