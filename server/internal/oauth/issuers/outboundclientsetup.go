package issuers

import (
	"context"
	"log/slog"
	"time"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
)

// outboundClientSetupTimeout bounds all public metadata requests for one summary.
const outboundClientSetupTimeout = 8 * time.Second

// OutboundClientSetup summarizes how an outbound session client could be set
// up with a remote MCP server's authorization server: through dynamic client
// registration, a Client ID Metadata Document, or a client registered by hand.
// It records advertised capabilities, not a verified OAuth connection, and
// deliberately excludes issuer URLs, upstream text, credentials and tenant
// data. Catalogue records store these JSON names.
type OutboundClientSetup struct {
	// SupportsDCR reports an advertised registration endpoint.
	SupportsDCR bool `json:"supports_dcr"`
	// SupportsCIMD reports metadata-document support compatible with public clients.
	SupportsCIMD bool `json:"supports_cimd"`
	// AuthSetup is how the outbound session client could be set up.
	AuthSetup OutboundClientSetupMethod `json:"auth_setup"`
	// Status distinguishes complete metadata from partial or unavailable discovery and explicit no-auth selection.
	Status OutboundClientSetupStatus `json:"status"`
}

// OutboundClientSetupMethod is how an outbound session client could be set up.
// Catalogue records store these values.
type OutboundClientSetupMethod string

const (
	// OutboundClientSetupMethodNone means the server needs no authentication.
	OutboundClientSetupMethodNone OutboundClientSetupMethod = "none"
	// OutboundClientSetupMethodDCR is dynamic client registration.
	OutboundClientSetupMethodDCR OutboundClientSetupMethod = "dcr"
	// OutboundClientSetupMethodCIMD is a Client ID Metadata Document.
	OutboundClientSetupMethodCIMD OutboundClientSetupMethod = "cimd"
	// OutboundClientSetupMethodManual is a client registered by hand.
	OutboundClientSetupMethodManual OutboundClientSetupMethod = "manual"
	// OutboundClientSetupMethodUnknown means discovery did not establish a method.
	OutboundClientSetupMethodUnknown OutboundClientSetupMethod = "unknown"
)

// OutboundClientSetupStatus is how complete discovery was. Catalogue records
// store these values.
type OutboundClientSetupStatus string

const (
	// OutboundClientSetupStatusComplete means the metadata established a method.
	OutboundClientSetupStatusComplete OutboundClientSetupStatus = "complete"
	// OutboundClientSetupStatusPartial means metadata was found but did not meet the policy.
	OutboundClientSetupStatusPartial OutboundClientSetupStatus = "partial"
	// OutboundClientSetupStatusUnavailable means no usable metadata was found.
	OutboundClientSetupStatusUnavailable OutboundClientSetupStatus = "unavailable"
	// OutboundClientSetupStatusNotRequired means the server needs no authentication.
	OutboundClientSetupStatusNotRequired OutboundClientSetupStatus = "not_required"
)

// UnknownOutboundClientSetup makes absence of evidence explicit, never a
// manual-setup conclusion.
func UnknownOutboundClientSetup() OutboundClientSetup {
	return OutboundClientSetup{SupportsDCR: false, SupportsCIMD: false, AuthSetup: OutboundClientSetupMethodUnknown, Status: OutboundClientSetupStatusUnavailable}
}

// OutboundClientSetupPolicy decides how complete discovered metadata must be
// before a summary names a setup method. There is no default: a policy the
// summary does not know yields an unknown summary.
type OutboundClientSetupPolicy string

// CatalogueOutboundClientSetupPolicy is the conservative policy catalogue
// records rely on. The summary is partial unless the protected resource
// document is valid for the endpoint, carries no warnings and names exactly
// one authorization server, and that issuer's metadata matches it and names
// authorization and token endpoints. Several issuers do not establish which
// registration strategy an installer will select.
const CatalogueOutboundClientSetupPolicy OutboundClientSetupPolicy = "catalogue"

// OutboundClientSetupDiscoverer summarizes outbound client setup for one
// caller under one policy. It reads only public resource and issuer metadata
// through the outbound policy: no OAuth clients are registered and no
// authentication is sent.
type OutboundClientSetupDiscoverer struct {
	// Caller names the workflow in issuer discovery telemetry.
	Caller wellknown.IssuerDiscoveryCaller

	// Policy is how complete metadata must be.
	Policy OutboundClientSetupPolicy

	// Guardian carries every outbound request. When nil, the summary is
	// unknown.
	Guardian *guardian.Policy

	// Logger receives issuer discovery diagnostics.
	Logger *slog.Logger
}

// Discover summarizes outbound client setup for the MCP server at endpoint.
// authMode is the server's declared authentication: "none" needs no
// authentication, "oauth" is discovered, and anything else is unknown.
func (d OutboundClientSetupDiscoverer) Discover(ctx context.Context, endpoint, authMode string) OutboundClientSetup {
	result := UnknownOutboundClientSetup()
	if d.Policy != CatalogueOutboundClientSetupPolicy {
		return result
	}
	if authMode == "none" {
		return OutboundClientSetup{SupportsDCR: false, SupportsCIMD: false, AuthSetup: OutboundClientSetupMethodNone, Status: OutboundClientSetupStatusNotRequired}
	}
	if authMode != "oauth" || d.Guardian == nil {
		return result
	}
	ctx, cancel := context.WithTimeout(ctx, outboundClientSetupTimeout)
	defer cancel()
	resource, warnings, err := wellknown.DiscoverProtectedResourceMetadata(ctx, d.Guardian, endpoint)
	if err != nil {
		return result
	}
	if !resource.ValidForResource(endpoint) || len(warnings) != 0 || len(resource.AuthorizationServers) != 1 {
		result.Status = OutboundClientSetupStatusPartial
		return result
	}
	issuer := resource.AuthorizationServers[0]
	discovered, err := wellknown.IssuerDiscoverer{
		Caller: d.Caller,
		Mode:   wellknown.MergedIssuerDiscoveryMode,
		Client: nil,
		Policy: d.Guardian,
		Logger: d.Logger,
	}.Discover(ctx, issuer)
	metadata := discovered.Discovered()
	if err != nil || metadata.UnreadableURL != "" || metadata.Issuer != issuer || metadata.AuthorizationEndpoint == "" || metadata.TokenEndpoint == "" {
		result.Status = OutboundClientSetupStatusPartial
		return result
	}
	result.SupportsDCR = metadata.RegistrationEndpoint != ""
	result.SupportsCIMD = SupportsClientIDMetadataDocument(metadata.ClientIDMetadataDocumentSupported, metadata.TokenEndpointAuthMethodsSupported)
	result.Status = OutboundClientSetupStatusComplete
	result.AuthSetup = OutboundClientSetupMethodManual
	if result.SupportsDCR {
		result.AuthSetup = OutboundClientSetupMethodDCR
	} else if result.SupportsCIMD {
		result.AuthSetup = OutboundClientSetupMethodCIMD
	}
	return result
}

// Valid rejects unbounded or contradictory summaries.
func (s OutboundClientSetup) Valid() bool {
	switch s.Status {
	case OutboundClientSetupStatusNotRequired:
		return s.AuthSetup == OutboundClientSetupMethodNone && !s.SupportsDCR && !s.SupportsCIMD
	case OutboundClientSetupStatusPartial, OutboundClientSetupStatusUnavailable:
		return s.AuthSetup == OutboundClientSetupMethodUnknown && !s.SupportsDCR && !s.SupportsCIMD
	case OutboundClientSetupStatusComplete:
		if s.SupportsDCR {
			return s.AuthSetup == OutboundClientSetupMethodDCR
		}
		if s.SupportsCIMD {
			return s.AuthSetup == OutboundClientSetupMethodCIMD
		}
		return s.AuthSetup == OutboundClientSetupMethodManual
	default:
		return false
	}
}
