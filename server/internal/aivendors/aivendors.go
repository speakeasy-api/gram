// Package aivendors owns AI product identities and immutable database catalog
// snapshots shared by CIMD admission, device scanning, and gateway attribution.
package aivendors

import (
	"slices"
	"sync"
)

// Category classifies a product. Mirrors aitargets.Category, duplicated rather
// than imported to keep this package a leaf.
type Category string

const (
	// CategoryHarness is an agentic coding tool or AI IDE.
	CategoryHarness Category = "harness"

	// CategoryAssistant speaks MCP like a harness but is not a coding tool.
	CategoryAssistant Category = "assistant"

	// CategoryLocalModel is an open model run locally.
	CategoryLocalModel Category = "local_model"
)

// Document is one Client ID Metadata Document a product publishes. Several per
// product is normal: stable and insiders builds, two origins, or one per MCP
// server are all the same product to someone deciding whether to allow it.
type Document struct {
	// Pattern marks a URL as a path-segment pattern, as stored in the database.
	Pattern bool `json:"pattern"`

	// URL is the client_id the vendor presents. Usually exact; may be a
	// wildcard pattern where the client_id space cannot be enumerated.
	URL string `json:"url"`

	// DisplayName is how the admission catalog lists this document —
	// per-document, since a vendor's connector and shared documents differ.
	DisplayName string `json:"display_name"`

	// Enabled gates the document without deleting it.
	Enabled bool `json:"enabled"`
}

// Signatures are the on-device footprints that identify a product. Mirrors
// aitargets.Signatures.
type Signatures struct {
	// BundleIDs are macOS CFBundleIdentifier values.
	BundleIDs []string `json:"bundle_ids"`

	// Binaries are bare command names resolved on the device PATH.
	Binaries []string `json:"binaries"`

	// ConfigDirs mark the tool installed by existing.
	ConfigDirs []string `json:"config_dirs"`

	// ProcessNames are checked for the running signal.
	ProcessNames []string `json:"process_names"`
}

// IsZero marks a product Speakeasy knows as an OAuth client but never scans for.
func (s Signatures) IsZero() bool {
	return len(s.BundleIDs)+len(s.Binaries)+len(s.ConfigDirs)+len(s.ProcessNames) == 0
}

// Product is one AI tool as a person deciding about it would mean. The unit is
// a product, not a vendor, because a vendor can ship several and a decision
// about one must not reach the others: ChatGPT and Codex share the key
// `openai`, so neither may be identified by it.
type Product struct {
	// ID is what scan reports key on and decisions are recorded against. Set
	// even for unscanned products, so both projections agree on names.
	ID string `json:"id"`

	// VendorKey groups products by vendor. Not unique; stable.
	VendorKey string `json:"vendor_key"`

	// Family groups a vendor's related products, such as Claude Code, Claude and
	// Cowork. Empty means the product is a family of its own. Families live in
	// the compiled registry by design, so database snapshots leave them empty
	// and omit them from the fingerprint.
	Family string `json:"family,omitempty"`

	DisplayName string `json:"display_name"`

	// Category is required when Signatures are set.
	Category Category `json:"category"`

	// Signatures are the on-device footprints, empty for a product Speakeasy knows
	// only as an OAuth client.
	Signatures Signatures `json:"signatures"`

	// VersionPlistKey overrides the Info.plist key read on a bundle match;
	// empty means CFBundleShortVersionString.
	VersionPlistKey string `json:"version_plist_key"`

	// ClientInfoNames are what the product reports at initialize. Attribution
	// only — self-reported, so any client can claim any name.
	ClientInfoNames []string `json:"client_info_names"`

	// Aliases are the other names producers report for the product: hook
	// sources and the surfaces telemetry dialects state, each with the client
	// the name implies. Attribution only, like ClientInfoNames. They live in
	// the compiled registry by design, so database snapshots leave them empty
	// and omit them from the fingerprint.
	Aliases []Alias `json:"aliases,omitempty"`

	// Documents are the CIMD documents it publishes.
	Documents []Document `json:"documents"`
}

// SpeaksCIMD reports whether a decision about this product is enforceable.
// A product whose documents are all disabled does NOT speak CIMD for this
// purpose: admission skips those rows, so no caller can be resolved through
// them, and reporting the product as CIMD-capable would let a de-admitted
// vendor be classified as enforceable.
func (p Product) SpeaksCIMD() bool {
	return hasEnabledDocument(p)
}

// FamilyOf is the compiled family of the product with id, or id when the
// registry declares none, so a product added in the database is its own family.
func FamilyOf(id string) string {
	if family, ok := families()[id]; ok {
		return family
	}
	return id
}

// families maps the id of every product that declares a family to it.
var families = sync.OnceValue(func() map[string]string {
	out := map[string]string{}
	for _, product := range registry {
		if product.Family != "" {
			out[product.ID] = product.Family
		}
	}
	return out
})

// IsScanned reports whether device agents probe for this product.
func (p Product) IsScanned() bool {
	return !p.Signatures.IsZero()
}

// Products returns the registry in declaration order, which is listing order;
// wildcard priority depends on specificity, not order. A golden test pins it.
func Products() []Product {
	out := make([]Product, 0, len(registry))
	for _, product := range registry {
		out = append(out, product.clone())
	}
	return out
}

// CIMDDocuments returns every document paired with its publisher, in
// declaration order. The admission catalog is this list, flattened.
func CIMDDocuments() []ProductDocument {
	out := make([]ProductDocument, 0, len(registry))
	for _, product := range registry {
		for _, document := range product.Documents {
			out = append(out, ProductDocument{Product: product.clone(), Document: document})
		}
	}
	return out
}

// ProductDocument pairs a document with its publisher, so a consumer carries
// the vendor key without re-deriving it.
type ProductDocument struct {
	Product  Product
	Document Document
}

// GatewayMatchers is how a product is recognized at Speakeasy's MCP gateway: what
// the server verified, never what a client reported about itself.
type GatewayMatchers struct {
	// VendorKeys is set only when the vendor publishes exactly one product.
	VendorKeys []string

	// ClientIDs are the product's document URLs, matched against the verified
	// client_id and against the catalog entry that admitted it.
	ClientIDs []string
}

func (p Product) clone() Product {
	out := p
	out.Signatures = Signatures{
		BundleIDs:    slices.Clone(p.Signatures.BundleIDs),
		Binaries:     slices.Clone(p.Signatures.Binaries),
		ConfigDirs:   slices.Clone(p.Signatures.ConfigDirs),
		ProcessNames: slices.Clone(p.Signatures.ProcessNames),
	}
	out.ClientInfoNames = slices.Clone(p.ClientInfoNames)
	out.Aliases = slices.Clone(p.Aliases)
	out.Documents = slices.Clone(p.Documents)
	return out
}

// hasEnabledDocument reports whether any of the product's CIMD documents is
// still admitted.
func hasEnabledDocument(product Product) bool {
	for _, document := range product.Documents {
		if document.Enabled {
			return true
		}
	}
	return false
}
