package relay

import (
	"bufio"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// credSource records where the effective hooks key came from, which governs
// the 401/403 recovery path: only a cache-sourced key is forgotten and
// re-minted, never an explicit env key.
type credSource int

const (
	credNone credSource = iota
	credEnv
	credCache
	// credOrg is the key baked into the plugin: the shared org key, or an
	// agent's own key when Config.AgentKey is set.
	credOrg
	// credToken is a short-lived device-agent bearer from the token command
	// (tokencommand.go). It authenticates with Authorization, never Gram-Key.
	credToken
	// credWorkload carries no credential at all: the sandbox's egress proxy
	// adds the workload's device-agent bearer to each request
	// (Config.WorkloadAuth).
	credWorkload
)

// creds is the resolved credential used to authenticate an ingest request.
type creds struct {
	ServerURL string
	APIKey    string
	Project   string
	Email     string
	Org       string
	Source    credSource
	// Bearer and ExpiresAt are set only for credToken.
	Bearer    string
	ExpiresAt time.Time
}

// keyless reports whether the credential authenticates without a hooks key.
// The skill content and transcript endpoints accept only keys, so a keyless
// credential has nothing it can send there.
func (c creds) keyless() bool {
	return c.Source == credToken || c.Source == credWorkload
}

// authFilePath returns the hooks credential cache location: the
// SPEAKEASY_AI_HOOKS_AUTH_FILE override, else
// $XDG_CONFIG_HOME/speakeasy-ai/hooks-auth.env. A cache an older release
// wrote under $XDG_CONFIG_HOME/gram stays in use while the new file does not
// exist, so upgrading does not sign anyone out or drop its saved org settings.
func authFilePath() string {
	path, _ := authFilePaths()
	return path
}

// authFilePaths returns the credential cache in use and, when the default
// location applies, the other default location (legacy or current) that
// forgetAuth must clear too. other is "" under an explicit override.
func authFilePaths() (path, other string) {
	if v := Env("HOOKS_AUTH_FILE"); v != "" {
		return v, ""
	}
	configHome := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
	if configHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			home = ""
		}
		configHome = filepath.Join(home, ".config")
	}
	current := filepath.Join(configHome, "speakeasy-ai", "hooks-auth.env")
	legacy := filepath.Join(configHome, "gram", "hooks-auth.env")
	if !fileExists(current) && (fileExists(legacy) || fileExists(legacy+".org-settings.json")) {
		return legacy, current
	}
	return current, legacy
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// readAuthFile parses the cache file into a key/value map. Missing files yield
// an empty map without error so callers can treat "no cache" uniformly.
func readAuthFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	defer f.Close()

	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if _, seen := out[key]; !seen {
			out[key] = val
		}
	}
	return out, sc.Err()
}

// readCachedAuth loads cached credentials, enforcing that the cache was minted
// for this server and, when both are known, this org. A cache from a different
// org must not authenticate — with shared slugs like "default" its events would
// enforce another org's policies. Within the org the key is shared, but the
// project always comes from this plugin's config: a cache minted in another
// workspace must not route this workspace's events to its project.
func readCachedAuth(cfg Config) (creds, bool) {
	values, err := readAuthFile(authFilePath())
	if err != nil {
		return creds{}, false
	}
	c := creds{
		ServerURL: values["server_url"],
		APIKey:    values["api_key"],
		Project:   values["project"],
		Email:     values["email"],
		Org:       values["org"],
		Source:    credCache,
	}
	if c.APIKey == "" || !sameDeployment(c.ServerURL, c.Org, cfg.ServerURL, cfg.OrgID) {
		return creds{}, false
	}
	if cfg.ProjectSlug != "" {
		c.Project = cfg.ProjectSlug
	}
	return c, true
}

// sameDeployment reports whether a stored credential or config describing
// (gotURL, gotOrg) may serve the deployment (wantURL, wantOrg): the server
// must match exactly, the org only when both sides are known. The one copy
// of this rule — the auth cache and the spool drain both gate on it, and a
// tightening must reach both.
func sameDeployment(gotURL, gotOrg, wantURL, wantOrg string) bool {
	return gotURL == wantURL && (wantOrg == "" || gotOrg == "" || gotOrg == wantOrg)
}

// resolveAuth returns the effective credential: an explicit env key wins over
// the cache and the plugin's baked key (see resolveStoredAuth). Only SPEAKEASY_AI_HOOKS_API_KEY (or its deprecated alias GRAM_HOOKS_API_KEY) is honored — the generic SPEAKEASY_AI_API_KEY and GRAM_API_KEY are
// a different product surface (MCP access) and must not silently authenticate
// hook telemetry. The second return is false when the machine holds no
// credential.
//
// A configured token command is exclusive: no key of any kind is consulted,
// because each would bypass the server's per-project check: a token box sends
// only to its configured hooks project, and only if the agent's
// org:hooks_ingest RBAC allows it.
//
// Workload authentication is exclusive for the same reason, and for one more:
// the server reads the proxy's token before any key, so a key would only ever
// be used when the proxy attached nothing, and would then record the agent's
// events under the key's owner instead of failing.
func resolveAuth(cfg Config) (creds, bool) {
	if argv, ok := tokenCommandArgv(); ok {
		return resolveTokenAuth(cfg, argv, false)
	}
	if cfg.WorkloadAuth {
		return creds{
			ServerURL: cfg.ServerURL,
			APIKey:    "",
			Project:   cfg.ProjectSlug,
			Email:     "",
			Org:       cfg.OrgID,
			Source:    credWorkload,
			Bearer:    "",
			ExpiresAt: time.Time{},
		}, true
	}
	apiKey := Env("HOOKS_API_KEY")
	if apiKey != "" {
		project := cfg.ProjectSlug
		if v := Env("HOOKS_PROJECT_SLUG"); v != "" {
			project = v
		}
		return creds{
			ServerURL: cfg.ServerURL,
			APIKey:    apiKey,
			Project:   project,
			Email:     "",
			Org:       cfg.OrgID,
			Source:    credEnv,
		}, true
	}
	return resolveStoredAuth(cfg)
}

// resolveStoredAuth returns the credential the machine and plugin hold, with
// no env key in play. A cached sign-in outranks the shared org key, so a
// person's events carry their own key. An agent's key outranks the cache: the
// plugin was installed for the agent, and a person who signed in on the same
// machine must not have the agent's events recorded under them.
func resolveStoredAuth(cfg Config) (creds, bool) {
	baked, hasBaked := bakedAuth(cfg)
	if hasBaked && cfg.AgentKey {
		return baked, true
	}
	if cached, ok := readCachedAuth(cfg); ok {
		return cached, true
	}
	return baked, hasBaked
}

// bakedAuth returns the key baked into the plugin's config, if any.
func bakedAuth(cfg Config) (creds, bool) {
	apiKey := strings.TrimSpace(cfg.HooksAPIKey)
	if apiKey == "" {
		return creds{ServerURL: "", APIKey: "", Project: "", Email: "", Org: "", Source: credNone}, false
	}
	return creds{
		ServerURL: cfg.ServerURL,
		APIKey:    apiKey,
		Project:   cfg.ProjectSlug,
		Email:     "",
		Org:       cfg.OrgID,
		Source:    credOrg,
	}, true
}

// writeAuth atomically persists credentials with 0600 permissions and marks the
// machine as established (the fail-closed ratchet). Values carrying line breaks
// are rejected: the cache is line-oriented and a value from the sign-in
// callback must not be able to inject extra keys. Embedded "=" is fine — the
// parser splits on the first one only.
func writeAuth(c creds) error {
	for _, v := range []string{c.ServerURL, c.APIKey, c.Project, c.Email, c.Org} {
		if strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("credential value contains a line break")
		}
	}

	body := fmt.Sprintf("server_url=%s\napi_key=%s\nproject=%s\nemail=%s\norg=%s\n",
		c.ServerURL, c.APIKey, c.Project, c.Email, c.Org)
	if err := atomicWriteCacheFile(authFilePath(), []byte(body)); err != nil {
		return err
	}
	markEstablished()
	clearReauthNeeded()
	return nil
}

// atomicWriteCacheFile commits a credential-adjacent cache file with the
// tightened permissions (0700 dir, 0600 file) and temp+rename protocol both
// the auth cache and the org-settings cache rely on, so hardening changes to
// the commit sequence apply to every cache at once.
func atomicWriteCacheFile(path string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create cache dir: %w", err)
	}
	tmp := fmt.Sprintf("%s.tmp.%d", path, os.Getpid())
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return fmt.Errorf("write cache file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("commit cache file: %w", err)
	}
	return nil
}

// forgetAuth removes the cached credential but leaves the established marker so
// a forgotten or invalidated key cannot silently disable enforcement.
func forgetAuth() {
	path, other := authFilePaths()
	_ = os.Remove(path)
	if other != "" {
		// Never let a stale key at the other default location take over once
		// this one is forgotten.
		_ = os.Remove(other)
	}
}

// authEstablished reports whether this machine has ever cached hook
// credentials. Before the first success, blocking paths fail open; afterwards
// they fail closed. The marker survives forgetAuth.
func authEstablished() bool {
	if _, err := os.Stat(authFilePath() + ".established"); err == nil {
		return true
	}
	_, err := os.Stat(authFilePath())
	return err == nil
}

func markEstablished() {
	f, err := os.OpenFile(authFilePath()+".established", os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_ = f.Close()
	}
}

// The reauth-needed marker records that a cached key was rejected by the
// server and cleared: prompt submissions keep nudging the user to reconnect
// (fail open) instead of blocking on a credential the machine no longer holds,
// while tool events still fail closed. It is cleared by the next successful
// sign-in.
func markReauthNeeded() {
	f, err := os.OpenFile(authFilePath()+".reauth-needed", os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_ = f.Close()
	}
}

func reauthNeeded() bool {
	_, err := os.Stat(authFilePath() + ".reauth-needed")
	return err == nil
}

func clearReauthNeeded() {
	_ = os.Remove(authFilePath() + ".reauth-needed")
}

// insecureServerURL reports whether sending credentials to serverURL would use
// plaintext HTTP to a non-loopback host. Only exact loopback hosts are exempt
// (local dev servers); everything else must be HTTPS so a hooks key never
// crosses the network in the clear.
func insecureServerURL(serverURL string) bool {
	if strings.HasPrefix(serverURL, "https://") {
		return false
	}
	if !strings.HasPrefix(serverURL, "http://") {
		return true
	}
	// The parsed host decides — a prefix check reads the userinfo trick
	// http://localhost:pw@evil.example as loopback.
	u, err := url.Parse(serverURL)
	if err != nil {
		return true
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1":
		return false
	}
	return true
}
