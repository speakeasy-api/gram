package plugins

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/speakeasy-api/gram/server/internal/conv"
)

// preBootstrapHooksReference contains independent synthetic historical outputs,
// not outputs of today's generator. See the README for provenance and inputs.
//
//go:embed all:testdata/legacy_hooks_prebootstrap
var preBootstrapHooksReference embed.FS

const preBootstrapFixtureAnnotation = " # brand-ok: literal historical fixture 33ac912385"

// Provenance annotations exempt literal historical copy from the brand ratchet.
// Strip only from our reference fixtures, never from repository artifacts.
func stripPreBootstrapFixtureAnnotations(b []byte) []byte {
	return bytes.ReplaceAll(b, []byte(preBootstrapFixtureAnnotation), nil)
}

var (
	preBootstrapServer      = regexp.MustCompile(`(?m)^server_url="\$\{GRAM_HOOKS_SERVER_URL:-([A-Za-z0-9:/._-]+)\}"$`)
	preBootstrapProject     = regexp.MustCompile(`(?m)^project_slug="\$\{GRAM_HOOKS_PROJECT_SLUG:-([A-Za-z0-9_-]*)\}"$`)
	preBootstrapKey         = regexp.MustCompile(`(?m)^gram_hooks_org_key="\$\{GRAM_HOOKS_ORG_KEY:-([A-Za-z0-9_.-]+)\}"$`)
	preBootstrapVersion     = regexp.MustCompile(`^0\.(12|13|14|15|16)\.[0-9]+$`)
	bootstrap16ServerURL    = regexp.MustCompile(`^[A-Za-z0-9:/._-]+$`)
	preBootstrapMarketplace = regexp.MustCompile(`\$HOME/\.codex/\.tmp/marketplaces/([A-Za-z0-9_.-]+)/`)
)

// completePreBootstrapHooksArtifacts recognizes the three-platform layouts
// shipped by generators 12 through 16 (see the reference fixture provenance).
// The caller supplies identity from its bound manifest: this proves the same
// baked org pin in every sender/login/preflight or binary configuration,
// not the provenance or authorization of that manifest. Nothing is executed.
// All runtime assets and registrations must match the historical renderer,
// modulo its known configuration substitutions and JSON whitespace/key order.
// Unknown formats fail closed. Other marketplace/MCP files are left to callers.
func completePreBootstrapHooksArtifacts(files map[string][]byte, orgName, orgID string) bool {
	if orgName == "" || orgID == "" || strings.ContainsAny(orgID, "\x00\r\n") {
		return false
	}
	slug := conv.ToSlug(orgName) + "-observability"
	roots := []string{slug, "cursor-plugins/" + slug + "-cursor", slug + "-codex"}
	var metadata struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(files[roots[0]+"/.claude-plugin/plugin.json"], &metadata) != nil || !preBootstrapVersion.MatchString(metadata.Version) {
		return false
	}
	if strings.HasPrefix(metadata.Version, "0.16.") {
		return completeBootstrap16HooksArtifacts(files, roots, orgName, orgID, metadata.Version)
	}
	sender := string(files[roots[0]+"/hooks/hook.sh"])
	extract := func(re *regexp.Regexp, s string) string {
		matches := re.FindAllStringSubmatch(s, -1)
		if len(matches) != 1 {
			return ""
		}
		return matches[0][1]
	}
	server := extract(preBootstrapServer, sender)
	project := extract(preBootstrapProject, sender)
	key := extract(preBootstrapKey, sender)
	if server == "" || key == "" {
		return false
	}
	// The project may legitimately be empty, but its assignment must still exist.
	if len(preBootstrapProject.FindAllStringSubmatch(sender, -1)) != 1 {
		return false
	}
	// Every Codex occurrence is checked against the instantiated template below;
	// use the first command only to recover the marketplace parameter.
	match := preBootstrapMarketplace.FindStringSubmatch(string(files[roots[2]+"/hooks/hooks.json"]))
	if len(match) != 2 {
		return false
	}
	marketplace := match[1]
	if marketplace == "." || marketplace == ".." {
		return false
	}
	jsonText := func(s string) string { b, _ := json.Marshal(s); return string(b[1 : len(b)-1]) }
	replacements := strings.NewReplacer(
		"Synthetic Example", jsonText(orgName),
		"synthetic-example-observability", slug,
		"0.13.1700000000", metadata.Version,
		"synthetic-marketplace", marketplace,
	)
	scriptReplacements := strings.NewReplacer(
		"https://hooks.example.invalid", server,
		"synthetic-project", project,
		"synthetic-hooks-key", key,
		"gram_hooks_org_hint='org-synthetic-example'", "gram_hooks_org_hint='"+strings.ReplaceAll(orgID, "'", `'\''`)+"'",
	)
	const fixtureRoot = "testdata/legacy_hooks_prebootstrap/"
	for _, mode := range []string{"default", "browser-login", "observability-mode", "observability-mode-browser-login"} {
		expected := make(map[string][]byte)
		valid := true
		layers := []string{"default"}
		if mode != "default" {
			layers = append(layers, mode)
		}
		for _, layer := range layers {
			err := fs.WalkDir(preBootstrapHooksReference, fixtureRoot+layer, func(name string, entry fs.DirEntry, err error) error {
				if err != nil {
					return fmt.Errorf("walk historical hooks reference: %w", err)
				}
				if entry.IsDir() {
					return nil
				}
				relative := strings.TrimPrefix(name, fixtureRoot+layer+"/")
				b, err := preBootstrapHooksReference.ReadFile(name)
				if err != nil {
					return fmt.Errorf("read historical hooks reference: %w", err)
				}
				b = stripPreBootstrapFixtureAnnotations(b)
				if strings.HasPrefix(metadata.Version, "0.12.") || strings.HasPrefix(metadata.Version, "0.15.") {
					b, err = preBootstrapGeneratorReference(strings.Split(metadata.Version, ".")[1], strings.TrimPrefix(name, fixtureRoot), b)
					if err != nil {
						return fmt.Errorf("patch historical hooks reference: %w", err)
					}
				}
				relative = strings.ReplaceAll(relative, "synthetic-example-observability", slug)
				if strings.HasSuffix(relative, ".json") {
					b = []byte(replacements.Replace(string(b)))
				} else {
					b = []byte(scriptReplacements.Replace(string(b)))
				}
				expected[relative] = b
				return nil
			})
			if err != nil {
				valid = false
				break
			}
		}
		if !valid {
			return false
		}
		if matchingHistoricalHooksArtifacts(files, expected, roots) {
			return true
		}
	}
	return false
}

// Exact deltas are applied only to frozen reference bytes, never repository bytes.
type historicalHooksPatch struct {
	Old string `json:"old"`
	New string `json:"new"`
}

type historicalHooksDelta struct {
	Patches []historicalHooksPatch `json:"patches"`
	Files   map[string][]int       `json:"files"`
}

func preBootstrapGeneratorReference(version, name string, content []byte) ([]byte, error) {
	raw, err := preBootstrapHooksReference.ReadFile("testdata/legacy_hooks_prebootstrap/generator" + version + "-reference-patches.json")
	if err != nil {
		return nil, fmt.Errorf("read historical reference delta: %w", err)
	}
	var reference historicalHooksDelta
	if err := json.Unmarshal(raw, &reference); err != nil {
		return nil, fmt.Errorf("decode historical reference delta: %w", err)
	}
	return applyHistoricalHooksPatches(content, reference.Patches, reference.Files[name])
}

func applyHistoricalHooksPatches(content []byte, patches []historicalHooksPatch, indices []int) ([]byte, error) {
	for _, index := range indices {
		if index < 0 || index >= len(patches) {
			return nil, fmt.Errorf("invalid historical reference patch")
		}
		patch := patches[index]
		if patch.Old == "" || bytes.Count(content, []byte(patch.Old)) != 1 {
			return nil, fmt.Errorf("historical reference patch does not match")
		}
		content = bytes.Replace(content, []byte(patch.Old), []byte(patch.New), 1)
	}
	return content, nil
}

// Generator 16 replaced the shell senders with a pinned 0.1.1 bootstrap. Its
// complete three-platform reference deduplicates shared scripts and applies
// tiny browser-login/install-fail-open deltas, independently of today's renderer.
func bootstrap16Reference(mode string) (map[string][]byte, error) {
	raw, err := preBootstrapHooksReference.ReadFile("testdata/legacy_hooks_prebootstrap/generator16-reference.json")
	if err != nil {
		return nil, fmt.Errorf("read bootstrap-16 reference: %w", err)
	}
	var reference struct {
		Contents []string                    `json:"contents"`
		Files    map[string]int              `json:"files"`
		Patches  []historicalHooksPatch      `json:"patches"`
		Modes    map[string]map[string][]int `json:"modes"`
	}
	if err := json.Unmarshal(raw, &reference); err != nil {
		return nil, fmt.Errorf("decode bootstrap-16 reference: %w", err)
	}
	patches, ok := reference.Modes[mode]
	if !ok {
		return nil, fmt.Errorf("unknown bootstrap-16 reference mode")
	}
	files := make(map[string][]byte, len(reference.Files))
	for name, index := range reference.Files {
		if index < 0 || index >= len(reference.Contents) {
			return nil, fmt.Errorf("invalid bootstrap-16 reference content")
		}
		b, err := applyHistoricalHooksPatches([]byte(reference.Contents[index]), reference.Patches, patches[name])
		if err != nil {
			return nil, fmt.Errorf("patch bootstrap-16 reference: %w", err)
		}
		files[name] = b
	}
	return files, nil
}

func completeBootstrap16HooksArtifacts(files map[string][]byte, roots []string, orgName, orgID, version string) bool {
	var config struct {
		ServerURL   string `json:"server_url"`
		Project     string `json:"project"`
		HooksAPIKey string `json:"hooks_api_key"`
	}
	if json.Unmarshal(files[roots[0]+"/speakeasy.json"], &config) != nil {
		return false
	}
	// These values also appear in shell/PowerShell literals. Unknown syntax is
	// intentionally unsupported, just as for the pre-bootstrap shell senders.
	if !bootstrap16ServerURL.MatchString(config.ServerURL) {
		return false
	}
	parsed, err := url.Parse(config.ServerURL)
	if err != nil || parsed.Host == "" {
		return false
	}
	jsonText := func(s string) string { b, _ := json.Marshal(s); return string(b[1 : len(b)-1]) }
	replacements := strings.NewReplacer(
		"Synthetic Example", jsonText(orgName),
		"synthetic-example-observability", roots[0],
		"org-synthetic-example", jsonText(orgID),
		"0.16.1700000000", version,
		"https://hooks.example.invalid", jsonText(config.ServerURL),
		"synthetic-project", jsonText(config.Project),
		"synthetic-hooks-key", jsonText(config.HooksAPIKey),
	)
	scriptReplacements := strings.NewReplacer(
		"https://hooks.example.invalid", strings.TrimRight(config.ServerURL, "/"),
		"hooks.example.invalid", parsed.Host,
	)
	for _, mode := range []string{"default", "browser-login", "fail-open", "fail-open-browser-login"} {
		if strings.TrimSpace(config.HooksAPIKey) == "" && !strings.HasSuffix(mode, "browser-login") {
			continue
		}
		reference, err := bootstrap16Reference(mode)
		if err != nil {
			return false
		}
		expected := make(map[string][]byte, len(reference))
		for name, content := range reference {
			if path.Ext(name) == ".json" {
				content = []byte(replacements.Replace(string(content)))
				if strings.HasSuffix(name, "/speakeasy.json") && config.HooksAPIKey == "" {
					// Historical FileConfig omitted an empty key. Browser login
					// can still authorize a complete, keyless installation.
					var document map[string]json.RawMessage
					if json.Unmarshal(content, &document) != nil {
						return false
					}
					delete(document, "hooks_api_key")
					content, err = json.Marshal(document)
					if err != nil {
						return false
					}
				}
			} else {
				content = []byte(scriptReplacements.Replace(string(content)))
			}
			expected[strings.ReplaceAll(name, "synthetic-example-observability", roots[0])] = content
		}
		if matchingHistoricalHooksArtifacts(files, expected, roots) {
			return true
		}
	}
	return false
}

// flatHooksArtifacts proves the exact two-platform renderer shipped at
// 02712dc3df. Unlike later layouts it has no org pin: callers must additionally
// validate the baked credential and destination against authoritative rows.
const flatFixtureAnnotation = " # brand-ok: literal historical fixture 02712dc3df"

type flatHooksArtifacts struct {
	orgName, key, project, server, digest string
}

var flatHooksKey = regexp.MustCompile(`(?m)^  -H "Gram-Key: ([A-Za-z0-9_.-]+)" \\$`)
var flatHooksProject = regexp.MustCompile(`(?m)^  -H "Gram-Project: ([A-Za-z0-9_-]+)" \\$`)
var flatHooksServer = regexp.MustCompile(`(?m)^  "([A-Za-z0-9:/._-]+)/rpc/hooks\.claude"$`)

func completeFlatHooksArtifacts(files map[string][]byte, orgName string) (flatHooksArtifacts, bool) {
	var proof flatHooksArtifacts
	proof.orgName = orgName
	if orgName == "" {
		return proof, false
	}
	slug := conv.ToSlug(orgName) + "-observability"
	sender := string(files[slug+"/hook.sh"])
	extract := func(re *regexp.Regexp) string {
		matches := re.FindAllStringSubmatch(sender, -1)
		if len(matches) != 1 {
			return ""
		}
		return matches[0][1]
	}
	proof.key, proof.project, proof.server = extract(flatHooksKey), extract(flatHooksProject), extract(flatHooksServer)
	// The shipped publish flow always supplied a project slug. Unattributed
	// download variants with no project header are deliberately not admitted.
	if proof.key == "" || proof.project == "" || proof.server == "" {
		return proof, false
	}
	jsonText := func(s string) string { b, _ := json.Marshal(s); return string(b[1 : len(b)-1]) }
	metadata := strings.NewReplacer("Synthetic Example", jsonText(orgName), "synthetic-example-observability", slug)
	prefix := proof.key
	if len(prefix) > 12 {
		prefix = prefix[:12]
	}
	scripts := strings.NewReplacer("synthetic-hooks-key", proof.key, "synthetic-ho", prefix, "synthetic-project", proof.project, "https://hooks.example.invalid", proof.server)
	expected := map[string][]byte{}
	const base = "testdata/legacy_hooks_prebootstrap/flat/"
	err := fs.WalkDir(preBootstrapHooksReference, strings.TrimSuffix(base, "/"), func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		b, err := preBootstrapHooksReference.ReadFile(name)
		if err != nil {
			return fmt.Errorf("read flat historical reference: %w", err)
		}
		b = bytes.ReplaceAll(b, []byte(flatFixtureAnnotation), nil)
		relative := strings.ReplaceAll(strings.TrimPrefix(name, base), "synthetic-example-observability", slug)
		if strings.HasSuffix(relative, ".json") {
			b = []byte(metadata.Replace(string(b)))
		} else {
			b = []byte(scripts.Replace(string(b)))
		}
		expected[relative] = b
		return nil
	})
	if err != nil || !matchingHistoricalHooksArtifacts(files, expected, []string{slug, slug + "-cursor"}) {
		return proof, false
	}
	// Bind runtime bytes to the authoritative validation recorded in the snapshot.
	// A second repository read cannot substitute a different historical key or
	// destination between reconciliation and carry.
	encoded, err := json.Marshal(expected)
	if err != nil {
		return proof, false
	}
	sum := sha256.Sum256(encoded)
	proof.digest = hex.EncodeToString(sum[:])
	return proof, true
}

func completeRecordedFlatHooksArtifacts(files map[string][]byte, snapshot []byte, orgName string) bool {
	var recorded struct {
		Digest string `json:"flat_hooks_artifact_hash"`
	}
	proof, ok := completeFlatHooksArtifacts(files, orgName)
	return ok && json.Unmarshal(snapshot, &recorded) == nil && recorded.Digest != "" && recorded.Digest == proof.digest
}

func matchingHistoricalHooksArtifacts(files, expected map[string][]byte, roots []string) bool {
	for name, want := range expected {
		got, ok := files[name]
		if !ok {
			return false
		}
		if path.Ext(name) == ".json" {
			var a, b any
			if json.Unmarshal(got, &a) != nil || json.Unmarshal(want, &b) != nil {
				return false
			}
			normalizedA, errA := json.Marshal(a)
			normalizedB, errB := json.Marshal(b)
			if errA != nil || errB != nil || !bytes.Equal(normalizedA, normalizedB) {
				return false
			}
		} else if !bytes.Equal(got, want) {
			return false
		}
	}
	// No undeclared runtime, bootstrap, metadata, or executable may hide in a
	// proved platform subtree. Unrelated marketplace/MCP files remain allowed.
	for name := range files {
		for _, root := range roots {
			if strings.HasPrefix(name, root+"/") {
				if _, ok := expected[name]; !ok {
					return false
				}
			}
		}
	}
	return true
}
