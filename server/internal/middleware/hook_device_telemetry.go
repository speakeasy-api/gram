package middleware

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/hooks/wire"
	"github.com/speakeasy-api/gram/server/internal/attr"
)

// maxDeviceHeaderLen caps a device-reported header value. Real values (an OS,
// a semver, a harness name) are a few characters, and the speakeasy-hooks
// binary truncates to the same cap before sending.
const maxDeviceHeaderLen = 64

// hookDeviceHeaderAttrs maps the X-Gram-Device-* headers the speakeasy-hooks
// binary stamps on its requests onto attribute keys. The elapsed-ms header is
// handled separately as an integer span attribute.
var hookDeviceHeaderAttrs = map[string]attribute.Key{
	wire.HeaderDeviceOS:             attr.HookDeviceOSKey,
	wire.HeaderDeviceArch:           attr.HookDeviceArchKey,
	wire.HeaderDeviceBinaryVersion:  attr.HookDeviceBinaryVersionKey,
	wire.HeaderDeviceHarness:        attr.HookDeviceHarnessKey,
	wire.HeaderDeviceHarnessVariant: attr.HookDeviceHarnessVariantKey,
	wire.HeaderDeviceHarnessVersion: attr.HookDeviceHarnessVersionKey,
	wire.HeaderDeviceInstallRoute:   attr.HookDeviceInstallRouteKey,
	wire.HeaderDeviceFailOpen:       attr.HookDeviceFailOpenKey,
	wire.HeaderDeviceDebugLog:       attr.HookDeviceDebugLogKey,
	wire.HeaderDeviceSpoolDepth:     attr.HookDeviceSpoolDepthKey,
}

type hookDeviceContextKey struct{}

type hookEndpointGenerationContextKey struct{}

// Values of the gram.hook.endpoint_generation attribute.
const (
	// HookEndpointGenerationLegacyUnkeyed is a retired per-tool endpoint
	// called without an API key or device token, so it can't be tied to an
	// org by its credentials.
	HookEndpointGenerationLegacyUnkeyed = "legacy_unkeyed"
	// HookEndpointGenerationLegacyKeyed is a retired per-tool endpoint called
	// with an API key or device token.
	HookEndpointGenerationLegacyKeyed = "legacy_keyed"
	// HookEndpointGenerationIngestScript is hooks.ingest from a bash/curl
	// sender rather than the speakeasy-hooks binary.
	HookEndpointGenerationIngestScript = "ingest_script"
	// HookEndpointGenerationIngestBinary is hooks.ingest from the
	// speakeasy-hooks binary.
	HookEndpointGenerationIngestBinary = "ingest_binary"
)

// hookEndpointGeneration classifies a hook request by the endpoint it hit
// and how it authenticated. It returns "" for routes that carry no hook
// events. hooks.ingest senders without the binary version header are
// classified as scripts here; the ingest handler can still recognise a
// binary from the envelope (see HookEndpointGenerationIngestBinary).
func hookEndpointGeneration(r *http.Request) string {
	switch r.URL.Path {
	case "/rpc/hooks.ingest":
		if SanitizeDeviceValue(r.Header.Get(wire.HeaderDeviceBinaryVersion)) != "" {
			return HookEndpointGenerationIngestBinary
		}
		return HookEndpointGenerationIngestScript
	case "/rpc/hooks.claude", "/rpc/hooks.cursor":
		if r.Header.Get("Gram-Key") != "" || r.Header.Get("Authorization") != "" {
			return HookEndpointGenerationLegacyKeyed
		}
		return HookEndpointGenerationLegacyUnkeyed
	default:
		return ""
	}
}

// HookEndpointGeneration returns the endpoint generation HookDeviceTelemetry
// recorded for the current hook request, or "" when there is none.
func HookEndpointGeneration(ctx context.Context) string {
	generation, _ := ctx.Value(hookEndpointGenerationContextKey{}).(string)
	return generation
}

// WithHookEndpointGeneration overrides the endpoint generation on ctx, for
// events written outside the request that delivered them.
func WithHookEndpointGeneration(ctx context.Context, generation string) context.Context {
	return context.WithValue(ctx, hookEndpointGenerationContextKey{}, generation)
}

// maxExpectedOrganizationLen bounds the organization a hooks sender names.
// Organization IDs are far shorter.
const maxExpectedOrganizationLen = 128

type hookExpectedOrganizationContextKey struct{}

// HookExpectedOrganization returns the organization the hooks sender said it
// is configured for (wire.HeaderExpectedOrganization), or "" when it named
// none. The value is sender-supplied: it only ever narrows what the request's
// own credential allows.
func HookExpectedOrganization(ctx context.Context) string {
	expected, _ := ctx.Value(hookExpectedOrganizationContextKey{}).(string)
	return expected
}

// WithHookExpectedOrganization records the organization a hooks sender named.
func WithHookExpectedOrganization(ctx context.Context, organizationID string) context.Context {
	return context.WithValue(ctx, hookExpectedOrganizationContextKey{}, organizationID)
}

// HookDeviceAttributes returns the machine details (OS, arch, binary build,
// harness) the speakeasy-hooks binary reported on the current hook request,
// keyed by their gram.hook.device.* attribute and already sanitized by
// HookDeviceTelemetry. It is nil when the request reported none: the legacy
// curl client and in-process callers send no X-Gram-Device-* headers. The map
// is shared with the request context, so callers must not modify it.
func HookDeviceAttributes(ctx context.Context) map[attr.Key]string {
	device, _ := ctx.Value(hookDeviceContextKey{}).(map[attr.Key]string)
	return device
}

// HookDeviceTelemetry lifts the X-Gram-Device-* headers stamped by the
// speakeasy-hooks binary onto the hook endpoint's server span, so traces the
// device began carry the machine details (OS, arch, binary build, harness)
// and the on-device elapsed time needed to measure hook performance end to
// end. The string details also ride on the request context for the hook
// telemetry rows (HookDeviceAttributes), whether or not the span is sampled.
// Must be registered after otelhttp so the span is in the request context.
// Header values are device-supplied input: they are bounded and sanitized
// before becoming attributes, and non-hook routes are untouched.
func HookDeviceTelemetry(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/rpc/hooks.") {
			next.ServeHTTP(w, r)
			return
		}

		// Allocated on the first reported value, so header-less senders
		// allocate nothing.
		var device map[attr.Key]string
		for header, key := range hookDeviceHeaderAttrs {
			v := SanitizeDeviceValue(r.Header.Get(header))
			if v == "" {
				continue
			}
			if device == nil {
				device = make(map[attr.Key]string, len(hookDeviceHeaderAttrs))
			}
			device[key] = v
		}
		ctx := r.Context()
		if expected := strings.TrimSpace(r.Header.Get(wire.HeaderExpectedOrganization)); expected != "" {
			// An oversized value is cut, not dropped: a cut value matches no
			// organization, so the request is refused rather than unbound.
			if len(expected) > maxExpectedOrganizationLen {
				expected = expected[:maxExpectedOrganizationLen]
			}
			ctx = WithHookExpectedOrganization(ctx, expected)
		}
		if device != nil {
			ctx = context.WithValue(ctx, hookDeviceContextKey{}, device)
		}
		if generation := hookEndpointGeneration(r); generation != "" {
			ctx = WithHookEndpointGeneration(ctx, generation)
		}
		if ctx != r.Context() {
			r = r.WithContext(ctx)
		}

		span := trace.SpanFromContext(r.Context())
		if span.IsRecording() {
			attrs := make([]attribute.KeyValue, 0, len(device)+1)
			for key, v := range device {
				attrs = append(attrs, key.String(v))
			}
			if v := r.Header.Get(wire.HeaderDeviceElapsedMS); v != "" {
				// A day bounds any plausible producer (hook processes live
				// seconds, drain runs minutes), so absurd values from a
				// hostile or broken sender are dropped, not recorded.
				if ms, err := strconv.ParseInt(v, 10, 64); err == nil && ms >= 0 && ms <= 24*60*60*1000 {
					attrs = append(attrs, attr.HookDeviceElapsedMsKey.Int64(ms))
				}
			}
			if len(attrs) > 0 {
				span.SetAttributes(attrs...)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// SanitizeDeviceValue bounds an untrusted device-reported value (a header or a
// report body field) before it becomes an attribute: trimmed, capped in
// length, and rejected outright if it carries anything beyond printable
// ASCII. The cap is applied in bytes before any decoding, so an oversized
// value costs no allocation; for the printable-ASCII values that survive,
// bytes and characters are the same.
func SanitizeDeviceValue(v string) string {
	v = strings.TrimSpace(v)
	if len(v) > maxDeviceHeaderLen {
		v = v[:maxDeviceHeaderLen]
	}
	for _, r := range v {
		if r < 0x20 || r > 0x7e {
			return ""
		}
	}
	return v
}
