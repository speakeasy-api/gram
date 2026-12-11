package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	santhosh "github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/speakeasy-api/gram/server/internal/attr"
)

func validateAndAttemptHealing(ctx context.Context, logger *slog.Logger, bodyBytes []byte, toolSchema string) (json.RawMessage, error) {
	err := validateToolCallBody(bodyBytes, toolSchema)
	if err == nil { // Validation passed, return the body as is
		return bodyBytes, nil
	}
	if errors.Is(err, errToolSchemaInvalid) {
		return bodyBytes, err
	}

	// Validation failed, attempt to heal the body by recursively parsing stringified JSON
	if len(bodyBytes) == 0 {
		return bodyBytes, err
	}

	healed, didHeal := healStringifiedJSON(ctx, logger, bodyBytes, toolSchema, failingInstanceLocations(err))
	if didHeal {
		// Re-validate after healing
		if err = validateToolCallBody(healed, toolSchema); err == nil {
			logger.InfoContext(ctx, "successfully healed stringified JSON body")
			return healed, nil
		}
	}

	return bodyBytes, err
}

// failingInstanceLocations returns the locations, as keys from locationKey, of
// every value that schema validation reported in err. It returns an empty set
// when err carries no validation result.
func failingInstanceLocations(err error) map[string]struct{} {
	locations := make(map[string]struct{})
	var validationErr *santhosh.ValidationError
	if !errors.As(err, &validationErr) {
		return locations
	}
	var collect func(*santhosh.ValidationError)
	collect = func(e *santhosh.ValidationError) {
		locations[locationKey(e.InstanceLocation)] = struct{}{}
		for _, cause := range e.Causes {
			collect(cause)
		}
	}
	collect(validationErr)
	return locations
}

// locationKey encodes a JSON value location as a map key.
func locationKey(location []string) string {
	return strings.Join(location, "\x00")
}

// healStringifiedJSON attempts to parse stringified JSON in a body. Only a
// string at a location in failing, where validation reported an error, is
// parsed; once parsed, its whole value is healed. Arguments that passed
// validation are kept as sent. Returns the healed body and a boolean
// indicating if any healing was performed.
func healStringifiedJSON(ctx context.Context, logger *slog.Logger, body json.RawMessage, schemaStr string, failing map[string]struct{}) (json.RawMessage, bool) {
	// Parse the body as a generic value (could be object, string, array, etc.)
	var bodyValue any
	if err := decodeSingleJSONValue(body, &bodyValue); err != nil {
		// Not valid JSON, can't heal
		return body, false
	}

	// Parse the schema
	var schemaMap map[string]any
	if err := json.Unmarshal([]byte(schemaStr), &schemaMap); err != nil {
		logger.WarnContext(ctx, "failed to parse schema for healing", attr.SlogError(err))
		return body, false
	}

	// Recursively heal the body based on the schema
	healed := healValue(bodyValue, schemaMap, nil, failing)

	// Marshal the healed body back to JSON
	healedBytes, err := json.Marshal(healed)
	if err != nil {
		logger.WarnContext(ctx, "failed to marshal healed body", attr.SlogError(err))
		return body, false
	}

	// Check if anything changed
	changed := !bytes.Equal(body, healedBytes)
	return json.RawMessage(healedBytes), changed
}

// healValue recursively heals a value based on its schema definition. path is
// the location of value in the body. A string is parsed as JSON only when its
// location is in failing; a nil failing heals every string, which applies
// inside a value that was itself parsed.
func healValue(value any, schema any, path []string, failing map[string]struct{}) any {
	// Step 1: If value is a string at a failing location, try to parse it as JSON
	if strVal, isString := value.(string); isString {
		if failing != nil {
			if _, ok := failing[locationKey(path)]; !ok {
				return value
			}
		}
		var parsed any
		if err := decodeSingleJSONValue([]byte(strVal), &parsed); err != nil {
			// If the value is a string but not valid JSON, there's nothing more to check
			return value
		}
		// Successfully parsed, continue healing the whole parsed value
		value = parsed
		failing = nil
	}

	// Step 2: If value is an object, recursively heal its properties
	valueMap, isMap := value.(map[string]any)
	if !isMap {
		// Not a map - check if it's an array
		if arr, isArray := value.([]any); isArray {
			// Heal array items if schema is available
			schemaMap, ok := schema.(map[string]any)
			if ok {
				if items, hasItems := schemaMap["items"]; hasItems {
					healed := make([]any, len(arr))
					for i, item := range arr {
						healed[i] = healValue(item, items, childPath(path, strconv.Itoa(i)), failing)
					}
					return healed
				}
			}
		}
		// For primitives or arrays without schema, return as-is
		return value
	}

	// Step 3: Extract properties schema from the schema definition
	// Handle various schema formats: type:object, oneOf, anyOf, or direct properties
	var propertiesSchema map[string]any

	if schemaMap, ok := schema.(map[string]any); ok {
		// Try direct properties
		if props, ok := schemaMap["properties"].(map[string]any); ok {
			propertiesSchema = props
		} else if oneOf, ok := schemaMap["oneOf"].([]any); ok {
			// For oneOf/anyOf, use the first option with properties
			for _, option := range oneOf {
				if optMap, ok := option.(map[string]any); ok {
					if props, ok := optMap["properties"].(map[string]any); ok {
						propertiesSchema = props
						break
					}
				}
			}
		} else if anyOf, ok := schemaMap["anyOf"].([]any); ok {
			for _, option := range anyOf {
				if optMap, ok := option.(map[string]any); ok {
					if props, ok := optMap["properties"].(map[string]any); ok {
						propertiesSchema = props
						break
					}
				}
			}
		}
	}

	// Step 4: Recursively heal each property in the object
	if propertiesSchema != nil {
		healed := make(map[string]any)
		for key, val := range valueMap {
			if propSchema, ok := propertiesSchema[key]; ok {
				healed[key] = healValue(val, propSchema, childPath(path, key), failing)
			} else {
				healed[key] = val
			}
		}
		return healed
	}

	// No schema found, return the value as-is
	return valueMap
}

// childPath returns path extended with name, without sharing its backing array.
func childPath(path []string, name string) []string {
	return append(slices.Clip(path), name)
}
