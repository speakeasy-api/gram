// Package wire declares the device-telemetry header names the speakeasy-hooks
// binary stamps on its requests and the server lifts onto hook endpoint spans.
// Both sides import it so the vocabulary cannot drift within the repo;
// deployed binaries still lag the server, so the server treats the values as
// untrusted strings regardless.
package wire

const (
	HeaderDeviceOS             = "X-Gram-Device-Os"
	HeaderDeviceArch           = "X-Gram-Device-Arch"
	HeaderDeviceBinaryVersion  = "X-Gram-Device-Binary-Version"
	HeaderDeviceHarness        = "X-Gram-Device-Harness"
	HeaderDeviceHarnessVariant = "X-Gram-Device-Harness-Variant"
	HeaderDeviceHarnessVersion = "X-Gram-Device-Harness-Version"
	HeaderDeviceElapsedMS      = "X-Gram-Device-Elapsed-Ms"
	HeaderDeviceInstallRoute   = "X-Gram-Device-Install-Route"
	HeaderDeviceFailOpen       = "X-Gram-Device-Fail-Open"
	HeaderDeviceDebugLog       = "X-Gram-Device-Debug-Log"
	HeaderDeviceSpoolDepth     = "X-Gram-Device-Spool-Depth"
)

// HeaderExpectedOrganization names the organization a hooks sender is
// configured for. A sender whose credential is attached by an egress proxy
// sets it, because it cannot see which organization the proxy's token belongs
// to. The server refuses a request authenticated for any other organization
// before evaluating or storing it.
const HeaderExpectedOrganization = "X-Gram-Expected-Organization"

// ExpectedOrganizationMatchedEffect is the IngestHookResult.Effects key the
// server sets to true on every response to a request that named an expected
// organization (HeaderExpectedOrganization) and was authenticated for it. A
// sender that relies on the check requires it, so a header dropped on the way
// reads as a request the server never bound.
const ExpectedOrganizationMatchedEffect = "expected_organization_matched"

// WorkloadAuthenticatedEffect is the IngestHookResult.Effects key the server
// sets to true on every response to a request it authenticated with a
// device-agent token. A sender that holds no credential of its own, because an
// egress proxy attaches the token, requires it: the server acknowledges a
// credential-less request with an allow it evaluated nothing for, and a
// server that predates this key sends the same allow.
const WorkloadAuthenticatedEffect = "workload_authenticated"
