package feature

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

type Provider interface {
	// IsFlagEnabled reports whether flag is enabled for the given distinctID.
	// groups carries PostHog group memberships (group type -> group key) so
	// that group-targeted flag releases evaluate correctly server-side; pass
	// nil when the flag is targeted purely by distinct ID. Use
	// OrgProjectGroups to build the org/project groups the dashboard registers.
	IsFlagEnabled(ctx context.Context, flag Flag, distinctID string, groups map[string]string) (bool, error)

	// IsFlagEnabledLocal evaluates a flag using only locally cached flag
	// definitions. Providers must fail closed without falling back to remote
	// evaluation when the local result is unavailable or inconclusive.
	IsFlagEnabledLocal(ctx context.Context, flag Flag, distinctID string, groups, personProperties map[string]string) (bool, error)

	// FlagPayload returns the raw JSON payload PostHog attaches to the flag
	// release that matches distinctID, or (nil, nil) when the flag is off, has
	// no payload, or the provider is disabled. groups is used for group-targeted
	// releases the same way as IsFlagEnabled. Callers should fail closed: treat a
	// nil payload or an error as "no clearance".
	FlagPayload(ctx context.Context, flag Flag, distinctID string, groups map[string]string) ([]byte, error)
}

type InMemory sync.Map

// AnyDistinctID sets an InMemory boolean flag for every distinct ID that has
// no entry of its own.
const AnyDistinctID = "*"

func (imp *InMemory) loadFlag(flag Flag, distinctID string) (enabled bool, ok bool) {
	val, ok := (*sync.Map)(imp).Load(distinctID + ":" + string(flag))
	if !ok {
		val, ok = (*sync.Map)(imp).Load(AnyDistinctID + ":" + string(flag))
	}
	if !ok {
		return false, false
	}
	enabled, ok = val.(bool)
	return enabled, ok
}

func (imp *InMemory) IsFlagEnabled(ctx context.Context, flag Flag, distinctID string, groups map[string]string) (bool, error) {
	enabled, _ := imp.loadFlag(flag, distinctID)
	return enabled, nil
}

func (imp *InMemory) IsFlagEnabledLocal(ctx context.Context, flag Flag, distinctID string, groups, personProperties map[string]string) (bool, error) {
	return imp.IsFlagEnabled(ctx, flag, distinctID, groups)
}

func (imp *InMemory) SetFlag(flag Flag, distinctID string, enabled bool) {
	key := distinctID + ":" + string(flag)

	(*sync.Map)(imp).Store(key, enabled)
}

// payloadKey namespaces payload entries so they never collide with the boolean
// entries SetFlag/IsFlagEnabled store under "<distinctID>:<flag>".
func payloadKey(flag Flag, distinctID string) string {
	return "payload:" + distinctID + ":" + string(flag)
}

func (imp *InMemory) FlagPayload(ctx context.Context, flag Flag, distinctID string, groups map[string]string) ([]byte, error) {
	val, ok := (*sync.Map)(imp).Load(payloadKey(flag, distinctID))
	if !ok {
		return nil, nil
	}

	payload, ok := val.([]byte)
	if !ok {
		return nil, nil
	}

	return payload, nil
}

func (imp *InMemory) SetFlagPayload(flag Flag, distinctID string, payload []byte) {
	(*sync.Map)(imp).Store(payloadKey(flag, distinctID), payload)
}

// variantKey namespaces variant entries so they never collide with the boolean
// or payload entries stored for the same flag.
func variantKey(flag Flag, distinctID string) string {
	return "variant:" + distinctID + ":" + string(flag)
}

func (imp *InMemory) FlagVariant(ctx context.Context, flag Flag, distinctID string, groups map[string]string) (Variant, error) {
	val, ok := (*sync.Map)(imp).Load(variantKey(flag, distinctID))
	if !ok {
		return "", nil
	}

	variant, ok := val.(Variant)
	if !ok {
		return "", nil
	}

	return variant, nil
}

func (imp *InMemory) SetFlagVariant(flag Flag, distinctID string, variant Variant) {
	(*sync.Map)(imp).Store(variantKey(flag, distinctID), variant)
}

// Variant is the release key a multivariate flag resolves to. An empty Variant
// means the flag is off, boolean-only, missing, or the provider could not
// decide — callers must map it to their own fail-safe default rather than
// treating it as a distinct behaviour.
type Variant string

// VariantProvider is implemented by providers that can resolve a multivariate
// flag's variant key. Kept separate from Provider so bool-only implementations
// (test fakes included) keep compiling.
type VariantProvider interface {
	FlagVariant(ctx context.Context, flag Flag, distinctID string, groups map[string]string) (Variant, error)
}

// FlagVariant resolves a multivariate flag's variant, returning "" for
// providers that only expose the bool contract or when no variant matched.
func FlagVariant(ctx context.Context, provider Provider, flag Flag, distinctID string, groups map[string]string) (Variant, error) {
	if provider == nil {
		return "", nil
	}
	resolver, ok := provider.(VariantProvider)
	if !ok {
		return "", nil
	}
	variant, err := resolver.FlagVariant(ctx, flag, distinctID, groups)
	if err != nil {
		return "", fmt.Errorf("resolve feature flag variant %q: %w", flag, err)
	}
	return variant, nil
}

// LocalVariantProvider is implemented by providers that can resolve a
// multivariate flag's variant from cached definitions alone, using person
// properties the caller supplies. Like IsFlagEnabledLocal it never calls out,
// so it suits hot paths.
type LocalVariantProvider interface {
	FlagVariantLocal(ctx context.Context, flag Flag, distinctID string, groups, personProperties map[string]string) (Variant, error)
}

// FlagVariantLocal resolves a multivariate flag's variant locally, returning
// "" for providers without local variant evaluation, when no variant matched,
// or when the definitions cannot decide.
func FlagVariantLocal(ctx context.Context, provider Provider, flag Flag, distinctID string, groups, personProperties map[string]string) (Variant, error) {
	if provider == nil {
		return "", nil
	}
	resolver, ok := provider.(LocalVariantProvider)
	if !ok {
		return "", nil
	}
	variant, err := resolver.FlagVariantLocal(ctx, flag, distinctID, groups, personProperties)
	if err != nil {
		return "", fmt.Errorf("resolve local feature flag variant %q: %w", flag, err)
	}
	return variant, nil
}

// FlagVariantLocal ignores person properties: in-memory variants are keyed by
// distinct ID only.
func (imp *InMemory) FlagVariantLocal(ctx context.Context, flag Flag, distinctID string, groups, _ map[string]string) (Variant, error) {
	return imp.FlagVariant(ctx, flag, distinctID, groups)
}

// Evaluation reports whether a flag provider reached an authoritative decision.
// It is intentionally separate from Provider so existing feature checks can keep
// their bool-only contract while safety-sensitive callers can distinguish an
// explicit disabled result from an unavailable evaluator.
type Evaluation uint8

const (
	EvaluationIndeterminate Evaluation = iota
	EvaluationDisabled
	EvaluationEnabled
)

// EvaluationProvider is implemented by providers that can distinguish an
// unavailable or inconclusive lookup from an explicit flag result.
type EvaluationProvider interface {
	EvaluateFlag(ctx context.Context, flag Flag, distinctID string, groups map[string]string) (Evaluation, error)
}

// PayloadEvaluationProvider is implemented by providers that return a flag's
// evaluation and its payload from one lookup, so a failed lookup is never
// mistaken for a flag with no payload.
type PayloadEvaluationProvider interface {
	EvaluateFlagPayload(ctx context.Context, flag Flag, distinctID string, groups map[string]string) (Evaluation, []byte, error)
}

// EvaluateFlagPayload returns flag's evaluation and, when it is enabled, its
// payload (nil when it has none). A nil provider, or one that cannot return
// both from one lookup, is indeterminate.
func EvaluateFlagPayload(ctx context.Context, provider Provider, flag Flag, distinctID string, groups map[string]string) (Evaluation, []byte, error) {
	evaluator, ok := provider.(PayloadEvaluationProvider)
	if provider == nil || !ok {
		return EvaluationIndeterminate, nil, nil
	}
	evaluation, payload, err := evaluator.EvaluateFlagPayload(ctx, flag, distinctID, groups)
	if err != nil {
		return EvaluationIndeterminate, nil, fmt.Errorf("evaluate feature flag %q with payload: %w", flag, err)
	}
	if evaluation != EvaluationEnabled {
		return evaluation, nil, nil
	}
	return evaluation, payload, nil
}

// LocalEvaluationProvider is implemented by providers that can tell, from
// cached definitions alone, an explicit flag result from one they cannot
// decide. Like IsFlagEnabledLocal it never calls out, so it suits hot paths.
type LocalEvaluationProvider interface {
	EvaluateFlagLocal(ctx context.Context, flag Flag, distinctID string, groups, personProperties map[string]string) (Evaluation, error)
}

// DefinitionsFreshness is implemented by providers that evaluate flags from
// periodically refreshed definitions. A provider that keeps serving cached
// definitions through an outage reports their age here, so callers can stop
// trusting an old result. ok is false when the definitions were never current.
type DefinitionsFreshness interface {
	FlagDefinitionsConfirmedAt() (at time.Time, ok bool)
}

// Switchable is implemented by providers that configuration can switch off,
// such as PostHog without an API key. A switched-off provider decides every
// flag off; that is a setting, not a lookup it failed to make.
type Switchable interface {
	FlagsSwitchedOff() bool
}

// FlagsSwitchedOff reports a nil provider, or one switched off by configuration.
func FlagsSwitchedOff(provider Provider) bool {
	if provider == nil {
		return true
	}
	switchable, ok := provider.(Switchable)
	return ok && switchable.FlagsSwitchedOff()
}

// FlagDefinitions is implemented by providers that evaluate flags from
// definitions they hold locally, so a caller can tell a flag that is not
// defined from one whose evaluation failed. A remote lookup cannot make that
// distinction: PostHog reports a transient failure and an unknown flag the
// same way.
type FlagDefinitions interface {
	// HasFlagDefinition reports what the provider's current definitions say
	// about flag, read from one snapshot. It returns an error when the
	// provider holds no definitions it can read, such as when it evaluates
	// flags remotely, has not confirmed any yet, or is installing new ones.
	HasFlagDefinition(ctx context.Context, flag Flag) (FlagDefinition, error)
}

// FlagDefinition is what one snapshot of a provider's definitions says about
// a flag.
type FlagDefinition struct {
	// Defined reports that the flag is in the definitions.
	Defined bool
	// ConfirmedAt is when the definitions were last confirmed current.
	ConfirmedAt time.Time
	// Generation identifies the installed definitions. It changes when the
	// provider installs new ones, not when it reconfirms the same ones, so a
	// caller can tell whether an evaluation came from the snapshot it read.
	Generation uint64
}

// HasFlagDefinition reports whether any boolean, payload or variant entry is
// set for flag: in-memory flags are the whole definition, always current.
func (imp *InMemory) HasFlagDefinition(_ context.Context, flag Flag) (FlagDefinition, error) {
	suffix := ":" + string(flag)
	defined := false
	(*sync.Map)(imp).Range(func(key, _ any) bool {
		name, ok := key.(string)
		defined = ok && strings.HasSuffix(name, suffix)
		return !defined
	})
	return FlagDefinition{Defined: defined, ConfirmedAt: time.Now(), Generation: 0}, nil
}

// EvaluateFlag returns an indeterminate result for providers that only expose
// the legacy bool contract. Callers that need a fail-safe carry-forward decision
// must not treat that legacy false as an explicit disable.
func EvaluateFlag(ctx context.Context, provider Provider, flag Flag, distinctID string, groups map[string]string) (Evaluation, error) {
	if provider == nil {
		return EvaluationIndeterminate, nil
	}
	if evaluator, ok := provider.(EvaluationProvider); ok {
		evaluation, err := evaluator.EvaluateFlag(ctx, flag, distinctID, groups)
		if err != nil {
			return EvaluationIndeterminate, fmt.Errorf("evaluate feature flag %q: %w", flag, err)
		}
		return evaluation, nil
	}
	return EvaluationIndeterminate, nil
}

// EvaluateFlagLocal evaluates flag from locally cached definitions only. It
// returns EvaluationIndeterminate when the definitions cannot decide, so
// callers that must not mistake "unknown" for "off" can tell the two apart.
// A nil provider is off. For providers without local evaluation results, a
// legacy false is indeterminate, because it cannot be told from undecided.
func EvaluateFlagLocal(ctx context.Context, provider Provider, flag Flag, distinctID string, groups, personProperties map[string]string) (Evaluation, error) {
	if provider == nil {
		return EvaluationDisabled, nil
	}
	if evaluator, ok := provider.(LocalEvaluationProvider); ok {
		evaluation, err := evaluator.EvaluateFlagLocal(ctx, flag, distinctID, groups, personProperties)
		if err != nil {
			return EvaluationIndeterminate, fmt.Errorf("locally evaluate feature flag %q: %w", flag, err)
		}
		return evaluation, nil
	}
	enabled, err := provider.IsFlagEnabledLocal(ctx, flag, distinctID, groups, personProperties)
	if err != nil {
		return EvaluationIndeterminate, fmt.Errorf("locally evaluate feature flag %q: %w", flag, err)
	}
	if enabled {
		return EvaluationEnabled, nil
	}
	return EvaluationIndeterminate, nil
}

// EvaluateFlagLocal reads an unset in-memory flag as disabled: in-memory
// flags are the whole definition, so there is nothing left to decide.
func (imp *InMemory) EvaluateFlagLocal(_ context.Context, flag Flag, distinctID string, _, _ map[string]string) (Evaluation, error) {
	if enabled, _ := imp.loadFlag(flag, distinctID); enabled {
		return EvaluationEnabled, nil
	}
	return EvaluationDisabled, nil
}

// FlagDefinitionsConfirmedAt reports the in-memory flags as always current.
func (imp *InMemory) FlagDefinitionsConfirmedAt() (time.Time, bool) {
	return time.Now(), true
}

// EvaluateFlagPayload reads the in-memory flag like EvaluateFlag, with the
// payload set by SetFlagPayload when the flag is enabled.
func (imp *InMemory) EvaluateFlagPayload(ctx context.Context, flag Flag, distinctID string, groups map[string]string) (Evaluation, []byte, error) {
	evaluation, err := imp.EvaluateFlag(ctx, flag, distinctID, groups)
	if err != nil || evaluation != EvaluationEnabled {
		return evaluation, nil, err
	}
	payload, err := imp.FlagPayload(ctx, flag, distinctID, groups)
	return evaluation, payload, err
}

func (imp *InMemory) EvaluateFlag(_ context.Context, flag Flag, distinctID string, _ map[string]string) (Evaluation, error) {
	enabled, ok := imp.loadFlag(flag, distinctID)
	if !ok {
		return EvaluationIndeterminate, nil
	}
	if enabled {
		return EvaluationEnabled, nil
	}
	return EvaluationDisabled, nil
}

// OrgProjectGroups returns the PostHog group memberships used to evaluate
// org/project-scoped flags. It keys the "organization" group by the org slug
// and the "slug" group by "<orgSlug>/<projectSlug>" — the same group types the
// dashboard (client/dashboard/src/contexts/Telemetry.tsx) and backend event
// capture (server/internal/thirdparty/posthog) register. PostHog caps a project
// at 5 group types and these are the only org/project ones that exist; any
// other group type is silently dropped at ingestion, so a flag release targeting
// it could never match. Empty slug components are omitted. Returns nil when no
// group can be built.
func OrgProjectGroups(orgSlug, projectSlug string) map[string]string {
	if orgSlug == "" {
		return nil
	}

	groups := map[string]string{"organization": orgSlug}
	if projectSlug != "" {
		groups["slug"] = orgSlug + "/" + projectSlug
	}

	return groups
}
