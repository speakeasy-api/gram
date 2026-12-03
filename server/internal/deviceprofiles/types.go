// Package deviceprofiles stores device config profiles and the rules that
// assign them to audiences, and turns their typed configurations into the
// harness-native settings the device agent writes (ADR 0033 in the device
// agent repository).
package deviceprofiles

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Harness is a stable device-agent tool id that a profile can configure. It
// is also the key under tool_config and managed_tool_config on the wire.
type Harness string

const (
	// HarnessClaudeCode is Anthropic's Claude Code CLI.
	HarnessClaudeCode Harness = "claude_code"
)

// SupportedHarnesses lists the harnesses a profile may name.
var SupportedHarnesses = []Harness{HarnessClaudeCode}

// ParseHarness validates a harness id.
func ParseHarness(value string) (Harness, error) {
	harness := Harness(value)
	if !slices.Contains(SupportedHarnesses, harness) {
		return "", invalidf("harnesses", "unsupported harness %q: supported harnesses are claude_code", value)
	}
	return harness, nil
}

// Layer is the settings layer a profile writes on the device.
type Layer string

const (
	// LayerUser writes into the harness's user settings, which the person can
	// still change (for Claude Code, ~/.claude/settings.json).
	LayerUser Layer = "user"

	// LayerManaged writes into the harness's managed settings through the
	// privileged helper, which the person cannot override (for Claude Code,
	// managed-settings.json).
	LayerManaged Layer = "managed"
)

// ParseLayer validates a layer name.
func ParseLayer(value string) (Layer, error) {
	switch layer := Layer(value); layer {
	case LayerUser, LayerManaged:
		return layer, nil
	default:
		return "", invalidf("layer", "unsupported layer %q: use user or managed", value)
	}
}

// ConfigurationType names one kind of typed configuration on a profile. A
// profile holds at most one configuration of each type.
type ConfigurationType string

const (
	// ConfigurationTypeInferenceEndpoint says where the harness sends model
	// requests.
	ConfigurationTypeInferenceEndpoint ConfigurationType = "inference_endpoint"

	// ConfigurationTypeHardCodedConfig is admin-authored harness settings,
	// limited to an allow-list of top-level keys.
	ConfigurationTypeHardCodedConfig ConfigurationType = "hard_coded_config"
)

// Settings is a harness-native settings tree, such as the JSON object
// Claude Code reads from settings.json. The harness owns its schema; the
// renderers here produce only keys they know.
type Settings map[string]any

// Configuration is a validated typed configuration that renders to
// harness-native settings.
type Configuration interface {
	// Type is the configuration's type.
	Type() ConfigurationType

	// Render returns the settings this configuration writes for a harness.
	Render(harness Harness) (Settings, error)
}

// maxConfigurationBodyBytes bounds a stored configuration body. Real bodies
// are a few hundred bytes; 64 KiB leaves room for long permission lists
// without letting one profile bloat every device's check-in response.
const maxConfigurationBodyBytes = 64 << 10 // 64 KiB

// ParseConfiguration decodes and validates a stored or submitted
// configuration body of the given type, for a profile at layer.
//
// The size limit applies to the compact JSON form, so a body measures the
// same when submitted and when read back from jsonb, which adds spaces.
func ParseConfiguration(typ ConfigurationType, layer Layer, body []byte) (Configuration, error) {
	var compact bytes.Buffer
	if err := json.Compact(&compact, body); err != nil {
		return nil, invalidf(string(typ), "must be valid JSON: %v", err)
	}
	if compact.Len() > maxConfigurationBodyBytes {
		return nil, invalidf(string(typ), "configuration is %d bytes; the limit is %d", compact.Len(), maxConfigurationBodyBytes)
	}
	body = compact.Bytes()
	if err := refuseExponentNumbers(string(typ), body); err != nil {
		return nil, err
	}

	switch typ {
	case ConfigurationTypeInferenceEndpoint:
		return ParseInferenceEndpoint(body)
	case ConfigurationTypeHardCodedConfig:
		return ParseHardCodedConfig(body, layer)
	default:
		return nil, invalidf("type", "unsupported configuration type %q: use inference_endpoint or hard_coded_config", typ)
	}
}

// ErrInvalidConfiguration marks every validation failure in this package, so
// handlers can map them to a client error with errors.Is.
var ErrInvalidConfiguration = errors.New("invalid device profile configuration")

// ValidationError explains why a profile or configuration was refused.
type ValidationError struct {
	// Field is where the problem is, such as "env.AWS_REGION" or "provider".
	Field string

	// Message is a complete sentence an admin can act on.
	Message string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("%s: %s", e.Field, e.Message)
}

// Unwrap lets errors.Is match ErrInvalidConfiguration.
func (e *ValidationError) Unwrap() error {
	return ErrInvalidConfiguration
}

func invalidf(field string, format string, args ...any) *ValidationError {
	return &ValidationError{Field: field, Message: fmt.Sprintf(format, args...)}
}

// decodeObject decodes body into a JSON object of raw members, refusing
// anything else (arrays, scalars, null, trailing data).
func decodeObject(field string, body []byte) (map[string]json.RawMessage, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(body, &members); err != nil {
		return nil, invalidf(field, "must be a JSON object: %v", err)
	}
	if members == nil {
		return nil, invalidf(field, "must be a JSON object, not null")
	}
	return members, nil
}

// refuseExponentNumbers refuses numbers in exponent form. jsonb writes
// numbers out in full, so 1e300 would read back hundreds of bytes longer and
// escape the size limit.
func refuseExponentNumbers(field string, body []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return invalidf(field, "must be valid JSON: %v", err)
		}
		if number, ok := token.(json.Number); ok && strings.ContainsAny(string(number), "eE") {
			return invalidf(field, "number %s uses exponent notation; write it out in full", number)
		}
	}
}

// decodeExactObject decodes body as one JSON object whose member names are
// all in allowed, each at most once. Field names in errors are prefix plus
// the member name.
func decodeExactObject(field string, prefix string, body []byte, allowed []string) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, invalidf(field, "must be a JSON object")
	}
	members := make(map[string]json.RawMessage, len(allowed))
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, invalidf(field, "must be a JSON object: %v", err)
		}
		name, _ := token.(string)
		if !slices.Contains(allowed, name) {
			return nil, invalidf(prefix+name, "unknown field %q: use %s", name, strings.Join(allowed, ", "))
		}
		if _, ok := members[name]; ok {
			return nil, invalidf(prefix+name, "appears more than once")
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, invalidf(prefix+name, "must be valid JSON: %v", err)
		}
		members[name] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, invalidf(field, "must be a JSON object: %v", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, invalidf(field, "must be a single JSON object")
	}
	return members, nil
}
