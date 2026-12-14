// Package toolparams decides which HTTP tool parameters belong to the gateway
// rather than to the caller of a tool. The gateway never sends a caller value
// for such a parameter, and tool input schemas leave them out.
package toolparams

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
)

// Tool input schema properties that hold an HTTP tool's named header and
// query parameters.
const (
	HeaderParametersProperty = "headerParameters"
	QueryParametersProperty  = "queryParameters"
)

// reservedHeaders are headers a tool call never sets on an upstream request,
// even when the operation declares a header parameter with that name. They
// either control the connection and message framing (hop-by-hop and framing
// headers), are set by the gateway itself (Content-Type from the operation's
// request body), carry credentials (Authorization, Cookie and the Proxy-*
// family), or are trusted by upstream proxies and load balancers to describe
// the original client (Forwarded, X-Real-Ip and the X-Forwarded-* family).
// The Proxy-* and X-Forwarded-* families are matched by reservedHeaderPrefixes.
// OpenAPI also ignores header parameters named Authorization and Content-Type.
var reservedHeaders = map[string]struct{}{
	"Authorization":     {},
	"Connection":        {},
	"Content-Length":    {},
	"Content-Type":      {},
	"Cookie":            {},
	"Forwarded":         {},
	"Host":              {},
	"Keep-Alive":        {},
	"Te":                {},
	"Trailer":           {},
	"Transfer-Encoding": {},
	"Upgrade":           {},
	"X-Real-Ip":         {},
}

// reservedHeaderPrefixes are canonical header name prefixes a tool call never
// sets on an upstream request.
var reservedHeaderPrefixes = []string{
	"Proxy-",
	"X-Forwarded-",
}

// IsReservedHeader reports whether name is a header that a tool call never
// sets on an upstream request, whatever the tool declares.
func IsReservedHeader(name string) bool {
	canonical := http.CanonicalHeaderKey(name)
	if _, ok := reservedHeaders[canonical]; ok {
		return true
	}
	for _, prefix := range reservedHeaderPrefixes {
		if strings.HasPrefix(canonical, prefix) {
			return true
		}
	}
	return false
}

// GatewayOwned holds the header and query parameter names of an operation that
// belong to the gateway: the reserved headers and the parameters its API key
// security schemes place credentials in.
type GatewayOwned struct {
	headers map[string]struct{}
	query   map[string]struct{}
}

// NewGatewayOwned returns a GatewayOwned that holds only the reserved headers.
// Add API key security schemes with AddAPIKey.
func NewGatewayOwned() *GatewayOwned {
	return &GatewayOwned{
		headers: make(map[string]struct{}),
		query:   make(map[string]struct{}),
	}
}

// AddAPIKey records the parameter that an API key security scheme places its
// credential in. placement is the scheme's "in" value; only "header" and
// "query" are carried by the gateway.
func (o *GatewayOwned) AddAPIKey(placement, name string) {
	if name == "" {
		return
	}
	switch placement {
	case "header":
		o.headers[http.CanonicalHeaderKey(name)] = struct{}{}
	case "query":
		o.query[name] = struct{}{}
	}
}

// Header reports whether the header name belongs to the gateway.
func (o *GatewayOwned) Header(name string) bool {
	if IsReservedHeader(name) {
		return true
	}
	_, ok := o.headers[http.CanonicalHeaderKey(name)]
	return ok
}

// Query reports whether the query parameter name belongs to the gateway.
func (o *GatewayOwned) Query(name string) bool {
	_, ok := o.query[name]
	return ok
}

// RemoveFromSchema returns an HTTP tool input schema with the header and query
// parameters that belong to the gateway left out of the headerParameters and
// queryParameters properties and their required lists. A group left with no
// required parameter is also left out of the top-level required list. It
// returns schema as given when nothing is removed, and an error when schema
// is not a single JSON object or null.
func (o *GatewayOwned) RemoveFromSchema(schema []byte) ([]byte, error) {
	var root map[string]any
	dec := json.NewDecoder(bytes.NewReader(schema))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("decode tool input schema: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("decode tool input schema: unexpected data after JSON value")
	}
	groups := map[string]func(string) bool{
		HeaderParametersProperty: o.Header,
		QueryParametersProperty:  o.Query,
	}

	properties, _ := root["properties"].(map[string]any)
	changed := false
	for group, isOwned := range groups {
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
		return nil, fmt.Errorf("encode tool input schema: %w", err)
	}
	return out, nil
}
