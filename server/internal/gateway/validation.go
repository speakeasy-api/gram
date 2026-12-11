package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/speakeasy-api/gram/server/internal/jsonschema"
)

var gramAddedFields = []string{"gram-request-summary", "environmentVariables"}

// errToolSchemaInvalid marks a tool whose input schema does not compile. A call
// to such a tool is refused because its input cannot be validated.
var errToolSchemaInvalid = errors.New("tool input schema is invalid")

// errTrailingJSONData marks input that holds more than one JSON value.
var errTrailingJSONData = errors.New("unexpected data after JSON value")

// decodeSingleJSONValue decodes data, which must hold exactly one JSON value,
// into v. Numbers decode as json.Number so they keep their precision.
func decodeSingleJSONValue(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("decode json: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errTrailingJSONData
	}
	return nil
}

// validateToolCallBody validates a tool call body against the tool's input
// schema. It fails closed: a schema that does not compile returns an error
// wrapping errToolSchemaInvalid, and a body that is not a single JSON value
// returns a validation error. An empty body validates as an empty object.
func validateToolCallBody(bodyBytes []byte, toolSchema string) error {
	schema, err := jsonschema.CompileSchema([]byte(toolSchema))
	if err != nil {
		return fmt.Errorf("%w: %w", errToolSchemaInvalid, err)
	}

	if len(bytes.TrimSpace(bodyBytes)) == 0 {
		bodyBytes = []byte("{}")
	}

	var body any
	if err := decodeSingleJSONValue(bodyBytes, &body); err != nil {
		return fmt.Errorf("input to toolschema validation failure: parse tool call body: %w", err)
	}

	// We need to remove gram added fields since they are not part of the tool json schema
	if bodyMap, ok := body.(map[string]any); ok {
		for _, field := range gramAddedFields {
			delete(bodyMap, field)
		}
	}

	if err := jsonschema.ValidateAgainstSchema(schema, body); err != nil {
		return fmt.Errorf("input to toolschema validation failure: %w", err)
	}

	return nil
}
