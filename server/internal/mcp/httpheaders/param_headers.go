package httpheaders

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
)

// Bounds on work over an untrusted tool input schema, including unannotated
// properties. The byte bound applies before parsing; the depth and node bounds
// cap recursive decoding and path copying. A schema over a bound fails closed.
const (
	// maxParamSchemaBytes caps a tool input schema at 1 MiB before decoding.
	maxParamSchemaBytes = 1 << 20 // 1 MiB

	// maxParamSchemaDepth caps nesting at 32 property edges.
	maxParamSchemaDepth = 32

	// maxParamSchemaNodes caps traversal at 4,096 schemas, the root included.
	maxParamSchemaNodes = 4096

	// maxSafeInteger is the largest integer an IEEE-754 double represents
	// exactly, 2^53 - 1. Larger integers are not mirrored.
	maxSafeInteger = 1<<53 - 1
)

// ParamHeaders returns the Mcp-Param-{Name} headers that MCP 2026-07-28
// (SEP-2243) mirrors from a tools/call's arguments, as the tool input schema's
// `x-mcp-header` annotations declare them. It follows the MCP Go SDK's client:
// annotations sit on properties (not the schema root, $ref, or combinators),
// an absent or null argument sends no header, an argument that is not a
// string, boolean, or safe integer sends none, and a value that is not
// header-safe is Base64-wrapped. Errors never include schema or argument
// content.
func ParamHeaders(schema json.RawMessage, arguments json.RawMessage) (http.Header, error) {
	if len(schema) > maxParamSchemaBytes {
		return nil, errors.New("tool input schema exceeds byte limit")
	}
	var bindings []paramBinding
	remaining := maxParamSchemaNodes
	if err := collectParamBindings(schema, nil, map[string]bool{}, &bindings, &remaining); err != nil {
		return nil, err
	}
	if len(bindings) == 0 || len(bytes.TrimSpace(arguments)) == 0 {
		return nil, nil
	}

	var args map[string]json.RawMessage
	if err := json.Unmarshal(arguments, &args); err != nil {
		return nil, paramJSONError("invalid tool arguments", err)
	}
	headers := make(http.Header)
	for _, binding := range bindings {
		raw, ok := lookupArgument(args, binding.path)
		if !ok {
			continue
		}
		value, ok := paramHeaderValue(raw)
		if !ok {
			continue
		}
		headers.Set(ParamHeaderPrefix+binding.header, value)
	}
	return headers, nil
}

// paramBinding is one annotated property: its path from the arguments
// object, and the header name its annotation gives.
type paramBinding struct {
	path   []string
	header string
}

func collectParamBindings(raw json.RawMessage, path []string, seen map[string]bool, bindings *[]paramBinding, remaining *int) error {
	if len(path) > maxParamSchemaDepth {
		return errors.New("tool input schema exceeds depth limit")
	}
	if *remaining <= 0 {
		return errors.New("tool input schema exceeds node limit")
	}
	*remaining--

	raw = bytes.TrimSpace(raw)
	// A boolean schema is a valid JSON schema with no annotations.
	if bytes.Equal(raw, []byte("true")) || bytes.Equal(raw, []byte("false")) {
		return nil
	}
	if len(raw) == 0 || raw[0] != '{' {
		return errors.New("invalid tool input schema (category=shape)")
	}
	var schema struct {
		Type       json.RawMessage `json:"type"`
		Header     json.RawMessage `json:"x-mcp-header"`
		Properties json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		return paramJSONError("invalid tool input schema", err)
	}

	if len(path) > 0 && schema.Header != nil {
		binding, err := annotatedBinding(schema.Type, schema.Header, path, seen)
		if err != nil {
			return err
		}
		*bindings = append(*bindings, binding)
	}

	if schema.Properties == nil {
		return nil
	}
	var properties map[string]json.RawMessage
	if err := json.Unmarshal(schema.Properties, &properties); err != nil {
		return paramJSONError("invalid tool input schema properties", err)
	}
	for name, property := range properties {
		child := append(append([]string(nil), path...), name)
		if err := collectParamBindings(property, child, seen, bindings, remaining); err != nil {
			return err
		}
	}
	return nil
}

// annotatedBinding validates one `x-mcp-header` annotation the way the SDK
// does before it lists a tool: a string, integer, or boolean property, a
// non-empty HTTP token name, and no name repeated case-insensitively.
func annotatedBinding(typ, header json.RawMessage, path []string, seen map[string]bool) (paramBinding, error) {
	var typeName string
	if err := json.Unmarshal(typ, &typeName); err != nil || (typeName != "integer" && typeName != "string" && typeName != "boolean") {
		return paramBinding{}, errors.New("x-mcp-header requires an integer, string, or boolean type")
	}
	var name string
	if err := json.Unmarshal(header, &name); err != nil || name == "" {
		return paramBinding{}, errors.New("x-mcp-header must be a non-empty string")
	}
	for _, c := range name {
		token := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", c)
		if !token {
			return paramBinding{}, errors.New("x-mcp-header must be an HTTP token")
		}
	}
	lower := strings.ToLower(name)
	if seen[lower] {
		return paramBinding{}, errors.New("duplicate x-mcp-header name (case-insensitive)")
	}
	seen[lower] = true
	return paramBinding{path: path, header: name}, nil
}

// lookupArgument follows path through nested argument objects.
func lookupArgument(args map[string]json.RawMessage, path []string) (json.RawMessage, bool) {
	object := args
	var raw json.RawMessage
	for i, part := range path {
		var ok bool
		raw, ok = object[part]
		if !ok {
			return nil, false
		}
		if i < len(path)-1 {
			object = nil
			if err := json.Unmarshal(raw, &object); err != nil {
				return nil, false
			}
		}
	}
	return raw, true
}

// paramHeaderValue formats a mirrored argument, and reports false for one
// that sends no header: null, or not a string, boolean, or safe integer.
func paramHeaderValue(raw json.RawMessage) (string, bool) {
	var primitive any
	if json.Unmarshal(raw, &primitive) != nil {
		return "", false
	}
	var value string
	switch v := primitive.(type) {
	case string:
		value = v
	case bool:
		value = strconv.FormatBool(v)
	case float64:
		// The SDK compares numbers by value, so an integer-valued decimal or
		// exponent mirrors as the integer.
		if math.IsNaN(v) || math.IsInf(v, 0) || v != math.Trunc(v) || v < -maxSafeInteger || v > maxSafeInteger {
			return "", false
		}
		value = strconv.FormatInt(int64(v), 10)
	default:
		return "", false
	}
	if requiresBase64(value) {
		return base64SentinelPrefix + base64.StdEncoding.EncodeToString([]byte(value)) + base64SentinelSuffix, true
	}
	return value, true
}

// requiresBase64 reports a value that cannot travel as a literal header:
// leading or trailing space or tab, a character outside visible ASCII and
// space, or a literal that reads as the Base64 sentinel. An empty value
// travels as a present, empty header.
func requiresBase64(value string) bool {
	if value == "" {
		return false
	}
	first, last := value[0], value[len(value)-1]
	if first == ' ' || first == '\t' || last == ' ' || last == '\t' {
		return true
	}
	for _, c := range value {
		if c < 0x20 || c > 0x7e {
			return true
		}
	}
	return strings.HasPrefix(value, base64SentinelPrefix) && strings.HasSuffix(value, base64SentinelSuffix)
}

// paramJSONError reports decoder metadata, never the decoder's message:
// encoding/json errors can quote values or schema-controlled field names.
// context must be static text, not schema or argument content.
func paramJSONError(context string, err error) error {
	if syntax, ok := errors.AsType[*json.SyntaxError](err); ok {
		return fmt.Errorf("%s (category=syntax offset=%d)", context, syntax.Offset)
	}
	if mismatch, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		return fmt.Errorf("%s (category=type offset=%d)", context, mismatch.Offset)
	}
	return fmt.Errorf("%s (category=decode)", context)
}
