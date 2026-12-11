// Package toolparams decides which HTTP tool parameters belong to the gateway
// rather than to the caller of a tool. The gateway never sends a caller value
// for such a parameter, and tool input schemas leave them out.
package toolparams

import (
	"net/http"
	"strings"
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
