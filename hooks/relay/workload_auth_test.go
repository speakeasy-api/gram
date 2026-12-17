package relay

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/speakeasy-api/agenthooks"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/hooks/sdk/models/components"
	"github.com/speakeasy-api/gram/hooks/wire"
)

// workloadConfig is a plugin config for a sandbox whose egress proxy attaches
// the workload's token, on a machine with no device agent and no key.
func workloadConfig(t *testing.T, serverURL string) Config {
	t.Helper()
	t.Setenv("SPEAKEASY_AI_HOOKS_AUTH_FILE", filepath.Join(t.TempDir(), "hooks-auth.env"))
	t.Setenv("SPEAKEASY_AI_HOOKS_DISABLE_LOCAL_AUTH", "1")
	t.Setenv("SPEAKEASY_AI_DEVICE_AGENT_COMMANDS", "speakeasy-hooks-test-missing-device-agent")
	t.Setenv("SPEAKEASY_AI_HOOKS_API_KEY", "")
	t.Setenv("GRAM_HOOKS_API_KEY", "")
	t.Setenv("SPEAKEASY_AI_HOOKS_WORKLOAD_AUTH", "")
	t.Setenv("GRAM_HOOKS_WORKLOAD_AUTH", "")
	return Config{ServerURL: serverURL, ProjectSlug: "default", OrgID: "org-1", WorkloadAuth: true}
}

// acknowledgeWorkload makes the fake server answer as one that authenticated
// the request with the token a proxy attached.
func acknowledgeWorkload(fs *fakeServer) {
	fs.effects = func(components.IngestRequestBody) map[string]any {
		return map[string]any{wire.WorkloadAuthenticatedEffect: true, wire.ExpectedOrganizationMatchedEffect: true}
	}
}

// A workload sandbox sends its events with no credential of its own, naming
// its project, so the proxy's Authorization is the only credential.
func TestWorkloadAuthSendsWithoutACredential(t *testing.T) {
	fs := newFakeServer(t, nil)
	acknowledgeWorkload(fs)
	cfg := workloadConfig(t, fs.URL)

	res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

	require.Equal(t, 0, res.ExitCode)
	require.Equal(t, "{}", string(bytes.TrimSpace(res.Stdout)))
	require.Equal(t, 1, fs.count())
	require.NotContains(t, fs.headers[0], "Gram-Key")
	require.NotContains(t, fs.headers[0], "Authorization", "the relay holds no token to send")
	require.Equal(t, "default", fs.headers[0].Get("Gram-Project"))
	require.NotEmpty(t, fs.headers[0].Get("Idempotency-Key"))
	require.NoFileExists(t, authFilePath(), "nothing is cached for a workload")
}

// A workload deny is enforced like any other.
func TestWorkloadAuthEnforcesDeny(t *testing.T) {
	fs := newFakeServer(t, func(components.IngestRequestBody) (int, decision) {
		return http.StatusOK, decision{Decision: "deny", Reason: "policy_denied", Message: "blocked by policy X"}
	})
	acknowledgeWorkload(fs)
	cfg := workloadConfig(t, fs.URL)

	res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

	require.Contains(t, string(res.Stdout), `"permissionDecision":"deny"`)
	require.Contains(t, string(res.Stdout), "blocked by policy X")
}

// A denial the server did not acknowledge still blocks, with its message, but
// it is not a delivery: the settings it carries are not cached, and nothing is
// queued.
func TestWorkloadAuthUnacknowledgedDenyBlocksWithoutCountingAsDelivered(t *testing.T) {
	setSpoolStateHome(t)
	fs := newFakeServer(t, func(components.IngestRequestBody) (int, decision) {
		return http.StatusOK, decision{Decision: "deny", Reason: "policy_denied", Message: "blocked by policy X"}
	})
	fs.effects = func(components.IngestRequestBody) map[string]any {
		return map[string]any{"org_settings": map[string]any{"fail_open": true}}
	}
	cfg := workloadConfig(t, fs.URL)

	res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

	require.Contains(t, string(res.Stdout), `"permissionDecision":"deny"`)
	require.Contains(t, string(res.Stdout), "blocked by policy X")
	_, cached := readOrgSettings(cfg)
	require.False(t, cached, "an unacknowledged denial must not set the fail-open posture")
	require.Empty(t, spoolFiles(t), "workload mode queues nothing")
}

// Workload authentication is exclusive: a key in the environment, the cache or
// the plugin is never sent, so a request the proxy did not authenticate cannot
// be recorded under the key's owner.
func TestWorkloadAuthSendsNoKeyTheMachineHolds(t *testing.T) {
	fs := newFakeServer(t, nil)
	acknowledgeWorkload(fs)
	cfg := workloadConfig(t, fs.URL)
	cfg.HooksAPIKey = "shared-org-key"
	t.Setenv("SPEAKEASY_AI_HOOKS_API_KEY", "env-key")
	require.NoError(t, os.WriteFile(authFilePath(), []byte("server_url="+fs.URL+"\napi_key=cached-key\nproject=default\norg=org-1\n"), 0o600))

	res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

	require.Equal(t, 0, res.ExitCode)
	require.Equal(t, 1, fs.count())
	require.NotContains(t, fs.headers[0], "Gram-Key")
}

// A refused workload fails closed and names the platform connection, since no
// sign-in can fix it. The machine's own credential state is untouched.
func TestWorkloadAuthRejectionFailsClosed(t *testing.T) {
	fs := newFakeServer(t, func(components.IngestRequestBody) (int, decision) {
		return http.StatusUnauthorized, decision{Decision: "", Reason: "", Message: "unauthorized"}
	})
	cfg := workloadConfig(t, fs.URL)

	res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

	require.Contains(t, string(res.Stdout), `"permissionDecision":"deny"`)
	require.Contains(t, string(res.Stdout), "workload identity")
	require.NoFileExists(t, authFilePath()+".reauth-needed", "a workload rejection does not ask for a sign-in")
	require.False(t, authEstablished())
}

// A server that predates the workload acknowledgement answers a request the
// proxy attached no token to with an allow it evaluated nothing for. Without
// the server's positive acknowledgement an allow authorizes nothing, and the
// event is not kept for later.
func TestWorkloadAuthAllowWithoutAcknowledgementFailsClosed(t *testing.T) {
	for name, effects := range map[string]map[string]any{
		"no effects":            nil,
		"other effects only":    {"org_settings": map[string]any{"fail_open": true}},
		"acknowledgement false": {wire.WorkloadAuthenticatedEffect: false},
		"acknowledgement typed": {wire.WorkloadAuthenticatedEffect: "true"},
		// A server that authenticated the proxy's token without holding it to
		// this plugin's organization: the header was lost on the way.
		"organization not confirmed":   {wire.WorkloadAuthenticatedEffect: true},
		"authentication not confirmed": {wire.ExpectedOrganizationMatchedEffect: true},
	} {
		t.Run(name, func(t *testing.T) {
			setSpoolStateHome(t)
			fs := newFakeServer(t, nil)
			fs.effects = func(components.IngestRequestBody) map[string]any { return effects }
			cfg := workloadConfig(t, fs.URL)

			res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

			require.Equal(t, 1, fs.count())
			require.Contains(t, string(res.Stdout), `"permissionDecision":"deny"`)
			require.Contains(t, string(res.Stdout), "workload identity")
			_, cached := readOrgSettings(cfg)
			require.False(t, cached, "an unacknowledged response must not set the fail-open posture")
			require.Empty(t, spoolFiles(t), "workload mode queues nothing")
		})
	}
}

// The acknowledgement is a workload sender's requirement only: a key holder's
// allow stands without it.
func TestWorkloadAcknowledgementIsNotRequiredOfKeyHolders(t *testing.T) {
	fs := newFakeServer(t, nil)
	cfg := authedConfig(t, fs.URL)

	res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

	require.Equal(t, 0, res.ExitCode)
	require.Equal(t, "{}", string(bytes.TrimSpace(res.Stdout)))
}

// Workload mode has no offline queue, so an action allowed during an outage
// would leave no record. An outage therefore blocks the action and says why,
// whatever asks for fail-open: the organization's cached setting, the
// environment, the legacy plugin flag, or a sandbox with no cached setting.
// Nothing is queued.
func TestWorkloadAuthOutageBlocksEvenWhenFailOpenIsOn(t *testing.T) {
	requireBlocked := func(t *testing.T, stdout []byte) {
		t.Helper()
		require.Contains(t, string(stdout), `"permissionDecision":"deny"`)
		require.Contains(t, string(stdout), "could not be reached")
		require.Contains(t, string(stdout), "do not keep events for later delivery")
		require.Empty(t, spoolFiles(t), "workload mode queues nothing")
	}
	for name, failOpen := range map[string]func(t *testing.T, cfg *Config){
		"organization setting": func(t *testing.T, cfg *Config) {
			writeOrgSettings(*cfg, true)
			require.True(t, failOpenAllowed(*cfg))
		},
		"environment": func(t *testing.T, _ *Config) {
			t.Setenv("SPEAKEASY_AI_HOOKS_FAIL_OPEN", "1")
		},
		"legacy plugin flag": func(_ *testing.T, cfg *Config) {
			cfg.Nonblocking = true
		},
		"no cached setting": func(t *testing.T, cfg *Config) {
			require.True(t, failOpenAllowed(*cfg), "a cold start fails open for a key holder")
		},
	} {
		t.Run(name+"/unreachable", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				setSpoolStateHome(t)
				cfg := workloadConfig(t, refusedPipeURL(t))
				failOpen(t, &cfg)

				requireBlocked(t, invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json").Stdout)
			})
		})
		t.Run(name+"/server error", func(t *testing.T) {
			setSpoolStateHome(t)
			fs := newFakeServer(t, func(components.IngestRequestBody) (int, decision) {
				return http.StatusBadGateway, decision{Decision: "", Reason: "", Message: ""}
			})
			cfg := workloadConfig(t, fs.URL)
			failOpen(t, &cfg)

			requireBlocked(t, invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json").Stdout)
		})
	}
}

// The same outage under a key is unchanged: the organization's fail-open
// choice allows the action and the event is queued for replay.
func TestKeyHoldersStillFailOpenAndQueueOnOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		setSpoolStateHome(t)
		cfg := authedConfig(t, refusedPipeURL(t))
		t.Setenv("SPEAKEASY_AI_HOOKS_FAIL_OPEN", "1")

		res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

		require.Equal(t, "{}", string(bytes.TrimSpace(res.Stdout)))
		names := spoolFiles(t)
		require.Len(t, names, 1)
		require.Equal(t, spoolEntryVersion, readSpoolEntry(t, names[0]).V)
	})
}

// A workload opt-in is a configured, policed install: it leaves no credential
// cache behind, so the preflight refusals must not read it as a machine that
// never authenticated and wave gated actions through.
func TestWorkloadAuthPreflightErrorsFailClosed(t *testing.T) {
	t.Run("insecure server url", func(t *testing.T) {
		cfg := workloadConfig(t, "http://speakeasy.example.test")

		res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

		require.Contains(t, string(res.Stdout), `"permissionDecision":"deny"`)
		require.Contains(t, string(res.Stdout), "insecure")
	})
	t.Run("unreadable plugin config", func(t *testing.T) {
		cfg := workloadConfig(t, "https://speakeasy.test")
		cfg.ConfigPath = filepath.Join(t.TempDir(), "missing.json")
		cfg.ConfigError = "open: no such file"

		res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

		require.Contains(t, string(res.Stdout), `"permissionDecision":"deny"`)
		require.Contains(t, string(res.Stdout), "cannot read the plugin config")
	})
	t.Run("no opt-in stays silent", func(t *testing.T) {
		cfg := workloadConfig(t, "http://speakeasy.example.test")
		cfg.WorkloadAuth = false

		res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

		require.Equal(t, 0, res.ExitCode)
		require.Equal(t, "{}", string(bytes.TrimSpace(res.Stdout)))
	})
}

// Without the setting, a machine with no key still sends nothing.
func TestWorkloadAuthOffKeepsNeverAuthedSilent(t *testing.T) {
	fs := newFakeServer(t, nil)
	cfg := workloadConfig(t, fs.URL)
	cfg.WorkloadAuth = false

	res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

	require.Equal(t, 0, res.ExitCode)
	require.Equal(t, 0, fs.count(), "no events may leak before authentication")
}

// The setting is read from the plugin's speakeasy.json and from the
// environment, which can only turn it on.
func TestWorkloadAuthIsReadFromConfigAndEnvironment(t *testing.T) {
	t.Setenv("SPEAKEASY_AI_HOOKS_WORKLOAD_AUTH", "")
	t.Setenv("GRAM_HOOKS_WORKLOAD_AUTH", "")
	path := filepath.Join(t.TempDir(), "speakeasy.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"server_url":"https://speakeasy.test","project":"default","workload_auth":true}`), 0o600))

	fromFile, _ := SplitInlineFlags(Config{}, []string{"--config=" + path})
	require.True(t, LoadConfig(fromFile).WorkloadAuth)

	require.False(t, LoadConfig(Config{}).WorkloadAuth)
	t.Setenv("SPEAKEASY_AI_HOOKS_WORKLOAD_AUTH", "1")
	require.True(t, LoadConfig(Config{}).WorkloadAuth)
	t.Setenv("SPEAKEASY_AI_HOOKS_WORKLOAD_AUTH", "false")
	require.True(t, LoadConfig(fromFile).WorkloadAuth, "the environment cannot turn off the plugin's setting")
}

// The skill content upload accepts only API keys, so a workload credential
// skips it instead of failing the delivery or wedging a spooled entry.
func TestWorkloadAuthSkipsSkillContentUpload(t *testing.T) {
	content := "---\nname: demo\n---\n"
	digest := sha256.Sum256([]byte(content))
	rawSHA256 := hex.EncodeToString(digest[:])
	res := ingestResult{statusCode: http.StatusOK, decision: decision{Decision: "allow"}, skillCapture: &skillCapture{rawSHA256: rawSHA256, contentRequired: true}}
	skill := &resolvedSkill{name: "demo", rawSHA256: rawSHA256, content: content, captureReady: true}
	c := creds{ServerURL: "https://speakeasy.test", Project: "default", Org: "org-1", Source: credWorkload}

	_, requested, err := requestedSkillUploadTask(c, res, skill)

	require.NoError(t, err)
	require.False(t, requested)
}

// A workload plugin has no use for a sign-in, and says so rather than opening
// a browser nobody is at.
func TestWorkloadAuthRefusesSignIn(t *testing.T) {
	cfg := workloadConfig(t, "https://speakeasy.test")
	cfg.BrowserLogin = true

	err := NewRelay(cfg).Login(t.Context(), true)

	require.ErrorContains(t, err, "workload")
}

// A rendered plugin carries the setting in its speakeasy.json.
func TestWorkloadAuthIsWrittenToThePluginConfig(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, writeConfigFile(dir, PluginConfig{ServerURL: "https://speakeasy.test", ProjectSlug: "default", OrgID: "org-1", BinaryPath: "/tmp/speakeasy-hooks", WorkloadAuth: true}))

	raw, err := os.ReadFile(filepath.Join(dir, configFileName))
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(raw, &doc))
	require.Equal(t, true, doc["workload_auth"])
}

// otherOrganization makes the fake server answer as one whose proxy token
// belongs to a different organization than the sender named: a refusal that
// evaluated and stored nothing.
func otherOrganization(_ components.IngestRequestBody) (int, decision) {
	return http.StatusForbidden, decision{Decision: "", Reason: "forbidden", Message: "this credential belongs to a different organization"}
}

// The relay cannot see whose token the proxy attaches, so every workload
// request names the organization the plugin was installed for.
func TestWorkloadAuthNamesItsOrganization(t *testing.T) {
	fs := newFakeServer(t, nil)
	acknowledgeWorkload(fs)
	cfg := workloadConfig(t, fs.URL)

	invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

	fs.mu.Lock()
	defer fs.mu.Unlock()
	require.Len(t, fs.headers, 1)
	require.Equal(t, "org-1", fs.headers[0].Get(wire.HeaderExpectedOrganization))
}

// A key holder's requests are unchanged: the organization is named only where
// the relay holds no credential of its own.
func TestKeyHoldersDoNotNameAnOrganization(t *testing.T) {
	fs := newFakeServer(t, nil)
	cfg := authedConfig(t, fs.URL)
	cfg.OrgID = "org-1"

	invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

	fs.mu.Lock()
	defer fs.mu.Unlock()
	require.Len(t, fs.headers, 1)
	require.Empty(t, fs.headers[0].Values(wire.HeaderExpectedOrganization))
}

// With no organization configured there is nothing to hold the proxy's token
// to, so a workload sends nothing and gated actions are blocked.
func TestWorkloadAuthWithoutAnOrganizationFailsClosed(t *testing.T) {
	fs := newFakeServer(t, nil)
	acknowledgeWorkload(fs)
	cfg := workloadConfig(t, fs.URL)
	cfg.OrgID = ""

	res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

	require.Equal(t, 0, fs.count())
	require.Contains(t, string(res.Stdout), `"permissionDecision":"deny"`)
	require.Contains(t, string(res.Stdout), "names no organization")
}

// A proxy pointed at another organization gets a refusal from the server. The
// action is blocked, the other organization's settings are not cached, and
// nothing is queued.
func TestWorkloadAuthOrganizationMismatchKeepsTheGateClosed(t *testing.T) {
	setSpoolStateHome(t)
	fs := newFakeServer(t, otherOrganization)
	fs.effects = func(components.IngestRequestBody) map[string]any {
		return map[string]any{wire.WorkloadAuthenticatedEffect: true, "org_settings": map[string]any{"fail_open": true}}
	}
	cfg := workloadConfig(t, fs.URL)

	res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

	require.Contains(t, string(res.Stdout), `"permissionDecision":"deny"`)
	_, cached := readOrgSettings(cfg)
	require.False(t, cached, "a refused response must not set the fail-open posture")
	require.Empty(t, spoolFiles(t), "workload mode queues nothing")
}

// The drain never runs in workload mode, whether the setting comes from the
// environment or the plugin's config. Anything queued was captured under a
// key, and the proxy's token would outrank that key and record the events
// under the agent. The backlog stays queued, and drains under its key once
// the setting is off.
func TestDrainNeverRunsInWorkloadMode(t *testing.T) {
	for name, optIn := range map[string]func(t *testing.T, serverURL string) (configPath string, undo func()){
		"environment": func(t *testing.T, _ string) (string, func()) {
			t.Setenv("SPEAKEASY_AI_HOOKS_WORKLOAD_AUTH", "1")
			return "", func() { t.Setenv("SPEAKEASY_AI_HOOKS_WORKLOAD_AUTH", "") }
		},
		"plugin config": func(t *testing.T, serverURL string) (string, func()) {
			path := filepath.Join(t.TempDir(), "speakeasy.json")
			write := func(workload string) {
				require.NoError(t, os.WriteFile(path, []byte(`{"server_url":"`+serverURL+`","project":"default","hooks_api_key":"shared-org-key","workload_auth":`+workload+`}`), 0o600))
			}
			write("true")
			return path, func() { write("false") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			drainEnv(t)
			t.Setenv("SPEAKEASY_AI_HOOKS_WORKLOAD_AUTH", "")
			t.Setenv("GRAM_HOOKS_WORKLOAD_AUTH", "")
			fs := newFakeServer(t, nil)
			// The server answers as it would with a proxy on the route: it
			// authenticated the proxy's token, whatever key came with it.
			acknowledgeWorkload(fs)
			configPath, undo := optIn(t, fs.URL)
			seedSpoolEntryWithConfig(t, fs.URL, time.Hour, "sess-keyed", configPath)
			seedSpoolEntryWithConfig(t, fs.URL, spoolMaxAge+time.Hour, "sess-expired", configPath)

			s := Drain(t.Context())

			require.Equal(t, 1, s.Expired, "an entry past the age cap is removed, unsent, as in any drain")
			require.Equal(t, 0, s.Replayed)
			require.Equal(t, 0, s.Dropped)
			require.Equal(t, 0, fs.count(), "a keyed entry is not sent where a proxy attaches a workload's token")
			require.Len(t, spoolFiles(t), 1)
			require.Equal(t, 1, s.Skipped, "the summary reports the entry it left behind")
			require.Equal(t, 1, s.Remaining)

			undo()
			s = Drain(t.Context())

			require.Equal(t, 1, s.Replayed)
			fs.mu.Lock()
			defer fs.mu.Unlock()
			require.NotEmpty(t, fs.headers[0].Get("Gram-Key"))
		})
	}
}

// A sandbox switched from a key to workload mode keeps what it queued under
// the key, but never queues or drains again, so nothing else would expire that
// backlog. A normal workload exchange removes the entry past the age cap by
// name, keeps the fresh one for a later keyed drain, and replays nothing.
func TestWorkloadExchangeExpiresQueuedEntriesWithoutReplayingThem(t *testing.T) {
	setSpoolStateHome(t)
	spawns := 0
	orig := startDrainProcess
	startDrainProcess = func() error { spawns++; return nil }
	t.Cleanup(func() { startDrainProcess = orig })

	fs := newFakeServer(t, nil)
	acknowledgeWorkload(fs)
	cfg := workloadConfig(t, fs.URL)
	fresh := seedSpoolEntry(t, fs.URL, time.Hour, "sess-fresh")
	seedSpoolEntry(t, fs.URL, spoolMaxAge+time.Hour, "sess-expired")

	res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

	require.Equal(t, 0, res.ExitCode)
	require.Equal(t, 1, fs.count(), "only the live event is sent; no queued entry is replayed")
	require.Zero(t, spawns, "workload mode never starts a drain")
	files := spoolFiles(t)
	require.Len(t, files, 1, "the expired entry is removed")
	require.Equal(t, fresh, readSpoolEntry(t, files[0]).IdempotencyKey, "the fresh entry stays for a keyed drain")
}

// Inside the debounce window a workload exchange does not read the queue: an
// expired entry stays until the next due pass.
func TestWorkloadExchangeSkipsTheQueueInsideTheExpiryWindow(t *testing.T) {
	setSpoolStateHome(t)
	fs := newFakeServer(t, nil)
	acknowledgeWorkload(fs)
	cfg := workloadConfig(t, fs.URL)
	seedSpoolEntry(t, fs.URL, spoolMaxAge+time.Hour, "sess-expired")
	dir := filepath.Join(os.Getenv("XDG_STATE_HOME"), "gram", "hooks", "spool")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "last-expire"), nil, 0o600))
	reads := 0
	orig := readSpoolDir
	readSpoolDir = func(name string) ([]os.DirEntry, error) {
		if name == dir {
			reads++
		}
		return orig(name)
	}
	t.Cleanup(func() { readSpoolDir = orig })

	res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

	require.Equal(t, 0, res.ExitCode)
	require.Zero(t, reads, "a fresh marker skips the pass without listing the queue")
	require.Len(t, spoolFiles(t), 1, "a fresh marker skips the pass")

	stale := time.Now().Add(-2 * spoolExpiryDebounce)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "last-expire"), stale, stale))
	reads = 0
	invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")
	require.Equal(t, 1, reads, "a due pass lists the queue once")
	require.Empty(t, spoolFiles(t), "a due pass removes the expired entry")
}

// Concurrent hooks can all find the expiry window due before any of them
// writes the marker. Exactly one lists the queue; the others return at once
// instead of waiting for its scan.
func TestConcurrentDueExpiryPassesListTheQueueOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the queue is unlocked on Windows")
	}
	setSpoolStateHome(t)
	fs := newFakeServer(t, nil)
	cfg := workloadConfig(t, fs.URL)
	seedSpoolEntry(t, fs.URL, spoolMaxAge+time.Hour, "sess-expired")
	dir := filepath.Join(os.Getenv("XDG_STATE_HOME"), "gram", "hooks", "spool")
	marker := filepath.Join(dir, "last-expire")

	var reads atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	orig := readSpoolDir
	readSpoolDir = func(name string) ([]os.DirEntry, error) {
		if name == dir && reads.Add(1) == 1 {
			close(entered)
			<-release
		}
		return orig(name)
	}
	t.Cleanup(func() { readSpoolDir = orig })

	winnerDone := make(chan struct{})
	go func() {
		defer close(winnerDone)
		NewRelay(cfg).maybeExpireSpool()
	}()
	<-entered

	// The first pass is mid-scan. Age its marker so the others pass the
	// fast check too, as hooks that checked before it was written would.
	stale := time.Now().Add(-2 * spoolExpiryDebounce)
	require.NoError(t, os.Chtimes(marker, stale, stale))

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { NewRelay(cfg).maybeExpireSpool() })
	}
	othersDone := make(chan struct{})
	go func() { wg.Wait(); close(othersDone) }()
	select {
	case <-othersDone:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("a concurrent pass waited behind the scan")
	}

	close(release)
	<-winnerDone
	require.Equal(t, int32(1), reads.Load(), "exactly one pass lists the queue")
	require.Empty(t, spoolFiles(t), "the scanning pass removes the expired entry")
}

// A keyed writer interrupted before its rename leaves a .tmp orphan that only
// the keyed writer's trim would sweep. Workload upkeep removes one past the
// grace period, keeps a recent one, and sends neither, even with no committed
// entries in the queue.
func TestWorkloadExchangeSweepsStaleQueueTempFiles(t *testing.T) {
	setSpoolStateHome(t)
	fs := newFakeServer(t, nil)
	acknowledgeWorkload(fs)
	cfg := workloadConfig(t, fs.URL)
	dir := filepath.Join(os.Getenv("XDG_STATE_HOME"), "gram", "hooks", "spool")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	oldTmp := filepath.Join(dir, spoolFileName(time.Now().Add(-spoolTmpGrace-time.Minute))+".tmp")
	recentTmp := filepath.Join(dir, spoolFileName(time.Now())+".tmp")
	require.NoError(t, os.WriteFile(oldTmp, []byte("{}"), 0o600))
	require.NoError(t, os.WriteFile(recentTmp, []byte("{}"), 0o600))

	res := invoke(t, cfg, agenthooks.ProviderClaudeCode, "claude/pre_tool_use.json")

	require.Equal(t, 0, res.ExitCode)
	require.Equal(t, 1, fs.count(), "only the live event is sent")
	require.NoFileExists(t, oldTmp)
	require.FileExists(t, recentTmp)
}

// Workload mode queues nothing, so an event that was not delivered is lost.
// The prompt-attachment cursor must not move past it, or the next delivered
// hook would skip those transcript lines. Under a key the event is queued, so
// the cursor moves as before.
func TestWorkloadAuthUnsentEventDoesNotAdvanceTheAttachmentCursor(t *testing.T) {
	unsent := ingestResult{statusCode: 0, cause: causeTimeout}
	accepted := ingestResult{statusCode: http.StatusOK, decision: decision{Decision: "allow"}}
	refused := ingestResult{statusCode: http.StatusForbidden}
	require.True(t, unsent.unsent())

	workload := NewRelay(workloadConfig(t, "https://speakeasy.test"))
	require.False(t, workload.eventKept(unsent))
	require.True(t, workload.eventKept(accepted))
	require.False(t, workload.eventKept(refused))

	keyed := NewRelay(authedConfig(t, "https://speakeasy.test"))
	require.True(t, keyed.eventKept(unsent), "a queued event is kept")
	require.True(t, keyed.eventKept(accepted))
	require.False(t, keyed.eventKept(refused))
}

// A workload cannot upload a transcript, so a Cowork Stop sends the reply as
// an event instead of dropping it. A device-agent token box is unchanged.
func TestWorkloadAuthCoworkStopSendsTheReplyAsAnEvent(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	fs := newFakeServer(t, nil)
	acknowledgeWorkload(fs)
	cfg := workloadConfig(t, fs.URL)
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "remote_cowork")
	transcript := claudeTranscriptFile(t)
	appendTranscript(t, transcript, transcriptUser+transcriptAssistant)

	stop := claudeStop(transcript)
	stop["last_assistant_message"] = "Two files."
	res := invokeClaude(t, cfg, stop)

	require.Equal(t, 0, res.ExitCode, res.Stderr)
	replies := fs.replyEvents()
	require.Len(t, replies, 1)
	require.Equal(t, "Two files.", *replies[0].Data.Message.Text)
	fs.mu.Lock()
	defer fs.mu.Unlock()
	require.NotContains(t, fs.paths, transcriptUploadPath, "a workload has no key to upload a transcript with")
	for _, h := range fs.headers {
		require.Empty(t, h.Values("Gram-Key"))
	}
}
