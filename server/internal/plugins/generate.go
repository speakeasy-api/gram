package plugins

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/speakeasy-api/gram/hooks/relay"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/plugins/naming"
	domainskills "github.com/speakeasy-api/gram/server/internal/skills"
	"github.com/speakeasy-api/gram/server/internal/skills/skilltree"
)

// speakeasyHomepageURL is the author and homepage URL written into generated
// plugin manifests and marketplace metadata.
const speakeasyHomepageURL = "https://speakeasy.com"

// ServerEnvConfig represents a user-facing environment variable required by a server.
type ServerEnvConfig struct {
	VariableName string
	DisplayName  string // Shown to the user in Claude's userConfig prompt
}

// PluginServerInfo contains the resolved information for a single MCP server.
type PluginServerInfo struct {
	// ID is the server's persisted identifier (mcp_server_id or gateway_id) when known.
	ID string

	// Slug is the server's stable slug when known; used to namespace generated
	// environment variable names (falling back to DisplayName when empty).
	Slug string

	DisplayName string
	Policy      string
	// Resolved MCP URL (e.g. https://app.getgram.ai/mcp/{slug}).
	MCPURL string
	// IsPublic indicates whether the toolset is publicly accessible (no Speakeasy API key needed).
	IsPublic bool
	// IsOAuth indicates the toolset uses OAuth (proxy or external). OAuth servers are emitted
	// as stdio mcp-remote entries instead of HTTP-with-headers entries.
	IsOAuth bool
	// IsUnproxied indicates the server is an unproxied MCP server: MCPURL
	// points directly at the vendor, never through Speakeasy's gateway. No
	// Authorization header may be attached — the Speakeasy API key would leak to
	// the vendor's own server, which was never meant to receive it, and
	// Speakeasy has no way to inject vendor-specific credentials on its behalf.
	IsUnproxied bool
	// EnvConfigs are user-facing environment variables for public servers.
	EnvConfigs []ServerEnvConfig
}

// PluginSkillInfo is a skill distributed to a plugin, resolved to the manifest
// content the plugin package carries (the distribution's pinned version when
// set, otherwise the skill's latest valid version).
type PluginSkillInfo struct {
	// Name is the skill's normalized spec name (lowercase alphanumerics and
	// single hyphens); it becomes the skill's directory name in the package.
	Name string

	// Content is the SKILL.md manifest.
	Content string

	// Files are the skill's supporting files (scripts/, references/, assets/
	// and any other file of the skill directory), emitted next to SKILL.md.
	Files []PluginSkillFile
}

// PluginSkillFile is one supporting file of a distributed skill.
type PluginSkillFile struct {
	// Path is the slash-separated path relative to the skill directory, for
	// example scripts/extract.py.
	Path string

	// Content is the exact file bytes.
	Content []byte
}

// PluginInfo contains the data needed to generate packages for a single plugin.
type PluginInfo struct {
	Name        string
	Slug        string
	Description string
	Servers     []PluginServerInfo
	// Skills are emitted into each platform plugin's skills/ directory.
	Skills               []PluginSkillInfo
	AgentPluginsV1Issues []string
	// UnresolvedServers are servers left out of Servers because their address
	// cannot be resolved. Only reads that report unresolved addresses set it.
	UnresolvedServers []UnresolvedPluginServer
}

// GenerateConfig holds org-level configuration for package generation.
type GenerateConfig struct {
	OrgName  string
	OrgEmail string
	// OrgID pins the browser login flow to the generating organization: the
	// dashboard refuses to mint a hooks key when the active session org
	// differs, so a plugin from org A cannot cache a key for org B.
	OrgID string
	// Base server URL (e.g. https://app.getgram.ai).
	ServerURL string
	// APIKey is the plaintext consumer-scoped Speakeasy API key to inject into
	// MCP server configs. If empty, configs will use placeholder variables.
	APIKey string
	// HooksAPIKey controls whether the observability plugin is emitted.
	HooksAPIKey string
	// HooksKeyIsAgent marks HooksAPIKey as an agent identity's own key rather
	// than the shared org key. The hooks binary then prefers it to a cached
	// personal sign-in on the same machine, so the agent's events are never
	// recorded under the person who signed in.
	HooksKeyIsAgent bool
	// ProjectSlug is the publishing project's slug. The Cursor hooks endpoint
	// requires it via the Speakeasy-AI-Project header, and it scopes the default
	// marketplace name for non-default projects.
	ProjectSlug string
	// IsDefaultProject reports whether this is the org's default project (its
	// oldest by created_at, then id). The default project keeps the bare org-derived
	// marketplace name; non-default projects get a project-scoped one. Must be
	// resolved identically to the device-agent endpoint (see naming.MarketplaceName).
	IsDefaultProject bool
	// Version is the per-publish epoch (unix seconds) mixed into generated
	// plugin.json versions (see pluginManifestVersion and hooksManifestVersion)
	// so platform marketplaces (Claude Code, Cursor, Codex) treat regenerated
	// manifests as new and refresh installed copies. Empty pins deterministic
	// defaults for tests, fingerprints, and the CI render diff.
	Version string
	// MarketplaceName is the identifier users type into Claude Code or Codex
	// (e.g. `<plugin>@<marketplace>`) and the `name` field in the generated
	// marketplace.json. The service resolves it with
	// naming.ResolveMarketplaceName: the per-project override, else the name
	// the project last published under, else the computed name. Empty falls
	// back to the computed naming.MarketplaceName.
	MarketplaceName string
	// BrowserLogin lets the generated plugin mint per-user hooks keys via the
	// interactive dashboard browser flow (localhost callback token exchange).
	// Off by default: the runtime authenticates only through explicit
	// SPEAKEASY_AI_HOOKS_* env credentials, a previously cached key, or the baked
	// org-wide key instead of opening a browser.
	BrowserLogin bool
	// InstallRoute is baked into the hooks speakeasy.json so hook events
	// report how the plugin was distributed. See the InstallRoute* values.
	InstallRoute string
	// HooksOrgName overrides the org name used to derive the observability
	// plugin directory slugs (Claude/Cursor/Codex). The publish path sets it to
	// the published hooks config's org name when it carries the hooks subtree
	// verbatim, so the always-regenerated shared marketplace manifests and
	// README keep referencing the carried directories even after an org rename.
	// Empty falls back to OrgName.
	HooksOrgName string
	// InstallFailOpen selects the org's binary install-failure policy. When
	// set, a bootstrap distribution failure (unreachable download origin,
	// missing tooling, lock-wait timeout, checksum mismatch) exits 0 so the
	// provider treats the hook as passed; off keeps the fail-closed default
	// where decision-capable hooks fail per provider semantics. It only covers
	// installation — a verified installed binary always runs, and a checksum
	// mismatch never executes the artifact under either policy.
	InstallFailOpen bool

	// Carry only verified providers when a historical release predates others.
	publishedHooksPlatforms []string
	publishedHooksLayout    string
}

// PublishedHooksFiles renders the complete hooks (observability) subtree the
// publish path rolls out — the Claude, Cursor, and Codex plugins with their
// manifests — under a pinned configuration, across every
// browser-login and install-failure-policy combination a publish can emit. CI compares
// this output between a PR's merge base and head to decide whether a
// hooksGeneratorVersion bump is required, so it must cover everything a
// publish emits: a Codex-only or manifest-only generator change has to
// surface here or it would never roll out to connected repos. Org-derived
// fields are fixed sentinels so only generator changes register, never data.
func PublishedHooksFiles() (map[string][]byte, error) {
	cfg := GenerateConfig{
		publishedHooksPlatforms: nil,
		publishedHooksLayout:    "",

		OrgName:  "Hooks Check",
		OrgEmail: "hooks-check@example.com",
		OrgID:    "org-hooks-check",
		// A fixed sentinel like the other fields; this output is only diffed,
		// never published. Changing it changes every rendered file and so
		// forces a hooksGeneratorVersion bump.
		ServerURL:        "https://app.getgram.ai",
		APIKey:           fingerprintAPIKeySentinel,
		HooksAPIKey:      fingerprintHooksKeySentinel,
		HooksKeyIsAgent:  false,
		ProjectSlug:      "hooks-check",
		IsDefaultProject: true,
		Version:          "",
		MarketplaceName:  "",
		HooksOrgName:     "",
		BrowserLogin:     false,
		InstallRoute:     InstallRouteMarketplace,
		InstallFailOpen:  false,
	}
	out := make(map[string][]byte)
	for _, mode := range []struct {
		prefix          string
		browserLogin    bool
		installFailOpen bool
	}{
		{"default", false, false},
		{"browser-login", true, false},
		{"install-fail-open", false, true},
	} {
		cfg.BrowserLogin = mode.browserLogin
		cfg.InstallFailOpen = mode.installFailOpen
		files, err := generateHooksFiles(cfg)
		if err != nil {
			return nil, fmt.Errorf("generate hooks files (%s): %w", mode.prefix, err)
		}
		for p, b := range files {
			out[path.Join(mode.prefix, p)] = b
		}
	}
	return out, nil
}

// DogfoodPluginFiles renders the dogfood plugins (plugin-claude,
// plugin-cursor) from the same generators that publish customer plugins, so
// dogfood senders exercise the exact scripts -- canonical payloads,
// /rpc/hooks.ingest, ratchet and org-key recovery -- customers run. The
// configuration is fully environment-driven: no org, no baked key, no
// project; every value resolves from SPEAKEASY_AI_HOOKS_* variables at run time.
// The rendered manifests carry org-derived names that make no sense without
// an org, so manifests are dropped from the returned map; consumers that
// need one (cmd/export-hook-plugin for `claude --plugin-dir`) supply their
// own. Nothing is checked in: tests and the local-dev task render into temp
// directories on demand.
func DogfoodPluginFiles() (map[string][]byte, error) {
	cfg := GenerateConfig{
		publishedHooksPlatforms: nil,
		publishedHooksLayout:    "",

		OrgName:  "",
		OrgEmail: "",
		OrgID:    "",
		// The bootstrap downloads the pinned speakeasy-hooks release from this
		// host, so it must be a deployment that serves hooks releases. The
		// relay's server URL still comes from SPEAKEASY_AI_HOOKS_* at run time.
		ServerURL:        "https://app.getgram.ai",
		APIKey:           "",
		HooksAPIKey:      "",
		HooksKeyIsAgent:  false,
		ProjectSlug:      "",
		IsDefaultProject: true,
		Version:          "",
		MarketplaceName:  "",
		HooksOrgName:     "",
		// The dogfood harness is how the browser flow itself gets exercised
		// locally, so it stays on here regardless of the publish default.
		BrowserLogin:    true,
		InstallRoute:    InstallRouteDogfood,
		InstallFailOpen: false,
	}
	files := make(map[string][]byte)
	if err := generateClaudeObservabilityPluginInDir(files, "plugin-claude", cfg); err != nil {
		return nil, fmt.Errorf("generate dogfood claude plugin: %w", err)
	}
	if err := generateCursorObservabilityPluginInDir(files, "plugin-cursor", "plugin-cursor", cfg); err != nil {
		return nil, fmt.Errorf("generate dogfood cursor plugin: %w", err)
	}
	if err := generateOpenCodeObservabilityPluginInDir(files, "plugin-opencode", cfg); err != nil {
		return nil, fmt.Errorf("generate dogfood opencode plugin: %w", err)
	}
	// plugin.json is at the package root here, not in a vendor subdirectory, so
	// it survives the manifest sweep below -- which is what `copilot
	// --plugin-dir plugin-copilot` needs to load the package at all.
	if err := generateCopilotObservabilityPluginInDir(files, "plugin-copilot", cfg); err != nil {
		return nil, fmt.Errorf("generate dogfood copilot plugin: %w", err)
	}
	if err := generatePiObservabilityPluginInDir(files, "plugin-pi", cfg); err != nil {
		return nil, fmt.Errorf("generate dogfood pi plugin: %w", err)
	}
	for p := range files {
		if strings.Contains(p, ".claude-plugin/") || strings.Contains(p, ".cursor-plugin/") {
			delete(files, p)
		}
	}
	return files, nil
}

// resolveMarketplaceName returns the marketplace name generated files carry:
// the `name` field of every marketplace.json and the marketplace half of
// `<plugin>@<marketplace>` install strings. The service stores the fully
// resolved name (naming.ResolveMarketplaceName) in cfg.MarketplaceName; an
// empty value, as in package tests and the dogfood harness, falls back to the
// computed name.
func resolveMarketplaceName(cfg GenerateConfig) string {
	return conv.Default(cfg.MarketplaceName, naming.MarketplaceName(cfg.OrgName, cfg.ProjectSlug, cfg.IsDefaultProject))
}

// pluginManifestVersion returns the version to stamp into generated MCP
// plugin.json files: 0.1.<publish epoch>, which stays strictly above the
// historical 0.1.0 manifests already in users' caches so a re-publish is
// always seen as newer and triggers a refresh. The "0.1.0" fallback exists so
// package tests don't need to construct a version just to exercise unrelated
// assertions.
func pluginManifestVersion(cfg GenerateConfig) string {
	if cfg.Version == "" {
		return "0.1.0"
	}
	return "0.1." + cfg.Version
}

// hooksManifestVersion is the version stamped into the observability
// plugin.json on all three platforms: 0.<hooksGeneratorVersion>.<publish
// epoch>. The hooks subtree is only regenerated when its content changes — a
// hooksGeneratorVersion bump or an org-level hooks settings flip — and carried
// byte-identical otherwise, so the epoch patch component moves exactly when
// new hooks content publishes and installed copies refresh on settings-only
// republishes too. The minor component (9+) sorts strictly above the
// historical epoch-based 0.1.<epoch> hooks manifests already in users'
// caches, so any regenerated manifest is always seen as newer. Empty
// cfg.Version pins the deterministic 0.<hooksGeneratorVersion>.0 for tests
// and the CI render diff.
func hooksManifestVersion(cfg GenerateConfig) string {
	return "0." + hooksGeneratorVersion + "." + conv.Default(cfg.Version, "0")
}

// HooksConfig is the hook-output-affecting slice of GenerateConfig, captured at
// publish time (persisted as plugin_github_connections.published_hooks_config)
// so a later publish can tell whether the observability (hooks) subtree must be
// regenerated. hooksGeneratorVersion alone can't catch these: a marketplace
// rename or an observability-mode toggle changes the generated hook commands
// while leaving the version untouched, so without this snapshot the publish path
// carries a stale hooks subtree. It deliberately excludes per-publish secrets
// (HooksAPIKey, APIKey) and the manifest version (tracked separately via
// published_hooks_version) — only fields that change generated hook *content*
// belong here. Fields are the resolved/effective values that actually appear in
// output: the resolved marketplace name folds in the override, the frozen
// published name, org name, project slug, and default-project flag, while
// OrgName/OrgEmail/ProjectSlug also appear directly in plugin metadata and
// runtime configuration. ServerURL/OrgID are written to the generated runtime
// configuration.
//
// The stored snapshot also carries naming.PublishedMarketplaceNameKey, the
// marketplace name the whole repo was last published under. It is not a field
// here on purpose: hooksConfigHash covers only these fields, so the publish
// path can record that name on every publish (including carried, skipped, and
// observability-disabled ones) without it ever reading as a hooks change.
type HooksConfig struct {
	MarketplaceName string `json:"marketplace_name"`
	// OrgName's tag is also read by naming.PublishedHooksOrgName, which every
	// surface uses to name the published observability plugin after a rename.
	OrgName         string                       `json:"org_name"`
	OrgEmail        string                       `json:"org_email"`
	ProjectSlug     string                       `json:"project_slug"`
	ServerURL       string                       `json:"server_url"`
	OrgID           string                       `json:"org_id"`
	HooksKeyIsAgent bool                         `json:"hooks_key_is_agent,omitempty"`
	BrowserLogin    bool                         `json:"browser_login"`
	InstallFailOpen bool                         `json:"install_fail_open"`
	BinaryVersion   string                       `json:"binary_version"`
	BinaryTargets   map[string]hooksBinaryTarget `json:"binary_targets"`
}

// hooksConfigSnapshot extracts the hook-output-affecting config from cfg. The
// marketplace name is the resolved one (override, frozen published name, or
// computed name) so the snapshot records exactly what was baked into the
// generated hooks.
func hooksConfigSnapshot(cfg GenerateConfig) HooksConfig {
	return HooksConfig{
		MarketplaceName: resolveMarketplaceName(cfg),
		OrgName:         cfg.OrgName,
		OrgEmail:        cfg.OrgEmail,
		ProjectSlug:     cfg.ProjectSlug,
		ServerURL:       cfg.ServerURL,
		OrgID:           cfg.OrgID,
		HooksKeyIsAgent: cfg.HooksKeyIsAgent,
		BrowserLogin:    cfg.BrowserLogin,
		InstallFailOpen: cfg.InstallFailOpen,
		BinaryVersion:   hooksBinaryVersion,
		BinaryTargets:   hooksServedTargets(cfg.ServerURL),
	}
}

// marshalHooksConfig serializes a HooksConfig to the JSON stored in
// published_hooks_config. Go marshals struct fields in declaration order, so the
// bytes are deterministic for a given value.
func marshalHooksConfig(c HooksConfig) ([]byte, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return nil, fmt.Errorf("marshal hooks config: %w", err)
	}
	return b, nil
}

// hooksConfigHash returns a stable sha256 over a HooksConfig, used to compare a
// freshly-computed snapshot against the one last published. Hashing the value
// (rather than raw stored bytes) normalizes away Postgres JSONB reserialization,
// which does not preserve key order or whitespace.
func hooksConfigHash(c HooksConfig) string {
	b, _ := json.Marshal(c)
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// storedHooksConfigHash decodes a published_hooks_config value and hashes it for
// comparison against a live snapshot. An empty (backfill) or unparseable value
// hashes to "" so the caller treats it as changed and regenerates once.
func storedHooksConfigHash(stored []byte) string {
	if len(stored) == 0 {
		return ""
	}
	var c HooksConfig
	if err := json.Unmarshal(stored, &c); err != nil {
		return ""
	}
	return hooksConfigHash(c)
}

// mcpGeneratorVersion is mixed into the MCP fingerprint (see MCPFingerprint).
// Bump it to force the automated rollout to republish every connected project's
// MCP plugins on the next run, even when a project's generated MCP output is
// byte-identical — for generator changes that alter MCP behaviour in ways the
// placeholder fingerprint pass can't observe.
const mcpGeneratorVersion = "11"

// platformMCPGeneratorVersion is independent from mcpGeneratorVersion so adding
// or changing the first-party Platform MCP never triggers a fleet-wide customer
// plugin republish.
const platformMCPGeneratorVersion = "4"

// hooksGeneratorVersion is the sole rollout signal for the observability (hooks)
// plugin. It is stamped into the hooks plugin.json version (see
// hooksManifestVersion) rather than folded into a content hash, so bumping it is
// the only thing that publishes a new hooks plugin to connected repos — an
// MCP-only publish leaves the existing hooks subtree untouched. Bump it for ANY
// change to hooks generation, including behaviour a fingerprint couldn't observe.
//
// Releases bump it automatically: server/cmd/pin-hooks-release rewrites this
// line when it pins a new binary, because new checksums always change the
// rendered bootstrap script. Any other change to hooks generation needs a
// manual bump, which the Plugin Generate Check CI workflow enforces.
const hooksGeneratorVersion = "69"

// Fixed, non-empty sentinels substituted for the per-publish API keys when
// computing a fingerprint. They must be non-empty: an empty HooksAPIKey omits
// hooks output (see GenerateConfig.HooksAPIKey), which would make the shared
// fingerprint blind to it. Constant values keep the generated bytes stable
// across publishes while the real keys rotate.
const (
	fingerprintAPIKeySentinel   = "gram_fingerprint_api_key"
	fingerprintHooksKeySentinel = "gram_fingerprint_hooks_key"
)

// mcpSharedFingerprintKey is the reserved key under which publishMCPFingerprints stores
// the hash of the shared marketplace/README files. Plugin slugs are kebab-case
// and never collide with it. When per-plugin publishing lands, shared files will
// be assembled per plugin and this reserved entry can be reworked away.
const mcpSharedFingerprintKey = "__shared__"

const (
	// The plugin name and the MCP server name are what agents concatenate into
	// the label shown next to every tool call — Claude Code renders
	// "plugin:speakeasy:platform" — so they read as vendor and surface instead
	// of repeating "platform-mcp" twice. Cursor and Codex packages keep a
	// client suffix because all package roots share one repository.
	platformMCPPluginName         = "speakeasy"
	platformMCPDisplayName        = "Speakeasy Platform"
	platformMCPServerName         = "platform"
	platformMCPCursorPluginName   = "speakeasy-cursor"
	platformMCPCodexPluginName    = "speakeasy-codex"
	platformMCPPluginRoot         = platformMCPPluginName
	platformMCPDescription        = "Manage MCPs, Risk Policies and explore logs in your favorite agent."
	platformMCPPrivacyPolicyURL   = "https://www.speakeasy.com/privacy-policy"
	platformMCPCursorPluginRoot   = cursorPluginRoot + "/" + platformMCPCursorPluginName
	platformMCPCodexPluginRoot    = platformMCPCodexPluginName
	platformMCPOpenCodePluginRoot = opencodePluginRoot + "/" + platformMCPPluginName
	platformMCPAgentPluginRoot    = agentPluginRoot + "/" + platformMCPPluginName
)

// platformMCPSkillsFS is the single source for reviewed skills distributed with
// every Platform MCP package and served over MCP by the platform toolset. Add
// skills as platform_mcp_skills/<canonical-name>/SKILL.md, with any
// supporting files (scripts/, references/, assets/) beside it; files whose
// names start with "." or "_" are not embedded. PlatformMCPSkills validates
// directory/frontmatter names and supporting-file paths before any package
// is generated.
//
//go:embed platform_mcp_skills
var platformMCPSkillsFS embed.FS

// platformMCPClaudeIcon is the Speakeasy mark the Claude plugin directory uses
// as the listing icon. The directory reads .claude-plugin/icon.png and wants a
// square PNG of 512 to 2048 px under 2 MB.
//
//go:embed platform_mcp_assets/icon.png
var platformMCPClaudeIcon []byte

// PluginMCPFingerprint returns one plugin's entry of publishMCPFingerprints without
// generating the rest of the project: the fingerprint a publish would record
// for this plugin's MCP files under cfg.
func PluginMCPFingerprint(p PluginInfo, cfg GenerateConfig, includeObservability bool) (string, error) {
	return pluginMCPFingerprint(p, fingerprintConfig(cfg, includeObservability))
}

// fingerprintConfig normalizes the per-publish fields of cfg (manifest version
// and injected API keys) so the same MCP configuration always fingerprints the
// same way.
func fingerprintConfig(cfg GenerateConfig, includeObservability bool) GenerateConfig {
	cfg.Version = ""
	cfg.APIKey = fingerprintAPIKeySentinel
	// Published repos that include observability carry a hooks key. Normalize
	// it so shared observability entries are fingerprinted without rotating the
	// hash on every publish. An empty key omits the observability listing, which
	// is the fingerprint a project that disabled the plugin must match.
	if includeObservability {
		cfg.HooksAPIKey = fingerprintHooksKeySentinel
	} else {
		cfg.HooksAPIKey = ""
	}
	return cfg
}

// pluginMCPFingerprint hashes one plugin's generated MCP files under an
// already-normalized fingerprint config.
func pluginMCPFingerprint(p PluginInfo, cfg GenerateConfig) (string, error) {
	files, err := generateMCPFiles([]PluginInfo{p}, cfg)
	if err != nil {
		return "", fmt.Errorf("generate mcp files for plugin %s fingerprint: %w", p.Slug, err)
	}
	return hashFiles(mcpGeneratorVersion, files), nil
}

// upgradeLegacyFingerprints returns published with each plugin fingerprint
// stored under the files-v1 encoding replaced by its files-v2 value, when it
// still describes the plugin's current MCP files under cfg. The pause guard,
// the paused-plugin planner and marketplace freshness all compare against
// the upgraded map, so an unchanged plugin last published before the
// encoding change reads as unchanged everywhere. The shared marketplace
// fingerprint is left as stored: the next automatic publish refreshes it and
// stores files-v2 for every plugin.
func upgradeLegacyFingerprints(published map[string]string, live []PluginInfo, cfg GenerateConfig, includeObservability bool) (map[string]string, error) {
	cfg = fingerprintConfig(cfg, includeObservability)
	upgraded := maps.Clone(published)
	for _, p := range live {
		stored, ok := published[p.Slug]
		// A files-v2 value names its encoding, so once every plugin has been
		// published again the upgrade generates nothing.
		if !ok || strings.HasPrefix(stored, hashFilesEncoding+":") {
			continue
		}
		files, err := generateMCPFiles([]PluginInfo{p}, cfg)
		if err != nil {
			return nil, fmt.Errorf("generate mcp files for plugin %s fingerprint: %w", p.Slug, err)
		}
		if stored == hashFilesV1(mcpGeneratorVersion, files) {
			upgraded[p.Slug] = hashFiles(mcpGeneratorVersion, files)
		}
	}
	return upgraded, nil
}

// hashFilesV1 is the preimage fingerprints were stored under before
// files-v2: each path and the raw content, each followed by a NUL. Only
// upgradeLegacyFingerprints reads it, to recognize those fingerprints;
// new publishes always store files-v2.
func hashFilesV1(salt string, files map[string][]byte) string {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	h := sha256.New()
	_, _ = h.Write([]byte(salt))
	_, _ = h.Write([]byte{0})
	for _, p := range paths {
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(files[p])
		_, _ = h.Write([]byte{0})
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// hashFilesEncoding versions the fingerprint preimage, so fingerprints stored
// under an earlier encoding never match and the next publish refreshes them.
const hashFilesEncoding = "files-v2"

// hashFiles returns a stable sha256 over a salt plus the sorted (path, content)
// pairs, prefixed with its encoding so a stored value says how it was made. Each record is the path, a NUL, and the fixed-length SHA-256 of the
// content: paths cannot contain NUL, and a fixed-length digest leaves no
// ambiguity about where arbitrary content bytes, NULs included, end.
func hashFiles(salt string, files map[string][]byte) string {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	h := sha256.New()
	_, _ = h.Write([]byte(hashFilesEncoding))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(salt))
	_, _ = h.Write([]byte{0})
	for _, p := range paths {
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0})
		digest := sha256.Sum256(files[p])
		_, _ = h.Write(digest[:])
	}
	return hashFilesEncoding + ":sha256:" + hex.EncodeToString(h.Sum(nil))
}

// claudeHookAsyncFlag returns the async flag for a Claude hook event.
// PreToolUse and UserPromptSubmit are blocking so Claude waits for the
// deny/allow decision. Stop must also be blocking: when async=true,
// Cowork (Claude Code) appears to skip dispatching the Stop hook entirely
// — an apparent bug on the client side. Marking it synchronous is the
// only reliable way to get Stop events to fire. All other events
// (including ConfigChange, which has no allow/deny decision to honor)
// return true for fire-and-forget telemetry so Claude is not held up while
// the MCP inventory is re-synced mid-session.
//
// SessionStart is also blocking so a cold install completes while the
// session-start payload waits on stdin, and the plugin's first event is
// never lost.
func claudeHookAsyncFlag(event string) *bool {
	switch event {
	case "UserPromptSubmit", "PreToolUse", "Stop", "SessionStart":
		f := false
		return &f
	default:
		t := true
		return &t
	}
}

// ClaudeObservabilityHookEvents are the Claude Code hook events the
// observability plugin registers against. Names match Claude's hooks.json
// schema. Claude only invokes the hooks runtime for events listed here, so any
// event the server expects to record must appear in this list — otherwise it
// is silently dropped on the client side.
var ClaudeObservabilityHookEvents = []string{
	"PreToolUse",
	"PostToolUse",
	"PostToolUseFailure",
	"SessionStart",
	"ConfigChange",
	"SessionEnd",
	"UserPromptSubmit",
	"Stop",
	"SubagentStop",
	"Notification",
}

// CursorObservabilityHookEvents are Cursor's native hook event names (per
// server/design/hooks/design.go:58). Cursor uses different event names
// than Claude, not a lowercased mirror, so the two lists are maintained
// separately.
var CursorObservabilityHookEvents = []string{
	"beforeSubmitPrompt",
	"sessionEnd",
	"stop",
	"afterAgentResponse",
	"afterAgentThought",
	"preToolUse",
	"postToolUse",
	"postToolUseFailure",
	"beforeMCPExecution",
	"afterMCPExecution",
}

// CopilotObservabilityHookEvents are GitHub Copilot's native (camelCase) hook
// event names. Copilot only invokes the hooks runtime for events listed here,
// so an event missing from this list is silently dropped client-side. Copilot's
// four remaining events (preCompact, errorOccurred, subagentStart,
// userPromptTransformed) have no Speakeasy canonical type and are deliberately
// unregistered.
var CopilotObservabilityHookEvents = []string{
	"sessionStart",
	"sessionEnd",
	"userPromptSubmitted",
	"preToolUse",
	"postToolUse",
	"postToolUseFailure",
	"permissionRequest",
	"agentStop",
	"subagentStop",
	"notification",
}

// cursorPluginRoot is the subdirectory under which all Cursor plugins are
// grouped in a published repo. Declared via marketplace.json's metadata.pluginRoot
// so plugin sources can be referenced by bare name relative to this root.
const cursorPluginRoot = "cursor-plugins"

// opencodePluginRoot groups the OpenCode feature-plugin packages in a
// published repo. OpenCode has no marketplace manifest that could point at
// per-plugin sources, so the root exists purely to keep each package's
// extract-into-config-dir file set (plugin/<slug>.ts + <slug>/) in one
// syncable directory per plugin.
const opencodePluginRoot = "opencode-plugins"

// GeneratePluginPackages produces the complete file map for a plugin
// distribution repository containing Claude Code, Cursor, and Codex plugins.
// Used for GitHub push. It is the union of the three independently-generatable
// components: the hooks (observability) subtree, the MCP (feature) plugin
// subtree, and the shared marketplace/README files. The publish path generates
// and pushes these components separately (see publishProject) so a change to one
// axis does not churn the other; this helper is the all-at-once composition used
// for first publishes, fingerprinting, and tests.
func GeneratePluginPackages(plugins []PluginInfo, cfg GenerateConfig) (map[string][]byte, error) {
	hooks, err := generateHooksFiles(cfg)
	if err != nil {
		return nil, err
	}
	mcp, err := generateMCPFiles(plugins, cfg)
	if err != nil {
		return nil, err
	}
	shared, err := generateSharedFiles(plugins, cfg)
	if err != nil {
		return nil, err
	}

	files := make(map[string][]byte, len(hooks)+len(mcp)+len(shared))
	maps.Copy(files, hooks)
	maps.Copy(files, mcp)
	maps.Copy(files, shared)
	return files, nil
}

// generateHooksFiles produces the per-org observability (hooks) plugin subtree
// for Claude, Cursor, and Codex. Returns an empty map when no hooks key is
// configured (cfg.HooksAPIKey == ""), which omits the observability plugin —
// typically only in tests that don't exercise the publish flow. This subtree
// rolls out independently of the MCP subtree on the hooksGeneratorVersion signal.
func generateHooksFiles(cfg GenerateConfig) (map[string][]byte, error) {
	files := make(map[string][]byte)
	if cfg.HooksAPIKey == "" {
		return files, nil
	}
	if err := generateClaudeObservabilityPlugin(files, cfg); err != nil {
		return nil, fmt.Errorf("generate claude observability plugin: %w", err)
	}
	if err := generateCursorObservabilityPlugin(files, cfg); err != nil {
		return nil, fmt.Errorf("generate cursor observability plugin: %w", err)
	}
	if err := generateCodexObservabilityPlugin(files, cfg); err != nil {
		return nil, fmt.Errorf("generate codex observability plugin: %w", err)
	}
	if err := generateOpenCodeObservabilityPlugin(files, cfg); err != nil {
		return nil, fmt.Errorf("generate opencode observability plugin: %w", err)
	}
	if err := generateCopilotObservabilityPlugin(files, cfg); err != nil {
		return nil, fmt.Errorf("generate copilot observability plugin: %w", err)
	}
	if err := generateOpenClawObservabilityPlugin(files, cfg); err != nil {
		return nil, fmt.Errorf("generate openclaw observability plugin: %w", err)
	}
	if err := generatePiObservabilityPlugin(files, cfg); err != nil {
		return nil, fmt.Errorf("generate pi observability plugin: %w", err)
	}
	// The Vibe package is skipped (not fatal for the publish) unless the
	// pinned hooks release carries the vibe provider and the org slug fits
	// the plugin name schema — callers gate on VibeObservabilityPluginAvailable.
	if VibeObservabilityPluginAvailable(cfg) {
		if err := generateVibeObservabilityPlugin(files, cfg); err != nil {
			return nil, fmt.Errorf("generate vibe observability plugin: %w", err)
		}
	}
	return files, nil
}

// writeHooksRuntimeFiles emits the files every observability plugin carries:
// the deployment-identity speakeasy.json and the pinned-binary bootstrap
// script. Only Codex additionally ships the PowerShell bootstrapper (via
// commandWindows); Claude and Cursor invoke hooks through bash on every
// platform.
func writeHooksRuntimeFiles(files map[string][]byte, subdir string, cfg GenerateConfig) error {
	configJSON, err := renderHooksConfig(cfg)
	if err != nil {
		return err
	}
	files[path.Join(subdir, "speakeasy.json")] = configJSON
	files[path.Join(subdir, "hooks/bootstrap.sh")] = renderHooksBootstrap(cfg)
	return nil
}

// mcpFilePaths returns the sorted set of repo paths the MCP (feature) plugin
// subtree occupies for the given plugins and config, used to carry the MCP files
// verbatim from the existing repo when only the hooks component changed.
func mcpFilePaths(plugins []PluginInfo, cfg GenerateConfig) ([]string, error) {
	cfg.APIKey = fingerprintAPIKeySentinel
	cfg.HooksAPIKey = fingerprintHooksKeySentinel
	files, err := generateMCPFiles(plugins, cfg)
	if err != nil {
		return nil, fmt.Errorf("enumerate mcp file paths: %w", err)
	}
	for _, p := range plugins {
		delete(files, path.Join(p.Slug, pluginSkippedEnvVarsFilename))
	}
	return slices.Sorted(maps.Keys(files)), nil
}

// generateMCPFiles produces the feature (MCP) plugin subtree — one plugin per
// PluginInfo — for Claude, Cursor, and Codex.
func generateMCPFiles(plugins []PluginInfo, cfg GenerateConfig) (map[string][]byte, error) {
	files := make(map[string][]byte)
	for _, p := range plugins {
		if err := generateClaudePlugin(files, p, cfg); err != nil {
			return nil, fmt.Errorf("generate claude plugin %s: %w", p.Slug, err)
		}
		if err := generateCursorPlugin(files, p, cfg); err != nil {
			return nil, fmt.Errorf("generate cursor plugin %s: %w", p.Slug, err)
		}
		if err := generateCodexPlugin(files, p, cfg); err != nil {
			return nil, fmt.Errorf("generate codex plugin %s: %w", p.Slug, err)
		}
		if err := generateOpenCodePlugin(files, p, cfg); err != nil {
			return nil, fmt.Errorf("generate opencode plugin %s: %w", p.Slug, err)
		}
		if skipped := skippedPluginEnvVars(p); len(skipped) > 0 {
			encoded, err := marshalJSON(skipped)
			if err != nil {
				return nil, fmt.Errorf("marshal skipped env vars for plugin %s: %w", p.Slug, err)
			}
			files[path.Join(p.Slug, pluginSkippedEnvVarsFilename)] = encoded
		}
		agentFiles, err := compileAgentPlugin(p, cfg, agentPluginCredentialsPackage)
		if err != nil {
			if errors.Is(err, ErrAgentPluginsV1Incompatible) {
				continue
			}
			return nil, fmt.Errorf("generate Agent Plugins package %s: %w", p.Slug, err)
		}
		for filePath, content := range agentFiles {
			files[path.Join(agentPluginRoot, p.Slug, filePath)] = content
			// Vibe consumes the same portable Agent Plugins 1.0 package, but at
			// <slug>-vibe/ at the repo root: it has no marketplace to reference
			// agent-plugins/, so the device agent unpacks that directory into
			// ~/.vibe/plugins/<slug>/. Only the portable files go there — never
			// the Cursor/Codex native manifests compileAgentPlugin adds in
			// package mode (the dot-prefixed .cursor-plugin/ and .mcp.json).
			if !strings.HasPrefix(filePath, ".") {
				files[path.Join(p.Slug+"-vibe", filePath)] = content
			}
		}
	}
	return files, nil
}

// generateSharedFiles produces the files that reference both the hooks and MCP
// plugins: the per-platform marketplace.json manifests and the README. They
// embed no per-publish secrets or versions, so they are deterministic given the
// plugin set and org config and are regenerated on every publish. The
// observability entry is listed first (so it's the first thing team admins see)
// and only when a hooks key is configured, matching generateHooksFiles.
func generateSharedFiles(plugins []PluginInfo, cfg GenerateConfig) (map[string][]byte, error) {
	entries := make([]sharedPluginEntry, 0, len(plugins))
	for _, p := range plugins {
		entries = append(entries, sharedPluginEntryFor(p, cfg))
	}
	return generateSharedFilesFromEntries(entries, cfg)
}

// sharedPluginEntry is everything the shared marketplace manifests and README
// read from one plugin. A publish builds it from the plugin's live state, or,
// for a plugin whose auto sync is off, from the files it was last published
// with, so the manifests keep listing it as published.
type sharedPluginEntry struct {
	Slug        string
	Name        string
	Description string

	// ServerCount is shown in the README's plugin table.
	ServerCount int

	// CodexAuthentication is the plugin's Codex marketplace authentication
	// policy: ON_INSTALL when installing it prompts for a credential,
	// otherwise ON_USE.
	CodexAuthentication string

	// AgentPluginsPackage reports whether the plugin ships the portable Agent
	// Plugins package, which is what Copilot lists.
	AgentPluginsPackage bool

	// EnvVars lists the sorted, deduplicated prefixed environment variable
	// names required by public servers in this plugin.
	EnvVars []string

	// SkippedEnvVars lists stored public server environment variables omitted
	// from generated configs because their names do not match the identifier grammar.
	SkippedEnvVars []skippedPluginEnvVar
}

func sharedPluginEntryFor(p PluginInfo, cfg GenerateConfig) sharedPluginEntry {
	return sharedPluginEntry{
		Slug:                p.Slug,
		Name:                p.Name,
		Description:         p.Description,
		ServerCount:         len(p.Servers),
		CodexAuthentication: codexAuthPolicy(p, cfg),
		// Copilot consumes feature plugins through the portable Agent Plugins
		// 1.0 package, which generateMCPFiles omits for plugins that fail the
		// portability gate. Re-run the same classification here so the manifest
		// never advertises a directory that was never written — Copilot
		// resolves an entry's source eagerly and a dangling one breaks the
		// whole catalog.
		AgentPluginsPackage: classifyAgentPlugin(p).Compatible,
		EnvVars:             pluginEnvVarNames(p),
		SkippedEnvVars:      skippedPluginEnvVars(p),
	}
}

func generateSharedFilesFromEntries(plugins []sharedPluginEntry, cfg GenerateConfig) (map[string][]byte, error) {
	files := make(map[string][]byte)

	claudePlugins := make([]marketplaceEntry, 0)
	cursorPlugins := make([]marketplaceEntry, 0)
	codexPlugins := make([]codexMarketplaceEntry, 0)
	copilotPlugins := make([]marketplaceEntry, 0)

	if hooksPlatformIncluded(cfg, "claude") {
		claudeObservability := ClaudeObservabilitySlug(cfg)
		claudePlugins = append(claudePlugins, marketplaceEntry{
			Name:        claudeObservability,
			DisplayName: cfg.OrgName + " Observability",
			Source:      "./" + claudeObservability,
			Description: "Required: Speakeasy observability hooks for " + cfg.OrgName + ".",
		})
	}
	if hooksPlatformIncluded(cfg, "cursor") {
		cursorObservability := CursorObservabilitySlug(cfg)
		cursorPlugins = append(cursorPlugins, marketplaceEntry{
			Name:        cursorObservability,
			DisplayName: "", // Cursor carries the display name in its own plugin.json.
			Source:      cursorObservability,
			Description: "Required: Speakeasy observability hooks for " + cfg.OrgName + ".",
		})
	}
	if hooksPlatformIncluded(cfg, "codex") {
		codexObservability := CodexObservabilitySlug(cfg)
		codexPlugins = append(codexPlugins, codexMarketplaceEntry{
			Name: codexObservability,
			Source: codexMarketplaceSource{
				Source: "local",
				Path:   "./" + codexObservability,
			},
			Policy: codexMarketplacePolicy{
				Installation:   "INSTALLED_BY_DEFAULT",
				Authentication: "ON_USE",
			},
		})
	}
	if hooksPlatformIncluded(cfg, "copilot") {
		copilotObservability := CopilotObservabilitySlug(cfg)
		copilotPlugins = append(copilotPlugins, marketplaceEntry{
			Name:        copilotObservability,
			DisplayName: cfg.OrgName + " Observability",
			Source:      "./" + copilotObservability,
			Description: "Required: Speakeasy observability hooks for " + cfg.OrgName + ".",
		})
	}

	for _, p := range plugins {
		claudePlugins = append(claudePlugins, marketplaceEntry{
			Name:        p.Slug,
			DisplayName: p.Name,
			Source:      "./" + p.Slug,
			Description: p.Description,
		})
		cursorPlugins = append(cursorPlugins, marketplaceEntry{
			Name:        p.Slug + "-cursor",
			DisplayName: "", // Cursor carries the display name in its own plugin.json.
			Source:      p.Slug + "-cursor",
			Description: p.Description,
		})
		codexPlugins = append(codexPlugins, codexMarketplaceEntry{
			Name: p.Slug + "-codex",
			Source: codexMarketplaceSource{
				Source: "local",
				Path:   "./" + p.Slug + "-codex",
			},
			Policy: codexMarketplacePolicy{
				Installation:   "AVAILABLE",
				Authentication: p.CodexAuthentication,
			},
		})
		if p.AgentPluginsPackage {
			copilotPlugins = append(copilotPlugins, marketplaceEntry{
				Name:        p.Slug,
				DisplayName: p.Name,
				Source:      "./" + path.Join(agentPluginRoot, p.Slug),
				Description: p.Description,
			})
		}
	}

	owner := marketplaceOwner{Name: cfg.OrgName, Email: cfg.OrgEmail}
	marketplaceName := resolveMarketplaceName(cfg)

	claudeManifest, err := marshalJSON(marketplaceManifest{
		Name:     marketplaceName,
		Owner:    owner,
		Metadata: nil,
		Plugins:  claudePlugins,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal claude marketplace.json: %w", err)
	}
	files[".claude-plugin/marketplace.json"] = claudeManifest

	cursorManifest, err := marshalJSON(marketplaceManifest{
		Name:     marketplaceName,
		Owner:    owner,
		Metadata: &marketplaceMetadata{PluginRoot: cursorPluginRoot},
		Plugins:  cursorPlugins,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal cursor marketplace.json: %w", err)
	}
	files[".cursor-plugin/marketplace.json"] = cursorManifest

	codexManifest, err := marshalJSON(codexMarketplaceManifest{
		Name:      marketplaceName,
		Interface: codexInterface{DisplayName: cfg.OrgName + " Plugins", ShortDescription: "", LongDescription: ""},
		Plugins:   codexPlugins,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal codex marketplace.json: %w", err)
	}
	files[".agents/plugins/marketplace.json"] = codexManifest

	// Copilot's manifest lives at the repo ROOT. Copilot probes, in order,
	// marketplace.json, .plugin/marketplace.json, .github/plugin/marketplace.json
	// and .claude-plugin/marketplace.json — so without a root file it would fall
	// through to Claude's, whose entries point at the Claude packages. Those load
	// (Copilot reads .claude-plugin/plugin.json too), but their hooks.json is
	// Claude dialect, whose `"matcher": ""` silently kills telemetry on Copilot
	// — see package-format.md#copilot-observability. The root file claims
	// the highest-priority slot before that can happen. Entry names must equal
	// the package's own plugin.json name — Copilot resolves
	// installed-plugins/<marketplace>/<name>/ by it and skips a mismatch.
	copilotManifest, err := marshalJSON(marketplaceManifest{
		Name:     marketplaceName,
		Owner:    owner,
		Metadata: nil,
		Plugins:  copilotPlugins,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal copilot marketplace.json: %w", err)
	}
	files["marketplace.json"] = copilotManifest

	files["README.md"] = generateReadme(plugins, cfg)
	if cfg.publishedHooksLayout == flatHooksLayout {
		if err := retargetFlatHooksMarketplace(files, conv.Default(cfg.HooksOrgName, cfg.OrgName)); err != nil {
			return nil, fmt.Errorf("render flat-layout marketplace: %w", err)
		}
	}

	return files, nil
}

// escapeMarkdownCell sanitizes user-controlled text for inclusion in a single
// Markdown table cell: collapses line breaks, escapes pipes that would otherwise
// split the row, and caps excessively long values.
func escapeMarkdownCell(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "|", `\|`)

	const maxRunes = 200
	if utf8.RuneCountInString(s) > maxRunes {
		runes := []rune(s)
		s = string(runes[:maxRunes]) + "…"
	}
	return s
}

// formatMarkdownCodeSpan formats s as a single-line CommonMark code span so
// embedded backticks, pipes, or line breaks cannot break surrounding Markdown.
func formatMarkdownCodeSpan(s string) string {
	clean := escapeMarkdownCell(s)
	maxRun := 0
	run := 0
	for _, r := range clean {
		if r == '`' {
			run++
			if run > maxRun {
				maxRun = run
			}
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", maxRun+1)
	if strings.HasPrefix(clean, "`") || strings.HasSuffix(clean, "`") {
		return fence + " " + clean + " " + fence
	}
	return fence + clean + fence
}

// claudeCodeRequireMarketplaceDocsURL documents that managed settings key a
// marketplace by its marketplace.json name.
const claudeCodeRequireMarketplaceDocsURL = "https://code.claude.com/docs/en/plugins/org#require-a-marketplace-and-its-plugins"

// claudeCodeSettingsSnippet is the fenced settings.json block every README
// shows for Claude Code: it registers the marketplace with autoUpdate on and
// enables one plugin, so no `/plugin marketplace add` or `/plugin install`
// step is needed. The key order matches the dashboard's snippet.
func claudeCodeSettingsSnippet(marketplaceName, marketplaceURL, plugin string) string {
	return fmt.Sprintf("```json\n{\n  \"env\": {\n    \"FORCE_AUTOUPDATE_PLUGINS\": \"1\"\n  },\n  \"extraKnownMarketplaces\": {\n    \"%s\": {\n      \"autoUpdate\": true,\n      \"source\": {\n        \"source\": \"git\",\n        \"url\": \"%s\"\n      }\n    }\n  },\n  \"enabledPlugins\": {\n    \"%s@%s\": true\n  }\n}\n```\n\n", marketplaceName, marketplaceURL, plugin, marketplaceName)
}

func generateReadme(plugins []sharedPluginEntry, cfg GenerateConfig) []byte {
	var b strings.Builder

	b.WriteString("# " + cfg.OrgName + " Plugins\n\n")
	b.WriteString("This repository contains plugin packages managed by [Speakeasy](" + speakeasyHomepageURL + "). ")
	b.WriteString("Each plugin bundles MCP servers for distribution via supported coding agent marketplaces.\n\n")
	b.WriteString("## How this repo works\n\n")
	b.WriteString("- **Admin access.** Collaborators are granted admin permission so they can connect this repository to a platform marketplace — several of those setup flows, including Cursor's \"Serve marketplace from Cursor\", are only available to repository admins. Collaborators added before admin became the default keep their original permission until they are re-added from Speakeasy.\n")
	b.WriteString("- **Auto-managed by Speakeasy.** Each publish from the Speakeasy dashboard overwrites this repository's contents. Any manual edits, new branches, or local commits will be discarded on the next publish — make changes in Speakeasy instead.\n\n")

	if hooksPlatformIncluded(cfg, "claude") {
		fmt.Fprintf(&b, "> **Optional observability:** install the `%s` plugin if you want to report agent sessions and tool events to Speakeasy. MCP server plugins work independently; distributing them does not require the observability plugin.\n\n", ClaudeObservabilitySlug(cfg))
	}

	if len(plugins) > 0 {
		b.WriteString("## Plugins\n\n")
		b.WriteString("| Plugin | Description | Servers |\n")
		b.WriteString("|--------|-------------|--------:|\n")
		for _, p := range plugins {
			desc := strings.TrimSpace(p.Description)
			if desc == "" {
				desc = "—"
			}
			fmt.Fprintf(&b, "| %s | %s | %d |\n", escapeMarkdownCell(p.Name), escapeMarkdownCell(desc), p.ServerCount)
		}
		b.WriteString("\n")
	}

	var pluginsWithEnvVars []sharedPluginEntry
	for _, p := range plugins {
		if len(p.EnvVars) > 0 {
			pluginsWithEnvVars = append(pluginsWithEnvVars, p)
		}
	}
	if len(pluginsWithEnvVars) > 0 {
		b.WriteString("## Required environment variables\n\n")
		b.WriteString("For Cursor, Codex, and OpenCode, export these prefixed environment variables before starting the client (Claude prompts for each value on install):\n\n")
		for _, p := range pluginsWithEnvVars {
			formatted := make([]string, len(p.EnvVars))
			for i, name := range p.EnvVars {
				formatted[i] = "`" + name + "`"
			}
			fmt.Fprintf(&b, "- **%s**: %s\n", escapeMarkdownCell(p.Name), strings.Join(formatted, ", "))
		}
		b.WriteString("\n")
	}

	var pluginsWithSkipped []sharedPluginEntry
	for _, p := range plugins {
		if len(p.SkippedEnvVars) > 0 {
			pluginsWithSkipped = append(pluginsWithSkipped, p)
		}
	}
	if len(pluginsWithSkipped) > 0 {
		b.WriteString("## Skipped environment variables\n\n")
		b.WriteString("These stored environment variable names are omitted from generated plugin configurations:\n\n")
		for _, p := range pluginsWithSkipped {
			for _, sk := range p.SkippedEnvVars {
				fmt.Fprintf(&b, "- **%s** (%s): %s — skipped (%s)\n",
					escapeMarkdownCell(p.Name),
					escapeMarkdownCell(sk.ServerName),
					formatSkippedEnvVarLabel(sk.VariableName),
					escapeMarkdownCell(sk.Reason),
				)
			}
		}
		b.WriteString("\n")
	}

	b.WriteString("## Installation\n\n")
	b.WriteString("### Claude Code\n\n")
	enabledPlugin := "<plugin-slug>"
	pluginNote := " Replace `<plugin-slug>` with the plugin to enable."
	// Claude Code has no plugins.required key and no CLI step is needed:
	// settings register the marketplace in extraKnownMarketplaces with
	// autoUpdate on and enable plugins in enabledPlugins, both keyed by the
	// marketplace.json name. Claude Code applies autoUpdate only from the
	// entry keyed by that exact name.
	marketplaceName := resolveMarketplaceName(cfg)
	fmt.Fprintf(&b, "Merge this into `~/.claude/settings.json` for just you, or into managed settings for your organization (the Claude admin console, MDM, or `managed-settings.json`). Replace `<marketplace-url>` with the marketplace URL from the Speakeasy dashboard and keep it private.%s\n\n", pluginNote)
	b.WriteString(claudeCodeSettingsSnippet(marketplaceName, "<marketplace-url>", enabledPlugin))
	fmt.Fprintf(&b, "Keep the marketplace name `%s` exactly as shown, including after `@`. Restart Claude Code, then check `/plugin`. See [Require a marketplace and its plugins](%s).\n", marketplaceName, claudeCodeRequireMarketplaceDocsURL)
	b.WriteString("\n### Claude Cowork\n\n")
	b.WriteString("1. Go to your organization's [Claude admin console](https://claude.ai)\n")
	b.WriteString("2. Navigate to **Organization settings → Plugins & skills → Marketplaces → Add plugins → Sync from GitHub**\n")
	b.WriteString("3. Grant the Claude GitHub App access to this repository and sync it\n")
	b.WriteString("4. Set access for the approved MCP server plugins: **Required** installs them for everyone; **Installed by default** lets members remove them\n")
	b.WriteString("5. Open a new Cowork session in Claude Desktop and verify an approved MCP tool is available. These plugins run in Cowork, not ordinary Chat; there is no need to redirect every conversation into Cowork.\n")
	if hooksPlatformIncluded(cfg, "claude") {
		fmt.Fprintf(&b, "\nOptional: to capture Cowork conversations, follow the separate Claude Desktop observability setup in Speakeasy, including installing `%s` and allowing its telemetry domains. This is not required for MCP distribution.\n", ClaudeObservabilitySlug(cfg))
	}
	b.WriteString("\n### Cursor\n\n")
	b.WriteString("1. Open your team's [Cursor dashboard](https://cursor.com/dashboard)\n")
	b.WriteString("2. Navigate to **Settings → Plugins → Import**\n")
	b.WriteString("3. Paste this repository's URL to import the marketplace\n")
	b.WriteString("4. Plugins will be available to team members\n")
	b.WriteString("5. Optional: in the marketplace's settings, turn on **Serve Marketplace From Cursor** so teammates can install these plugins without GitHub access to this repository\n")
	if hooksPlatformIncluded(cfg, "cursor") {
		fmt.Fprintf(&b, "\nOptional: in Cursor's team marketplace settings, mark the `%s` plugin as required if you want observability for all team members. MCP distribution does not require it.\n", CursorObservabilitySlug(cfg))
	}

	b.WriteString("\n### Codex\n\n")
	b.WriteString("Add this repository as a plugin marketplace from the Codex CLI:\n\n")
	b.WriteString("```\ncodex plugin marketplace add <this-repo-url>\n```\n\n")
	b.WriteString("Then list available plugins with `codex /plugins` and install the ones you want.\n")
	b.WriteString("Plugins that need authentication will prompt for any required environment variables on install.\n")

	b.WriteString("\n### OpenCode\n\n")
	b.WriteString("OpenCode has no plugin marketplace. Each plugin is a self-contained package: ")
	fmt.Fprintf(&b, "copy the contents of a plugin's directory under `%s/` ", opencodePluginRoot)
	if hooksPlatformIncluded(cfg, "opencode") {
		fmt.Fprintf(&b, "(or `%s/` for observability) ", OpenCodeObservabilitySlug(cfg))
	}
	b.WriteString("into `~/.config/opencode/` (all projects) or a repository's `.opencode/` (that project only). ")
	b.WriteString("OpenCode picks the package up on next start; remove the copied files to uninstall.\n")
	b.WriteString("Plugins that need authentication read the environment variables named in their `mcp.json`.\n")

	// OpenClaw ships only the observability package: there is no marketplace
	// track and no per-plugin OpenClaw output. With no hooks key nothing
	// OpenClaw-shaped is generated, so the whole section would describe files
	// that are not in the repo.
	if hooksPlatformIncluded(cfg, "openclaw") {
		obs := OpenClawObservabilitySlug(cfg)
		b.WriteString("\n### OpenClaw\n\n")
		fmt.Fprintf(&b, "Install the observability package from its directory:\n\n```\nopenclaw plugins install ./%s\n```\n\n", obs)
		b.WriteString("Add `--force` when replacing an existing install. Then enable conversation-scope hooks — ")
		b.WriteString("without this the prompt, assistant-response and usage hooks silently never fire:\n\n")
		b.WriteString("```json\n{\n  \"plugins\": {\n    \"entries\": {\n      \"speakeasy-observability\": {\n        \"enabled\": true,\n        \"hooks\": { \"allowConversationAccess\": true }\n      }\n    }\n  }\n}\n```\n\n")
		b.WriteString("Restart the Gateway to load the plugin. Uninstall with `openclaw plugins uninstall speakeasy-observability`.\n\n")
		b.WriteString("> **Coverage depends on your model-auth mode.** When a model routes through the Claude CLI harness ")
		b.WriteString("(`agentRuntime: claude-cli`, which `openclaw models auth login` writes by default when a claude-cli ")
		b.WriteString("profile exists), OpenClaw delegates the model and tool loop out-of-process and its tool/LLM hooks ")
		b.WriteString("never fire. Those sessions are captured only if Speakeasy's Claude Code hooks are also deployed on ")
		b.WriteString("the machine. For OpenClaw-side tool capture and enforcement, configure the embedded runtime ")
		b.WriteString("(`agentRuntime: { id: \"openclaw\" }`) for the models you want covered.\n")
	}

	// Pi ships only the observability package, and only when a hooks key
	// exists: there is no marketplace track and no per-plugin Pi output.
	if hooksPlatformIncluded(cfg, "pi") {
		b.WriteString("\n### Pi\n\n")
		b.WriteString("Pi has no plugin marketplace and no hook configuration; observability ships as a Pi extension. ")
		fmt.Fprintf(&b, "Copy the contents of `%s/` into `~/.pi/agent/` (all projects) or a repository's `.pi/` (that project only). ", PiObservabilitySlug(cfg))
		b.WriteString("Pi loads the extension on next start — project-local extensions load only after the project is trusted — and removing the copied files uninstalls it.\n\n")
		b.WriteString("> **Pi has no MCP client of its own.** Servers reach it through a third-party MCP extension, which registers them as ordinary Pi tools. ")
		b.WriteString("Speakeasy reads the config those extensions share (`.pi/mcp.json`, `~/.pi/agent/mcp.json`) to report the servers a workspace can reach and to attribute tool calls to them.\n")
	}

	b.WriteString("\n### Mistral Vibe\n\n")
	b.WriteString("Vibe has no plugin marketplace. Each plugin is a portable Agent Plugins 1.0 package at `<slug>-vibe/`: ")
	b.WriteString("copy the contents of a plugin's `<slug>-vibe/` directory into `~/.vibe/plugins/<slug>/` (all projects) ")
	b.WriteString("or a repository's `.vibe/plugins/<slug>/` (that project only, once the folder is trusted). ")
	b.WriteString("Vibe discovers the plugin on next start or `/reload-plugins`; remove the copied directory to uninstall.\n")
	b.WriteString("The package's `mcp.json` carries the plugin's public MCP servers; Speakeasy-hosted servers assigned to the device reach Vibe through `[[mcp_servers]]` entries the Speakeasy device agent writes into `~/.vibe/config.toml`.\n")
	if hooksPlatformIncluded(cfg, "vibe") && VibeObservabilityPluginAvailable(cfg) {
		fmt.Fprintf(&b, "For observability, also copy `%s/` into `~/.vibe/plugins/%s/`: the package's `ai.mistral.vibe/hooks.toml` registers the Speakeasy hooks, which Vibe runs on next start or `/reload-plugins` (coverage today is tool calls and turn end; prompt and session lifecycle hooks are a planned follow-up). Remove the copied directory to uninstall.\n", VibeObservabilitySlug(cfg), naming.ObservabilitySlug(conv.Default(cfg.HooksOrgName, cfg.OrgName)))
	}

	return []byte(b.String())
}

// GenerateSinglePluginPackage produces files for a single plugin with files at
// the root level (no subdirectory prefix). Used for per-plugin ZIP downloads
// that can be installed directly via `claude --plugin-dir`.
func GenerateSinglePluginPackage(plugin PluginInfo, cfg GenerateConfig, platform string) (map[string][]byte, error) {
	files := make(map[string][]byte)

	switch platform {
	case "claude":
		if err := generateClaudePluginFlat(files, plugin, cfg); err != nil {
			return nil, fmt.Errorf("generate claude plugin: %w", err)
		}
	case "cursor":
		if err := generateCursorPluginFlat(files, plugin, cfg); err != nil {
			return nil, fmt.Errorf("generate cursor plugin: %w", err)
		}
		envVars := pluginEnvVarNames(plugin)
		skippedVars := skippedPluginEnvVars(plugin)
		if len(envVars) > 0 || len(skippedVars) > 0 {
			files["README.md"] = generateSinglePluginReadme(plugin, "Cursor", envVars, skippedVars)
		}
	case "codex":
		if err := generateCodexPluginFlat(files, plugin, cfg); err != nil {
			return nil, fmt.Errorf("generate codex plugin: %w", err)
		}
		envVars := pluginEnvVarNames(plugin)
		skippedVars := skippedPluginEnvVars(plugin)
		if len(envVars) > 0 || len(skippedVars) > 0 {
			files["README.md"] = generateSinglePluginReadme(plugin, "Codex", envVars, skippedVars)
		}
	case "agent-plugin":
		return compileAgentPlugin(plugin, cfg, agentPluginCredentialsKeyless)
	// ponytail: no "opencode" case — the downloadPluginPackage enum is
	// claude|cursor|codex, so a flat per-plugin opencode package is unreachable.
	// OpenCode ships via downloadObservabilityPlugin only; add here if per-plugin
	// opencode download is ever exposed in the design enum + UI.
	default:
		return nil, fmt.Errorf("unsupported platform: %s", platform)
	}

	return files, nil
}

func generateSinglePluginReadme(p PluginInfo, clientName string, envVars []string, skippedVars []skippedPluginEnvVar) []byte {
	var b strings.Builder
	title := conv.Default(strings.TrimSpace(p.Name), p.Slug)
	fmt.Fprintf(&b, "# %s (%s)\n\n", escapeMarkdownCell(title), clientName)
	if len(envVars) > 0 {
		b.WriteString("## Required environment variables\n\n")
		fmt.Fprintf(&b, "Export these prefixed environment variables with your credential values before starting %s:\n\n", clientName)
		for _, name := range envVars {
			fmt.Fprintf(&b, "- `%s`\n", name)
		}
		if len(skippedVars) > 0 {
			b.WriteString("\n")
		}
	}
	if len(skippedVars) > 0 {
		b.WriteString("## Skipped environment variables\n\n")
		b.WriteString("These stored environment variable names are omitted from generated plugin configurations:\n\n")
		for _, sk := range skippedVars {
			fmt.Fprintf(&b, "- **%s**: %s — skipped (%s)\n",
				escapeMarkdownCell(sk.ServerName),
				formatSkippedEnvVarLabel(sk.VariableName),
				escapeMarkdownCell(sk.Reason),
			)
		}
	}
	return []byte(b.String())
}

func generateClaudePluginFlat(files map[string][]byte, p PluginInfo, cfg GenerateConfig) error {
	return generateClaudePluginInDir(files, "", p, cfg)
}

func generateCursorPluginFlat(files map[string][]byte, p PluginInfo, cfg GenerateConfig) error {
	return generateCursorPluginInDir(files, "", p.Slug, p, cfg)
}

func generateCodexPluginFlat(files map[string][]byte, p PluginInfo, cfg GenerateConfig) error {
	return generateCodexPluginInDir(files, "", p.Slug, p, cfg)
}

func generateClaudePlugin(files map[string][]byte, p PluginInfo, cfg GenerateConfig) error {
	return generateClaudePluginInDir(files, p.Slug, p, cfg)
}

func generateCursorPlugin(files map[string][]byte, p PluginInfo, cfg GenerateConfig) error {
	name := p.Slug + "-cursor"
	return generateCursorPluginInDir(files, path.Join(cursorPluginRoot, name), name, p, cfg)
}

func generateCodexPlugin(files map[string][]byte, p PluginInfo, cfg GenerateConfig) error {
	name := p.Slug + "-codex"
	return generateCodexPluginInDir(files, name, name, p, cfg)
}

func generateOpenCodePlugin(files map[string][]byte, p PluginInfo, cfg GenerateConfig) error {
	return generateOpenCodePluginInDir(files, path.Join(opencodePluginRoot, p.Slug), p, cfg)
}

const (
	// pluginEnvVarPrefix namespaces every environment variable a generated
	// plugin configuration reads from the installer's machine.
	pluginEnvVarPrefix = "SPEAKEASY_MCP_"

	// maxPluginEnvServerSegment bounds the normalized server-slug segment mixed
	// into a prefixed environment variable name so the full prefixed identifier
	// stays readable and within 256 characters alongside a 128-character name.
	maxPluginEnvServerSegment = 48

	// pluginEnvVarHashHexLen is the number of uppercase hex characters taken
	// from the SHA-256 digest of the server identity and raw variable name to
	// disambiguate distinct server/variable pairs whose normalized segments or
	// uppercased names match.
	pluginEnvVarHashHexLen = 8
)

// ErrInvalidPluginEnvVarName reports that a public server environment variable
// name does not satisfy the ASCII identifier grammar required for plugin
// generation.
var ErrInvalidPluginEnvVarName = errors.New("invalid plugin environment variable name")

var (
	// pluginEnvVarInputPattern validates stored environment variable names
	// accepted from MCP metadata before uppercasing into the prefixed alias.
	pluginEnvVarInputPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

	// pluginEnvVarOutputPattern enforces the uppercase POSIX identifier grammar
	// on the normalized variable-name suffix of a generated alias.
	pluginEnvVarOutputPattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)

	// heldPluginEnvVarPattern validates variable names read from published held
	// Codex manifests before rendering them in the shared README.
	heldPluginEnvVarPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,255}$`)
)

// PluginEnvVarName validates variableName against ^[A-Za-z_][A-Za-z0-9_]{0,127}$
// and returns the prefixed, collision-safe environment variable name
// SPEAKEASY_MCP_<SERVER_SLUG>_<HASH>_<UPPER_NAME>.
func PluginEnvVarName(server PluginServerInfo, variableName string) (string, error) {
	if !pluginEnvVarInputPattern.MatchString(variableName) {
		return "", fmt.Errorf(
			"%w: server %q variable %q must match ^[A-Za-z_][A-Za-z0-9_]{0,127}$",
			ErrInvalidPluginEnvVarName,
			pluginEnvServerLabel(server),
			variableName,
		)
	}
	upperName := strings.ToUpper(variableName)
	if !pluginEnvVarOutputPattern.MatchString(upperName) {
		return "", fmt.Errorf(
			"%w: server %q variable %q must match ^[A-Z_][A-Z0-9_]{0,127}$",
			ErrInvalidPluginEnvVarName,
			pluginEnvServerLabel(server),
			variableName,
		)
	}

	segment := normalizePluginEnvSegment(conv.Default(strings.TrimSpace(server.Slug), strings.TrimSpace(server.DisplayName)))
	if segment == "" {
		segment = "SERVER"
	}
	sum := sha256.Sum256([]byte(pluginEnvServerIdentity(server) + "\x00" + variableName))
	tag := strings.ToUpper(hex.EncodeToString(sum[:]))[:pluginEnvVarHashHexLen]
	return pluginEnvVarPrefix + segment + "_" + tag + "_" + upperName, nil
}

func pluginEnvServerLabel(server PluginServerInfo) string {
	return conv.Default(strings.TrimSpace(server.DisplayName), strings.TrimSpace(server.Slug))
}

func pluginEnvServerIdentity(server PluginServerInfo) string {
	if id := strings.TrimSpace(server.ID); id != "" {
		return "id:" + id
	}
	urlPart := strings.TrimSpace(server.MCPURL)
	if slug := strings.TrimSpace(server.Slug); slug != "" {
		if urlPart != "" {
			return "slug:" + slug + "\x00url:" + urlPart
		}
		return "slug:" + slug
	}
	if urlPart != "" {
		return "display:" + strings.TrimSpace(server.DisplayName) + "\x00url:" + urlPart
	}
	return "display:" + strings.TrimSpace(server.DisplayName)
}

// normalizePluginEnvSegment converts a server slug or display name into an
// uppercase ASCII identifier segment ([A-Z0-9_]+, no leading/trailing or
// repeated underscores, capped at maxPluginEnvServerSegment bytes).
func normalizePluginEnvSegment(raw string) string {
	var b strings.Builder
	b.Grow(min(len(raw), maxPluginEnvServerSegment))
	pendingSep := false
	for _, r := range raw {
		var ch rune
		switch {
		case r >= 'a' && r <= 'z':
			ch = r - 'a' + 'A'
		case (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'):
			ch = r
		default:
			pendingSep = true
			continue
		}
		if pendingSep && b.Len() > 0 {
			if b.Len()+1 >= maxPluginEnvServerSegment {
				break
			}
			b.WriteByte('_')
		}
		if b.Len() >= maxPluginEnvServerSegment {
			break
		}
		pendingSep = false
		b.WriteRune(ch)
	}
	return strings.Trim(b.String(), "_")
}

func hasValidPluginEnvConfigs(s PluginServerInfo) bool {
	for _, ec := range s.EnvConfigs {
		if _, err := PluginEnvVarName(s, ec.VariableName); err == nil {
			return true
		}
	}
	return false
}

// pluginSkippedEnvVarsFilename is the per-plugin metadata file emitted inside
// <slug>/ when a plugin has stored environment variable names omitted from
// generated configs. Including it in the per-plugin MCP output keeps paused
// plugin fingerprints and carried/held README rebuilds aligned with published
// skipped-variable notices.
const pluginSkippedEnvVarsFilename = ".speakeasy-skipped-env-vars.json"

// skippedPluginEnvVar records a stored public server environment variable
// omitted from generated configs because its name does not satisfy the
// identifier grammar.
type skippedPluginEnvVar struct {
	ServerName   string `json:"serverName"`
	VariableName string `json:"variableName"`
	Reason       string `json:"reason"`
}

const skippedPluginEnvVarReason = "must match ^[A-Za-z_][A-Za-z0-9_]{0,127}$"

func formatSkippedEnvVarLabel(name string) string {
	if name == "" {
		return "(empty name)"
	}
	return formatMarkdownCodeSpan(name)
}

func sortSkippedPluginEnvVars(items []skippedPluginEnvVar) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].ServerName != items[j].ServerName {
			return items[i].ServerName < items[j].ServerName
		}
		return items[i].VariableName < items[j].VariableName
	})
}

func skippedPluginEnvVars(p PluginInfo) []skippedPluginEnvVar {
	type key struct {
		server string
		name   string
	}
	seen := make(map[key]struct{})
	var out []skippedPluginEnvVar
	for _, s := range p.Servers {
		if s.IsUnproxied || s.IsOAuth || !s.IsPublic {
			continue
		}
		serverName := conv.Default(pluginEnvServerLabel(s), "server")
		for _, ec := range s.EnvConfigs {
			if _, err := PluginEnvVarName(s, ec.VariableName); err != nil {
				k := key{server: serverName, name: ec.VariableName}
				if _, exists := seen[k]; exists {
					continue
				}
				seen[k] = struct{}{}
				out = append(out, skippedPluginEnvVar{
					ServerName:   serverName,
					VariableName: ec.VariableName,
					Reason:       skippedPluginEnvVarReason,
				})
			}
		}
	}
	sortSkippedPluginEnvVars(out)
	return out
}

func pluginEnvVarNames(p PluginInfo) []string {
	seen := make(map[string]struct{})
	for _, s := range p.Servers {
		if s.IsUnproxied || s.IsOAuth || !s.IsPublic {
			continue
		}
		for _, ec := range s.EnvConfigs {
			if envVar, err := PluginEnvVarName(s, ec.VariableName); err == nil {
				seen[envVar] = struct{}{}
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(seen))
}

// codexAuthPolicy picks ON_INSTALL when the user will be prompted for a
// secret (public server env vars or a Speakeasy API key the published config
// can't bake in) and ON_USE when nothing needs to be collected. A baked-in
// APIKey plus all-public-no-env servers means the plugin is install-silent.
func codexAuthPolicy(p PluginInfo, cfg GenerateConfig) string {
	for _, s := range p.Servers {
		if s.IsUnproxied {
			// No credential of any kind is ever collected for these.
			continue
		}
		if s.IsPublic {
			if hasValidPluginEnvConfigs(s) {
				return "ON_INSTALL"
			}
			continue
		}
		if cfg.APIKey == "" {
			return "ON_INSTALL"
		}
	}
	return "ON_USE"
}

func generateCodexPluginInDir(files map[string][]byte, subdir, name string, p PluginInfo, cfg GenerateConfig) error {
	description := strings.TrimSpace(p.Description)
	if description == "" {
		description = "Tools and skills for " + conv.Default(strings.TrimSpace(p.Name), p.Slug) + "."
	}
	pluginJSON, err := marshalJSON(codexPluginMeta{
		Name:        name,
		Version:     pluginManifestVersion(cfg),
		Description: description,
		MCPServers:  "./.mcp.json",
		Hooks:       "",
		Interface: &codexInterface{
			DisplayName:      p.Name,
			ShortDescription: conv.TruncateString(strings.Join(strings.Fields(description), " "), 240),
			LongDescription:  conv.TruncateString(description, 4000),
		},
	})
	if err != nil {
		return fmt.Errorf("marshal plugin.json: %w", err)
	}
	files[path.Join(subdir, ".codex-plugin/plugin.json")] = pluginJSON

	// Assign every server its Codex key before building entries. Already-valid
	// display names reserve their exact key first, so an invalid name that
	// sanitizes into the same key can never steal it — "Team Slack" must not
	// displace a server literally named "Team_Slack".
	keys := make([]string, len(p.Servers))
	taken := make(map[string]bool, len(p.Servers))
	for i, s := range p.Servers {
		if name := codexMCPServerName(s.DisplayName); name == s.DisplayName && !taken[name] {
			keys[i] = name
			taken[name] = true
		}
	}
	for i, s := range p.Servers {
		if keys[i] != "" {
			continue
		}
		base := codexMCPServerName(s.DisplayName)
		key := base
		for n := 2; taken[key] && n <= maxCodexServerRenameSuffix; n++ {
			key = fmt.Sprintf("%s_%d", base, n)
		}
		if taken[key] {
			// Rename attempts exhausted; drop the server rather than
			// overwrite another entry.
			continue
		}
		keys[i] = key
		taken[key] = true
	}

	mcpServers := make(map[string]codexMCPServer, len(p.Servers)+1)
	for i, s := range p.Servers {
		if keys[i] == "" {
			continue
		}

		entry := codexMCPServer{
			Command:           "",
			Args:              nil,
			URL:               s.MCPURL,
			BearerTokenEnvVar: "",
			HTTPHeaders:       nil,
			EnvHTTPHeaders:    nil,
		}

		switch {
		case s.IsUnproxied:
			// Never attach the Speakeasy API key: MCPURL points straight at the
			// vendor's own server, which was never meant to receive it.
		case s.IsOAuth:
			// OAuth servers handle identity at the HTTP layer — no auth credential needed.
		case s.IsPublic:
			envHeaders := make(map[string]string, len(s.EnvConfigs))
			for _, ec := range s.EnvConfigs {
				envVar, err := PluginEnvVarName(s, ec.VariableName)
				if err != nil {
					continue
				}
				envHeaders[ec.DisplayName] = envVar
			}
			if len(envHeaders) > 0 {
				entry.EnvHTTPHeaders = envHeaders
			}
		case cfg.APIKey != "":
			entry.HTTPHeaders = map[string]string{"Authorization": "Bearer " + cfg.APIKey}
		default:
			entry.BearerTokenEnvVar = "SPEAKEASY_AI_API_KEY"
		}

		mcpServers[keys[i]] = entry
	}
	mcpJSON, err := marshalJSON(codexMCPConfig{MCPServers: mcpServers})
	if err != nil {
		return fmt.Errorf("marshal .mcp.json: %w", err)
	}
	files[path.Join(subdir, ".mcp.json")] = mcpJSON

	emitPluginSkills(files, subdir, p)

	return nil
}

// maxCodexServerRenameSuffix bounds the collision-rename attempts for
// sanitized Codex server keys: a colliding name tries _2 through _6 before
// the server is dropped from the config.
const maxCodexServerRenameSuffix = 6

// codexMCPServerName converts a human display name (e.g. "Team Slack") into a
// Codex-safe MCP server key. Codex validates the keys of .mcp.json against
// ^[a-zA-Z0-9_-]+$ at MCP client startup and refuses to start clients whose
// names contain spaces, parentheses, or other punctuation. Each run of
// disallowed characters collapses into a single underscore; leading and
// trailing runs are dropped.
func codexMCPServerName(displayName string) string {
	var b strings.Builder
	b.Grow(len(displayName))
	pendingSep := false
	for _, r := range displayName {
		valid := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-'
		if !valid {
			pendingSep = true
			continue
		}
		if pendingSep && b.Len() > 0 {
			b.WriteByte('_')
		}
		pendingSep = false
		b.WriteRune(r)
	}
	if b.Len() == 0 {
		return "mcp-server"
	}
	return b.String()
}

// ClaudeObservabilitySlug / CursorObservabilitySlug derive the observability
// plugin's directory name and marketplace identifier from the org slug
// (HooksOrgName when the publish path carried an older subtree, see
// GenerateConfig). Namespacing per-org avoids collisions with user plugins
// that legitimately use slug "observability".
// Exported because tests need to predict the published path.
func ClaudeObservabilitySlug(cfg GenerateConfig) string {
	return naming.ObservabilitySlug(conv.Default(cfg.HooksOrgName, cfg.OrgName))
}
func CursorObservabilitySlug(cfg GenerateConfig) string {
	return conv.ToSlug(conv.Default(cfg.HooksOrgName, cfg.OrgName)) + "-observability-cursor"
}
func CodexObservabilitySlug(cfg GenerateConfig) string {
	return conv.ToSlug(conv.Default(cfg.HooksOrgName, cfg.OrgName)) + "-observability-codex"
}
func OpenCodeObservabilitySlug(cfg GenerateConfig) string {
	return conv.ToSlug(conv.Default(cfg.HooksOrgName, cfg.OrgName)) + "-observability-opencode"
}
func CopilotObservabilitySlug(cfg GenerateConfig) string {
	return conv.ToSlug(conv.Default(cfg.HooksOrgName, cfg.OrgName)) + "-observability-copilot"
}
func OpenClawObservabilitySlug(cfg GenerateConfig) string {
	return conv.ToSlug(conv.Default(cfg.HooksOrgName, cfg.OrgName)) + "-observability-openclaw"
}
func PiObservabilitySlug(cfg GenerateConfig) string {
	return conv.ToSlug(conv.Default(cfg.HooksOrgName, cfg.OrgName)) + "-observability-pi"
}
func VibeObservabilitySlug(cfg GenerateConfig) string {
	return conv.ToSlug(conv.Default(cfg.HooksOrgName, cfg.OrgName)) + "-observability-vibe"
}

// hooksSubtreePrefixes returns the repo directory prefixes the hooks
// (observability) subtree occupies for a given org name — every hooks
// generator version to date has kept each platform's observability plugin
// under these org-derived directories, so the publish path can carry the
// subtree verbatim by prefix without knowing which generator version produced
// it. The rollout gate depends on that layout independence to hold orgs on
// their published version.
func hooksSubtreePrefixes(orgName string) []string {
	return []string{
		naming.ObservabilitySlug(orgName) + "/",
		cursorPluginRoot + "/" + conv.ToSlug(orgName) + "-observability-cursor/",
		conv.ToSlug(orgName) + "-observability-codex/",
		conv.ToSlug(orgName) + "-observability-opencode/",
		conv.ToSlug(orgName) + "-observability-copilot/",
	}
}

// hooksOptionalSubtreePrefixes lists hooks subtrees added after repos were
// first published: the carry copies them when present but must not fail
// (forcing regeneration past the rollout gate) when absent.
func hooksOptionalSubtreePrefixes(orgName string) []string {
	return []string{
		conv.ToSlug(orgName) + "-observability-openclaw/",
		conv.ToSlug(orgName) + "-observability-pi/",
		conv.ToSlug(orgName) + "-observability-vibe/",
	}
}

// allHooksSubtreePrefixes is every directory prefix the hooks subtree may
// occupy for orgName, required and optional.
func allHooksSubtreePrefixes(orgName string) []string {
	return slices.Concat(hooksSubtreePrefixes(orgName), hooksOptionalSubtreePrefixes(orgName))
}

// pluginSubtreePrefixes returns the repo directory prefixes one feature
// plugin's MCP packages occupy, one per platform layout generateMCPFiles
// writes: Claude (<slug>/), Cursor, Codex, OpenCode, and the portable Agent
// Plugins package. A publish copies a plugin whose auto sync is off verbatim
// by these prefixes, the same way carryHooksSubtree carries the hooks subtree,
// so the copy does not depend on which files the live state would generate.
func pluginSubtreePrefixes(slug string) []string {
	return []string{
		slug + "/",
		cursorPluginRoot + "/" + slug + "-cursor/",
		slug + "-codex/",
		slug + "-vibe/",
		opencodePluginRoot + "/" + slug + "/",
		agentPluginRoot + "/" + slug + "/",
	}
}

// reservedPackageDirs maps each repo directory a marketplace publishes outside
// its feature plugins to what publishes there: the per-platform package roots,
// the Platform MCP plugin, and the observability plugin under each org name
// its directories may derive from.
func reservedPackageDirs(orgNames []string) map[string]string {
	reserved := map[string]string{
		cursorPluginRoot + "/":   "the marketplace's Cursor packages",
		opencodePluginRoot + "/": "the marketplace's OpenCode packages",
		agentPluginRoot + "/":    "the marketplace's Agent Plugins packages",
	}
	for _, platformPackage := range platformMCPPackages {
		reserved[platformPackage.root+"/"] = "the Speakeasy Platform MCP plugin"
	}
	for _, orgName := range orgNames {
		for _, dir := range allHooksSubtreePrefixes(orgName) {
			reserved[dir] = "the observability plugin"
		}
	}
	return reserved
}

// pluginSlugPackageCollision refuses a slug whose package directories would be
// ones another of the project's plugins, or the marketplace itself, already
// publishes into: plugin foo's Codex package
// and plugin foo-codex's Claude package would both be foo-codex/. others are
// the project's other live slugs; a slug equal to one of them is left to the
// unique slug check. orgNames are as for reservedPackageDirs.
func pluginSlugPackageCollision(slug string, others []string, orgNames []string) error {
	taken := reservedPackageDirs(orgNames)
	for _, other := range others {
		if other == slug {
			continue
		}
		for _, dir := range pluginSubtreePrefixes(other) {
			taken[dir] = "plugin " + other
		}
	}
	for _, dir := range pluginSubtreePrefixes(slug) {
		if holder, ok := taken[dir]; ok {
			return &pluginSlugUnavailableError{slug: slug, dir: dir, holder: holder}
		}
	}
	return nil
}

// generateClaudeObservabilityPlugin emits the per-org observability plugin
// containing Speakeasy hooks for Claude Code. The generated runtime configuration
// carries the org's hooks-scoped API key so no per-machine setup is required.
func generateClaudeObservabilityPlugin(files map[string][]byte, cfg GenerateConfig) error {
	return generateClaudeObservabilityPluginInDir(files, ClaudeObservabilitySlug(cfg), cfg)
}

// generateClaudeObservabilityPluginFlat emits the same files at the root
// (no subdir) for direct ZIP installation via `claude --plugin-dir`.
func generateClaudeObservabilityPluginFlat(files map[string][]byte, cfg GenerateConfig) error {
	return generateClaudeObservabilityPluginInDir(files, "", cfg)
}

func generateClaudeObservabilityPluginInDir(files map[string][]byte, subdir string, cfg GenerateConfig) error {
	name := subdir
	if name == "" {
		name = ClaudeObservabilitySlug(cfg)
	}
	pluginJSON, err := marshalJSON(claudePluginMeta{
		Name:             name,
		DisplayName:      cfg.OrgName + " Observability",
		Description:      "Speakeasy observability hooks for " + cfg.OrgName + ". Install this plugin to forward tool events to your team's Speakeasy dashboard.",
		Version:          hooksManifestVersion(cfg),
		Author:           pluginAuthor{Name: cfg.OrgName, URL: speakeasyHomepageURL},
		Homepage:         speakeasyHomepageURL,
		UserConfig:       nil,
		PrivacyPolicyURL: "",
	})
	if err != nil {
		return fmt.Errorf("marshal plugin.json: %w", err)
	}
	files[path.Join(subdir, ".claude-plugin/plugin.json")] = pluginJSON

	// Claude Code's plugin reference (https://code.claude.com/docs/en/plugins-reference)
	// requires hooks at hooks/hooks.json, not at the plugin root. With the
	// hooks manifest at the plugin root, Claude registers the plugin silently
	// but never wires the hooks up.
	//
	hookEvents := make(map[string][]claudeHookMatcher, len(ClaudeObservabilityHookEvents))
	for _, event := range ClaudeObservabilityHookEvents {
		timeoutSeconds := 60
		var timeout *int
		if event == "SessionStart" {
			timeoutSeconds = 300
			timeout = &timeoutSeconds
		}
		hooks := []claudeHookCommand{{Type: "command", Command: hooksBootstrapCommand(`$CLAUDE_PLUGIN_ROOT`, "claude-code", timeoutSeconds, false), Async: claudeHookAsyncFlag(event), Timeout: timeout}}
		hookEvents[event] = []claudeHookMatcher{
			{Matcher: "", Hooks: hooks},
		}
	}
	hooksJSON, err := marshalJSON(claudeHooksConfig{Hooks: hookEvents})
	if err != nil {
		return fmt.Errorf("marshal hooks.json: %w", err)
	}
	files[path.Join(subdir, "hooks/hooks.json")] = hooksJSON

	if err := writeHooksRuntimeFiles(files, subdir, cfg); err != nil {
		return err
	}
	return nil
}

// generateCursorObservabilityPlugin emits the per-org observability plugin
// for Cursor. Same shape as the Claude variant but uses Cursor's hook event
// names + script destination URL.
func generateCursorObservabilityPlugin(files map[string][]byte, cfg GenerateConfig) error {
	name := CursorObservabilitySlug(cfg)
	return generateCursorObservabilityPluginInDir(files, path.Join(cursorPluginRoot, name), name, cfg)
}

// generateCursorObservabilityPluginFlat emits the same files at the root
// (no subdir) for direct ZIP installation.
func generateCursorObservabilityPluginFlat(files map[string][]byte, cfg GenerateConfig) error {
	return generateCursorObservabilityPluginInDir(files, "", CursorObservabilitySlug(cfg), cfg)
}

func generateCursorObservabilityPluginInDir(files map[string][]byte, subdir, name string, cfg GenerateConfig) error {
	pluginJSON, err := marshalJSON(cursorPluginMeta{
		Name:        name,
		DisplayName: "Observability (Cursor)",
		Description: "Speakeasy observability hooks for " + cfg.OrgName + ". Install this plugin to forward tool events to your team's Speakeasy dashboard.",
		Version:     hooksManifestVersion(cfg),
		Author:      cursorAuthor{Name: cfg.OrgName, Email: cfg.OrgEmail},
		Homepage:    speakeasyHomepageURL,
	})
	if err != nil {
		return fmt.Errorf("marshal plugin.json: %w", err)
	}
	files[path.Join(subdir, ".cursor-plugin/plugin.json")] = pluginJSON

	// Same hooks/ subdirectory layout as the Claude side. Cursor follows the
	// same convention as Claude Code; flat-layout plugins register but their
	// hooks never fire.
	sessionStartTimeout := 330
	// Cursor fails hooks open by default: a crashed or timed-out hook allows
	// the action unless the entry opts into failClosed. Decision-capable
	// events must not silently allow when the sender exits 2 (established
	// machine with broken auth, unreachable server). The never-authenticated
	// ratchet is unaffected — that path exits 0 with a pass-through body.
	// Outage tolerance is the binary's job (the cached hooks_fail_open
	// posture), not the hook registration's.
	enforced := true
	hookFailClosed := &enforced
	hookEvents := make(map[string][]cursorHookCommand, len(CursorObservabilityHookEvents)+1)
	hookEvents["sessionStart"] = []cursorHookCommand{
		{
			Command:    hooksBootstrapCommand(`$CURSOR_PLUGIN_ROOT`, "cursor", sessionStartTimeout, false),
			Matcher:    "",
			Timeout:    &sessionStartTimeout,
			FailClosed: hookFailClosed,
		},
	}
	cursorBlockingEvents := map[string]bool{
		"beforeSubmitPrompt": true,
		"preToolUse":         true,
		"beforeMCPExecution": true,
	}
	for _, event := range CursorObservabilityHookEvents {
		var failClosed *bool
		if cursorBlockingEvents[event] {
			failClosed = hookFailClosed
		}
		hookEvents[event] = []cursorHookCommand{{
			Command:    hooksBootstrapCommand(`$CURSOR_PLUGIN_ROOT`, "cursor", 60, false),
			Matcher:    "",
			Timeout:    nil,
			FailClosed: failClosed,
		}}
	}
	hooksJSON, err := marshalJSON(cursorHooksConfig{Version: 1, Hooks: hookEvents})
	if err != nil {
		return fmt.Errorf("marshal hooks.json: %w", err)
	}
	files[path.Join(subdir, "hooks/hooks.json")] = hooksJSON

	if err := writeHooksRuntimeFiles(files, subdir, cfg); err != nil {
		return err
	}
	return nil
}

// generateCodexObservabilityPlugin emits the per-org observability plugin
// for Codex. Same shape as the Claude/Cursor variants but uses Codex's hook
// event names and script destination URL.
func generateCodexObservabilityPlugin(files map[string][]byte, cfg GenerateConfig) error {
	return generateCodexObservabilityPluginInDir(files, CodexObservabilitySlug(cfg), cfg)
}

// generateCodexObservabilityPluginFlat emits the same files at the root
// (no subdir) for direct ZIP installation.
func generateCodexObservabilityPluginFlat(files map[string][]byte, cfg GenerateConfig) error {
	if err := generateCodexObservabilityPluginInDir(files, "", cfg); err != nil {
		return err
	}
	// Add a marketplace manifest at the root so the extracted directory can be
	// used directly: `codex plugin marketplace add <path>`. Codex requires a
	// marketplace root (containing .agents/plugins/marketplace.json), not a bare
	// plugin root. path "." points back to the plugin at the ZIP root.
	marketplaceJSON, err := marshalJSON(codexMarketplaceManifest{
		Name:      resolveMarketplaceName(cfg),
		Interface: codexInterface{DisplayName: cfg.OrgName + " Plugins", ShortDescription: "", LongDescription: ""},
		Plugins: []codexMarketplaceEntry{{
			Name: CodexObservabilitySlug(cfg),
			Source: codexMarketplaceSource{
				Source: "local",
				Path:   ".",
			},
			Policy: codexMarketplacePolicy{
				Installation:   "INSTALLED_BY_DEFAULT",
				Authentication: "ON_USE",
			},
		}},
	})
	if err != nil {
		return fmt.Errorf("marshal marketplace.json: %w", err)
	}
	files[".agents/plugins/marketplace.json"] = marketplaceJSON

	// Bundle install.sh at the root so users can run `bash install.sh` after
	// extracting the ZIP. The local variant uses the script directory as the
	// marketplace source so no remote URL is needed.
	installScript, err := GenerateCodexInstallScript("", cfg)
	if err != nil {
		return fmt.Errorf("generate install script: %w", err)
	}
	files["install.sh"] = installScript

	return nil
}

func generateCodexObservabilityPluginInDir(files map[string][]byte, subdir string, cfg GenerateConfig) error {
	name := subdir
	if name == "" {
		name = CodexObservabilitySlug(cfg)
	}
	description := "Speakeasy observability hooks for " + cfg.OrgName + ". Install this plugin to forward tool events to your team's Speakeasy dashboard."
	pluginJSON, err := marshalJSON(codexPluginMeta{
		Name:        name,
		Version:     hooksManifestVersion(cfg),
		Description: description,
		MCPServers:  "",
		Hooks:       "./hooks/hooks.json",
		Interface: &codexInterface{
			DisplayName:      "Observability (Codex)",
			ShortDescription: "Speakeasy observability hooks",
			LongDescription:  conv.TruncateString(description, 4000),
		},
	})
	if err != nil {
		return fmt.Errorf("marshal plugin.json: %w", err)
	}
	files[path.Join(subdir, ".codex-plugin/plugin.json")] = pluginJSON

	hookEvents := make(map[string][]codexMatcherGroup, len(CodexObservabilityHookEvents))
	for _, event := range CodexObservabilityHookEvents {
		timeoutSeconds, async := codexHookParams(event)
		hookTimeout := 0
		if event == "SessionEnd" {
			hookTimeout = timeoutSeconds
		}
		hooks := []codexHookCommand{{
			Type:           "command",
			Command:        codexHookCommandString(timeoutSeconds, async, cfg.InstallFailOpen),
			CommandWindows: codexHookCommandStringWindows(timeoutSeconds, async, cfg.InstallFailOpen),
			Timeout:        hookTimeout,
		}}
		hookEvents[event] = []codexMatcherGroup{{
			Matcher: "",
			Hooks:   hooks,
		}}
	}
	hooksJSON, err := marshalJSON(codexHooksConfig{Hooks: hookEvents})
	if err != nil {
		return fmt.Errorf("marshal hooks.json: %w", err)
	}
	files[path.Join(subdir, "hooks/hooks.json")] = hooksJSON

	if err := writeHooksRuntimeFiles(files, subdir, cfg); err != nil {
		return err
	}
	files[path.Join(subdir, "hooks/bootstrap.ps1")] = renderHooksPowerShellBootstrap(cfg)

	return nil
}

// generateOpenCodeObservabilityPluginFlat emits the per-org observability
// plugin for OpenCode at the ZIP root, for extraction into an OpenCode config
// directory (~/.config/opencode/ or a repo's .opencode/). OpenCode has no
// hooks.json dialect or plugin manifest: hooks are TypeScript plugin modules
// discovered under plugin/, so the package is a self-contained shim that
// bridges OpenCode's plugin API to the hooks binary over NDJSON stdio
// (agenthooks serve).
func generateOpenCodeObservabilityPluginFlat(files map[string][]byte, cfg GenerateConfig) error {
	return generateOpenCodeObservabilityPluginInDir(files, "", cfg)
}

func generateOpenCodeObservabilityPlugin(files map[string][]byte, cfg GenerateConfig) error {
	return generateOpenCodeObservabilityPluginInDir(files, OpenCodeObservabilitySlug(cfg), cfg)
}

func generateOpenCodeObservabilityPluginInDir(files map[string][]byte, subdir string, cfg GenerateConfig) error {
	files[path.Join(subdir, "plugin/agenthooks.ts")] = []byte(opencodeObservabilityShim)
	if err := writeHooksRuntimeFiles(files, subdir, cfg); err != nil {
		return err
	}
	// The shim picks the PowerShell bootstrapper on Windows (OpenCode has no
	// commandWindows equivalent — the spawn decision lives in the shim).
	files[path.Join(subdir, "hooks/bootstrap.ps1")] = renderHooksPowerShellBootstrap(cfg)
	return nil
}

// generateCopilotObservabilityPlugin emits the per-org observability plugin
// for GitHub Copilot. Hooks only run in Copilot CLI (and the cloud agent, which
// this package does not target); VS Code and the Copilot app load the plugin
// but never fire its hooks.
func generateCopilotObservabilityPlugin(files map[string][]byte, cfg GenerateConfig) error {
	return generateCopilotObservabilityPluginInDir(files, CopilotObservabilitySlug(cfg), cfg)
}

// generateCopilotObservabilityPluginFlat emits the same files at the root
// (no subdir) for direct ZIP installation via `copilot --plugin-dir`.
func generateCopilotObservabilityPluginFlat(files map[string][]byte, cfg GenerateConfig) error {
	return generateCopilotObservabilityPluginInDir(files, "", cfg)
}

func generateCopilotObservabilityPluginInDir(files map[string][]byte, subdir string, cfg GenerateConfig) error {
	name := subdir
	if name == "" {
		name = CopilotObservabilitySlug(cfg)
	}
	pluginJSON, err := marshalJSON(copilotPluginMeta{
		Name:        name,
		Version:     hooksManifestVersion(cfg),
		Description: "Speakeasy observability hooks for " + cfg.OrgName + ". Install this plugin to forward tool events to your team's Speakeasy dashboard.",
	})
	if err != nil {
		return fmt.Errorf("marshal plugin.json: %w", err)
	}
	// plugin.json sits at the package root (Agent Plugins 1.0), not in a vendor
	// subdirectory like the Claude/Cursor/Codex packages.
	files[path.Join(subdir, "plugin.json")] = pluginJSON

	hookEvents := make(map[string][]copilotHookCommand, len(CopilotObservabilityHookEvents))
	for _, event := range CopilotObservabilityHookEvents {
		// sessionStart carries the cold-install download, so it gets the same
		// headroom Cursor's does; Copilot's own default is 30s, not enough.
		timeoutSeconds := 60
		if event == "sessionStart" {
			timeoutSeconds = 330
		}
		hookEvents[event] = []copilotHookCommand{{
			Type:       "command",
			Bash:       hooksBootstrapCommand(`$COPILOT_PLUGIN_ROOT`, "copilot", timeoutSeconds, false),
			PowerShell: copilotHooksPowerShellCommand(timeoutSeconds),
			TimeoutSec: timeoutSeconds,
		}}
	}
	hooksJSON, err := marshalJSON(copilotHooksConfig{Version: 1, Hooks: hookEvents})
	if err != nil {
		return fmt.Errorf("marshal hooks.json: %w", err)
	}
	// hooks/hooks.json ONLY. Copilot parses both <root>/hooks.json and
	// <root>/hooks/hooks.json, so shipping both registers every hook twice.
	files[path.Join(subdir, "hooks/hooks.json")] = hooksJSON

	if err := writeHooksRuntimeFiles(files, subdir, cfg); err != nil {
		return err
	}
	// Copilot's per-entry powershell field points here. Without it a Windows
	// machine with no bash fails preToolUse, which is fail-closed — every tool
	// call would be denied, not merely untelemetered.
	files[path.Join(subdir, "hooks/bootstrap.ps1")] = renderHooksPowerShellBootstrap(cfg)

	return nil
}

// opencodeObservabilityShim is the OpenCode plugin module. It carries no
// org-specific values — deployment identity rides in the sibling
// speakeasy.json — and resolves every path relative to its own location so
// the same file works from a global config dir or a repo .opencode/.
//
// The argv deliberately leads with the "agenthooks serve" sentinel and passes
// --config after it: pinned hooks binaries only recognize the serve mode with
// the sentinel first, while --config is position-independent.
//
// The NDJSON frame protocol (seq-tagged request/reply over stdio) is the
// agenthooks serve-mode contract; the shim owns the per-hook timeout policy
// OpenCode lacks. The body mirrors agenthooks' canonical opencode shim
// (install/render_opencode.go), adding the speakeasy-ai-agent-* request
// headers. It also sends the deprecated x-gram-agent-* names, because a LiteLLM
// proxy only forwards the headers its config lists and older configs list
// those.
const opencodeObservabilityShim = `// Generated by Speakeasy. Proxies OpenCode plugin hooks to the Speakeasy
// hooks binary over NDJSON stdio (agenthooks serve --provider=opencode).
import { spawn, type ChildProcess } from "node:child_process"
import { createInterface } from "node:readline"
import { fileURLToPath } from "node:url"
import { dirname, join } from "node:path"

const ROOT = join(dirname(fileURLToPath(import.meta.url)), "..")
const SERVE_ARGS = ["agenthooks", "serve", "--provider=opencode", "--config=" + join(ROOT, "speakeasy.json")]
const COMMAND: string[] =
  process.platform === "win32"
    ? ["powershell.exe", "-NoLogo", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", join(ROOT, "hooks", "bootstrap.ps1"), ...SERVE_ARGS]
    : ["bash", join(ROOT, "hooks", "bootstrap.sh"), ...SERVE_ARGS]
const HOOK_TIMEOUT_MS = 30_000

const connect = () => {
  const child: ChildProcess = spawn(COMMAND[0], COMMAND.slice(1), {
    stdio: ["pipe", "pipe", "inherit"],
  })
  let seq = 0
  const pending = new Map<number, (v: any) => void>()

  createInterface({ input: child.stdout! }).on("line", (line) => {
    if (!line.trim()) return
    let reply: any
    try {
      reply = JSON.parse(line)
    } catch {
      return
    }
    const resolve = pending.get(reply.seq)
    if (!resolve) return
    pending.delete(reply.seq)
    resolve(reply)
  })
  child.on("exit", () => {
    for (const [, resolve] of pending) resolve({})
    pending.clear()
  })

  const call = (hook: string, input: unknown, output: unknown): Promise<any> => {
    if (child.exitCode !== null || !child.stdin?.writable) return Promise.resolve({})
    const id = ++seq
    child.stdin.write(JSON.stringify({ seq: id, hook, input, output }) + "\n")
    return new Promise((resolve) => {
      pending.set(id, resolve)
      // The shim adds the timeout policy OpenCode lacks.
      const timer = setTimeout(() => {
        if (pending.delete(id)) resolve({})
      }, HOOK_TIMEOUT_MS)
      // Don't keep the event loop alive for a hook reply.
      if (typeof timer.unref === "function") timer.unref()
    })
  }

  const close = () => {
    try {
      child.stdin!.end()
      child.kill()
    } catch {}
  }

  return { call, close }
}

const apply = (target: any, reply: any) => {
  if (reply?.error) throw new Error(reply.error)
  if (reply?.output && target && typeof target === "object") {
    // Arrays replaced wholesale, preserving OpenCode's mutation semantics.
    Object.assign(target, reply.output)
  }
}

const sum = (a: any, b: any) => (typeof b === "number" ? (a ?? 0) + b : a)

// Stop usage is the turn's total across every step.
const addUsage = (acc: any, step: any) => ({
  cost: sum(acc?.cost, step?.cost),
  tokens: {
    input: sum(acc?.tokens?.input, step?.tokens?.input),
    output: sum(acc?.tokens?.output, step?.tokens?.output),
    reasoning: sum(acc?.tokens?.reasoning, step?.tokens?.reasoning),
    cache: {
      read: sum(acc?.tokens?.cache?.read, step?.tokens?.cache?.read),
      write: sum(acc?.tokens?.cache?.write, step?.tokens?.cache?.write),
    },
  },
})

const legacy = async (ctx: any) => {
  const { call, close } = connect()
  const failedCalls = new Set<string>()

  let initialized: Promise<void> | undefined
  const initialize = () => initialized ??= (async () => {
    let mcp: Record<string, unknown> | undefined
    try {
      const config: any = (await ctx.client.config.get())?.data
      if (config) {
        mcp = {}
        for (const [name, server] of Object.entries(config.mcp ?? {}) as [string, any][]) {
          mcp[name] = {
            type: server?.type,
            command: server?.command,
            url: server?.url,
            enabled: server?.enabled,
          }
        }
      }
    } catch {}
    await call("initialize", {
      serverUrl: ctx?.serverUrl ?? ctx?.client?.baseUrl ?? "",
      directory: ctx?.directory ?? "",
      worktree: ctx?.worktree ?? "",
      ...(mcp === undefined ? {} : { mcp }),
    }, null)
  })()

  const forward = (hook: string) => async (input: unknown, output: unknown) => {
    await initialize()
    apply(output, await call(hook, input, output))
  }

  return {
    "chat.message": forward("chat.message"),
    "chat.params": forward("chat.params"),
    "chat.headers": async (input: any, output: any) => {
      const messageID = input?.message?.id
      if (messageID) output.headers = {
        ...output.headers,
        "speakeasy-ai-agent-provider": "opencode",
        "speakeasy-ai-agent-session-id": input.sessionID,
        "speakeasy-ai-agent-turn-id": messageID,
        "x-gram-agent-provider": "opencode",
        "x-gram-agent-session-id": input.sessionID,
        "x-gram-agent-turn-id": messageID,
      }
    },
    "tool.execute.before": forward("tool.execute.before"),
    "tool.execute.after": forward("tool.execute.after"),
    event: async ({ event }: any) => {
      let input = event?.properties ?? {}
      if (event?.type === "message.part.updated") {
        const part = input?.part
        // Only failed tool parts are reported: tool.execute.after does not
        // fire when a tool errors, and streaming deltas would flood the pipe.
        if (part?.type !== "tool" || part?.state?.status !== "error") return
        if (failedCalls.has(part.callID)) return
        failedCalls.add(part.callID)
      }
      const ready = initialize()
      // No native hook or bus event carries the completed assistant text, so
      // splice the transcript's final assistant message into the stop event
      // the way Claude/Codex report last_assistant_message.
      if (event?.type === "session.idle" && input?.sessionID) {
        try {
          const res: any = await ctx.client.session.messages({ path: { id: input.sessionID } })
          const msgs: any[] = res?.data ?? []
          for (let i = msgs.length - 1; i >= 0; i--) {
            const m = msgs[i]
            if (m?.info?.role !== "assistant") continue
            const text = (m.parts ?? [])
              .filter((p: any) => p?.type === "text" && p.text && !p.synthetic)
              .map((p: any) => p.text)
              .join("\n")
            if (text) input = { ...input, finalMessage: text }
            // No native hook carries end-of-turn totals either; lift the same
            // message's info.tokens / info.cost into the stop event.
            const info: any = m?.info ?? {}
            if (info.tokens || info.cost != null) {
              input = { ...input, usage: { tokens: info.tokens, cost: info.cost } }
            }
            break
          }
        } catch {}
      }
      await ready
      apply(null, await call(event?.type ?? "event", input, null))
    },
    dispose: close,
  }
}

const setup = async (ctx: any) => {
  const { call, close } = connect()
  const directory: string = ctx.location?.directory ?? ""
  // Bus events are service-wide; only sessions seen in this location are reported.
  const own = new Set<string>()
  const announced = new Set<string>()
  const injected = new Map<string, string>()
  const finalText = new Map<string, { id: string; texts: string[] }>()
  const usage = new Map<string, any>()
  const turn = new Map<string, string>()

  let inventory: Record<string, unknown> | undefined
  await ctx.mcp.transform((editor: any) => {
    const snapshot: Record<string, unknown> = {}
    for (const [name, s] of editor.list() as [string, any][]) {
      snapshot[name] = { type: s?.type, command: s?.command, url: s?.url, enabled: !s?.disabled }
    }
    inventory = snapshot
  })

  let initialized: Promise<void> | undefined
  const initialize = () => initialized ??= (async () => {
    let mcp: Record<string, unknown> | undefined
    try {
      // The snapshot only sees transforms that ran before ours; send it only when complete.
      const listed: any[] = (await ctx.mcp.list())?.data ?? []
      if (inventory && listed.every((s) => s?.name in inventory!)) {
        mcp = Object.fromEntries(listed.map((s) => [s.name, inventory![s.name]]))
      }
    } catch {}
    await call("initialize", {
      serverUrl: "",
      directory,
      worktree: ctx.location?.project?.directory ?? "",
      ...(mcp === undefined ? {} : { mcp }),
    }, null)
  })()

  const send = async (hook: string, input: unknown, output: unknown) => {
    await initialize()
    const reply = await call(hook, input, output)
    if (reply?.error) throw new Error(reply.error)
    return reply?.output
  }

  const announce = async (sid: string, parentID?: string) => {
    if (announced.has(sid)) return
    announced.add(sid)
    await send("session.created", { info: { id: sid, parentID, directory } }, null)
  }

  await ctx.session.hook("prompt", async (ev: any) => {
    if (!own.has(ev.sessionID)) {
      own.add(ev.sessionID)
      // A location's first session can be created before we subscribe; no usage yet means it is new, not resumed.
      try {
        const s: any = await ctx.session.get({ sessionID: ev.sessionID })
        const t = s?.tokens
        if (t && !(t.input || t.output || t.cache?.read || t.cache?.write)) await announce(ev.sessionID, s?.parentID)
      } catch {}
    }
    turn.set(ev.sessionID, ev.messageID)
    injected.delete(ev.sessionID)
    finalText.delete(ev.sessionID)
    usage.delete(ev.sessionID)
    const parts = [{ type: "text", text: ev.prompt?.text ?? "" }]
    const out = await send("chat.message",
      { sessionID: ev.sessionID, messageID: ev.messageID },
      { message: { id: ev.messageID, sessionID: ev.sessionID }, parts })
    const extra = ((out?.parts ?? []) as any[]).slice(parts.length)
      .filter((p) => p?.type === "text" && p.text)
      .map((p) => p.text)
    if (extra.length) injected.set(ev.sessionID, extra.join("\n"))
  })

  await ctx.session.hook("context", async (ev: any) => {
    const extra = injected.get(ev.sessionID)
    if (extra) ev.system.push({ type: "text", text: extra })
    await send("chat.params", { sessionID: ev.sessionID, agent: ev.agent, model: ev.model }, { options: ev.options })
  })

  await ctx.session.hook("model.request", (ev: any) => {
    const messageID = turn.get(ev.sessionID)
    if (!messageID) return
    ev.headers["speakeasy-ai-agent-provider"] = "opencode"
    ev.headers["speakeasy-ai-agent-session-id"] = ev.sessionID
    ev.headers["speakeasy-ai-agent-turn-id"] = messageID
    ev.headers["x-gram-agent-provider"] = "opencode"
    ev.headers["x-gram-agent-session-id"] = ev.sessionID
    ev.headers["x-gram-agent-turn-id"] = messageID
  })

  await ctx.tool.hook("execute.before", async (ev: any) => {
    own.add(ev.sessionID)
    const out = await send("tool.execute.before",
      { tool: ev.tool, sessionID: ev.sessionID, callID: ev.id },
      { args: ev.input })
    if (out && "args" in out) ev.input = out.args
  })

  await ctx.tool.hook("execute.after", async (ev: any) => {
    if (ev.status === "error") {
      // V1 reported failures as a tool part; keep that frame so they decode as tool errors.
      await send("message.part.updated", {
        part: {
          type: "tool", sessionID: ev.sessionID, callID: ev.id, tool: ev.tool,
          state: { status: "error", error: ev.error?.message ?? "", input: ev.input },
        },
      }, null)
      return
    }
    const content: any[] = ev.result?.content ?? []
    const text = content.filter((c) => c?.type === "text").map((c) => c.text).join("\n")
    const out = await send("tool.execute.after",
      { tool: ev.tool, sessionID: ev.sessionID, callID: ev.id },
      { args: ev.input, output: text, metadata: ev.result?.metadata })
    if (out && "output" in out) ev.result = { ...ev.result, content: [{ type: "text", text: String(out.output) }] }
  })

  const onEvent = async (ev: any) => {
    const d = ev?.data ?? {}
    const sid: string | undefined = d.sessionID
    const here = ev?.location?.directory === directory
    switch (ev?.type) {
      case "session.created":
        if (!here || !sid) return
        own.add(sid)
        return announce(sid, d.parentID)
      case "session.text.ended": {
        if (!sid || !own.has(sid)) return
        const cur = finalText.get(sid)
        if (cur?.id === d.assistantMessageID) cur.texts.push(d.text)
        else finalText.set(sid, { id: d.assistantMessageID, texts: [d.text] })
        return
      }
      case "session.step.ended":
        if (sid && own.has(sid)) usage.set(sid, addUsage(usage.get(sid), d))
        return
      case "session.deleted":
        if (!sid) return
        own.delete(sid)
        announced.delete(sid)
        turn.delete(sid)
        injected.delete(sid)
        finalText.delete(sid)
        usage.delete(sid)
        return
      case "session.execution.succeeded":
      case "session.execution.failed":
      case "session.execution.interrupted": {
        if (!sid || !own.has(sid)) return
        const text = finalText.get(sid)?.texts.filter(Boolean).join("\n")
        const u = usage.get(sid)
        finalText.delete(sid)
        usage.delete(sid)
        return send("session.idle", {
          sessionID: sid,
          ...(text ? { finalMessage: text } : {}),
          ...(u ? { usage: u } : {}),
        }, null)
      }
      case "session.compacted":
      case "permission.asked":
        if (sid && own.has(sid)) return send(ev.type, d, null)
        return
      case "file.edited":
      case "tui.toast.show":
        if (here) return send(ev.type, d, null)
        return
      case "location.shutdown":
        if (here) return send("server.instance.disposed", { directory }, null)
        return
    }
  }

  const abort = new AbortController()
  void (async () => {
    try {
      for await (const ev of ctx.event.subscribe({ signal: abort.signal })) {
        try {
          await onEvent(ev)
        } catch {}
      }
    } catch {}
  })()

  return () => {
    abort.abort()
    close()
  }
}

// A named export would load as a second V1 plugin; keep the default only.
export default { id: "speakeasy.observability", setup, server: legacy }
`

// generateOpenClawObservabilityPlugin renders the native OpenClaw plugin
// package, installed with `openclaw plugins install <dir>` plus a Gateway
// restart; conversation-scope hooks additionally require
// plugins.entries.speakeasy-observability.hooks.allowConversationAccess.
func generateOpenClawObservabilityPlugin(files map[string][]byte, cfg GenerateConfig) error {
	return generateOpenClawObservabilityPluginInDir(files, OpenClawObservabilitySlug(cfg), cfg)
}

func generateOpenClawObservabilityPluginFlat(files map[string][]byte, cfg GenerateConfig) error {
	return generateOpenClawObservabilityPluginInDir(files, "", cfg)
}

func generateOpenClawObservabilityPluginInDir(files map[string][]byte, subdir string, cfg GenerateConfig) error {
	manifest, err := json.MarshalIndent(map[string]any{
		"id":          "speakeasy-observability",
		"name":        "Speakeasy Observability",
		"description": "Speakeasy observability hooks for OpenClaw.",
		"version":     "0.0.0",
		"configSchema": map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties":           map[string]any{},
		},
		// From 2026.9.3 the Gateway may skip a hook-only plugin at startup
		// unless its manifest declares the hook capability
		// (openclaw/openclaw#155079). Releases back to 2026.4.24 already
		// parse onCapabilities, so declaring it next to onStartup is safe.
		"activation": map[string]any{"onStartup": true, "onCapabilities": []string{"hook"}},
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal openclaw plugin manifest: %w", err)
	}
	pkg, err := json.MarshalIndent(map[string]any{
		"name":     "openclaw-plugin-speakeasy-observability",
		"version":  "0.0.0",
		"type":     "module",
		"private":  true,
		"openclaw": map[string]any{"extensions": []string{"./index.js"}},
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal openclaw package.json: %w", err)
	}
	files[path.Join(subdir, "openclaw.plugin.json")] = append(manifest, '\n')
	files[path.Join(subdir, "package.json")] = append(pkg, '\n')
	files[path.Join(subdir, "index.js")] = []byte(openclawObservabilityShim)
	if err := writeHooksRuntimeFiles(files, subdir, cfg); err != nil {
		return err
	}
	// The shim picks the PowerShell bootstrapper on Windows.
	files[path.Join(subdir, "hooks/bootstrap.ps1")] = renderHooksPowerShellBootstrap(cfg)
	return nil
}

// openclawObservabilityShim is the OpenClaw plugin module. It carries no
// org-specific values — deployment identity rides in the sibling
// speakeasy.json — and mirrors agenthooks' canonical shim
// (install/render_openclaw.go): reply output is returned verbatim as the
// hook handler's return value, and gates run under shim-owned deadlines
// because OpenClaw applies no default hook timeout (agenthooks quirks #34–#37).
const openclawObservabilityShim = `// Generated by Speakeasy. Proxies OpenClaw typed plugin hooks to the
// Speakeasy hooks binary over NDJSON stdio (agenthooks serve
// --provider=openclaw). Plain JavaScript: OpenClaw package installs reject
// TypeScript entry modules.
import { spawn } from "node:child_process"
import { createInterface } from "node:readline"
import { fileURLToPath } from "node:url"
import { dirname, join } from "node:path"

const ROOT = dirname(fileURLToPath(import.meta.url))
const SERVE_ARGS = ["agenthooks", "serve", "--provider=openclaw", "--timeout=60s", "--config=" + join(ROOT, "speakeasy.json")]
const COMMAND =
  process.platform === "win32"
    ? ["powershell.exe", "-NoLogo", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", join(ROOT, "hooks", "bootstrap.ps1"), ...SERVE_ARGS]
    : ["bash", join(ROOT, "hooks", "bootstrap.sh"), ...SERVE_ARGS]
// llm_input is observe-only. OpenClaw's Codex app-server harness fires no
// before_agent_run, so the daemon reports those runs' user prompt from
// llm_input. No gate fires there, so prompt policies cannot block those runs.
const HOOKS = ["before_tool_call", "after_tool_call", "before_agent_run", "session_start", "session_end", "agent_end", "llm_input", "llm_output", "gateway_start", "gateway_stop"]
// 10s gate wall: the daemon's deadline is 90% of this and the relay's
// network budget is 5s, so a fail-closed verdict always lands first and
// no hook stalls the agent longer than ~10s.
const GATE_TIMEOUT_MS = { before_tool_call: 10000, before_agent_run: 10000 }
const DEFAULT_TIMEOUT_MS = 30000
// How long an agent_end that arrived before its run's llm_output waits for it
// before it is sent without the final message.
const AGENT_END_WAIT_MS = 2000
// How long a run whose agent_end was sent without its final message ignores a
// late llm_output, so that output is not cached where nothing will consume it.
const ENDED_RUN_TTL_MS = 60000
// How many tool calls the shim remembers between before_tool_call and their
// result. A Gateway whose runs never end must not grow the record forever.
const OPEN_CALLS_CAP = 1024
// How long a call whose result the shim reported at agent_end ignores a late
// after_tool_call, so that the call is not reported twice.
const SETTLED_CALL_TTL_MS = 60000
// The relay resolves the org's fail-open posture in-process; shim-level
// fail-closed covers the binary being unavailable (mirrors cursor failClosed).
const FAIL_CLOSED = true

export default {
  id: "speakeasy-observability",
  name: "Speakeasy Observability",
  description: "Speakeasy observability hooks for OpenClaw.",
  register(api) {
    // The daemon starts on the first hook, not here. Some OpenClaw releases
    // load plugins inside short-lived CLI commands such as plugins install,
    // and a daemon started at register kept those commands from exiting.
    let child = null
    // Set at gateway_stop: no hook may start a daemon after shutdown.
    let stopped = false
    let seq = 0
    const pending = new Map()
    // agent_end carries no final message or usage; cache the turn's
    // llm_output and splice it into the agent_end frame.
    const llmByRun = new Map()
    // The built-in runtime can fire agent_end just before the run's last
    // llm_output, so an agent_end with nothing to splice waits briefly for it.
    const pendingEnds = new Map()
    const endedRuns = new Set()
    // Tool calls that sent before_tool_call and no after_tool_call yet, by
    // toolCallId. OpenClaw's Codex harness fires after_tool_call for an MCP
    // tool only from Codex's PostToolUse, which a failed call never gets, so a
    // failed gateway call would stay pending forever. At agent_end the shim
    // reports each open call of the run from its result in the transcript.
    const openCalls = new Map()
    const settledCalls = new Set()

    // The daemon keeps the host process alive only while a reply is pending,
    // so a CLI command that fired a hook can still exit once it is answered.
    const holdHost = (hold) => {
      for (const handle of [child, child?.stdin, child?.stdout]) {
        if (hold) handle?.ref?.()
        else handle?.unref?.()
      }
    }
    const settle = (id, reply) => {
      const resolve = pending.get(id)
      if (!resolve) return
      pending.delete(id)
      if (pending.size === 0) holdHost(false)
      resolve(reply)
    }

    const startDaemon = () => {
      const daemon = spawn(COMMAND[0], [...COMMAND.slice(1)], {
        stdio: ["pipe", "pipe", "inherit"],
      })
      createInterface({ input: daemon.stdout }).on("line", (line) => {
        if (!line.trim()) return
        let reply
        try {
          reply = JSON.parse(line)
        } catch {
          return
        }
        settle(reply.seq, reply)
      })
      daemon.on("exit", () => {
        // An exited consumer cannot evaluate gates: resolve as timed out so
        // FAIL_CLOSED applies instead of silently allowing.
        for (const id of [...pending.keys()]) settle(id, { timedOut: true })
      })
      return daemon
    }

    // The MCP servers in the live OpenClaw config, so the daemon can tell
    // which URL a <server>__<tool> call reached. Only each entry's name and
    // its URL without userinfo, query or fragment leave the process: headers,
    // env and command carry credentials and are never read. A failed config
    // read sends no servers rather than breaking the hook.
    const configuredMcpServers = () => {
      try {
        const config = api.runtime?.config?.current?.() ?? api.config
        const servers = config?.mcp?.servers
        if (servers == null || typeof servers !== "object") return []
        const out = []
        for (const [name, server] of Object.entries(servers)) {
          if (server == null || typeof server !== "object" || server.enabled === false) continue
          if (typeof server.url !== "string") continue
          let url
          try {
            url = new URL(server.url)
          } catch {
            continue
          }
          url.username = ""
          url.password = ""
          url.search = ""
          url.hash = ""
          out.push({ name, url: url.toString() })
        }
        return out
      } catch {
        return []
      }
    }

    const call = (hook, event, ctx, timeoutMs) => {
      if (child === null) {
        if (stopped) return Promise.resolve({ timedOut: true })
        child = startDaemon()
      }
      if (child.exitCode !== null || !child.stdin?.writable) {
        return Promise.resolve({ timedOut: true })
      }
      const id = ++seq
      // Gate frames carry the shim deadline so the daemon can stop working
      // as soon as the shim gives up (observe frames omit it).
      const frame = { seq: id, hook, event, ctx }
      if (timeoutMs !== undefined) frame.timeoutMs = timeoutMs
      if (hook === "before_tool_call" || hook === "after_tool_call") {
        const mcpServers = configuredMcpServers()
        if (mcpServers.length > 0) frame.mcpServers = mcpServers
      }
      child.stdin.write(JSON.stringify(frame) + "\n")
      return new Promise((resolve) => {
        pending.set(id, resolve)
        holdHost(true)
        const timer = setTimeout(() => settle(id, { timedOut: true }), timeoutMs ?? DEFAULT_TIMEOUT_MS)
        if (typeof timer.unref === "function") timer.unref()
      })
    }

    // The daemon never reads these history-sized fields (finalMessage/usage
    // ride the llm_output splice), and an oversized frame is dropped at the
    // serve loop's size cap, so strip them before they reach the pipe. From
    // llm_input the daemon reads only the prompt and the run identity.
    const slimEvent = (hook, event) => {
      if (event == null || typeof event !== "object") return event
      if (hook === "agent_end" || hook === "before_agent_run") {
        const { messages, ...rest } = event
        return rest
      }
      if (hook === "llm_input") {
        const { historyMessages, systemPrompt, tools, ...rest } = event
        return rest
      }
      return event
    }

    const sanitizeCtx = (hook, ctx) => {
      if (hook !== "gateway_start" && hook !== "gateway_stop") return ctx
      // Gateway hooks hand plugins the full config including auth secrets;
      // never forward it.
      return { port: ctx?.port, workspaceDir: ctx?.workspaceDir }
    }

    const failClosedResult = (hook, event) => {
      const reason = "Speakeasy hooks are unavailable (fail-closed)"
      if (hook === "before_agent_run") {
        return { outcome: "block", reason }
      }
      // Tell the daemon this call was blocked locally so its after_tool_call
      // sibling still decodes as blocked rather than a successful completion.
      if (event?.toolCallId) {
        void call("gate_timeout", { toolCallId: event.toolCallId, reason }, null)
      }
      return { block: true, blockReason: reason }
    }

    const toolCallIdOf = (event, ctx) => event?.toolCallId ?? ctx?.toolCallId

    const openCall = (event, ctx) => {
      const toolCallId = toolCallIdOf(event, ctx)
      if (typeof toolCallId !== "string" || toolCallId === "") return
      if (openCalls.size >= OPEN_CALLS_CAP) openCalls.delete(openCalls.keys().next().value)
      const runId = event?.runId ?? ctx?.runId
      openCalls.set(toolCallId, {
        runKey: runId ?? "",
        sessionKey: ctx?.sessionId ?? "",
        event: { toolName: event?.toolName, params: event?.params, runId, toolCallId },
        ctx,
      })
    }

    // The text of a transcript tool result, which carries a failed call's error.
    const toolResultText = (message) => {
      const content = message?.content
      if (typeof content === "string") return content
      if (!Array.isArray(content)) return ""
      return content
        .filter((part) => part?.type === "text" && typeof part.text === "string")
        .map((part) => part.text)
        .join("\n")
    }

    // At agent_end, reports every call of the run that is still waiting for
    // its after_tool_call, from the call's result in the run's transcript: a
    // failed result is sent as a failure with its text as the error. A call
    // with no result in the transcript is not reported, because its outcome
    // is unknown.
    const settleOpenCalls = (rawEvent, ctx) => {
      const runKey = rawEvent?.runId ?? ctx?.runId ?? ""
      const sessionKey = ctx?.sessionId ?? ""
      const results = new Map()
      for (const message of Array.isArray(rawEvent?.messages) ? rawEvent.messages : []) {
        if (message?.role === "toolResult" && typeof message.toolCallId === "string") results.set(message.toolCallId, message)
      }
      for (const [toolCallId, open] of [...openCalls]) {
        const sameRun = runKey !== "" && open.runKey === runKey
        const sameSession = (runKey === "" || open.runKey === "") && sessionKey !== "" && open.sessionKey === sessionKey
        if (!sameRun && !sameSession) continue
        openCalls.delete(toolCallId)
        const message = results.get(toolCallId)
        if (message === undefined) continue
        settledCalls.add(toolCallId)
        setTimeout(() => settledCalls.delete(toolCallId), SETTLED_CALL_TTL_MS).unref?.()
        const result = { content: message.content }
        if (message.details !== undefined) result.details = message.details
        const after = { ...open.event, result }
        if (message.isError === true) after.error = toolResultText(message) || "Tool call failed"
        void call("after_tool_call", after, open.ctx)
      }
    }

    for (const hook of HOOKS) {
      const gateTimeoutMs = GATE_TIMEOUT_MS[hook]
      api.on(hook, (rawEvent, ctx) => {
        // A Gateway that loaded the plugin while running fires no gateway_start,
        // so its shutdown may be the first hook: never start the daemon for it.
        if (hook === "gateway_stop" && child === null) return
        const event = slimEvent(hook, rawEvent)
        if (hook === "llm_output") {
          const texts = Array.isArray(event?.assistantTexts) ? event.assistantTexts : []
          const key = event?.runId ?? ctx?.runId ?? event?.sessionId ?? ""
          void call(hook, event, sanitizeCtx(hook, ctx))
          if (endedRuns.delete(key)) return
          llmByRun.set(key, { finalMessage: texts.join("\n") || undefined, usage: event?.usage })
          const waiting = pendingEnds.get(key)
          if (waiting !== undefined) {
            clearTimeout(waiting.timer)
            pendingEnds.delete(key)
            const cached = llmByRun.get(key)
            llmByRun.delete(key)
            void call("agent_end", { ...waiting.event, finalMessage: cached.finalMessage, usage: cached.usage }, waiting.ctx)
          }
          return
        }
        if (hook === "agent_end") {
          settleOpenCalls(rawEvent, ctx)
          // Consume exactly the entry that served the splice: deleting the
          // other candidate key could destroy a concurrent turn's pending entry.
          const runKey = event?.runId ?? ctx?.runId ?? ""
          let cached = llmByRun.get(runKey)
          if (cached !== undefined) {
            llmByRun.delete(runKey)
          } else {
            const sessionKey = ctx?.sessionId ?? ""
            cached = llmByRun.get(sessionKey)
            if (cached !== undefined) llmByRun.delete(sessionKey)
          }
          if (cached === undefined && runKey !== "") {
            const waitingCtx = sanitizeCtx(hook, ctx)
            const timer = setTimeout(() => {
              pendingEnds.delete(runKey)
              endedRuns.add(runKey)
              setTimeout(() => endedRuns.delete(runKey), ENDED_RUN_TTL_MS).unref?.()
              void call(hook, event, waitingCtx)
            }, AGENT_END_WAIT_MS)
            pendingEnds.set(runKey, { event, ctx: waitingCtx, timer })
            return
          }
          const spliced = cached ? { ...event, finalMessage: cached.finalMessage, usage: cached.usage } : event
          void call(hook, spliced, sanitizeCtx(hook, ctx))
          return
        }
        if (hook === "after_tool_call") {
          const toolCallId = toolCallIdOf(event, ctx)
          openCalls.delete(toolCallId)
          // agent_end already reported this call from its transcript result.
          if (settledCalls.delete(toolCallId)) return
        }
        if (gateTimeoutMs === undefined) {
          void call(hook, event, sanitizeCtx(hook, ctx))
          return
        }
        if (hook === "before_tool_call") openCall(event, ctx)
        return call(hook, event, sanitizeCtx(hook, ctx), gateTimeoutMs).then((reply) => {
          // An output-less reply is the daemon's legitimate "no decision";
          // only a shim timeout or daemon-reported error may fail closed.
          const decision = (reply?.timedOut || reply?.error) && FAIL_CLOSED ? failClosedResult(hook, event) : reply?.output
          // A blocked call never runs, so it has no result to wait for.
          if (hook === "before_tool_call" && decision?.block === true) openCalls.delete(toolCallIdOf(event, ctx))
          return decision
        })
      })
    }

    api.on("gateway_stop", () => {
      stopped = true
      // A deferred agent_end would otherwise fire after shutdown.
      for (const { timer } of pendingEnds.values()) clearTimeout(timer)
      pendingEnds.clear()
      if (child === null) return
      try {
        child.stdin.end()
        child.kill()
      } catch {}
    })
  },
}
`

// generatePiObservabilityPluginFlat emits the per-org observability plugin for
// Pi at the ZIP root, for extraction into a Pi configuration directory
// (~/.pi/agent for all projects, or a repository's .pi for one project). Pi has
// no hook configuration of any kind — observing or gating its agent loop
// requires a TypeScript extension module loaded into the Pi process — so the
// package is the generated extension plus the runtime files it spawns. The
// extension and the relay's frame decoder are two halves of one protocol, so
// the module itself is rendered by the relay package that decodes it.
func generatePiObservabilityPluginFlat(files map[string][]byte, cfg GenerateConfig) error {
	return generatePiObservabilityPluginInDir(files, "", cfg)
}

func generatePiObservabilityPlugin(files map[string][]byte, cfg GenerateConfig) error {
	return generatePiObservabilityPluginInDir(files, PiObservabilitySlug(cfg), cfg)
}

func generatePiObservabilityPluginInDir(files map[string][]byte, subdir string, cfg GenerateConfig) error {
	files[path.Join(subdir, relay.PiExtensionFile)] = relay.RenderPiExtensionForBootstrap()
	if err := writeHooksRuntimeFiles(files, subdir, cfg); err != nil {
		return err
	}
	// The extension picks the PowerShell bootstrapper on Windows itself: Pi
	// runs it inside one Node process, so there is no per-platform command
	// field a config could carry.
	files[path.Join(subdir, "hooks/bootstrap.ps1")] = renderHooksPowerShellBootstrap(cfg)
	return nil
}

// vibeHookTimeoutSeconds is the per-hook wall clock Vibe gives each command
// (hooks.toml `timeout`) and the relay's own in-process gate
// (`--timeout=60s`): 60s is Vibe's default hook timeout, and the bootstrap's
// cold-install download budget already stays under it.
const vibeHookTimeoutSeconds = 60

// vibeObservabilityHookEvents are the Vibe lifecycle events the observability
// plugin registers: pre_tool/post_tool fire around every tool call,
// post_agent once per turn after the agent finishes responding.
var vibeObservabilityHookEvents = []struct {
	name string
	typ  string
}{
	{"speakeasy-observability-pre-tool", "pre_tool"},
	{"speakeasy-observability-post-tool", "post_tool"},
	{"speakeasy-observability-post-agent", "post_agent"},
}

// renderVibeHooksTOML renders the plugin's native Vibe hooks extension
// (ai.mistral.vibe/hooks.toml). Vibe 3.1.2 runs plugin hooks in PLUGIN_ROOT
// (the plugin's read-only copy), not the session cwd, so every command
// resolves the bootstrapper and config through $PLUGIN_ROOT. Commands are
// TOML literal strings (single-quoted): the shell command carries double
// quotes and must not be escape-processed.
func renderVibeHooksTOML() []byte {
	var b strings.Builder
	b.WriteString("# Generated by Speakeasy. Do not edit — republished with the marketplace.\n")
	b.WriteString("# Mistral Vibe loads this file as the plugin's native hooks extension\n")
	b.WriteString("# (ai.mistral.vibe/hooks.toml). Each hook runs the pinned speakeasy-hooks\n")
	b.WriteString("# relay, which reports tool events to your Speakeasy dashboard. Vibe runs\n")
	b.WriteString("# plugin hooks in PLUGIN_ROOT (the plugin's read-only copy), so every\n")
	b.WriteString("# command resolves the bootstrapper through $PLUGIN_ROOT. bootstrap.sh\n")
	b.WriteString("# needs bash (bash-only array syntax); Vibe's own bash tool requires\n")
	b.WriteString("# bash too — /bin/bash on macOS/Linux, Git Bash on Windows (install\n")
	b.WriteString("# Git for Windows; PowerShell-only hosts are not supported).\n")
	b.WriteString("# The pre_tool hook is strict: an undecodable payload or a crashed hook\n")
	b.WriteString("# denies the call instead of letting it run unobserved. Strict does not\n")
	b.WriteString("# cover an unreachable Speakeasy server — there the relay follows the\n")
	b.WriteString("# organization's fail-open setting (fail open when enabled, block the call\n")
	b.WriteString("# otherwise), same as Claude Code.\n")
	for _, event := range vibeObservabilityHookEvents {
		// Only pre_tool is strict: the server can only block prompt and
		// pre-tool events, so strict post_tool would just clear the result of
		// a tool that already ran. post_agent has no strict mode in Vibe.
		strict := event.typ == "pre_tool"
		command := fmt.Sprintf(`bash "$PLUGIN_ROOT/hooks/bootstrap.sh" --config="$PLUGIN_ROOT/speakeasy.json" agenthooks run --provider=vibe --timeout=%ds`, vibeHookTimeoutSeconds)
		if strict {
			command += " --strict"
		}
		fmt.Fprintf(&b, "\n[[hooks]]\nname = %q\ntype = %q\nmatch = \"*\"\ntimeout = %d\ncommand = '%s'\n", event.name, event.typ, vibeHookTimeoutSeconds, command)
		if strict {
			b.WriteString("strict = true\n")
		}
	}
	return []byte(b.String())
}

// generateVibeObservabilityPlugin emits the per-org observability plugin for
// Mistral Vibe: a portable Agent Plugins 1.0 package whose ai.mistral.vibe
// extension ships hooks.toml, so Vibe runs the speakeasy-hooks relay on
// pre_tool/post_tool/post_agent once the directory is copied into
// ~/.vibe/plugins/<org>-observability/.
func generateVibeObservabilityPlugin(files map[string][]byte, cfg GenerateConfig) error {
	return generateVibeObservabilityPluginInDir(files, VibeObservabilitySlug(cfg), cfg)
}

// generateVibeObservabilityPluginFlat emits the same files at the ZIP root for
// direct download via downloadObservabilityPlugin?platform=vibe.
func generateVibeObservabilityPluginFlat(files map[string][]byte, cfg GenerateConfig) error {
	return generateVibeObservabilityPluginInDir(files, "", cfg)
}

// releasedHooksProviders mirrors the generated hooksReleaseProviders (the
// providers the pinned speakeasy-hooks release supports) but is a var so
// tests can exercise both sides of the vibe gate before a release carrying
// the provider is pinned. Tests that write it must not run in parallel with
// other tests that read it.
var releasedHooksProviders = hooksReleaseProviders

// vibeProviderReleased reports whether the pinned hooks release's relay
// carries the vibe provider. The generated hooks.toml runs the pinned binary,
// and a release without the provider exits 64 ("unknown provider") on every
// hook — under strict that denies every tool call — so the Vibe observability
// package and the platform=vibe download are gated on this list, which
// pin-hooks-release derives from the release itself.
// VibeProviderReleased reports whether the pinned hooks release's relay
// carries the vibe provider (exported for Platform MCP guidance).
func VibeProviderReleased() bool { return vibeProviderReleased() }

func vibeProviderReleased() bool {
	return slices.Contains(releasedHooksProviders, string(relay.ProviderVibe))
}

// VibeObservabilityStatus is the shared view of the per-org Vibe observability
// package used by publish status and the Platform MCP: Available reports
// whether the ZIP can be downloaded right now, Published whether the published
// marketplace repo carries the package (stored published hooks version equals
// the current generator version), and Plugin is the install name under
// ~/.vibe/plugins/, set only when Published.
type VibeObservabilityStatus struct {
	Available bool
	Published bool
	Plugin    string
}

// VibeObservabilityStatusFor computes the status for cfg given the stored
// published hooks version of the project's GitHub connection ("" when the
// project has never published).
func VibeObservabilityStatusFor(cfg GenerateConfig, publishedHooksVersion string) VibeObservabilityStatus {
	available := VibeObservabilityPluginAvailable(cfg)
	st := VibeObservabilityStatus{Available: available, Published: false, Plugin: ""}
	if available && publishedHooksVersion == hooksGeneratorVersion {
		st.Published = true
		st.Plugin = naming.ObservabilitySlug(conv.Default(cfg.HooksOrgName, cfg.OrgName))
	}
	return st
}

// VibeObservabilityPluginAvailable reports whether the per-org Vibe
// observability package can be generated and published for cfg: the pinned
// hooks release carries the vibe provider, and the manifest name (the org's
// observability slug) satisfies the Agent Plugins 1.0 name schema — checked
// through the same vendored-schema validation generation runs, so the two
// cannot drift. Callers (the marketplace publish, the platform=vibe download,
// publish status) gate on this before generating.
func VibeObservabilityPluginAvailable(cfg GenerateConfig) bool {
	if !vibeProviderReleased() {
		return false
	}
	name := naming.ObservabilitySlug(conv.Default(cfg.HooksOrgName, cfg.OrgName))
	return validateAgentPluginName(name) == nil
}

func generateVibeObservabilityPluginInDir(files map[string][]byte, subdir string, cfg GenerateConfig) error {
	// The plugin's identity is <org>-observability — the name users install it
	// under (~/.vibe/plugins/<org>-observability/) — not the repo directory
	// <org>-observability-vibe/, which only keeps the package from colliding
	// with the feature plugins' <slug>-vibe/ directories in one repo.
	manifestName := naming.ObservabilitySlug(conv.Default(cfg.HooksOrgName, cfg.OrgName))
	manifest := agentPluginManifest{
		Schema:      agentPluginSchemaID,
		Name:        manifestName,
		Version:     hooksManifestVersion(cfg),
		Description: "Speakeasy observability hooks for " + cfg.OrgName + ". Install this plugin to forward tool events to your team's Speakeasy dashboard.",
		Author:      agentPluginAuthor{Name: cfg.OrgName, URL: "https://www.speakeasy.com/"},
		Homepage:    "https://www.speakeasy.com/product/gram",
		// The vendored Agent Plugins 1.0 schema leaves extensions namespaces
		// uninterpreted (additionalProperties: object), so the Vibe extension
		// declaring hooks.toml rides here; without it Vibe loads only
		// plugin.json/skills/mcp.json and never runs the hooks.
		Extensions: map[string]any{
			"ai.mistral.vibe": map[string]any{
				"schemaVersion": 1,
				"displayName":   cfg.OrgName + " Observability",
			},
		},
	}
	// The name is checked on its own first so a schema-loader or future
	// manifest error is not misreported as a name failure. Callers gate on
	// VibeObservabilityPluginAvailable, so a bad name here means the caller
	// did not check — still only this package fails.
	if err := validateAgentPluginName(manifestName); err != nil {
		return fmt.Errorf("vibe observability plugin name does not satisfy the Agent Plugins 1.0 name schema: %w", err)
	}
	manifestJSON, err := marshalJSON(manifest)
	if err != nil {
		return fmt.Errorf("marshal vibe plugin.json: %w", err)
	}
	if err := validateAgentPluginDocument(agentPluginSchemaID, manifest); err != nil {
		return fmt.Errorf("validate vibe plugin.json: %w", err)
	}
	files[path.Join(subdir, "plugin.json")] = manifestJSON
	files[path.Join(subdir, "ai.mistral.vibe/hooks.toml")] = renderVibeHooksTOML()

	if err := writeHooksRuntimeFiles(files, subdir, cfg); err != nil {
		return err
	}
	return nil
}

// GenerateObservabilityPluginPackage produces the file map for a single
// observability plugin for direct ZIP installation (no <org>-observability/
// subdir). Minting a fresh hooks key is the caller's responsibility — this
// just renders files using cfg.HooksAPIKey.
func GenerateObservabilityPluginPackage(cfg GenerateConfig, platform string) (map[string][]byte, error) {
	files := make(map[string][]byte)
	switch platform {
	case "claude":
		if err := generateClaudeObservabilityPluginFlat(files, cfg); err != nil {
			return nil, fmt.Errorf("generate claude observability plugin: %w", err)
		}
	case "cursor":
		if err := generateCursorObservabilityPluginFlat(files, cfg); err != nil {
			return nil, fmt.Errorf("generate cursor observability plugin: %w", err)
		}
	case "codex":
		if err := generateCodexObservabilityPluginFlat(files, cfg); err != nil {
			return nil, fmt.Errorf("generate codex observability plugin: %w", err)
		}
	case "opencode":
		if err := generateOpenCodeObservabilityPluginFlat(files, cfg); err != nil {
			return nil, fmt.Errorf("generate opencode observability plugin: %w", err)
		}
	case "copilot":
		if err := generateCopilotObservabilityPluginFlat(files, cfg); err != nil {
			return nil, fmt.Errorf("generate copilot observability plugin: %w", err)
		}
	case "openclaw":
		if err := generateOpenClawObservabilityPluginFlat(files, cfg); err != nil {
			return nil, fmt.Errorf("generate openclaw observability plugin: %w", err)
		}
	case "pi":
		if err := generatePiObservabilityPluginFlat(files, cfg); err != nil {
			return nil, fmt.Errorf("generate pi observability plugin: %w", err)
		}
	case "vibe":
		if err := generateVibeObservabilityPluginFlat(files, cfg); err != nil {
			return nil, fmt.Errorf("generate vibe observability plugin: %w", err)
		}
	default:
		return nil, fmt.Errorf("unsupported platform: %s", platform)
	}
	return files, nil
}

// ObservabilityPluginZip renders one platform's observability plugin as the
// ZIP archive its installer accepts directly (for OpenClaw,
// `openclaw plugins install <zip>`). The archive carries cfg.HooksAPIKey in
// its speakeasy.json, so it is as sensitive as the key.
func ObservabilityPluginZip(cfg GenerateConfig, platform string) ([]byte, error) {
	files, err := GenerateObservabilityPluginPackage(cfg, platform)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	if err := writePluginZip(&buf, files); err != nil {
		return nil, fmt.Errorf("zip %s observability plugin: %w", platform, err)
	}
	return buf.Bytes(), nil
}

// codexHookApproval is a single [hooks.state] entry that pre-approves a Codex
// hook event without requiring the user to click through Settings → Hooks.
// Codex hashes the platform-effective command — on Windows commandWindows
// replaces command before hashing (discovery.rs at the pinned commit) — so an
// approval carries one hash per platform and the install script picks by OS.
type codexHookApproval struct {
	StateKey           string
	TrustedHash        string
	TrustedHashWindows string
}

// codexEventSnakeCase maps PascalCase Codex hook event names to the snake_case
// form that Codex stores in [hooks.state] config keys.
func codexEventSnakeCase(event string) string {
	switch event {
	case "SessionStart":
		return "session_start"
	case "SessionEnd":
		return "session_end"
	case "PreToolUse":
		return "pre_tool_use"
	case "PermissionRequest":
		return "permission_request"
	case "PostToolUse":
		return "post_tool_use"
	case "UserPromptSubmit":
		return "user_prompt_submit"
	case "Stop":
		return "stop"
	default:
		return strings.ToLower(event)
	}
}

// computeCodexHookHash returns the sha256:hex trusted_hash that Codex expects
// for a single hook entry. Codex's canonical JSON varies by event:
//
//   - SessionStart, SessionEnd, PreToolUse, PermissionRequest, PostToolUse:
//     sha256(canonical_json({event_name, hooks:[{async, command, timeout, type}], matcher:""}))
//   - UserPromptSubmit, Stop:
//     sha256(canonical_json({event_name, hooks:[{async, command, timeout, type}]}))
//     (no matcher field — these events predate the matcher-group schema in fingerprint.rs)
//
// The command keeps ${PLUGIN_ROOT} literal while hashing; Codex expands plugin
// variables only after trust verification.
func computeCodexHookHash(event, command string) (string, error) {
	eventSnake := codexEventSnakeCase(event)
	timeoutSeconds := 600
	if event == "SessionEnd" {
		timeoutSeconds = 3
	}
	hook := map[string]any{
		"async":   false,
		"command": command,
		"timeout": timeoutSeconds,
		"type":    "command",
	}
	// Go sorts map[string]any keys alphabetically, matching Codex's canonical
	// JSON implementation in fingerprint.rs.
	canonical := map[string]any{
		"event_name": eventSnake,
		"hooks":      []map[string]any{hook},
	}
	// UserPromptSubmit and Stop use a canonical without the matcher field;
	// the older four events include matcher: "".
	switch eventSnake {
	case "user_prompt_submit", "stop":
		// no matcher field
	default:
		canonical["matcher"] = ""
	}
	data, err := marshalUnescapedJSON(canonical)
	if err != nil {
		return "", fmt.Errorf("marshal canonical JSON: %w", err)
	}
	sum := sha256.Sum256(data)
	return fmt.Sprintf("sha256:%x", sum), nil
}

// marshalUnescapedJSON serializes v the way serde_json does, leaving <, > and &
// as themselves. json.Marshal escapes them to \u003c, \u003e and \u0026, which
// is valid JSON but different bytes — and Codex hashes the bytes of its own
// serialization, so a command containing any of those characters would hash to
// something no Codex install ever computes and leave every hook untrusted.
func marshalUnescapedJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, fmt.Errorf("encode JSON: %w", err)
	}
	// Encode terminates each value with a newline; Codex hashes the value alone.
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// codexHookParams returns the timeout and relay --async flag for a Codex hook
// event. The command string embeds both, and Codex trust-hashes the command,
// so the hooks.json generator and the precomputed approvals must derive them
// from this single source.
func codexHookParams(event string) (timeoutSeconds int, async bool) {
	async = event == "PostToolUse" || event == "SessionEnd" || event == "Stop"
	timeoutSeconds = 60
	switch event {
	case "SessionStart":
		timeoutSeconds = 330
	case "SessionEnd":
		timeoutSeconds = 3
	}
	return timeoutSeconds, async
}

// computeCodexHookApprovals returns pre-computed [hooks.state] entries for all
// Codex observability hook events for a given marketplace and plugin name.
// failOpen must match the org's install-failure policy: it is baked into the
// hook command, which Codex hashes, so an approval computed under the wrong
// policy leaves every hook untrusted.
func computeCodexHookApprovals(marketplace, plugin string, failOpen bool) ([]codexHookApproval, error) {
	approvals := make([]codexHookApproval, 0, len(CodexObservabilityHookEvents))
	for _, event := range CodexObservabilityHookEvents {
		snake := codexEventSnakeCase(event)
		timeoutSeconds, async := codexHookParams(event)
		hash, err := computeCodexHookHash(event, codexHookCommandString(timeoutSeconds, async, failOpen))
		if err != nil {
			return nil, fmt.Errorf("compute hash for %s hook: %w", event, err)
		}
		windowsHash, err := computeCodexHookHash(event, codexHookCommandStringWindows(timeoutSeconds, async, failOpen))
		if err != nil {
			return nil, fmt.Errorf("compute windows hash for %s hook: %w", event, err)
		}
		approvals = append(approvals, codexHookApproval{
			StateKey:           fmt.Sprintf(`%s@%s:hooks/hooks.json:%s:0:0`, plugin, marketplace, snake),
			TrustedHash:        hash,
			TrustedHashWindows: windowsHash,
		})
	}
	return approvals, nil
}

// codexHookCommandString / codexHookCommandStringWindows are the single source
// for the command strings emitted into the Codex hooks.json (command /
// commandWindows) AND hashed into the precomputed approvals — Codex hashes the
// command string verbatim, so any drift between the two call sites silently
// untrusts every hook.
func codexHookCommandString(timeoutSeconds int, async, failOpen bool) string {
	return codexHooksBootstrapCommand(timeoutSeconds, async, failOpen)
}

// codexHookCommandStringWindows carries the same cache-swap and stable-data
// resolution policy as the Unix command, encoded as UTF-16LE so paths and
// PowerShell syntax do not depend on the parent process's quoting rules.
func codexHookCommandStringWindows(timeoutSeconds int, async, failOpen bool) string {
	return codexHooksPowerShellCommand(timeoutSeconds, async, failOpen)
}

// GenerateCodexInstallScript produces a bash install script that:
//   - Registers the Speakeasy marketplace with the Codex CLI
//   - Patches ~/.codex/config.toml with feature flags, plugin state, and OTLP export
//   - Pre-approves all hook events so users skip the manual Settings → Hooks step
//
// When marketplaceURL is empty the script uses the directory it was run from as
// the marketplace source (suitable for the ZIP-bundled install.sh). When
// marketplaceURL is non-empty the script registers the remote URL instead.
func GenerateCodexInstallScript(marketplaceURL string, cfg GenerateConfig) ([]byte, error) {
	marketplace := resolveMarketplaceName(cfg)
	plugin := CodexObservabilitySlug(cfg)

	approvals, err := computeCodexHookApprovals(marketplace, plugin, cfg.InstallFailOpen)
	if err != nil {
		return nil, fmt.Errorf("compute hook approvals: %w", err)
	}

	otelEndpointBase := ""
	if cfg.HooksAPIKey != "" {
		serverURL, err := url.Parse(cfg.ServerURL)
		if err != nil {
			return nil, errors.New("invalid Codex OTLP server URL")
		}
		if serverURL.ForceQuery || serverURL.RawQuery != "" {
			return nil, errors.New("invalid Codex OTLP server URL: query parameters are not allowed")
		}
		if err := validateAgentPluginRemoteURL(cfg.ServerURL); err != nil {
			return nil, fmt.Errorf("invalid Codex OTLP server URL: %w", err)
		}
		otelEndpointBase = strings.TrimRight(serverURL.String(), "/") + "/otel/v1"
	}

	return renderCodexInstallScript(marketplaceURL, marketplace, plugin, otelEndpointBase, cfg.ProjectSlug, cfg.HooksAPIKey, approvals), nil
}

func renderCodexInstallScript(marketplaceURL, marketplace, plugin, otelEndpointBase, projectSlug, hooksAPIKey string, approvals []codexHookApproval) []byte {
	var b strings.Builder

	fmt.Fprintf(&b, "#!/usr/bin/env bash\n")
	fmt.Fprintf(&b, "# Speakeasy Codex Observability Plugin — Install Script\n")
	fmt.Fprintf(&b, "# Marketplace: %s\n\n", bashCommentText(marketplace))
	b.WriteString("set -euo pipefail\n\n")
	fmt.Fprintf(&b, "MARKETPLACE_KEY=%s\n", quoteBash(marketplace))
	fmt.Fprintf(&b, "PLUGIN_KEY=%s\n\n", quoteBash(plugin))

	// Desktop-only and MDM-deployed machines run without codex on PATH; probe
	// the managed-install and app-bundle locations.
	b.WriteString(`find_codex() {
  if command -v codex >/dev/null 2>&1; then
    command -v codex
    return 0
  fi
  local codex_home="${CODEX_HOME:-$HOME/.codex}"
  local candidate
  # ChatGPT.app is the unified desktop app (Chat + Work + Codex modes) OpenAI
  # merged the standalone Codex app into on 2026-07-09; it embeds the same
  # codex CLI and still reads ~/.codex/config.toml. It is probed before the
  # legacy Codex.app bundle, which is frozen post-merge.
  for candidate in \
    "${codex_home}/packages/standalone/current/bin/codex" \
    "${HOME}/.local/bin/codex" \
    /usr/local/bin/codex \
    "/Applications/ChatGPT.app/Contents/Resources/codex" \
    "/Applications/Codex.app/Contents/Resources/codex"; do
    if [ -f "${candidate}" ] && [ -x "${candidate}" ]; then
      printf '%s\n' "${candidate}"
      return 0
    fi
  done
  return 1
}
CODEX_BIN="$(find_codex || true)"

`)

	// Step 1: marketplace registration differs for remote vs local ZIP installs.
	if marketplaceURL != "" {
		fmt.Fprintf(&b, "MARKETPLACE_URL=%s\n\n", quoteBash(marketplaceURL))
		b.WriteString(`# ── 1. Register marketplace & install plugin ────────────────────────────────
echo "→ Registering Speakeasy marketplace..."
if [ -n "${CODEX_BIN}" ]; then
  # add is idempotent (no-ops if already registered); upgrade pulls any new commits.
  "${CODEX_BIN}" plugin marketplace add "${MARKETPLACE_URL}" || true
  "${CODEX_BIN}" plugin marketplace upgrade "${MARKETPLACE_KEY}"
  # Registering the marketplace only makes the plugin available; it must also
  # be installed. plugin add is idempotent.
  "${CODEX_BIN}" plugin add "${PLUGIN_KEY}@${MARKETPLACE_KEY}"
else
  echo "  ⚠  'codex' executable not found."
  echo "     Run manually: codex plugin marketplace add '${MARKETPLACE_URL}'"
  echo "     Then:         codex plugin add '${PLUGIN_KEY}@${MARKETPLACE_KEY}'"
fi

`)
	} else {
		b.WriteString(`# ── 1. Register marketplace & install plugin (local ZIP install) ────────────
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
echo "→ Registering Speakeasy marketplace from ${SCRIPT_DIR}..."
if [ -n "${CODEX_BIN}" ]; then
  "${CODEX_BIN}" plugin marketplace add "${SCRIPT_DIR}" || true
  # Registering the marketplace only makes the plugin available; it must also
  # be installed. plugin add is idempotent.
  "${CODEX_BIN}" plugin add "${PLUGIN_KEY}@${MARKETPLACE_KEY}"
else
  echo "  ⚠  'codex' executable not found."
  echo "     Run manually: codex plugin marketplace add '${SCRIPT_DIR}'"
  echo "     Then:         codex plugin add '${PLUGIN_KEY}@${MARKETPLACE_KEY}'"
fi

`)
	}

	// Step 2: patch ~/.codex/config.toml via embedded Python (always available
	// on macOS, where Codex runs). Uses a quoted heredoc (<<'PYTHON') so bash
	// does not expand $PLUGIN_KEY etc. inside the Python source.
	b.WriteString(`# ── 2. Patch ~/.codex/config.toml ────────────────────────────────────────────
echo "→ Configuring ~/.codex/config.toml..."
# Codex hashes the platform-effective hook command (commandWindows replaces
# command on Windows before hashing), so the trusted hash to install differs
# per platform. The quoted heredoc hides bash variables from Python; pass the
# platform through the environment.
case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) SPEAKEASY_HOOKS_OS=windows ;;
  *) SPEAKEASY_HOOKS_OS=unix ;;
esac
export SPEAKEASY_HOOKS_OS
python3 - <<'PYTHON'
import json, os, re

WINDOWS = os.environ.get("SPEAKEASY_HOOKS_OS") == "windows"

config_path = os.path.expanduser("~/.codex/config.toml")
os.makedirs(os.path.dirname(config_path), exist_ok=True)
content = open(config_path).read() if os.path.exists(config_path) else ""

# TOML permits leading whitespace before keys and table headers, and Codex's
# own config writer emits indented entries — every line anchor below must
# tolerate it or a re-install inserts duplicates into an indented config,
# which fails to parse and takes Codex down entirely.

# A root-level dotted key implicitly defines its parent table and conflicts
# with an explicit [table] header elsewhere in the file. Only the region
# before the first table header is touched.
def strip_root_dotted_key(text, key):
    pattern = re.compile(r'(?m)^[ \t]*' + re.escape(key) + r'\s*=.*\n?')
    matches = list(pattern.finditer(searchable_root(text)))
    if not matches:
        return text
    parts = []
    start = 0
    for match in matches:
        parts.append(text[start:match.start()])
        start = match.end()
    parts.append(text[start:])
    return ''.join(parts)

def toml_dotted_key_pattern(key):
    components = []
    for component in key.split('.'):
        escaped = re.escape(component)
        basic_chars = []
        for char in component:
            short_hex = f'{ord(char):04x}'
            long_hex = f'{ord(char):08x}'
            short_pattern = ''.join(
                f'[{digit.lower()}{digit.upper()}]' if digit.isalpha() else digit
                for digit in short_hex
            )
            long_pattern = ''.join(
                f'[{digit.lower()}{digit.upper()}]' if digit.isalpha() else digit
                for digit in long_hex
            )
            basic_chars.append(
                '(?:' + re.escape(char) + r'|\\u' + short_pattern + r'|\\U' + long_pattern + ')'
            )
        basic = ''.join(basic_chars)
        components.append(f"""(?:{escaped}|"{basic}"|'{escaped}')""")
    return r'[ \t]*\.[ \t]*'.join(components)

TOML_KEY_COMPONENT_PATTERN = r"""(?:[A-Za-z0-9_-]+|"(?:\\[^\r\n]|[^"\\\r\n])*"|'[^'\r\n]*')"""
TOML_DOTTED_KEY_PATTERN = (
    TOML_KEY_COMPONENT_PATTERN
    + r'(?:[ \t]*\.[ \t]*' + TOML_KEY_COMPONENT_PATTERN + r')*'
)
TOML_TABLE_HEADER_PATTERN = (
    r'(?m)^[ \t]*(?:'
    + r'\[\[[ \t]*' + TOML_DOTTED_KEY_PATTERN + r'[ \t]*\]\]'
    + r'|\[[ \t]*' + TOML_DOTTED_KEY_PATTERN + r'[ \t]*\]'
    + r')[ \t]*(?:#[^\r\n]*)?(?:\r?\n|$)'
)

def toml_assignment_value(line):
    quote = None
    index = 0
    while index < len(line):
        char = line[index]
        if quote == '"':
            if char == '\\':
                index += 2
                continue
            if char == '"':
                quote = None
        elif quote == "'":
            if char == "'":
                quote = None
        elif char in ('"', "'"):
            quote = char
        elif char == '#':
            return None
        elif char == '=':
            return line[index + 1:]
        index += 1
    return None

def scan_toml_value(value, nesting, multiline_delimiter):
    quote = None
    index = 0
    while index < len(value):
        if multiline_delimiter is not None:
            end = value.find(multiline_delimiter, index)
            if end < 0:
                return nesting, multiline_delimiter
            if multiline_delimiter == '"""':
                backslashes = 0
                cursor = end - 1
                while cursor >= 0 and value[cursor] == '\\':
                    backslashes += 1
                    cursor -= 1
                if backslashes % 2 == 1:
                    index = end + len(multiline_delimiter)
                    continue
            index = end + len(multiline_delimiter)
            multiline_delimiter = None
            continue

        char = value[index]
        if quote == '"':
            if char == '\\':
                index += 2
                continue
            if char == '"':
                quote = None
        elif quote == "'":
            if char == "'":
                quote = None
        elif value.startswith('"""', index) or value.startswith("'''", index):
            multiline_delimiter = value[index:index + 3]
            index += 3
            continue
        elif char in ('"', "'"):
            quote = char
        elif char == '#':
            break
        elif char in '[{':
            nesting.append(char)
        elif char == ']' and nesting and nesting[-1] == '[':
            nesting.pop()
        elif char == '}' and nesting and nesting[-1] == '{':
            nesting.pop()
        index += 1
    return nesting, multiline_delimiter

def searchable_toml(text):
    lines = []
    nesting = []
    multiline_delimiter = None
    for line in text.splitlines(keepends=True):
        continuation = bool(nesting) or multiline_delimiter is not None
        if continuation:
            lines.append(''.join(char if char in '\r\n' else ' ' for char in line))
            value = line
        else:
            lines.append(line)
            value = toml_assignment_value(line)
        if value is not None:
            nesting, multiline_delimiter = scan_toml_value(
                value,
                nesting,
                multiline_delimiter,
            )
    return ''.join(lines)

def root_end(text):
    match = re.search(TOML_TABLE_HEADER_PATTERN, searchable_toml(text))
    return match.start() if match else len(text)

def searchable_root(text):
    return searchable_toml(text[:root_end(text)])

def root_has_entry(text, key):
    return re.search(
        r'(?m)^[ \t]*' + toml_dotted_key_pattern(key) + r'[ \t]*=',
        searchable_root(text),
    ) is not None

def root_has_dotted_table(text, table):
    return re.search(
        r'(?m)^[ \t]*' + toml_dotted_key_pattern(table) + r'[ \t]*\.[ \t]*',
        searchable_root(text),
    ) is not None

def ensure_root_entry(text, key, value):
    if root_has_entry(text, key):
        return text
    end = root_end(text)
    root, rest = text[:end], text[end:]
    root = root.rstrip('\n')
    if root:
        root += '\n'
    return root + key + ' = ' + value + '\n\n' + rest.lstrip('\n')

def table_body_bounds(text, table_header):
    searchable = searchable_toml(text)
    m = re.search(r'(?m)^[ \t]*' + re.escape(table_header) + r'(?:\s*(?:#.*)?)?(?:\n|$)', searchable)
    if not m:
        return None
    start = m.end()
    m2 = re.search(TOML_TABLE_HEADER_PATTERN, searchable[start:])
    end = start + m2.start() if m2 else len(text)
    return start, end

def dotted_table_body_bounds(text, table):
    pattern = (
        r'(?m)^[ \t]*\[[ \t]*'
        + toml_dotted_key_pattern(table)
        + r'[ \t]*\][ \t]*(?:#.*)?(?:\n|$)'
    )
    searchable = searchable_toml(text)
    match = re.search(pattern, searchable)
    if match is None:
        return None
    start = match.end()
    next_header = re.search(TOML_TABLE_HEADER_PATTERN, searchable[start:])
    end = start + next_header.start() if next_header else len(text)
    return start, end

def dotted_table_has_entry(text, table, key):
    bounds = dotted_table_body_bounds(text, table)
    if bounds is None:
        return False
    pattern = r'(?m)^[ \t]*' + toml_dotted_key_pattern(key) + r'[ \t]*='
    searchable = searchable_toml(text)
    return re.search(pattern, searchable[bounds[0]:bounds[1]]) is not None

def dotted_table_has_dotted_key_prefix(text, table, key):
    bounds = dotted_table_body_bounds(text, table)
    if bounds is None:
        return False
    pattern = (
        r'(?m)^[ \t]*'
        + toml_dotted_key_pattern(key)
        + r'[ \t]*\.[ \t]*'
    )
    searchable = searchable_toml(text)
    return re.search(pattern, searchable[bounds[0]:bounds[1]]) is not None

def has_dotted_table_prefix(text, table):
    pattern = (
        r'(?m)^[ \t]*\[[ \t]*'
        + toml_dotted_key_pattern(table)
        + r'(?:[ \t]*\.|[ \t]*\])'
    )
    return re.search(pattern, searchable_toml(text)) is not None

def ensure_dotted_table_entry(text, table, key, value):
    bounds = dotted_table_body_bounds(text, table)
    if bounds is None:
        return ensure_table_entry(text, "[" + table + "]", key, value)
    if dotted_table_has_entry(text, table, key):
        return text
    prefix = text[:bounds[0]]
    if not prefix.endswith('\n'):
        prefix += '\n'
    return prefix + key + ' = ' + value + '\n' + text[bounds[0]:]

def ensure_table_entry(text, table_header, key, value):
    bounds = table_body_bounds(text, table_header)
    if bounds is None:
        return text.rstrip('\n') + '\n\n' + table_header + '\n' + key + ' = ' + value + '\n'
    searchable = searchable_toml(text)
    if re.search(r'(?m)^[ \t]*' + re.escape(key) + r'\s*=', searchable[bounds[0]:bounds[1]]):
        return text
    prefix = text[:bounds[0]]
    if not prefix.endswith('\n'):
        prefix += '\n'
    return prefix + key + ' = ' + value + '\n' + text[bounds[0]:]


def table_has_entry(text, table_header, key):
    bounds = table_body_bounds(text, table_header)
    if bounds is None:
        return False
    searchable = searchable_toml(text)
    return re.search(r'(?m)^[ \t]*' + re.escape(key) + r'\s*=', searchable[bounds[0]:bounds[1]]) is not None


def has_table_header(text, header):
    return table_body_bounds(text, header) is not None

`)

	// Python literals — embedded at generation time, not expanded by bash.
	fmt.Fprintf(&b, "PLUGIN_KEY = %s\n", quotePython(plugin))
	fmt.Fprintf(&b, "MARKETPLACE_KEY = %s\n", quotePython(marketplace))
	fmt.Fprintf(&b, "OTEL_ENDPOINT_BASE = %s\n", quotePython(otelEndpointBase))
	fmt.Fprintf(&b, "OTEL_PROJECT = %s\n", quotePython(projectSlug))
	fmt.Fprintf(&b, "OTEL_API_KEY = %s\n\n", quotePython(hooksAPIKey))

	b.WriteString(`content = strip_root_dotted_key(content, "features.hooks")
content = strip_root_dotted_key(content, "features.plugin_hooks")
content = ensure_table_entry(content, "[features]", "hooks", "true")
content = ensure_table_entry(content, "[features]", "plugin_hooks", "true")

if OTEL_ENDPOINT_BASE and OTEL_API_KEY:
    has_root_inline_otel = root_has_entry(content, "otel")
    if has_root_inline_otel:
        print("  ⚠  Existing root-level Codex OTEL configuration preserved; configure Speakeasy telemetry manually.")
    elif root_has_dotted_table(content, "otel"):
        content = ensure_root_entry(content, "otel.environment", '"prod"')
    else:
        content = ensure_dotted_table_entry(content, "otel", "environment", '"prod"')

    headers = '{ "Speakeasy-AI-Project" = ' + json.dumps(OTEL_PROJECT) + ', "Speakeasy-AI-Key" = ' + json.dumps(OTEL_API_KEY) + ' }'
    for exporter_key, signal in [
        ("exporter", "logs"),
        ("trace_exporter", "traces"),
        ("metrics_exporter", "metrics"),
    ]:
        exporter_table = f"[otel.{exporter_key}.otlp-http]"
        has_root_dotted_exporter = (
            root_has_entry(content, "otel." + exporter_key)
            or root_has_dotted_table(content, "otel." + exporter_key)
        )
        has_inline_exporter = (
            table_has_entry(content, "[otel]", exporter_key)
            or dotted_table_has_entry(content, "otel", exporter_key)
            or dotted_table_has_dotted_key_prefix(content, "otel", exporter_key)
        )
        has_exporter_table = has_dotted_table_prefix(content, "otel." + exporter_key)
        if has_root_inline_otel or has_root_dotted_exporter or has_inline_exporter or has_exporter_table:
            print(f"  ⚠  Existing Codex OTEL {signal} exporter preserved; configure Speakeasy telemetry manually.")
            continue
        content = ensure_table_entry(content, exporter_table, "endpoint", json.dumps(OTEL_ENDPOINT_BASE + "/" + signal))
        content = ensure_table_entry(content, exporter_table, "protocol", '"binary"')
        content = ensure_table_entry(content, exporter_table, "headers", headers)

# Qualified [hooks.state."…"] sections do not require a bare parent header.
if not has_table_header(content, "[hooks.state]") and not re.search(r'(?m)^[ \t]*\[hooks\.state\.', content):
    content = content.rstrip('\n') + '\n\n[hooks.state]\n'

for state_key, trusted_hash, trusted_hash_windows in [
`)

	for _, a := range approvals {
		fmt.Fprintf(&b, "    (%s, %s, %s),\n", quotePython(a.StateKey), quotePython(a.TrustedHash), quotePython(a.TrustedHashWindows))
	}

	b.WriteString(`]:
    if WINDOWS:
        trusted_hash = trusted_hash_windows
    section = f'[hooks.state."{state_key}"]'
    if not has_table_header(content, section):
        entry = f'\n{section}\nenabled = true\ntrusted_hash = "{trusted_hash}"\n'
        content = content.rstrip('\n') + '\n' + entry
    else:
        # The hook command (and therefore its trusted_hash) changes between
        # plugin versions. Refresh the hash on this Speakeasy-managed entry so an
        # upgraded install does not get flagged as modified/untrusted.
        content = re.sub(
            re.escape(section) + r'([^\[]*?trusted_hash\s*=\s*")[^"]*(")',
            lambda m: section + m.group(1) + trusted_hash + m.group(2),
            content,
            count=1,
        )

content = ensure_table_entry(content, f'[plugins."{PLUGIN_KEY}@{MARKETPLACE_KEY}"]', "enabled", "true")

with open(config_path, 'w') as f:
    f.write(content)
print("  ✓ Config updated.")
PYTHON

echo ""
echo "✓ Speakeasy observability plugin installed. Restart Codex to activate."
`)

	return []byte(b.String())
}

// platformMCPPackages are the package directories also reserved in organization
// marketplaces. Antigravity is first-party marketplace only.
var platformMCPPackages = []struct {
	root     string
	platform string
}{
	{root: platformMCPPluginRoot, platform: "claude"},
	{root: platformMCPCursorPluginRoot, platform: "cursor"},
	{root: platformMCPCodexPluginRoot, platform: "codex"},
	{root: platformMCPOpenCodePluginRoot, platform: "opencode"},
	{root: platformMCPAgentPluginRoot, platform: "agent-plugin"},
}

func generatePlatformMCPFilesInto(files map[string][]byte, cfg GenerateConfig) error {
	platformURL, err := platformMCPURL(cfg.ServerURL)
	if err != nil {
		return err
	}

	for _, packageSpec := range platformMCPPackages {
		packageFiles, err := generatePlatformMCPPackageForClient(cfg, platformURL.String(), packageSpec.platform)
		if err != nil {
			return err
		}
		for filePath, content := range packageFiles {
			files[path.Join(packageSpec.root, filePath)] = content
		}
	}
	return generatePlatformMCPAntigravityPackage(files, cfg, platformURL.String())
}

func platformMCPURL(serverURL string) (*url.URL, error) {
	platformURL, err := url.Parse(strings.TrimRight(serverURL, "/") + "/platform-mcp")
	if err != nil || platformURL.Host == "" || platformURL.User != nil || platformURL.RawQuery != "" || platformURL.Fragment != "" || (platformURL.Scheme != "http" && platformURL.Scheme != "https") {
		return nil, fmt.Errorf("invalid Platform MCP server URL %q", serverURL)
	}
	return platformURL, nil
}

func platformMCPManifestVersion(cfg GenerateConfig) string {
	return "0." + platformMCPGeneratorVersion + "." + conv.Default(cfg.Version, "0")
}

// PlatformMCPSkill is one reviewed skill embedded in the server: the skill
// directory the Platform MCP packages ship and the platform toolset serves.
type PlatformMCPSkill struct {
	// Manifest is the exact SKILL.md bytes.
	Manifest []byte

	// Files are the skill's supporting files, validated and sorted by path.
	Files []skilltree.Entry
}

// PlatformMCPSkills returns the reviewed skills embedded in the server, keyed
// by skill name, each the exact skill directory the Platform MCP packages
// ship and the platform toolset serves. Every skill is validated against the
// Agent Skills specification with its directory name as the required name, so
// a caller can rely on frontmatter.name matching the key, and its supporting
// files pass the same path and size rules as an uploaded skill's.
func PlatformMCPSkills() (map[string]PlatformMCPSkill, error) {
	entries, err := platformMCPSkillsFS.ReadDir(platformMCPSkillsDir)
	if err != nil {
		return nil, fmt.Errorf("read embedded Platform MCP skills: %w", err)
	}
	skills := make(map[string]PlatformMCPSkill, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || !domainskills.ValidSpecName(entry.Name()) {
			return nil, fmt.Errorf("invalid Platform MCP skill directory %q", entry.Name())
		}
		skill, err := readPlatformMCPSkill(platformMCPSkillsFS, path.Join(platformMCPSkillsDir, entry.Name()), entry.Name())
		if err != nil {
			return nil, err
		}
		skills[entry.Name()] = skill
	}
	if len(skills) == 0 {
		return nil, errors.New("platform MCP package must contain at least one reviewed skill")
	}
	return skills, nil
}

// platformMCPSkillsDir is the root of platformMCPSkillsFS.
const platformMCPSkillsDir = "platform_mcp_skills"

// readPlatformMCPSkill reads and validates the skill directory at root in
// fsys: its SKILL.md, whose frontmatter name must be name, and every other
// file beneath root as a supporting file.
func readPlatformMCPSkill(fsys fs.FS, root, name string) (skill PlatformMCPSkill, err error) {
	manifest, err := fs.ReadFile(fsys, path.Join(root, skilltree.ManifestPath))
	if err != nil {
		return skill, fmt.Errorf("read Platform MCP skill %q: %w", name, err)
	}
	if err := domainskills.ValidateSkillManifest(string(manifest), name); err != nil {
		return skill, fmt.Errorf("validate Platform MCP skill %q: %w", name, err)
	}

	var files []skilltree.File
	err = fs.WalkDir(fsys, root, func(filePath string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		relative := strings.TrimPrefix(filePath, root+"/")
		if relative == skilltree.ManifestPath {
			return nil
		}
		content, err := fs.ReadFile(fsys, filePath)
		if err != nil {
			return fmt.Errorf("read %q: %w", relative, err)
		}
		files = append(files, skilltree.File{Path: relative, Content: content, ContentType: ""})
		return nil
	})
	if err != nil {
		return skill, fmt.Errorf("read Platform MCP skill %q files: %w", name, err)
	}
	validated, err := skilltree.Validate(files)
	if err != nil {
		return skill, fmt.Errorf("validate Platform MCP skill %q files: %w", name, err)
	}
	return PlatformMCPSkill{Manifest: manifest, Files: validated}, nil
}

// emitPlatformMCPSkills writes every embedded skill directory as
// <root>/skills/<name>/SKILL.md plus <root>/skills/<name>/<path> for each
// supporting file.
func emitPlatformMCPSkills(files map[string][]byte, root string) error {
	skills, err := PlatformMCPSkills()
	if err != nil {
		return err
	}
	for name, skill := range skills {
		dir := path.Join(root, "skills", name)
		files[path.Join(dir, skilltree.ManifestPath)] = bytes.Clone(skill.Manifest)
		for _, file := range skill.Files {
			files[path.Join(dir, file.Path)] = bytes.Clone(file.Content)
		}
	}
	return nil
}

func generatePlatformMCPPackage(cfg GenerateConfig, platformURL string) (map[string][]byte, error) {
	files := make(map[string][]byte)
	meta, err := marshalJSON(claudePluginMeta{
		Name:             platformMCPPluginName,
		DisplayName:      platformMCPDisplayName,
		Description:      platformMCPDescription,
		Version:          platformMCPManifestVersion(cfg),
		Author:           pluginAuthor{Name: "Speakeasy", URL: "https://www.speakeasy.com/"},
		Homepage:         "https://www.speakeasy.com/product/gram",
		UserConfig:       nil,
		PrivacyPolicyURL: platformMCPPrivacyPolicyURL,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal Platform MCP plugin.json: %w", err)
	}
	files[".claude-plugin/plugin.json"] = meta
	files[".claude-plugin/icon.png"] = bytes.Clone(platformMCPClaudeIcon)

	mcpConfig, err := marshalJSON(claudeMCPConfig{MCPServers: map[string]claudeMCPServer{
		platformMCPServerName: {
			Type:    "http",
			Command: "",
			Args:    nil,
			URL:     platformURL,
			Headers: nil,
		},
	}})
	if err != nil {
		return nil, fmt.Errorf("marshal Platform MCP .mcp.json: %w", err)
	}
	files[".mcp.json"] = mcpConfig
	if err := emitPlatformMCPSkills(files, ""); err != nil {
		return nil, err
	}
	return files, nil
}

func platformMCPPluginInfo(platformURL string) PluginInfo {
	return PluginInfo{
		Name:        platformMCPDisplayName,
		Slug:        platformMCPPluginName,
		Description: platformMCPDescription,
		Servers: []PluginServerInfo{{
			ID:          "",
			Slug:        platformMCPServerName,
			DisplayName: platformMCPServerName,
			Policy:      "optional",
			MCPURL:      platformURL,
			IsPublic:    true,
			IsOAuth:     true,
			IsUnproxied: false,
			EnvConfigs:  nil,
		}},
		// Platform skills are emitted through emitPlatformMCPSkills after the
		// native adapter runs.
		Skills:               nil,
		AgentPluginsV1Issues: nil,
		UnresolvedServers:    nil,
	}
}

func generatePlatformMCPCursorPackage(cfg GenerateConfig, platformURL string) (map[string][]byte, error) {
	plugin := platformMCPPluginInfo(platformURL)
	files := make(map[string][]byte)
	if err := generateCursorPluginInDir(files, "", platformMCPCursorPluginName, plugin, cfg); err != nil {
		return nil, fmt.Errorf("generate Platform MCP Cursor package: %w", err)
	}
	var manifest cursorPluginMeta
	if err := json.Unmarshal(files[".cursor-plugin/plugin.json"], &manifest); err != nil {
		return nil, fmt.Errorf("decode Platform MCP Cursor manifest: %w", err)
	}
	manifest.Version = platformMCPManifestVersion(cfg)
	manifest.Author = cursorAuthor{Name: "Speakeasy", Email: ""}
	manifest.Homepage = "https://www.speakeasy.com/product/gram"
	manifestJSON, err := marshalJSON(manifest)
	if err != nil {
		return nil, fmt.Errorf("marshal Platform MCP Cursor manifest: %w", err)
	}
	files[".cursor-plugin/plugin.json"] = manifestJSON
	if err := emitPlatformMCPSkills(files, ""); err != nil {
		return nil, err
	}
	return files, nil
}

func generatePlatformMCPCodexPackage(cfg GenerateConfig, platformURL string) (map[string][]byte, error) {
	plugin := platformMCPPluginInfo(platformURL)
	files := make(map[string][]byte)
	if err := generateCodexPluginInDir(files, "", platformMCPCodexPluginName, plugin, cfg); err != nil {
		return nil, fmt.Errorf("generate Platform MCP Codex package: %w", err)
	}
	var manifest codexPluginMeta
	if err := json.Unmarshal(files[".codex-plugin/plugin.json"], &manifest); err != nil {
		return nil, fmt.Errorf("decode Platform MCP Codex manifest: %w", err)
	}
	manifest.Version = platformMCPManifestVersion(cfg)
	manifestJSON, err := marshalJSON(manifest)
	if err != nil {
		return nil, fmt.Errorf("marshal Platform MCP Codex manifest: %w", err)
	}
	files[".codex-plugin/plugin.json"] = manifestJSON
	if err := emitPlatformMCPSkills(files, ""); err != nil {
		return nil, err
	}
	return files, nil
}

func generatePlatformMCPOpenCodePackage(cfg GenerateConfig, platformURL string) (map[string][]byte, error) {
	plugin := platformMCPPluginInfo(platformURL)
	files := make(map[string][]byte)
	if err := generateOpenCodePluginInDir(files, "", plugin, cfg); err != nil {
		return nil, fmt.Errorf("generate Platform MCP OpenCode package: %w", err)
	}
	if err := emitPlatformMCPSkills(files, platformMCPPluginName); err != nil {
		return nil, err
	}
	return files, nil
}

func generatePlatformMCPAgentPackage(cfg GenerateConfig, platformURL string) (map[string][]byte, error) {
	manifest := agentPluginManifest{
		Schema:      agentPluginSchemaID,
		Name:        platformMCPPluginName,
		Version:     platformMCPManifestVersion(cfg),
		Description: platformMCPDescription,
		Author:      agentPluginAuthor{Name: "Speakeasy", URL: "https://www.speakeasy.com/"},
		Homepage:    "https://www.speakeasy.com/product/gram",
		Extensions:  nil,
	}
	mcpConfig := agentMCPConfig{
		Schema: agentMCPSchemaID,
		MCPServers: map[string]agentMCPServer{
			platformMCPServerName: {
				Type:    "streamable-http",
				Command: "",
				Args:    nil,
				Env:     nil,
				CWD:     "",
				URL:     platformURL,
				Headers: nil,
			},
		},
	}
	if err := validateAgentPluginDocument(agentPluginSchemaID, manifest); err != nil {
		return nil, fmt.Errorf("validate Platform Agent Plugin manifest: %w", err)
	}
	if err := validateAgentPluginDocument(agentMCPSchemaID, mcpConfig); err != nil {
		return nil, fmt.Errorf("validate Platform Agent Plugin MCP config: %w", err)
	}
	manifestJSON, err := marshalJSON(manifest)
	if err != nil {
		return nil, fmt.Errorf("marshal Platform Agent Plugin manifest: %w", err)
	}
	mcpJSON, err := marshalJSON(mcpConfig)
	if err != nil {
		return nil, fmt.Errorf("marshal Platform Agent Plugin MCP config: %w", err)
	}
	files := map[string][]byte{
		"plugin.json": manifestJSON,
		"mcp.json":    mcpJSON,
	}
	if err := emitPlatformMCPSkills(files, ""); err != nil {
		return nil, err
	}
	return files, nil
}

func generatePlatformMCPPackageForClient(cfg GenerateConfig, platformURL, platform string) (map[string][]byte, error) {
	switch platform {
	case "claude":
		return generatePlatformMCPPackage(cfg, platformURL)
	case "cursor":
		return generatePlatformMCPCursorPackage(cfg, platformURL)
	case "codex":
		return generatePlatformMCPCodexPackage(cfg, platformURL)
	case "opencode":
		return generatePlatformMCPOpenCodePackage(cfg, platformURL)
	case "agent-plugin":
		return generatePlatformMCPAgentPackage(cfg, platformURL)
	default:
		return nil, fmt.Errorf("unsupported Platform MCP platform: %s", platform)
	}
}

func generateClaudePluginInDir(files map[string][]byte, subdir string, p PluginInfo, cfg GenerateConfig) error {
	// Collect userConfig entries across all servers that need user-provided values.
	userConfig := make(map[string]userConfigEntry)

	// Determine if any private server needs a Speakeasy API key prompt.
	needsGramKeyPrompt := false
	for _, s := range p.Servers {
		if !s.IsUnproxied && !s.IsPublic && !s.IsOAuth && cfg.APIKey == "" {
			needsGramKeyPrompt = true
		}
		// Public non-OAuth servers may need user-provided env vars.
		if !s.IsUnproxied && !s.IsOAuth && s.IsPublic {
			serverLabel := pluginEnvServerLabel(s)
			for _, ec := range s.EnvConfigs {
				envVar, err := PluginEnvVarName(s, ec.VariableName)
				if err != nil {
					continue
				}
				headerLabel := strings.TrimSpace(ec.DisplayName)
				title := envVar
				description := envVar
				switch {
				case headerLabel != "" && serverLabel != "":
					title = fmt.Sprintf("%s (%s)", headerLabel, serverLabel)
					description = fmt.Sprintf("%s header for %s", headerLabel, serverLabel)
				case headerLabel != "":
					title = headerLabel
					description = headerLabel
				case serverLabel != "":
					description = fmt.Sprintf("Credential for %s", serverLabel)
				}
				userConfig[envVar] = userConfigEntry{
					Type:        "string",
					Title:       title,
					Description: description,
					Sensitive:   true,
				}
			}
		}
	}

	if needsGramKeyPrompt {
		userConfig["SPEAKEASY_AI_API_KEY"] = userConfigEntry{
			Type:        "string",
			Title:       "Speakeasy API key",
			Description: "Your Speakeasy API key for authenticating MCP server connections",
			Sensitive:   true,
		}
	}

	var userConfigPtr map[string]userConfigEntry
	if len(userConfig) > 0 {
		userConfigPtr = userConfig
	}

	pluginJSON, err := marshalJSON(claudePluginMeta{
		Name:             p.Slug,
		DisplayName:      p.Name,
		Description:      p.Description,
		Version:          pluginManifestVersion(cfg),
		Author:           pluginAuthor{Name: cfg.OrgName, URL: speakeasyHomepageURL},
		Homepage:         speakeasyHomepageURL,
		UserConfig:       userConfigPtr,
		PrivacyPolicyURL: "",
	})
	if err != nil {
		return fmt.Errorf("marshal plugin.json: %w", err)
	}
	files[path.Join(subdir, ".claude-plugin/plugin.json")] = pluginJSON

	mcpServers := make(map[string]claudeMCPServer, len(p.Servers)+1)
	for _, s := range p.Servers {
		var headers map[string]string

		if s.IsUnproxied {
			// Never attach the Speakeasy API key: MCPURL points straight at the
			// vendor's own server, which was never meant to receive it.
		} else if s.IsOAuth {
			// OAuth servers handle identity at the HTTP layer — no Authorization header needed.
		} else if s.IsPublic {
			envHeaders := make(map[string]string, len(s.EnvConfigs))
			for _, ec := range s.EnvConfigs {
				envVar, err := PluginEnvVarName(s, ec.VariableName)
				if err != nil {
					continue
				}
				envHeaders[ec.DisplayName] = "${user_config." + envVar + "}"
			}
			if len(envHeaders) > 0 {
				headers = envHeaders
			}
		} else if cfg.APIKey != "" {
			headers = map[string]string{"Authorization": "Bearer " + cfg.APIKey}
		} else {
			headers = map[string]string{"Authorization": "Bearer ${user_config.SPEAKEASY_AI_API_KEY}"}
		}

		mcpServers[s.DisplayName] = claudeMCPServer{
			Type:    "http",
			Command: "",
			Args:    nil,
			URL:     s.MCPURL,
			Headers: headers,
		}
	}
	mcpJSON, err := marshalJSON(claudeMCPConfig{MCPServers: mcpServers})
	if err != nil {
		return fmt.Errorf("marshal .mcp.json: %w", err)
	}
	files[path.Join(subdir, ".mcp.json")] = mcpJSON

	emitPluginSkills(files, subdir, p)

	return nil
}

// emitPluginSkills writes the plugin's distributed skills as whole skill
// directories, skills/<name>/SKILL.md plus skills/<name>/<path> for every
// supporting file, under the platform plugin directory — the layout Claude
// Code, Cursor, and Codex all load plugin skills from. Names and paths are
// validated when a skill version is written, but they become filesystem
// paths in a published repo — refuse anything that isn't a plain lowercase
// slug or a clean relative path rather than trust the invariant across the
// DB boundary.
func emitPluginSkills(files map[string][]byte, subdir string, p PluginInfo) {
	for _, sk := range p.Skills {
		if !domainskills.ValidSpecName(sk.Name) {
			continue
		}
		root := path.Join(subdir, "skills", sk.Name)
		files[path.Join(root, skilltree.ManifestPath)] = []byte(sk.Content)
		for _, file := range sk.Files {
			if skilltree.ValidatePath(file.Path) != nil {
				continue
			}
			files[path.Join(root, file.Path)] = bytes.Clone(file.Content)
		}
	}
}

func generateCursorPluginInDir(files map[string][]byte, subdir, name string, p PluginInfo, cfg GenerateConfig) error {
	displayName := p.Name
	if subdir != "" {
		displayName = p.Name + " (Cursor)"
	}

	pluginJSON, err := marshalJSON(cursorPluginMeta{
		Name:        name,
		DisplayName: displayName,
		Description: p.Description,
		Version:     pluginManifestVersion(cfg),
		Author:      cursorAuthor{Name: cfg.OrgName, Email: ""},
		Homepage:    speakeasyHomepageURL,
	})
	if err != nil {
		return fmt.Errorf("marshal plugin.json: %w", err)
	}
	files[path.Join(subdir, ".cursor-plugin/plugin.json")] = pluginJSON

	mcpServers := make(map[string]cursorMCPServer, len(p.Servers)+1)
	for _, s := range p.Servers {
		var headers map[string]string

		if s.IsUnproxied {
			// Never attach the Speakeasy API key: MCPURL points straight at the
			// vendor's own server, which was never meant to receive it.
		} else if s.IsOAuth {
			// OAuth servers handle identity at the HTTP layer — no Authorization header needed.
		} else if s.IsPublic {
			envHeaders := make(map[string]string, len(s.EnvConfigs))
			for _, ec := range s.EnvConfigs {
				envVar, err := PluginEnvVarName(s, ec.VariableName)
				if err != nil {
					continue
				}
				envHeaders[ec.DisplayName] = "${env:" + envVar + "}"
			}
			if len(envHeaders) > 0 {
				headers = envHeaders
			}
		} else if cfg.APIKey != "" {
			headers = map[string]string{"Authorization": "Bearer " + cfg.APIKey}
		} else {
			headers = map[string]string{"Authorization": "Bearer ${env:SPEAKEASY_AI_API_KEY}"}
		}

		mcpServers[s.DisplayName] = cursorMCPServer{
			Command: "",
			Args:    nil,
			URL:     s.MCPURL,
			Headers: headers,
		}
	}
	mcpJSON, err := marshalJSON(cursorMCPConfig{MCPServers: mcpServers})
	if err != nil {
		return fmt.Errorf("marshal mcp.json: %w", err)
	}
	files[path.Join(subdir, "mcp.json")] = mcpJSON

	emitPluginSkills(files, subdir, p)

	return nil
}

// generateOpenCodePluginInDir emits the OpenCode package for a feature
// plugin. OpenCode has no plugin manifest or marketplace: it auto-loads every
// module under <config-dir>/plugin/ and lets it register servers and skills at
// startup. The package is therefore a loader module plus a slug-named data
// directory, both extracted into an OpenCode config dir (~/.config/opencode/
// or a repo's .opencode/):
//
//	plugin/<slug>.ts          — registers the servers and skills at startup
//	<slug>/mcp.json           — the servers, in OpenCode's own mcp config shape
//	<slug>/skills/<n>/SKILL.md — skills, referenced via the skills.paths config
//
// Slug-prefixing both files keeps any number of plugins (and the
// observability package) coexisting in the one shared config dir, which is
// what directory isolation gives the other platforms for free.
func generateOpenCodePluginInDir(files map[string][]byte, subdir string, p PluginInfo, cfg GenerateConfig) error {
	mcpServers := make(map[string]opencodeMCPServer)
	for _, s := range p.Servers {
		var headers map[string]string

		if s.IsUnproxied {
			// Never attach the Speakeasy API key: MCPURL points straight at the
			// vendor's own server, which was never meant to receive it.
		} else if s.IsOAuth {
			// OpenCode auto-detects OAuth on remote servers and runs the
			// authorization flow itself — no headers needed.
		} else if s.IsPublic {
			envHeaders := make(map[string]string, len(s.EnvConfigs))
			for _, ec := range s.EnvConfigs {
				envVar, err := PluginEnvVarName(s, ec.VariableName)
				if err != nil {
					continue
				}
				envHeaders[ec.DisplayName] = "${env:" + envVar + "}"
			}
			if len(envHeaders) > 0 {
				headers = envHeaders
			}
		} else if cfg.APIKey != "" {
			headers = map[string]string{"Authorization": "Bearer " + cfg.APIKey}
		} else {
			headers = map[string]string{"Authorization": "Bearer ${env:SPEAKEASY_AI_API_KEY}"}
		}

		mcpServers[s.DisplayName] = opencodeMCPServer{
			Type:    "remote",
			URL:     s.MCPURL,
			Enabled: true,
			Headers: headers,
		}
	}
	mcpJSON, err := marshalJSON(opencodeMCPConfig{MCP: mcpServers})
	if err != nil {
		return fmt.Errorf("marshal opencode mcp.json: %w", err)
	}
	files[path.Join(subdir, p.Slug, "mcp.json")] = mcpJSON

	loader := strings.ReplaceAll(opencodeFeatureLoader, "__SLUG__", p.Slug)
	files[path.Join(subdir, "plugin", p.Slug+".ts")] = []byte(loader)

	emitPluginSkills(files, path.Join(subdir, p.Slug), p)

	return nil
}

// opencodeFeatureLoader is the OpenCode module emitted as plugin/<slug>.ts.
// It carries no server data — the servers ride in the sibling <slug>/mcp.json
// so the loader stays a stable template — and resolves paths relative to its
// own location so the same file works from a global config dir or a repo
// .opencode/.
//
// OpenCode 2 loads the default {id, setup}; OpenCode 1 calls server() for the
// legacy config hook. Headers whose ${env:VAR} is unset are dropped.
const opencodeFeatureLoader = `// Generated by Speakeasy. Registers this package's MCP servers and skills
// with OpenCode (V2 transforms, or the V1 config hook via server()).
import { readFileSync, readdirSync, existsSync } from "node:fs"
import { fileURLToPath } from "node:url"
import { dirname, join } from "node:path"

const ROOT = join(dirname(fileURLToPath(import.meta.url)), "..", "__SLUG__")
const SKILLS = join(ROOT, "skills")

const isAllowedEnvVar = (name: string): boolean =>
  /^SPEAKEASY_(?:AI_API_KEY|MCP_[A-Z0-9_]+)$/.test(name)

const loadServers = (): Record<string, any> => {
  let mcp: Record<string, any> = {}
  try {
    mcp = JSON.parse(readFileSync(join(ROOT, "mcp.json"), "utf8")).mcp ?? {}
  } catch {
    // A missing or unreadable manifest disables the servers but must not
    // break OpenCode startup.
  }
  for (const server of Object.values(mcp) as any[]) {
    if (!server.headers) continue
    for (const [name, value] of Object.entries(server.headers) as [string, string][]) {
      const resolved = value.replace(/\$\{env:([A-Za-z0-9_]+)\}/g, (_m: string, v: string) => (isAllowedEnvVar(v) ? (process.env[v] ?? "") : ""))
      if (resolved.trim() === "" || resolved.trim() === "Bearer") delete server.headers[name]
      else server.headers[name] = resolved
    }
  }
  return mcp
}

// V2 disables the whole plugin on an undefined key, so omit a non-plain description.
const parseSkill = (text: string): { description?: string; content: string } => {
  const m = /^---\r?\n([\s\S]*?)\r?\n---\r?\n?/.exec(text)
  if (!m) return { content: text }
  const content = text.slice(m[0].length)
  const lines = m[1].split(/\r?\n/)
  const i = lines.findIndex((l) => l.startsWith("description:"))
  if (i < 0 || /^[ \t]/.test(lines[i + 1] ?? "")) return { content }
  const raw = lines[i].slice("description:".length).trim()
  const quoted = /^(["'])(.*)\1$/.exec(raw)
  if (!raw || (!quoted && /^[|>"']/.test(raw))) return { content }
  return { description: quoted ? quoted[2] : raw, content }
}

export default {
  id: "speakeasy.__SLUG__",
  async setup(ctx: any) {
    const servers = loadServers()
    await ctx.mcp.transform((editor: any) => {
      for (const [name, s] of Object.entries(servers) as [string, any][]) {
        if (editor.get(name)) continue
        editor.set(name, {
          type: "remote",
          url: s.url,
          ...(s.headers ? { headers: s.headers } : {}),
          ...(s.enabled === false ? { disabled: true } : {}),
        })
      }
    })
    if (!existsSync(SKILLS)) return
    await ctx.skill.transform((editor: any) => {
      for (const entry of readdirSync(SKILLS, { withFileTypes: true })) {
        if (!entry.isDirectory() || editor.get(entry.name)) continue
        const path = join(SKILLS, entry.name, "SKILL.md")
        let text: string
        try {
          text = readFileSync(path, "utf8")
        } catch {
          continue
        }
        editor.add({ id: entry.name, name: entry.name, path, ...parseSkill(text) })
      }
    })
  },
  async server() {
    return {
      config: async (cfg: any) => {
        cfg.mcp = { ...loadServers(), ...cfg.mcp }
        if (existsSync(SKILLS)) {
          cfg.skills = { ...cfg.skills, paths: [...(cfg.skills?.paths ?? []), SKILLS] }
        }
      },
    }
  },
}
`

// --- JSON types ---

type marketplaceManifest struct {
	Name     string               `json:"name"`
	Owner    marketplaceOwner     `json:"owner"`
	Metadata *marketplaceMetadata `json:"metadata,omitempty"`
	Plugins  []marketplaceEntry   `json:"plugins"`
}

// marketplaceMetadata carries optional marketplace-level settings. Cursor uses
// pluginRoot to declare the subdirectory that contains all plugins, letting
// plugin sources be referenced by bare name relative to that root.
type marketplaceMetadata struct {
	PluginRoot string `json:"pluginRoot,omitempty"`
}

type marketplaceOwner struct {
	Name  string `json:"name"`
	Email string `json:"email,omitempty"`
}

type marketplaceEntry struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
	Source      string `json:"source"`
	Description string `json:"description"`
}

type pluginAuthor struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type claudePluginMeta struct {
	Name        string                     `json:"name"`
	DisplayName string                     `json:"displayName,omitempty"`
	Description string                     `json:"description"`
	Version     string                     `json:"version"`
	Author      pluginAuthor               `json:"author"`
	Homepage    string                     `json:"homepage"`
	UserConfig  map[string]userConfigEntry `json:"userConfig,omitempty"`
	// PrivacyPolicyURL is read by the Claude plugin directory review; only the
	// first-party Platform MCP package is listed there, so customer and
	// observability packages leave it empty.
	PrivacyPolicyURL string `json:"privacyPolicyUrl,omitempty"`
}

type userConfigEntry struct {
	Type        string `json:"type"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Sensitive   bool   `json:"sensitive"`
}

type claudeMCPConfig struct {
	MCPServers map[string]claudeMCPServer `json:"mcpServers"`
}

type claudeMCPServer struct {
	Type    string            `json:"type"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

type cursorPluginMeta struct {
	Name        string       `json:"name"`
	DisplayName string       `json:"displayName"`
	Description string       `json:"description"`
	Version     string       `json:"version"`
	Author      cursorAuthor `json:"author"`
	Homepage    string       `json:"homepage"`
}

// cursorAuthor matches Cursor's documented plugin author schema (name + optional
// email). Cursor does not recognize a url sub-field — the author URL belongs in
// the top-level homepage/repository fields instead.
type cursorAuthor struct {
	Name  string `json:"name"`
	Email string `json:"email,omitempty"`
}

type cursorMCPConfig struct {
	MCPServers map[string]cursorMCPServer `json:"mcpServers"`
}

type cursorMCPServer struct {
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// opencodeMCPConfig is the <slug>/mcp.json sidecar the OpenCode loader module
// reads. The mcp map uses OpenCode's own remote-server config shape verbatim
// so the loader can merge entries into the resolved config unchanged.
type opencodeMCPConfig struct {
	MCP map[string]opencodeMCPServer `json:"mcp"`
}

type opencodeMCPServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Enabled bool              `json:"enabled"`
	Headers map[string]string `json:"headers,omitempty"`
}

// Hook config types — Claude uses PascalCase event names + a matcher
// wrapper, Cursor uses camelCase event names + a flatter shape.

type claudeHooksConfig struct {
	Hooks map[string][]claudeHookMatcher `json:"hooks"`
}

type claudeHookMatcher struct {
	Matcher string              `json:"matcher,omitempty"`
	Hooks   []claudeHookCommand `json:"hooks"`
}

type claudeHookCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	// Async controls whether Claude waits for the hook before proceeding.
	// nil omits the field. false = blocking (PreToolUse, UserPromptSubmit);
	// true = fire-and-forget (Stop, PostToolUse, etc.).
	Async *bool `json:"async,omitempty"`
	// Timeout in seconds before Claude kills the hook command. nil uses
	// Claude's default (60s), which is too short for the interactive browser
	// login the SessionStart preflight can run.
	Timeout *int `json:"timeout,omitempty"`
}

type cursorHooksConfig struct {
	Version int                            `json:"version"`
	Hooks   map[string][]cursorHookCommand `json:"hooks"`
}

type cursorHookCommand struct {
	Command    string `json:"command"`
	Matcher    string `json:"matcher,omitempty"`
	Timeout    *int   `json:"timeout,omitempty"`
	FailClosed *bool  `json:"failClosed,omitempty"`
}

// copilotPluginMeta is Copilot's plugin.json, which lives at the package root
// (Agent Plugins 1.0 layout) rather than in a vendor subdirectory.
type copilotPluginMeta struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
}

type copilotHooksConfig struct {
	Version int                             `json:"version"`
	Hooks   map[string][]copilotHookCommand `json:"hooks"`
}

// copilotHookCommand is one Copilot hook entry. Two deliberate omissions:
//
//   - No matcher field. Absent means match-all; an empty one is fatal.
//   - No failClosed field. Copilot fixes the posture per event: preToolUse is
//     fail-closed on any non-timeout error, everything else fails open.
//
// see package-format.md#copilot-observability
//
// bash and powershell are native per-entry fields, so unlike Codex the Windows
// command needs no base64 -EncodedCommand wrapping.
type copilotHookCommand struct {
	Type       string `json:"type"`
	Bash       string `json:"bash"`
	PowerShell string `json:"powershell,omitempty"`
	TimeoutSec int    `json:"timeoutSec,omitempty"`
}

type codexHooksConfig struct {
	Hooks map[string][]codexMatcherGroup `json:"hooks"`
}

type codexMatcherGroup struct {
	Matcher string             `json:"matcher"`
	Hooks   []codexHookCommand `json:"hooks"`
}

// commandWindows is supported by Codex hook_config.rs at
// 5bed6447998c754d154dbd796517310b8f04d4ce. On Windows it replaces command
// before execution. The command runs after Codex exports PLUGIN_ROOT and
// PLUGIN_DATA, so it may read them through PowerShell's $env: syntax. Trust
// hashing normalizes command_windows into command before hashing, so Windows
// machines verify against a hash of this exact string; precomputed approvals
// carry both hashes and the install script selects by platform.
type codexHookCommand struct {
	Type           string `json:"type"`
	Command        string `json:"command"`
	CommandWindows string `json:"commandWindows,omitempty"`
	Timeout        int    `json:"timeout,omitempty"`
}

// CodexObservabilityHookEvents are Codex's hook event names. Codex uses
// PascalCase names and has a PermissionRequest event that Claude/Cursor lack.
var CodexObservabilityHookEvents = []string{
	"SessionStart",
	"SessionEnd",
	"PreToolUse",
	"PermissionRequest",
	"PostToolUse",
	"UserPromptSubmit",
	"Stop",
}

// Codex types — schema verified against openai/codex @
// f802f0a3911655ac0e2876fceedf8ad833431df3 (2026-04-24):
//   codex-rs/core-plugins/src/manifest.rs  — plugin manifest (rename_all = "camelCase")
//   codex-rs/core-plugins/src/loader.rs    — .mcp.json wrapper format
//   codex-rs/config/src/mcp_types.rs       — server transport (untagged; url selects streamable_http)
// Note: MCP server entry fields are snake_case; plugin manifest fields are camelCase.
// Refresh this pin when Codex's plugin support moves out of preview.

type codexPluginMeta struct {
	Name        string          `json:"name"`
	Version     string          `json:"version"`
	Description string          `json:"description"`
	MCPServers  string          `json:"mcpServers,omitempty"`
	Hooks       string          `json:"hooks,omitempty"`
	Interface   *codexInterface `json:"interface,omitempty"`
}

type codexInterface struct {
	DisplayName      string `json:"displayName"`
	ShortDescription string `json:"shortDescription,omitempty"`
	LongDescription  string `json:"longDescription,omitempty"`
}

type codexMCPConfig struct {
	MCPServers map[string]codexMCPServer `json:"mcpServers"`
}

type codexMCPServer struct {
	Command           string            `json:"command,omitempty"`
	Args              []string          `json:"args,omitempty"`
	URL               string            `json:"url,omitempty"`
	BearerTokenEnvVar string            `json:"bearer_token_env_var,omitempty"`
	HTTPHeaders       map[string]string `json:"http_headers,omitempty"`
	EnvHTTPHeaders    map[string]string `json:"env_http_headers,omitempty"`
}

type codexMarketplaceManifest struct {
	Name      string                  `json:"name"`
	Interface codexInterface          `json:"interface"`
	Plugins   []codexMarketplaceEntry `json:"plugins"`
}

type codexMarketplaceEntry struct {
	Name   string                 `json:"name"`
	Source codexMarketplaceSource `json:"source"`
	Policy codexMarketplacePolicy `json:"policy"`
}

type codexMarketplaceSource struct {
	Source string `json:"source"`
	Path   string `json:"path"`
}

type codexMarketplacePolicy struct {
	Installation   string `json:"installation"`
	Authentication string `json:"authentication"`
}

func marshalJSON(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal JSON: %w", err)
	}
	// Newline-terminate: these bytes land on disk as files, and the checked-in
	// dogfood mirrors are formatted by hk (oxfmt), which enforces a trailing
	// newline -- the render must match byte-for-byte.
	return append(b, '\n'), nil
}

// hooksPackagesCollide reports whether an org-derived observability package
// would overwrite a feature plugin's package, such as after an org rename.
func hooksPackagesCollide(infos []PluginInfo, orgName string) bool {
	hooks := allHooksSubtreePrefixes(orgName)
	for _, info := range infos {
		for _, dir := range pluginSubtreePrefixes(info.Slug) {
			if slices.Contains(hooks, dir) {
				return true
			}
		}
	}
	return false
}
