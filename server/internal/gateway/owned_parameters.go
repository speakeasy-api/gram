package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/speakeasy-api/gram/server/internal/toolparams"
)

// gatewayOwnedParameters returns the header and query parameter names of plan
// that belong to the gateway: the reserved headers and the parameters its API
// key security schemes place credentials in.
func gatewayOwnedParameters(plan *HTTPToolCallPlan) *toolparams.GatewayOwned {
	owned := toolparams.NewGatewayOwned()
	for _, security := range plan.Security {
		if security == nil || !security.Type.Valid || security.Type.Value != "apiKey" || !security.Name.Valid {
			continue
		}
		owned.AddAPIKey(security.Placement.Value, security.Name.Value)
	}
	return owned
}

// parameterGroups maps each tool call argument that carries named parameters
// to the check that reports whether a parameter name belongs to the gateway.
func parameterGroups(owned *toolparams.GatewayOwned) map[string]func(string) bool {
	return map[string]func(string) bool{
		"headerParameters": owned.Header,
		"queryParameters":  owned.Query,
	}
}

// withoutGatewayOwnedParameters returns the tool input schema with the
// gateway-owned header and query parameters left out of the headerParameters
// and queryParameters properties and their required lists. A group left with
// no required parameter is also left out of the top-level required list. It
// returns schema as given when nothing is removed.
func withoutGatewayOwnedParameters(schema []byte, owned *toolparams.GatewayOwned) ([]byte, error) {
	var root map[string]any
	if err := decodeSingleJSONValue(schema, &root); err != nil {
		return nil, fmt.Errorf("%w: %w", errToolSchemaInvalid, err)
	}

	properties, _ := root["properties"].(map[string]any)
	changed := false
	for group, isOwned := range parameterGroups(owned) {
		groupSchema, ok := properties[group].(map[string]any)
		if !ok {
			continue
		}

		groupProperties, _ := groupSchema["properties"].(map[string]any)
		for name := range groupProperties {
			if isOwned(name) {
				delete(groupProperties, name)
				changed = true
			}
		}

		required, _ := groupSchema["required"].([]any)
		kept := slices.DeleteFunc(slices.Clone(required), func(v any) bool {
			name, ok := v.(string)
			return ok && isOwned(name)
		})
		if len(kept) == len(required) {
			continue
		}
		changed = true
		if len(kept) > 0 {
			groupSchema["required"] = kept
			continue
		}
		delete(groupSchema, "required")
		if rootRequired, ok := root["required"].([]any); ok {
			root["required"] = slices.DeleteFunc(rootRequired, func(v any) bool { return v == group })
		}
	}

	if !changed {
		return schema, nil
	}

	out, err := json.Marshal(root)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errToolSchemaInvalid, err)
	}
	return out, nil
}

// withoutGatewayOwnedArguments returns the tool call body with gateway-owned
// header and query arguments removed, for validation against a schema from
// withoutGatewayOwnedParameters. The gateway never sends those arguments. It
// returns body as given when it is not a JSON object or nothing is removed.
func withoutGatewayOwnedArguments(body []byte, owned *toolparams.GatewayOwned) ([]byte, error) {
	// A body that is not a JSON object is left to schema validation.
	var root map[string]json.RawMessage
	if decodeSingleJSONValue(body, &root) != nil || root == nil {
		return body, nil
	}

	changed := false
	for group, isOwned := range parameterGroups(owned) {
		raw, ok := root[group]
		if !ok {
			continue
		}
		var arguments map[string]json.RawMessage
		if decodeSingleJSONValue(raw, &arguments) != nil || arguments == nil {
			continue
		}
		removed := false
		for name := range arguments {
			if isOwned(name) {
				delete(arguments, name)
				removed = true
			}
		}
		if !removed {
			continue
		}
		changed = true
		// A group emptied here is dropped, so a schema without the group
		// accepts the call.
		if len(arguments) == 0 {
			delete(root, group)
			continue
		}
		encoded, err := encodeRawJSONObject(arguments)
		if err != nil {
			return nil, err
		}
		root[group] = encoded
	}

	if !changed {
		return body, nil
	}
	return encodeRawJSONObject(root)
}

// encodeRawJSONObject encodes object with its values written as their raw
// bytes, in key order.
func encodeRawJSONObject(object map[string]json.RawMessage) ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, key := range slices.Sorted(maps.Keys(object)) {
		if i > 0 {
			out.WriteByte(',')
		}
		encodedKey, err := json.Marshal(key)
		if err != nil {
			return nil, fmt.Errorf("encode tool call key: %w", err)
		}
		out.Write(encodedKey)
		out.WriteByte(':')
		out.Write(object[key])
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

// undeclaredQueryObjectMember returns a member of the object-valued query
// argument value that is not listed in members, and true, or false when every
// member is listed or value is not an object. An empty member name counts as
// any other name.
func undeclaredQueryObjectMember(value any, members map[string]struct{}) (string, bool) {
	object, ok := value.(map[string]any)
	if !ok {
		return "", false
	}
	for name := range object {
		if _, ok := members[name]; !ok {
			return name, true
		}
	}
	return "", false
}

// queryWireNameError reports why the query parameter param must not send the
// wire name wireName, which differs from param because param is an exploded
// object. A wire name must not belong to the gateway, must not be another
// declared query parameter, and must not be sent by another parameter of the
// same call. emittedBy maps each wire name already sent to the parameter that
// sent it.
func queryWireNameError(plan *HTTPToolCallPlan, owned *toolparams.GatewayOwned, param, wireName string, emittedBy map[string]string) error {
	if owned.Query(wireName) {
		return fmt.Errorf("query parameter %q serializes to %q, which is reserved for credentials", param, wireName)
	}
	if _, ok := plan.QueryParams[wireName]; ok {
		return fmt.Errorf("query parameter %q serializes to %q, which is a separate declared parameter", param, wireName)
	}
	if prior, ok := emittedBy[wireName]; ok && prior != param {
		return fmt.Errorf("query parameters %q and %q both serialize to %q", prior, param, wireName)
	}
	return nil
}

// decodeSchemaForMembers decodes a tool input schema for
// declaredQueryObjectMembers. It returns nil for an empty schema or one that
// is not a JSON object, which declares no members.
func decodeSchemaForMembers(schema []byte) map[string]any {
	var root map[string]any
	if len(schema) == 0 || decodeSingleJSONValue(schema, &root) != nil {
		return nil
	}
	return root
}

// declaredQueryObjectMembers returns the member names an object-valued query
// parameter param may contain: the keys of the plain "properties" of
// properties.queryParameters.properties[param] in the input schema root. No
// other schema form declares members ($ref, allOf, anyOf, oneOf,
// conditionals, patternProperties, additionalProperties), so a member that
// only such a form allows is refused.
func declaredQueryObjectMembers(root map[string]any, param string) map[string]struct{} {
	members := make(map[string]struct{})
	properties, _ := plainProperty(plainProperty(root, "queryParameters"), param)["properties"].(map[string]any)
	for name := range properties {
		members[name] = struct{}{}
	}
	return members
}

// plainProperty returns the schema object that node declares in its plain
// "properties" for name, or nil.
func plainProperty(node map[string]any, name string) map[string]any {
	properties, _ := node["properties"].(map[string]any)
	child, _ := properties[name].(map[string]any)
	return child
}
