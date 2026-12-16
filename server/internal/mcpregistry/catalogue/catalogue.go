// Package catalogue holds the Speakeasy MCP catalogue as files in the
// repository. Each entry is a directory under entries/ named after its server
// name, so `entries/app.linear/mcp/` holds `app.linear/mcp`. See README.md for
// the authoring format.
//
// The files are embedded in the server binary. Load reads and structurally
// checks them; Validate adds the registry contract and catalogue-wide rules.
// Apply writes them to the registry database at worker startup.
package catalogue

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"image/png"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogreader"
)

//go:embed all:entries
var embedded embed.FS

const (
	entriesDir    = "entries"
	entryFileName = "entry.json"
	versionsDir   = "versions"
	iconFileName  = "icon.svg"
	darkIconName  = "icon-dark.svg"
	// serverIconName is the PNG the seed publishes as server.icons for
	// versions that do not list their own icons.
	serverIconName = "server-icon.png"

	// iconByteLimit bounds a curated icon file.
	iconByteLimit = 256 << 10
	// serverIconMinSide and serverIconMaxSide bound a server icon's width
	// and height in pixels.
	serverIconMinSide = 16
	serverIconMaxSide = 1024

	// seedRevision is raised when Apply changes what it writes for the same
	// files, so that deployed environments apply the seed again.
	// 2: entries are synced from code instead of only gap-filled.
	// 3: synced entries are marked as code-owned, and dropped ones released.
	// 4: icon.svg and icon-dark.svg are published as the entry's icons.
	// 5: syncs record their generation and refuse older catalogues.
	seedRevision = 6

	// versionHexLength keeps 48 bits of the content hash: enough to tell seed
	// versions apart, short enough to read in a workflow ID.
	versionHexLength = 12

	// maxSecretSlots bounds an entry's secrets. The Admin MCP returns at
	// most this many.
	maxSecretSlots = 20
)

var (
	secretKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	// issuerSlugPattern accepts any slug the global issuer API stores (it
	// only trims and rejects blanks), short of whitespace and overlong ones.
	issuerSlugPattern = regexp.MustCompile(`^\S{1,128}$`)
	versionPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)
)

// Entry is one catalogue entry: an MCP server and all of its versions.
type Entry struct {
	// Name is the server name shared by every version, e.g. "app.linear/mcp".
	Name string
	// Published reports whether the entry is visible in the catalogue.
	Published bool
	// DefaultVersion is the version new installations use.
	DefaultVersion string
	// Secrets declares the per-environment values the entry needs. Values
	// never live in the repository.
	Secrets []SecretSlot
	// Versions maps each version to its MCP Registry ServerResponse record.
	Versions map[string]json.RawMessage
	// Icons are the curated light and dark SVG icons, when present.
	Icons Icons
	// ClearIcons lists curated SVG slots to clear instead of preserving them.
	ClearIcons mcpregistry.CatalogIconClears
	// ServerIcon is the PNG from server-icon.png, or nil. The seed stores
	// it as a platform image and lists it as server.icons on versions that
	// have none, so no environment's asset URL lives in the repository.
	ServerIcon []byte
}

// SecretSlot declares one per-environment secret an entry needs.
type SecretSlot = mcpregistry.SecretSlot

// Icons are an entry's curated SVG icons. Either may be nil.
type Icons struct {
	Light []byte
	Dark  []byte
}

// Default returns the record for the default version.
func (e Entry) Default() json.RawMessage {
	return e.Versions[e.DefaultVersion]
}

// entryFile is the on-disk shape of entry.json.
type entryFile struct {
	Published      *bool                         `json:"published"`
	DefaultVersion string                        `json:"defaultVersion"`
	Secrets        []SecretSlot                  `json:"secrets,omitempty"`
	ClearIcons     mcpregistry.CatalogIconClears `json:"clearIcons"`
}

var (
	loadOnce sync.Once
	loaded   []Entry
	errLoad  error
)

// Load returns the embedded catalogue, sorted by name.
func Load() ([]Entry, error) {
	loadOnce.Do(func() {
		sub, err := fs.Sub(embedded, entriesDir)
		if err != nil {
			errLoad = fmt.Errorf("open embedded catalogue: %w", err)
			return
		}
		loaded, errLoad = LoadFS(sub)
	})
	return loaded, errLoad
}

// LoadFS reads a catalogue rooted at the entries directory and applies the
// structural rules. Every problem is reported, not just the first.
func LoadFS(fsys fs.FS) ([]Entry, error) {
	var files []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk catalogue: %w", err)
	}
	sort.Strings(files)

	var errs []error
	dirs := map[string]bool{}
	for _, p := range files {
		if path.Base(p) == entryFileName {
			dirs[path.Dir(p)] = true
		}
	}
	for dir := range dirs {
		for parent := path.Dir(dir); parent != "."; parent = path.Dir(parent) {
			if dirs[parent] {
				errs = append(errs, fmt.Errorf("%s: entry nested inside entry %s", dir, parent))
			}
		}
	}

	entries := map[string]*Entry{}
	for dir := range dirs {
		entries[dir] = &Entry{
			Name:           dir,
			Published:      false,
			DefaultVersion: "",
			Secrets:        nil,
			Versions:       map[string]json.RawMessage{},
			Icons:          Icons{Light: nil, Dark: nil},
			ClearIcons:     mcpregistry.CatalogIconClears{Light: false, Dark: false},
			ServerIcon:     nil,
		}
	}
	for _, p := range files {
		dir, rel, ok := owningEntry(dirs, p)
		if !ok {
			errs = append(errs, fmt.Errorf("%s: file is not inside an entry directory (missing %s?)", p, entryFileName))
			continue
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p, err)
		}
		e := entries[dir]
		switch {
		case rel == entryFileName:
			errs = append(errs, readEntryFile(e, p, data)...)
		case rel == iconFileName:
			e.Icons.Light = data
			errs = append(errs, checkIcon(p, data)...)
		case rel == darkIconName:
			e.Icons.Dark = data
			errs = append(errs, checkIcon(p, data)...)
		case rel == serverIconName:
			e.ServerIcon = data
			if err := checkServerIcon(data); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", p, err))
			}
		case path.Dir(rel) == versionsDir && path.Ext(rel) == ".json":
			version := strings.TrimSuffix(path.Base(rel), ".json")
			e.Versions[version] = data
			errs = append(errs, checkVersion(e.Name, version, p, data)...)
		default:
			errs = append(errs, fmt.Errorf("%s: unexpected file; entries contain only %s, %s, %s, %s and %s/<version>.json", p, entryFileName, iconFileName, darkIconName, serverIconName, versionsDir))
		}
	}

	result := make([]Entry, 0, len(entries))
	for _, e := range entries {
		errs = append(errs, checkIconClears(*e)...)
		if len(e.Versions) == 0 {
			errs = append(errs, fmt.Errorf("%s: entry has no %s/<version>.json files", e.Name, versionsDir))
		} else if _, ok := e.Versions[e.DefaultVersion]; !ok && e.DefaultVersion != "" {
			errs = append(errs, fmt.Errorf("%s: defaultVersion %q has no %s/%s.json", e.Name, e.DefaultVersion, versionsDir, e.DefaultVersion))
		}
		result = append(result, *e)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return result, nil
}

// owningEntry returns the entry directory containing p and p's path inside it.
func owningEntry(dirs map[string]bool, p string) (string, string, bool) {
	for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
		if dirs[dir] {
			return dir, strings.TrimPrefix(p, dir+"/"), true
		}
	}
	return "", "", false
}

func readEntryFile(e *Entry, p string, data []byte) []error {
	var f entryFile
	if err := decodeStrict(data, &f); err != nil {
		return []error{fmt.Errorf("%s: %w", p, err)}
	}
	var errs []error
	if f.Published == nil {
		errs = append(errs, fmt.Errorf("%s: published is required", p))
	} else {
		e.Published = *f.Published
	}
	if f.DefaultVersion == "" {
		errs = append(errs, fmt.Errorf("%s: defaultVersion is required", p))
	}
	e.DefaultVersion = f.DefaultVersion
	if len(f.Secrets) > maxSecretSlots {
		errs = append(errs, fmt.Errorf("%s: an entry can declare at most %d secrets", p, maxSecretSlots))
	}
	seen := map[string]bool{}
	for i, slot := range f.Secrets {
		if !secretKeyPattern.MatchString(slot.Key) {
			errs = append(errs, fmt.Errorf("%s: secrets[%d].key must match %s", p, i, secretKeyPattern))
		}
		if seen[slot.Key] {
			errs = append(errs, fmt.Errorf("%s: secrets[%d].key %q is declared twice", p, i, slot.Key))
		}
		seen[slot.Key] = true
		if strings.TrimSpace(slot.Description) == "" {
			errs = append(errs, fmt.Errorf("%s: secrets[%d].description is required", p, i))
		}
		switch slot.Kind {
		case mcpregistry.SecretKindOAuthClient:
			if !issuerSlugPattern.MatchString(slot.Issuer) {
				errs = append(errs, fmt.Errorf("%s: secrets[%d].issuer must be the slug of the global OAuth issuer that holds the client, matching %s", p, i, issuerSlugPattern))
			}
		case mcpregistry.SecretKindValue:
			errs = append(errs, fmt.Errorf("%s: secrets[%d].kind %q is not supported yet; only %q slots can be set", p, i, slot.Kind, mcpregistry.SecretKindOAuthClient))
		default:
			errs = append(errs, fmt.Errorf("%s: secrets[%d].kind must be %q", p, i, mcpregistry.SecretKindOAuthClient))
		}
	}
	e.Secrets = f.Secrets
	e.ClearIcons = f.ClearIcons
	return errs
}

func checkVersion(name, version, p string, data []byte) []error {
	if !versionPattern.MatchString(version) {
		return []error{fmt.Errorf("%s: version file name must match %s", p, versionPattern)}
	}
	root, err := object(data)
	if err != nil {
		return []error{fmt.Errorf("%s: decode record: %w", p, err)}
	}
	server, err := object(root["server"])
	if err != nil {
		return []error{fmt.Errorf("%s: decode server: %w", p, err)}
	}
	var errs []error
	if got := stringField(server, "name"); got != name {
		errs = append(errs, fmt.Errorf("%s: server.name %q must match the entry directory %q", p, got, name))
	}
	if got := stringField(server, "version"); got != version {
		errs = append(errs, fmt.Errorf("%s: server.version %q must match the file name %q", p, got, version))
	}
	if referencesPlatformImage(data) {
		errs = append(errs, fmt.Errorf("%s: record must not reference a platform-hosted image (assets.serveImage), whose URL carries one environment's asset ID; add the icon as %s or icon.svg instead", p, serverIconName))
	}
	return errs
}

// platformImageEndpoint is the lowercased name of the platform's image
// endpoint. Its URLs carry one environment's asset IDs.
const platformImageEndpoint = "assets.serveimage"

// referencesPlatformImage reports whether a JSON value mentions the
// platform's image endpoint anywhere, in any case. Raw bytes, decoded JSON
// strings and keys, and their percent-decoded forms are all checked, so a
// JSON escape or URL encoding of the endpoint name is still caught.
func referencesPlatformImage(raw []byte) bool {
	if bytes.Contains(bytes.ToLower(raw), []byte(platformImageEndpoint)) {
		return true
	}
	// UseNumber keeps an out-of-range number from failing the decode and
	// skipping every string in the record.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return false
	}
	return valueReferencesPlatformImage(v)
}

func valueReferencesPlatformImage(v any) bool {
	switch t := v.(type) {
	case string:
		return stringReferencesPlatformImage(t)
	case []any:
		if slices.ContainsFunc(t, valueReferencesPlatformImage) {
			return true
		}
	case map[string]any:
		for k, item := range t {
			if stringReferencesPlatformImage(k) || valueReferencesPlatformImage(item) {
				return true
			}
		}
	}
	return false
}

// percentEscape matches one valid percent-encoded byte.
var percentEscape = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)

// stringReferencesPlatformImage checks s and up to three rounds of
// percent-decoding, which covers double-encoded URLs. Only valid escapes
// are decoded, so a stray % elsewhere in the text cannot stop the check.
func stringReferencesPlatformImage(s string) bool {
	for range 4 {
		if strings.Contains(strings.ToLower(s), platformImageEndpoint) {
			return true
		}
		decoded := percentEscape.ReplaceAllStringFunc(s, func(esc string) string {
			b, _ := hex.DecodeString(esc[1:])
			return string(b)
		})
		if decoded == s {
			return false
		}
		s = decoded
	}
	return false
}

// object decodes a JSON object keeping its keys exactly as written. Struct
// decoding matches keys case-insensitively, but the registry and Postgres
// read exact keys, so every catalogue check must too: otherwise "Name" could
// satisfy a check that the stored "name" does not. Absent or null is nil.
func object(raw json.RawMessage) (map[string]json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("expected an object: %w", err)
	}
	return obj, nil
}

// stringField returns obj[key] when it is a JSON string, and "" otherwise.
func stringField(obj map[string]json.RawMessage, key string) string {
	var s string
	if err := json.Unmarshal(obj[key], &s); err != nil {
		return ""
	}
	return s
}

// svgNamespace is the namespace an SVG root element must be in.
const svgNamespace = "http://www.w3.org/2000/svg"

// checkIcon requires a bounded, well-formed XML document with exactly one
// root element, svg in the SVG namespace. The whole document is read, so
// truncated, mismatched or multi-root files are rejected. Outside the root
// only an XML declaration before it, comments and whitespace are allowed; a
// DOCTYPE is refused because it can declare entities.
func checkIcon(p string, data []byte) []error {
	if len(data) == 0 || len(data) > iconByteLimit {
		return []error{fmt.Errorf("%s: icon must be between 1 byte and %d bytes", p, iconByteLimit)}
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	depth, roots := 0, 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return []error{fmt.Errorf("%s: icon is not a well-formed SVG document", p)}
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 0 {
				roots++
				if roots > 1 {
					return []error{fmt.Errorf("%s: icon must have exactly one root element", p)}
				}
				if t.Name.Local != "svg" {
					return []error{fmt.Errorf("%s: icon root element must be svg", p)}
				}
				if t.Name.Space != svgNamespace {
					return []error{fmt.Errorf("%s: icon root element must be in the %s namespace", p, svgNamespace)}
				}
			}
			depth++
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(t)) > 0 {
				return []error{fmt.Errorf("%s: icon has text outside the svg element", p)}
			}
		case xml.ProcInst:
			if depth == 0 && (roots > 0 || t.Target != "xml") {
				return []error{fmt.Errorf("%s: icon may only have an XML declaration before the svg element", p)}
			}
		case xml.Directive:
			return []error{fmt.Errorf("%s: icon must not contain a DOCTYPE or other directive", p)}
		}
	}
	if roots == 0 || depth != 0 {
		return []error{fmt.Errorf("%s: icon is not a complete SVG document", p)}
	}
	// Icons are rendered in the dashboard and may come from automated PRs,
	// so they must pass the same allowlist as platform image uploads.
	if assets.ValidateStaticSVG(data) != nil {
		return []error{fmt.Errorf("%s: icon must be a static SVG using only paths, basic shapes and local clip paths, with no scripts, event handlers, styles, links, embedded content or external references", p)}
	}
	return nil
}

// pngSignature starts every PNG file.
var pngSignature = []byte("\x89PNG\r\n\x1a\n")

// checkIconClears rejects specifying both actions for an SVG slot.
func checkIconClears(e Entry) []error {
	var errs []error
	if e.ClearIcons.Light && e.Icons.Light != nil {
		errs = append(errs, fmt.Errorf("%s: clearIcons.light cannot be true when %s exists", path.Join(e.Name, entryFileName), iconFileName))
	}
	if e.ClearIcons.Dark && e.Icons.Dark != nil {
		errs = append(errs, fmt.Errorf("%s: clearIcons.dark cannot be true when %s exists", path.Join(e.Name, entryFileName), darkIconName))
	}
	return errs
}

// checkServerIcon requires a bounded PNG that decodes completely, so a
// truncated or disguised file fails CI rather than the seed. Errors are
// relative to the file.
func checkServerIcon(data []byte) error {
	if len(data) == 0 || len(data) > iconByteLimit {
		return fmt.Errorf("server icon must be between 1 byte and %d bytes", iconByteLimit)
	}
	if !bytes.HasPrefix(data, pngSignature) {
		return errors.New("server icon is not a PNG file")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return errors.New("server icon has an unreadable PNG header")
	}
	if cfg.Width < serverIconMinSide || cfg.Height < serverIconMinSide || cfg.Width > serverIconMaxSide || cfg.Height > serverIconMaxSide {
		return fmt.Errorf("server icon must be between %d and %d pixels on each side", serverIconMinSide, serverIconMaxSide)
	}
	r := bytes.NewReader(data)
	if _, err := png.Decode(r); err != nil {
		return errors.New("server icon is not a complete PNG image")
	}
	// The decoder stops at the end chunk, so anything after it would be
	// stored and served unchecked.
	if r.Len() != 0 {
		return errors.New("server icon has data after the end of the PNG image")
	}
	return nil
}

// serverIconSizes is the server.icons sizes value for a checked PNG.
func serverIconSizes(data []byte) (string, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("read server icon size: %w", err)
	}
	return fmt.Sprintf("%dx%d", cfg.Width, cfg.Height), nil
}

// hasServerIcons reports whether a record lists any server.icons.
func hasServerIcons(raw json.RawMessage) bool {
	root, err := object(raw)
	if err != nil {
		return false
	}
	server, err := object(root["server"])
	if err != nil {
		return false
	}
	var icons []json.RawMessage
	if err := json.Unmarshal(server["icons"], &icons); err != nil {
		return false
	}
	return len(icons) > 0
}

func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("decode: expected exactly one JSON value")
	}
	return nil
}

// RecordValidator applies the registry record contract. Both
// *mcpregistry.Validator and *mcpregistry.Service satisfy it.
type RecordValidator interface {
	Validate(data json.RawMessage) []mcpregistry.Issue
}

// backendOwnedNamespaces are _meta namespaces the registry writes itself. A
// record that supplies them is rejected on create or depends on assets that
// exist in only one environment, so authored versions must not carry them.
var backendOwnedNamespaces = []string{"com.speakeasy.ai/registry", "com.speakeasy.ai/icons"}

// typedServerFields are the server fields readers decode into typed values.
var typedServerFields = []string{"name", "title", "description", "version", "websiteUrl", "repository", "icons", "remotes", "packages"}

// caseVariants reports keys that differ only in case from a known field.
// Exact-key checks ignore them, but readers that decode case-insensitively
// (Go structs) would read them as that field, so one stray "Remotes" object
// next to a valid "remotes" could break catalogue listing.
func caseVariants(prefix string, obj map[string]json.RawMessage, known ...string) []string {
	var problems []string
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, field := range known {
			if k != field && strings.EqualFold(k, field) {
				problems = append(problems, fmt.Sprintf("%s%s differs from %s%s only in case; use the exact key", prefix, k, prefix, field))
			}
		}
	}
	return problems
}

// checkAuthoredRecord applies the catalogue rules that are stricter than the
// shared registry contract. Keys are matched exactly, as the registry reads
// them.
func checkAuthoredRecord(raw json.RawMessage) []string {
	root, err := object(raw)
	if err != nil {
		return []string{fmt.Sprintf("decode record: %v", err)}
	}
	server, err := object(root["server"])
	if err != nil {
		return []string{fmt.Sprintf("decode server: %v", err)}
	}
	meta, err := object(root["_meta"])
	if err != nil {
		return []string{fmt.Sprintf("decode _meta: %v", err)}
	}
	var remotes []json.RawMessage
	if raw, ok := server["remotes"]; ok {
		if err := json.Unmarshal(raw, &remotes); err != nil {
			return []string{fmt.Sprintf("decode server.remotes: %v", err)}
		}
	}
	var problems []string
	// The field checks below give precise messages for common mistakes; this
	// covers everything else the native catalogue reads, nested fields included.
	if err := catalogreader.CheckNativeRecord(raw); err != nil {
		problems = append(problems, fmt.Sprintf("native catalogue read: %v", err))
	}
	problems = append(problems, caseVariants("", root, "server", "_meta")...)
	problems = append(problems, caseVariants("server.", server, typedServerFields...)...)
	installable := false
	for i, r := range remotes {
		remote, err := object(r)
		if err != nil {
			problems = append(problems, fmt.Sprintf("server.remotes[%d]: %v", i, err))
			continue
		}
		problems = append(problems, caseVariants(fmt.Sprintf("server.remotes[%d].", i), remote, "type", "url", "headers")...)
		endpoint := stringField(remote, "url")
		if strings.TrimSpace(endpoint) == "" {
			problems = append(problems, fmt.Sprintf("server.remotes[%d].url is required", i))
			continue
		}
		if stringField(remote, "type") == "streamable-http" && strings.HasPrefix(strings.ToLower(endpoint), "https://") {
			installable = true
		}
	}
	// The dashboard installer only connects over HTTPS streamable HTTP, so
	// an entry needs one such endpoint; other transports may be listed too.
	if !installable {
		problems = append(problems, "server.remotes must include an https:// streamable-http endpoint")
	}
	for _, ns := range backendOwnedNamespaces {
		if _, ok := meta[ns]; ok {
			problems = append(problems, fmt.Sprintf("_meta.%s is managed by the server and must not be authored", ns))
		}
	}
	return problems
}

// Validate applies the registry contract and the catalogue authoring rules to
// every version, plus the rules that span entries. It returns every problem
// found.
func Validate(entries []Entry, validator RecordValidator) []error {
	var errs []error
	claims := map[string]string{}
	for _, e := range entries {
		errs = append(errs, checkIconClears(e)...)
		versions := make([]string, 0, len(e.Versions))
		for v := range e.Versions {
			versions = append(versions, v)
		}
		sort.Strings(versions)
		if e.ServerIcon != nil {
			used := false
			for _, v := range versions {
				used = used || !hasServerIcons(e.Versions[v])
			}
			if !used {
				errs = append(errs, fmt.Errorf("%s: %s is unused because every version lists its own server.icons", e.Name, serverIconName))
			}
		}
		names := map[string]bool{}
		for _, v := range versions {
			raw := e.Versions[v]
			for _, issue := range validator.Validate(raw) {
				errs = append(errs, fmt.Errorf("%s@%s: %s: %s", e.Name, v, mcpregistry.LogPath(issue.Path), issue.Message))
			}
			for _, problem := range checkAuthoredRecord(raw) {
				errs = append(errs, fmt.Errorf("%s@%s: %s", e.Name, v, problem))
			}
			mapping, err := mcpregistry.ParseOktaMapping(raw)
			switch {
			case errors.Is(err, mcpregistry.ErrNoOktaMapping):
			case err != nil:
				errs = append(errs, fmt.Errorf("%s@%s: %w", e.Name, v, err))
			default:
				for _, oin := range mapping.OINNames {
					names[oin] = true
				}
			}
		}
		claimed := make([]string, 0, len(names))
		for oin := range names {
			claimed = append(claimed, oin)
		}
		sort.Strings(claimed)
		for _, oin := range claimed {
			if other, ok := claims[oin]; ok {
				errs = append(errs, fmt.Errorf("%s: Okta OIN name %q is already claimed by %s", e.Name, oin, other))
				continue
			}
			claims[oin] = e.Name
		}
	}
	return errs
}

// Version identifies what the seed would write. It changes when any embedded
// file or seedRevision does, and only then.
func Version() string {
	sub, err := fs.Sub(embedded, entriesDir)
	if err != nil {
		panic(fmt.Errorf("open embedded catalogue: %w", err))
	}
	version, err := versionOf(sub)
	if err != nil {
		panic(err)
	}
	return version
}

func versionOf(fsys fs.FS) (string, error) {
	// Writes to a hash never fail.
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "revision %d\n", seedRevision)
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return fmt.Errorf("read %s: %w", p, err)
		}
		_, _ = fmt.Fprintf(h, "%s %d\n", p, len(data))
		_, _ = h.Write(data)
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("hash catalogue: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil))[:versionHexLength], nil
}
