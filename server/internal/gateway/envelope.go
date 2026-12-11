package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

// errDuplicateJSONKey marks input in which an object holds the same key twice.
var errDuplicateJSONKey = errors.New("duplicate object key")

// decodeToolCallBody decodes a tool call envelope. data must hold a single
// JSON value with no duplicate object keys at any depth, and fields are
// matched by their exact names, so the arguments a call dispatches are the
// ones schema validation reads. body keeps its raw bytes.
func decodeToolCallBody(data []byte) (ToolCallBody, error) {
	var envelope ToolCallBody
	var root map[string]json.RawMessage
	if err := decodeSingleJSONValue(data, &root); err != nil {
		return envelope, err
	}
	if err := checkNoDuplicateJSONKeys(data); err != nil {
		return envelope, err
	}

	fields := []struct {
		name   string
		target any
	}{
		{name: "pathParameters", target: &envelope.PathParameters},
		{name: "queryParameters", target: &envelope.QueryParameters},
		{name: "headerParameters", target: &envelope.HeaderParameters},
		{name: "responseFilter", target: &envelope.ResponseFilter},
		{name: "environmentVariables", target: &envelope.EnvironmentVariables},
		{name: "gram-request-summary", target: &envelope.GramRequestSummary},
	}
	for _, field := range fields {
		raw, ok := root[field.name]
		if !ok {
			continue
		}
		if err := decodeSingleJSONValue(raw, field.target); err != nil {
			return envelope, fmt.Errorf("decode %s: %w", field.name, err)
		}
	}
	if raw, ok := root["body"]; ok {
		envelope.Body = slices.Clone(raw)
	}
	return envelope, nil
}

// checkNoDuplicateJSONKeys returns errDuplicateJSONKey when any object in
// data holds the same key twice.
func checkNoDuplicateJSONKeys(data []byte) error {
	type frame struct {
		keys      map[string]struct{}
		expectKey bool
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var stack []*frame
	for {
		token, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read json: %w", err)
		}

		top := (*frame)(nil)
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}

		switch t := token.(type) {
		case json.Delim:
			switch t {
			case '{':
				stack = append(stack, &frame{keys: make(map[string]struct{}), expectKey: true})
				continue
			case '[':
				stack = append(stack, &frame{keys: nil, expectKey: false})
				continue
			default:
				stack = stack[:len(stack)-1]
				if len(stack) > 0 {
					top = stack[len(stack)-1]
				} else {
					top = nil
				}
			}
		case string:
			if top != nil && top.keys != nil && top.expectKey {
				if _, dup := top.keys[t]; dup {
					return fmt.Errorf("%w %q", errDuplicateJSONKey, t)
				}
				top.keys[t] = struct{}{}
				top.expectKey = false
				continue
			}
		}

		// A value is complete; an enclosing object expects its next key.
		if top != nil && top.keys != nil {
			top.expectKey = true
		}
	}
}
