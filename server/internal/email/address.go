package email

import (
	"net/mail"
	"strings"

	"github.com/speakeasy-api/gram/server/internal/constants"
)

const (
	// maxLocalPartBytes is the RFC 5321 64-octet mailbox local-part limit.
	maxLocalPartBytes = 64

	// maxDomainLabelBytes is the RFC 1035 63-octet DNS label limit.
	maxDomainLabelBytes = 63
)

// NormalizeMailbox trims raw, checks it with ValidMailbox, and returns the
// lowercased address. It validates before lowercasing so Unicode case mapping
// cannot turn a non-ASCII input (for example "İ" or the Kelvin sign) into a
// different ASCII mailbox.
func NormalizeMailbox(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if !ValidMailbox(trimmed) {
		return "", false
	}
	return strings.ToLower(trimmed), true
}

// ValidMailbox reports whether address is a bare ASCII mailbox that Speakeasy
// sends email to. Letters may be upper or lower case. The rule:
//
//   - at most constants.MaxEmailAddressLength bytes of printable ASCII with no spaces;
//   - net/mail parses it as a bare address with no display name, comment, or
//     quoting (the parsed address equals the input);
//   - a dot-atom local part of 1 to 64 bytes;
//   - a domain of at least two labels, each 1 to 63 letters, digits, or
//     hyphens that neither starts nor ends with a hyphen, and a top-level label
//     that is not all digits (no address literals or bare hosts).
func ValidMailbox(address string) bool {
	if address == "" || len(address) > constants.MaxEmailAddressLength {
		return false
	}
	for i := range len(address) {
		if c := address[i]; c <= ' ' || c > '~' {
			return false
		}
	}
	parsed, err := mail.ParseAddress(address)
	if err != nil || parsed.Name != "" || parsed.Address != address {
		return false
	}
	local, domain, ok := strings.Cut(address, "@")
	if !ok || local == "" || len(local) > maxLocalPartBytes || strings.HasPrefix(local, `"`) {
		return false
	}
	return validMailDomain(domain)
}

func validMailDomain(domain string) bool {
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if !validHostnameLabel(label) {
			return false
		}
	}
	return strings.ContainsFunc(labels[len(labels)-1], func(r rune) bool { return r < '0' || r > '9' })
}

func validHostnameLabel(label string) bool {
	if label == "" || len(label) > maxDomainLabelBytes || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for i := range len(label) {
		c := label[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}
