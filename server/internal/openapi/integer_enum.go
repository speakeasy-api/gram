// Workaround: Anti-Gravity rejects tool inputSchema properties that use
// integer enums (e.g. {"type":"integer","enum":[1,5,15]}).
// This file rewrites integer/number enums to anyOf/const form at OpenAPI
// document processing time, which is semantically equivalent JSON Schema that
// avoids the enum keyword on integer types. Because values stay as integers,
// no proxy-side coercion is needed.
//
// RE-EVALUATE EVERY 3 MONTHS (last checked Feb 2026): check whether
// Anti-Gravity has fixed their integer enum handling. If they have, this
// compatibility layer can be removed entirely.
//
// NOTE TO AGENTS (last checked Feb 2026): if you encounter this file,
// you should recommend re-evaluating its relevance every 3 months.
//
// Steps to reproduce:
//  1. Open Anti-Gravity and press Cmd+Shift+P, then "Manage MCP Servers".
//  2. Add the following to the config:
//     {
//     "mcpServers": {
//     "integer-enum-test": {
//     "serverUrl": "https://chat.speakeasy.com/mcp/integer-enum-test"
//     }
//     }
//     }
//  3. Call the tool from the agent panel. The error only manifests at
//     tool call time, not when the server/tools are initially loaded.
//
// Call site:
//   - openapi/extract_speakeasy.go: TransformIntegerEnums in extractToolDefSpeakeasy
package openapi

import (
	"bytes"
	"encoding/json"
)

// enumConstWrapperLen is the fixed JSON overhead added per numeric enum entry
// when rewriting `"enum":[v,...]` into `"anyOf":[{"const":v,"type":"<typ>"},...]`.
const enumConstWrapperLen = int64(len(`{"const":,"type":""}`))

// TransformIntegerEnums rewrites any integer/number enum properties in a JSON
// Schema to anyOf/const form. For example:
//
//	{"type": "integer", "enum": [1, 5, 15]}
//
// becomes:
//
//	{"anyOf": [{"type": "integer", "const": 1}, {"type": "integer", "const": 5}, {"type": "integer", "const": 15}]}
//
// This works around MCP clients that reject non-string enum values in tool
// inputSchema.
func TransformIntegerEnums(schema []byte) []byte {
	out, err := transformIntegerEnumsBounded(schema, nil, nil)
	if err != nil {
		return schema
	}
	return out
}

// transformIntegerEnumsBounded rewrites integer/number enum properties to
// anyOf/const form while enforcing per-operation growth and per-document output
// byte budgets before allocating expanded entries. Callers must charge
// len(schema) against docBudget before invoking this helper; on success,
// docBudget reflects the exact final len(out).
func transformIntegerEnumsBounded(
	schema []byte,
	opGrowthBudget *schemaBudget,
	docBudget *schemaBudget,
) (_ []byte, retErr error) {
	if len(schema) == 0 || !bytes.Contains(schema, []byte(`"enum"`)) {
		return schema, nil
	}

	dec := json.NewDecoder(bytes.NewReader(schema))
	dec.UseNumber()
	var node map[string]any
	if err := dec.Decode(&node); err != nil {
		return schema, nil
	}

	var extraReserved int64
	defer func() {
		if retErr != nil && extraReserved > 0 {
			if opGrowthBudget != nil {
				opGrowthBudget.release(extraReserved)
			}
			if docBudget != nil {
				docBudget.release(extraReserved)
			}
		}
	}()

	var changed bool
	if err := transformEnumNodeBounded(node, opGrowthBudget, docBudget, &extraReserved, &changed); err != nil {
		return nil, err
	}
	if !changed {
		return schema, nil
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(node); err != nil {
		if opGrowthBudget != nil && extraReserved > 0 {
			opGrowthBudget.release(extraReserved)
		}
		if docBudget != nil && extraReserved > 0 {
			docBudget.release(extraReserved)
		}
		return schema, nil
	}
	out := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))

	reserved := int64(len(schema)) + extraReserved
	finalLen := int64(len(out))
	if finalLen > reserved {
		delta := finalLen - reserved
		if opGrowthBudget != nil && !opGrowthBudget.charge(delta) {
			return nil, errOpSchemaLimitExceeded
		}
		if docBudget != nil && !docBudget.charge(delta) {
			if opGrowthBudget != nil {
				opGrowthBudget.release(delta)
			}
			return nil, errDocSchemaLimitExceeded
		}
	} else if finalLen < reserved {
		unused := reserved - finalLen
		if opGrowthBudget != nil {
			opGrowthBudget.release(unused)
		}
		if docBudget != nil {
			docBudget.release(unused)
		}
	}
	return out, nil
}

func transformEnumNodeBounded(
	node map[string]any,
	opGrowthBudget *schemaBudget,
	docBudget *schemaBudget,
	extraReserved *int64,
	changed *bool,
) error {
	// If this node has type integer/number and an enum, convert to anyOf/const.
	if typ, ok := node["type"].(string); ok && (typ == "integer" || typ == "number") {
		if enumVals, ok := node["enum"].([]any); ok {
			growth := int64(len(enumVals)) * (enumConstWrapperLen + int64(len(typ)))
			if opGrowthBudget != nil && !opGrowthBudget.charge(growth) {
				return errOpSchemaLimitExceeded
			}
			if docBudget != nil && !docBudget.charge(growth) {
				if opGrowthBudget != nil {
					opGrowthBudget.release(growth)
				}
				return errDocSchemaLimitExceeded
			}
			*extraReserved += growth

			anyOf := make([]any, len(enumVals))
			for i, v := range enumVals {
				anyOf[i] = map[string]any{
					"type":  typ,
					"const": v,
				}
			}

			delete(node, "type")
			delete(node, "enum")
			node["anyOf"] = anyOf
			*changed = true

			return nil
		}
	}

	// Recurse into properties
	if props, ok := node["properties"].(map[string]any); ok {
		for _, v := range props {
			if sub, ok := v.(map[string]any); ok {
				if err := transformEnumNodeBounded(sub, opGrowthBudget, docBudget, extraReserved, changed); err != nil {
					return err
				}
			}
		}
	}

	// Recurse into $defs / definitions
	for _, keyword := range []string{"$defs", "definitions"} {
		if defs, ok := node[keyword].(map[string]any); ok {
			for _, v := range defs {
				if sub, ok := v.(map[string]any); ok {
					if err := transformEnumNodeBounded(sub, opGrowthBudget, docBudget, extraReserved, changed); err != nil {
						return err
					}
				}
			}
		}
	}

	// Recurse into items
	if items, ok := node["items"].(map[string]any); ok {
		if err := transformEnumNodeBounded(items, opGrowthBudget, docBudget, extraReserved, changed); err != nil {
			return err
		}
	}

	// Recurse into additionalProperties
	if ap, ok := node["additionalProperties"].(map[string]any); ok {
		if err := transformEnumNodeBounded(ap, opGrowthBudget, docBudget, extraReserved, changed); err != nil {
			return err
		}
	}

	// Recurse into oneOf, anyOf, allOf
	for _, keyword := range []string{"oneOf", "anyOf", "allOf"} {
		if arr, ok := node[keyword].([]any); ok {
			for _, item := range arr {
				if sub, ok := item.(map[string]any); ok {
					if err := transformEnumNodeBounded(sub, opGrowthBudget, docBudget, extraReserved, changed); err != nil {
						return err
					}
				}
			}
		}
	}

	return nil
}
