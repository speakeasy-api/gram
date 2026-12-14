package k8s

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
)

const (
	// maxK8sDNSLabelLength is the RFC 1123 DNS label limit enforced on
	// Kubernetes resource names and label values.
	maxK8sDNSLabelLength = 63

	// domainNameHashBytes is the number of SHA-256 bytes appended to derived
	// custom-domain resource names (8 bytes = 16 hex characters = 64 bits).
	domainNameHashBytes = 8

	// domainNameHashHexLength is the hex-encoded length of domainNameHashBytes.
	domainNameHashHexLength = domainNameHashBytes * 2

	// tlsSecretSuffix is appended to a primary custom-domain resource name to
	// derive its TLS Secret name.
	tlsSecretSuffix = "-tls"

	// wellKnownRootRole is the longest secondary ingress role suffix, used to
	// reserve room so primary names never trigger secondary truncation.
	wellKnownRootRole = "wellknown-root"

	// maxPrimaryDomainPrefixLength caps the human-readable hostname prefix so
	// "<prefix>-<16-hex>-wellknown-root" always fits within 63 characters
	// (63 - len("-wellknown-root") - len("-") - 16 = 31).
	maxPrimaryDomainPrefixLength = maxK8sDNSLabelLength - len("-"+wellKnownRootRole) - 1 - domainNameHashHexLength

	// secondaryFallbackHashBytes is kept for pre-existing primary names longer
	// than 48 characters so secondary ingress names remain stable.
	secondaryFallbackHashBytes = 4
)

var nonK8sNameChars = regexp.MustCompile("[^a-z0-9-]+")

var nonLegacyK8sNameChars = regexp.MustCompile("[^a-zA-Z0-9-]+")

// normalizeDomainForK8sName canonicalizes a hostname to lowercase ASCII
// (punycode for internationalized labels) with surrounding whitespace and a
// single trailing root dot removed.
func normalizeDomainForK8sName(domain string) (string, error) {
	trimmed := strings.TrimSuffix(strings.TrimSpace(domain), ".")
	if trimmed == "" {
		return "", fmt.Errorf("invalid domain name")
	}
	// Registration accepts ASCII DNS labels that IDNA would reject, such as
	// internal double hyphens or ACE-looking labels. Preserve those literal
	// hostnames; apply IDNA mapping only when the input contains Unicode.
	ascii := trimmed
	if strings.IndexFunc(trimmed, func(r rune) bool { return r > unicode.MaxASCII }) >= 0 {
		var err error
		ascii, err = idna.Lookup.ToASCII(trimmed)
		if err != nil {
			return "", fmt.Errorf("normalize domain name: %w", err)
		}
	}
	normalized := strings.ToLower(ascii)
	if len(k8svalidation.IsDNS1123Subdomain(normalized)) > 0 {
		return "", fmt.Errorf("invalid domain name")
	}
	for label := range strings.SplitSeq(normalized, ".") {
		if len(k8svalidation.IsDNS1123Label(label)) > 0 {
			return "", fmt.Errorf("invalid domain label")
		}
	}
	return normalized, nil
}

// SanitizeDomainForK8sName derives a deterministic, length-safe Kubernetes
// primary resource name for a custom domain. The name combines a sanitized
// prefix with a 16-hex-character (64-bit) SHA-256 digest of the full
// canonicalized ASCII hostname so distinct hostnames do not share a name even
// when punctuation differs or the prefix truncates.
func SanitizeDomainForK8sName(domain string) (string, error) {
	normalized, err := normalizeDomainForK8sName(domain)
	if err != nil {
		return "", err
	}

	digest := sha256.Sum256([]byte(normalized))
	hash := hex.EncodeToString(digest[:domainNameHashBytes])

	prefix := strings.ReplaceAll(normalized, ".", "-")
	prefix = nonK8sNameChars.ReplaceAllString(prefix, "")
	prefix = strings.Trim(prefix, "-")
	if len(prefix) > maxPrimaryDomainPrefixLength {
		prefix = strings.TrimRight(prefix[:maxPrimaryDomainPrefixLength], "-")
	}
	if prefix == "" {
		return "", fmt.Errorf("invalid domain name")
	}
	return prefix + "-" + hash, nil
}

// TLSSecretName derives the TLS Secret name from a primary custom-domain
// resource name.
func TLSSecretName(primaryResourceName string) (string, error) {
	if primaryResourceName == "" {
		return "", fmt.Errorf("primary resource name is empty")
	}
	return primaryResourceName + tlsSecretSuffix, nil
}

// TLSSecretNameForDomain derives the TLS Secret name for a custom domain from
// its canonical primary resource name. Apply and the DeleteDomain identity
// checkpoint share it so every tombstone carries a cleanable identity even
// when Apply never persisted one.
func TLSSecretNameForDomain(domain string) (string, error) {
	primaryName, err := SanitizeDomainForK8sName(domain)
	if err != nil {
		return "", err
	}
	return TLSSecretName(primaryName)
}

// TLSSecretNameForBinding fills a missing Secret name without changing an
// existing legacy binding. Historical primary names truncated at 63 characters,
// while their Secret names retained the full flattened hostname. Matching that
// naming convention does not replace the provisioner's ownership checks.
func TLSSecretNameForBinding(domain, persistedResourceName string) (string, error) {
	if persistedResourceName == "" {
		return TLSSecretNameForDomain(domain)
	}
	if legacyPrimary, legacySecret := legacyResourceNamesForDomain(domain); persistedResourceName == legacyPrimary {
		return legacySecret, nil
	}
	return TLSSecretName(persistedResourceName)
}

// ResourceNamesForBinding returns the primary resource name and TLS Secret
// name a custom domain row binds to. A persisted name (including a legacy
// unhashed name) is kept; an empty one is derived from the hostname. Deletion
// checkpoints use it so tombstone cleanup targets the same objects Apply wrote.
func ResourceNamesForBinding(domain, persistedResourceName string) (string, string, error) {
	resourceName := persistedResourceName
	if resourceName == "" {
		var err error
		resourceName, err = SanitizeDomainForK8sName(domain)
		if err != nil {
			return "", "", err
		}
	}
	secretName, err := TLSSecretNameForBinding(domain, persistedResourceName)
	if err != nil {
		return "", "", err
	}
	return resourceName, secretName, nil
}

// RootIngressName derives the secondary root-ingress name from the primary
// custom-domain resource name. The hash preserves determinism when the primary
// name is too long to append the role suffix directly.
func RootIngressName(primaryResourceName string) (string, error) {
	return secondaryIngressName(primaryResourceName, "root")
}

// WellKnownRootIngressName derives the secondary ingress name that rewrites
// root OAuth discovery paths to the selected MCP endpoint.
func WellKnownRootIngressName(primaryResourceName string) (string, error) {
	return secondaryIngressName(primaryResourceName, wellKnownRootRole)
}

func secondaryIngressName(primaryResourceName, role string) (string, error) {
	if primaryResourceName == "" {
		return "", fmt.Errorf("primary resource name is empty")
	}

	suffix := "-" + role
	if len(primaryResourceName)+len(suffix) <= maxK8sDNSLabelLength {
		return primaryResourceName + suffix, nil
	}

	digest := sha256.Sum256([]byte(primaryResourceName))
	hash := hex.EncodeToString(digest[:secondaryFallbackHashBytes])
	hashedSuffix := suffix + "-"
	prefixLength := maxK8sDNSLabelLength - len(hashedSuffix) - len(hash)
	prefix := strings.Trim(primaryResourceName[:prefixLength], "-")
	if prefix == "" {
		return "", fmt.Errorf("invalid primary resource name")
	}
	return prefix + hashedSuffix + hash, nil
}

// RootIngressNameForDomain is shared by reconciliation and health checks so
// their expected Kubernetes resource identities cannot drift.
func RootIngressNameForDomain(domain string) (string, error) {
	primaryName, err := SanitizeDomainForK8sName(domain)
	if err != nil {
		return "", err
	}
	return RootIngressName(primaryName)
}

// WellKnownRootIngressNameForDomain is shared by reconciliation and health
// checks so their expected Kubernetes resource identities cannot drift.
func WellKnownRootIngressNameForDomain(domain string) (string, error) {
	primaryName, err := SanitizeDomainForK8sName(domain)
	if err != nil {
		return "", err
	}
	return WellKnownRootIngressName(primaryName)
}

// legacyResourceNamesForDomain derives the primary Ingress and TLS Secret names
// custom domains used before resource names carried a hostname digest: the
// flattened hostname truncated to 63 characters, and the full flattened
// hostname with a "-tls" suffix. The primary name is empty when the hostname
// has no usable characters.
func legacyResourceNamesForDomain(domain string) (string, string) {
	legacyHostname := strings.ReplaceAll(domain, ".", "-")
	legacyPrimary := strings.Trim(nonLegacyK8sNameChars.ReplaceAllString(legacyHostname, ""), "-")
	if len(legacyPrimary) > maxK8sDNSLabelLength {
		legacyPrimary = legacyPrimary[:maxK8sDNSLabelLength]
	}
	return strings.ToLower(legacyPrimary), strings.ToLower(legacyHostname) + tlsSecretSuffix
}
