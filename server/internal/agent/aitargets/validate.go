package aitargets

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/speakeasy-api/gram/server/internal/aivendors"
)

// These bounds are mirrored by the device agent's decode-time validator and
// the Goa design; keep the three in step.
const (
	// MaxTargets caps the served list.
	MaxTargets = 200

	// MaxSignatureEntries caps each signature list on a target.
	MaxSignatureEntries = 16

	// MaxDisplayNameLength caps the display name.
	MaxDisplayNameLength = 128

	// MaxEnvelopeBytes caps the encoded served list, so a catalog can never
	// turn every plugin poll into a large payload.
	MaxEnvelopeBytes = 256 * 1024

	// MaxGatewayClientEntries caps each gateway-client matcher list.
	MaxGatewayClientEntries = 16

	// MaxOAuthClientIDLength caps an OAuth client id or CIMD catalog URL.
	MaxOAuthClientIDLength = 512

	// MaxClientInfoNameLength caps a reported MCP client name.
	MaxClientInfoNameLength = 128
)

var (
	targetIDPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	bundleIDPattern    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	binaryPattern      = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	processNamePattern = regexp.MustCompile(`^[A-Za-z0-9 ._-]{1,64}$`)
	plistKeyPattern    = regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`)
	vendorKeyPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
)

// ValidID reports whether id has the shape target ids and catalog product ids take.
func ValidID(id string) bool { return targetIDPattern.MatchString(id) }

// ValidVendorKey reports whether key has the shape catalog vendor keys take.
func ValidVendorKey(key string) bool { return vendorKeyPattern.MatchString(key) }

// ErrInvalidTarget is wrapped by every validation failure.
var ErrInvalidTarget = errors.New("invalid ai scan target")

// ValidateCatalog checks every enabled document URL and the device-facing projection of a catalog snapshot.
func ValidateCatalog(catalog *aivendors.Snapshot) error {
	for _, preset := range catalog.Catalog() {
		if !preset.Enabled {
			continue
		}
		if err := ValidateMetadataURL(preset.URL, ""); err != nil {
			return fmt.Errorf("%w: product %q: document %w", ErrInvalidTarget, preset.ProductID, err)
		}
	}
	return ValidateServed(catalog, Defaults(catalog))
}

// Validate checks the count bound, id uniqueness, and every per-target rule.
// A vendor key is held to the catalog when it is written, not here, so one the
// catalog later retires never blocks an unrelated write.
func Validate(catalog *aivendors.Snapshot, targets []Target) error {
	if len(targets) > MaxTargets {
		return fmt.Errorf("%w: %d targets exceeds the maximum of %d", ErrInvalidTarget, len(targets), MaxTargets)
	}
	seen := make(map[string]struct{}, len(targets))
	// A gateway matcher answers "which tool is this caller?", so two targets
	// claiming the same matcher would make a block on either silently cover
	// the other. Claims are tracked per layer, because MatchGatewayCaller
	// resolves the layers in order and only a tie within one is ambiguous.
	vendorKeys := make(map[string]string, len(targets))
	clientIDs := make(map[string]string, len(targets))
	for _, target := range targets {
		if err := ValidateTarget(catalog, target, target.GatewayClient.CIMDVendorKeys); err != nil {
			return err
		}
		if _, duplicate := seen[target.ID]; duplicate {
			return fmt.Errorf("%w: duplicate target id %q", ErrInvalidTarget, target.ID)
		}
		seen[target.ID] = struct{}{}
		for _, claim := range []struct {
			kind   string
			values []string
			owners map[string]string
		}{
			{kind: "CIMD vendor key", values: target.GatewayClient.CIMDVendorKeys, owners: vendorKeys},
			{kind: "OAuth client id", values: target.GatewayClient.OAuthClientIDs, owners: clientIDs},
		} {
			for _, value := range claim.values {
				if owner, taken := claim.owners[value]; taken {
					return fmt.Errorf("%w: targets %q and %q both claim the %s %q", ErrInvalidTarget, owner, target.ID, claim.kind, value)
				}
				claim.owners[value] = target.ID
			}
		}
	}
	return nil
}

// ValidateServed checks the set served after catalog and organization overlays: the
// per-target rules plus the count and encoded-size caps agents enforce. The
// size is measured at the widest list_version so a later revision cannot
// push an accepted set over the cap.
func ValidateServed(catalog *aivendors.Snapshot, targets []Target) error {
	if err := Validate(catalog, targets); err != nil {
		return err
	}
	return NewSnapshot(math.MaxInt32, targets).validateWireLimits()
}

func (s *Snapshot) validateWireLimits() error {
	if len(s.targets) > MaxTargets {
		return fmt.Errorf("%w: %d targets exceeds the maximum of %d", ErrInvalidTarget, len(s.targets), MaxTargets)
	}
	if s.envelopeBytes == 0 {
		return fmt.Errorf("%w: could not encode served list", ErrInvalidTarget)
	}
	// A future revision can change the number of digits in list_version.
	// The ETag is fixed-width, so reuse the snapshot's encoded byte count.
	size := s.envelopeBytes + len(strconv.Itoa(math.MaxInt32)) - len(strconv.Itoa(int(s.ListVersion)))
	if size > MaxEnvelopeBytes {
		return fmt.Errorf("%w: served list is %d bytes, over the %d byte cap", ErrInvalidTarget, size, MaxEnvelopeBytes)
	}
	return nil
}

// ValidateTarget checks one target against the rules the device agent
// enforces on receipt. Vendor keys in saved were claimed before this write and
// skip the catalog check, which the gateway still applies when matching.
func ValidateTarget(catalog *aivendors.Snapshot, target Target, saved []string) error {
	if !ValidID(target.ID) {
		return fmt.Errorf("%w: id %q must match %s", ErrInvalidTarget, target.ID, targetIDPattern)
	}
	fail := func(format string, args ...any) error {
		return fmt.Errorf("%w: target %q: %s", ErrInvalidTarget, target.ID, fmt.Sprintf(format, args...))
	}

	name := strings.TrimSpace(target.DisplayName)
	if name == "" || name != target.DisplayName || utf8.RuneCountInString(target.DisplayName) > MaxDisplayNameLength {
		return fail("display name must be 1-%d characters with no surrounding whitespace", MaxDisplayNameLength)
	}
	if !slices.Contains(KnownCategories(), target.Category) {
		return fail("unknown category %q", target.Category)
	}

	sig := target.Signatures
	for _, list := range [][]string{sig.BundleIDs, sig.Binaries, sig.ConfigDirs, sig.ProcessNames} {
		if len(list) > MaxSignatureEntries {
			return fail("a signature list may hold at most %d entries", MaxSignatureEntries)
		}
	}
	for _, id := range sig.BundleIDs {
		if !bundleIDPattern.MatchString(id) {
			return fail("bundle id %q must match %s", id, bundleIDPattern)
		}
	}
	for _, bin := range sig.Binaries {
		if !binaryPattern.MatchString(bin) || bin == "." || bin == ".." {
			return fail("binary %q must be a bare command name matching %s", bin, binaryPattern)
		}
	}
	for _, proc := range sig.ProcessNames {
		if !processNamePattern.MatchString(proc) {
			return fail("process name %q must match %s", proc, processNamePattern)
		}
	}
	if target.VersionHint != nil && !plistKeyPattern.MatchString(target.VersionHint.PlistKey) {
		return fail("version hint plist key %q must match %s", target.VersionHint.PlistKey, plistKeyPattern)
	}
	if len(sig.BundleIDs)+len(sig.Binaries)+len(sig.ConfigDirs) == 0 {
		return fail("at least one install signature (bundle id, binary, or config dir) is required")
	}
	return validateGatewayClient(catalog, target.Category, target.GatewayClient, saved, fail)
}

func isSpaceOrControl(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r)
}

// validateGatewayClient checks the matcher lists. They are held to shapes the
// server can actually produce — a catalog vendor key, or a CIMD document URL
// it can verify — so a matcher that could never match is rejected at write
// time rather than read as a silently inert block.
func validateGatewayClient(catalog *aivendors.Snapshot, category Category, gateway GatewayClient, saved []string, fail func(string, ...any) error) error {
	// A harness and an assistant both call Speakeasy's MCP gateway, so both can
	// name a caller. An open model run locally is software on a laptop and
	// nothing else, so a matcher on one would name a caller that cannot exist.
	if !CallsGateway(category) && !gateway.IsZero() {
		return fail("only a harness or assistant can carry gateway client matchers; %q never calls the MCP gateway", category)
	}
	for _, list := range [][]string{gateway.CIMDVendorKeys, gateway.OAuthClientIDs, gateway.ClientInfoNames} {
		if len(list) > MaxGatewayClientEntries {
			return fail("a gateway client list may hold at most %d entries", MaxGatewayClientEntries)
		}
	}
	// A vendor key is a handle on the admission catalog, not free text, and
	// the same rule that stops a built-in claiming a shared key has to hold
	// for an organization writing one by hand: `anthropic` covers both Claude
	// Code and Claude, so a block on a custom target claiming it would deny
	// both. Rejecting the key at write time is the only place that reads as an
	// error rather than as over-broad enforcement nobody asked for.
	for _, key := range gateway.CIMDVendorKeys {
		if !ValidVendorKey(key) {
			return fail("cimd vendor key %q must match %s", key, vendorKeyPattern)
		}
		if !slices.Contains(saved, key) && !catalog.BlockableVendorKey(key) {
			return fail("cimd vendor key %q does not name a single CIMD-publishing vendor Speakeasy can recognize at the gateway; name the client id metadata document url instead", key)
		}
	}
	// Blocking is CIMD-only, and a CIMD client_id IS the https URL its
	// document is served from. Holding the column to that shape is what keeps
	// the rule true in the data rather than only in the matcher: a
	// dynamically registered client's opaque id cannot be written here at
	// all, so nobody can record a block that looks real and covers one
	// laptop's registration.
	for _, id := range gateway.OAuthClientIDs {
		if err := ValidateMetadataURL(id, "; only CIMD-published clients can be blocked at the gateway"); err != nil {
			return fail("%v", err)
		}
	}
	for _, name := range gateway.ClientInfoNames {
		switch {
		case strings.TrimSpace(name) == "":
			return fail("client info name must not be blank")
		case utf8.RuneCountInString(name) > MaxClientInfoNameLength:
			return fail("client info name %q exceeds %d characters", name, MaxClientInfoNameLength)
		}
	}
	return nil
}

// ValidateMetadataURL holds a CIMD URL or catalog pattern to the client_id rules; httpsReason explains the https rule.
func ValidateMetadataURL(id, httpsReason string) error {
	switch {
	case id == "":
		return errors.New("client id metadata document url must not be empty")
	case utf8.RuneCountInString(id) > MaxOAuthClientIDLength:
		return fmt.Errorf("client id metadata document url %q exceeds %d characters", id, MaxOAuthClientIDLength)
	case strings.ContainsFunc(id, isSpaceOrControl):
		return fmt.Errorf("client id metadata document url %q must not contain whitespace or control characters", id)
	case !strings.HasPrefix(id, "https://"):
		return fmt.Errorf("client id metadata document url %q must be an https URL%s", id, httpsReason)
	}
	if err := validateClientIDURLShape(id); err != nil {
		return fmt.Errorf("client id metadata document url %q %w", id, err)
	}
	return nil
}

// validateClientIDURLShape holds an OAuth matcher to the same URL syntax the
// CIMD spec holds a presented client_id to, minus the wildcard segment a
// catalog pattern is allowed to carry. Without it a matcher can be written in
// a shape no client_id can ever take — a fragment, a bare origin, a userinfo
// component — and read afterwards as a block that quietly never fires.
//
// The rules are cimd.ValidateClientIDURL's, restated rather than called: that
// function is the authorization-time gate and rejects the `*` a catalog
// pattern needs, and importing the OAuth surface into the scan-target model to
// borrow four line-noise checks is the wrong dependency to take on.
//
// Restating them means they have to stay in step. Anything this accepts and
// that gate rejects stores as a matcher an administrator is told is
// enforceable, on a target the gateway can never resolve, so the block reads
// as active and silently never fires.
func validateClientIDURLShape(id string) error {
	if strings.Contains(id, "#") {
		return errors.New("must not contain a fragment")
	}
	rest := strings.TrimPrefix(id, "https://")
	if query := strings.IndexByte(rest, '?'); query >= 0 {
		rest = rest[:query]
	}
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return errors.New("must include a path component; a bare origin is not a client id")
	}
	host := rest[:slash]
	if host == "" {
		return errors.New("must include a host")
	}
	if strings.Contains(host, "@") {
		return errors.New("must not contain a userinfo component")
	}
	// Percent-escapes are judged by parsing rather than by eye. A malformed
	// one such as "%gh" passes every string test above, but url.Parse rejects
	// it, and so does the authorization-time gate when a client presents the
	// same id. The wildcard a catalog pattern carries is stubbed out first,
	// the way ValidatePattern does it, so a legal pattern still parses.
	parsed, err := url.Parse(strings.ReplaceAll(id, "*", "x"))
	if err != nil {
		return errors.New("must be a parseable https URL")
	}
	// Dot segments are checked on the DECODED path. url.Parse leaves "%2e%2e"
	// alone in the raw path, and the authorization-time gate compares the
	// decoded form, so checking the raw string alone would accept a matcher
	// that gate rejects.
	for segment := range strings.SplitSeq(parsed.Path, "/") {
		if segment == "." || segment == ".." {
			return errors.New(`must not contain "." or ".." path segments`)
		}
	}
	return nil
}
