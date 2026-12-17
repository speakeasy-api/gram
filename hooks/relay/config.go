// Package relay wires the agenthooks runtime to the Speakeasy hooks backend. It
// builds an agenthooks.Runner whose handlers translate every coding-agent hook
// event into the canonical Speakeasy ingest contract, POST it to the authenticated
// /rpc/hooks.ingest endpoint, and honor the server's allow/deny verdict. The
// server remains the sole authority on blocking; this package only relays
// events and enforces the returned decision.
package relay

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// DefaultServerURL is the production Speakeasy endpoint used when no override is
// configured in the environment.
const DefaultServerURL = "https://app.getgram.ai"

// Config holds the deployment identity baked into a generated plugin. Every
// field has an environment override so a single binary can serve any
// project/org without recompilation, mirroring the env knobs the legacy bash
// senders read.
type Config struct {
	// ServerURL is the Speakeasy API base, e.g. https://app.getgram.ai.
	ServerURL string
	// SiteURL is the dashboard origin the browser sign-in opens. Production
	// serves the API and dashboard from one domain, so this stays empty and
	// ServerURL is used; local development splits them across ports and needs
	// the override.
	SiteURL string
	// ProjectSlug routes events to a project via the Gram-Project header.
	ProjectSlug string
	// OrgID scopes the cached credential so a key minted for another org can
	// never authenticate this plugin (shared "default" slugs would otherwise
	// cross project boundaries).
	OrgID string
	// HooksAPIKey is the shared org-wide hooks key baked into a published
	// plugin. It is a fallback behind explicit and cached per-user keys, unless
	// AgentKey marks it as an agent's key, and is never persisted locally.
	HooksAPIKey string
	// AgentKey marks HooksAPIKey as an agent identity's own key rather than
	// the shared org key. It then outranks a cached personal sign-in, so an
	// agent installed on a machine where a person has signed in still records
	// its events under the agent.
	AgentKey bool
	// BrowserLogin controls whether fresh machines may mint a per-user hooks
	// key through the dashboard. Published plugins default this off and use the
	// shared org key unless the organization opts in.
	BrowserLogin bool
	// Nonblocking is the legacy observability-mode flag still baked into
	// plugins published before the feature was removed. It is honored only as
	// the fail-open posture (unreachable/5xx allow); explicit deny decisions
	// and credential failures enforce regardless. New plugins never set it.
	Nonblocking bool
	// DebugLog, when set, appends one diagnostic line per event. It travels as
	// a command flag (--debug-log=) so it survives providers that scrub the
	// hook environment, and as SPEAKEASY_AI_HOOKS_DEBUG_LOG for the providers that
	// pass the environment through, where a customer can turn diagnostics on
	// without hand-editing a generated hook command. The flag wins when both
	// name a path.
	DebugLog string
	// ConfigPath records the speakeasy.json the config was loaded from, so the
	// login nudge can point the sign-in command at the same deployment identity
	// instead of the production defaults.
	ConfigPath string
	// ConfigError records a failure to read an explicitly referenced
	// speakeasy.json. The deployment identity is unknown, so events must not
	// fall back to the default server where a cached key could route them to
	// another workspace.
	ConfigError string
	// InstallRoute names how this install was distributed (marketplace,
	// download, agent install, the binary's own install command), so the
	// server can tell install routes apart. SPEAKEASY_AI_HOOKS_INSTALL_ROUTE
	// overrides it for managed installs.
	InstallRoute string
	// WorkloadAuth marks a sandbox whose egress proxy authenticates hooks
	// requests as the agent's workload: the proxy exchanges the workload's
	// identity for a device-agent token and adds it as Authorization. Events
	// are then sent with no key at all, because the relay never holds the
	// token and a key beside it would record the agent's events under the
	// key's owner whenever the proxy attached nothing.
	WorkloadAuth bool
}

// FileConfig is the on-disk schema of a plugin's speakeasy.json. Evolution is
// strictly additive: readers ignore unknown keys and default missing ones, so
// a binary and a config file can skew in either direction. Never rename or
// repurpose a key.
type FileConfig struct {
	ServerURL    string `json:"server_url"`
	SiteURL      string `json:"site_url,omitempty"`
	Project      string `json:"project"`
	Org          string `json:"org,omitempty"`
	HooksAPIKey  string `json:"hooks_api_key,omitempty"`
	AgentKey     bool   `json:"agent_key,omitempty"`
	BrowserLogin bool   `json:"browser_login,omitempty"`
	Nonblocking  bool   `json:"nonblocking,omitempty"`
	InstallRoute string `json:"install_route,omitempty"`
	WorkloadAuth bool   `json:"workload_auth,omitempty"`
}

// SplitInlineFlags extracts the deployment flags from a hook command's argv and
// returns the config they carry plus the remaining args to hand to agenthooks.
// The install packaging bakes only --config=<path>: deployment values
// must never ride argv because providers parse and filter hook commands
// (Cursor drops the whole hooks.json over a scheme:// URL, agenthooks quirk
// #29) and Codex trust-hashes the command definition. The remaining flags are
// manual overrides layered on top of the file.
func SplitInlineFlags(defaults Config, args []string) (Config, []string) {
	cfg := defaults
	overrides := Config{ServerURL: "", SiteURL: "", ProjectSlug: "", OrgID: "", HooksAPIKey: "", AgentKey: false, BrowserLogin: false, Nonblocking: false, DebugLog: "", ConfigPath: "", ConfigError: "", InstallRoute: "", WorkloadAuth: false}
	rest := make([]string, 0, len(args))
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "--config="):
			cfg.ConfigPath = strings.TrimPrefix(a, "--config=")
			if fc, err := readFileConfig(cfg.ConfigPath); err == nil {
				cfg.ConfigError = ""
				cfg.ServerURL = fc.ServerURL
				cfg.SiteURL = fc.SiteURL
				cfg.ProjectSlug = fc.Project
				cfg.OrgID = fc.Org
				cfg.HooksAPIKey = fc.HooksAPIKey
				cfg.AgentKey = fc.AgentKey
				cfg.BrowserLogin = fc.BrowserLogin
				cfg.Nonblocking = fc.Nonblocking
				cfg.InstallRoute = fc.InstallRoute
				cfg.WorkloadAuth = fc.WorkloadAuth
			} else {
				cfg.ConfigError = err.Error()
			}
		case strings.HasPrefix(a, "--server-url="):
			overrides.ServerURL = strings.TrimPrefix(a, "--server-url=")
		case strings.HasPrefix(a, "--site-url="):
			overrides.SiteURL = strings.TrimPrefix(a, "--site-url=")
		case strings.HasPrefix(a, "--project="):
			overrides.ProjectSlug = strings.TrimPrefix(a, "--project=")
		case strings.HasPrefix(a, "--org="):
			overrides.OrgID = strings.TrimPrefix(a, "--org=")
		case a == "--nonblocking":
			overrides.Nonblocking = true
		case strings.HasPrefix(a, "--debug-log="):
			overrides.DebugLog = strings.TrimPrefix(a, "--debug-log=")
		default:
			rest = append(rest, a)
		}
	}
	if overrides.ServerURL != "" {
		cfg.ServerURL = overrides.ServerURL
	}
	if overrides.SiteURL != "" {
		cfg.SiteURL = overrides.SiteURL
	}
	if overrides.ProjectSlug != "" {
		cfg.ProjectSlug = overrides.ProjectSlug
	}
	if overrides.OrgID != "" {
		cfg.OrgID = overrides.OrgID
	}
	if overrides.Nonblocking {
		cfg.Nonblocking = true
	}
	if overrides.DebugLog != "" {
		cfg.DebugLog = overrides.DebugLog
	}
	return cfg, rest
}

// envDebugLog returns the SPEAKEASY_AI_HOOKS_DEBUG_LOG path, or "" when the override
// is unset. It is the environment half of the debug log: the flag remains the
// only way to reach providers that scrub the hook environment, so this is a
// fallback rather than a replacement, and every entrypoint that resolves a
// config picks it up. Entrypoints that run without one (the drain process)
// read it directly.
func envDebugLog() string {
	return Env("HOOKS_DEBUG_LOG")
}

// envWorkloadAuth reports whether SPEAKEASY_AI_HOOKS_WORKLOAD_AUTH opts this
// environment into workload authentication. The environment can only turn it
// on, so a sandbox cannot drop the setting a plugin's speakeasy.json carries.
func envWorkloadAuth() bool {
	v := Env("HOOKS_WORKLOAD_AUTH")
	return v == "1" || strings.EqualFold(v, "true")
}

// readFileConfig loads a speakeasy.json. A missing or malformed file yields an
// error so the caller keeps its defaults; hooks must not crash over config.
func readFileConfig(path string) (FileConfig, error) {
	var fc FileConfig
	b, err := os.ReadFile(path)
	if err != nil {
		return fc, err
	}
	if err := json.Unmarshal(b, &fc); err != nil {
		return fc, fmt.Errorf("parse %s: %w", path, err)
	}
	return fc, nil
}

// LoadConfig resolves the effective config from the environment, layering the
// SPEAKEASY_AI_HOOKS_* overrides over the provided defaults.
func LoadConfig(defaults Config) Config {
	cfg := defaults
	if v := Env("HOOKS_SERVER_URL"); v != "" {
		cfg.ServerURL = v
	}
	if cfg.ServerURL == "" {
		cfg.ServerURL = DefaultServerURL
	}
	if v := Env("HOOKS_SITE_URL"); v != "" {
		cfg.SiteURL = v
	}
	if v := Env("HOOKS_PROJECT_SLUG"); v != "" {
		cfg.ProjectSlug = v
	}
	if v := Env("HOOKS_ORG_ID"); v != "" {
		cfg.OrgID = v
	}
	if v := Env("HOOKS_ORG_KEY"); v != "" {
		cfg.HooksAPIKey = v
		cfg.AgentKey = false
	}
	if v := Env("HOOKS_BROWSER_LOGIN"); v != "" {
		cfg.BrowserLogin = v == "1" || strings.EqualFold(v, "true")
	}
	if Env("HOOKS_NONBLOCKING") != "" || Env("HOOKS_OBSERVABILITY_MODE") != "" {
		cfg.Nonblocking = true
	}
	if cfg.DebugLog == "" {
		cfg.DebugLog = envDebugLog()
	}
	if v := Env("HOOKS_INSTALL_ROUTE"); v != "" {
		cfg.InstallRoute = v
	}
	if envWorkloadAuth() {
		cfg.WorkloadAuth = true
	}
	cfg.ServerURL = strings.TrimRight(cfg.ServerURL, "/")
	cfg.SiteURL = strings.TrimRight(cfg.SiteURL, "/")
	return cfg
}
