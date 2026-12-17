package relay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/speakeasy-api/gram/hooks/sdk/models/components"
)

// Draining the offline payload spool (DNO-498, part 2 of the capture in
// spool.go). Entries replay oldest-first — global chronological order, which
// implies per-session order — each under its originally minted
// Idempotency-Key so the server stores at most one copy no matter how many
// delivery paths raced. Every replayed request carries the X-Gram-Replayed
// marker so downtime backlog is distinguishable from live traffic
// (DNO-499).
//
// Two things trigger a drain: any hook invocation whose send succeeds while
// entries exist (maybeSpawnDrain — the control plane just proved reachable),
// and the device agent exec'ing `speakeasy-hooks drain` the moment its
// downtime detector sees recovery (device-agent ADR-0012). Both funnel into
// RunDrain and serialize on the drain lock.

// DrainSummary reports one drain run's outcome.
type DrainSummary struct {
	// Replayed entries were accepted by the server and deleted.
	Replayed int
	// Dropped entries were deleted without acceptance: the server rejected
	// them definitively (4xx — a replay would fail identically), or the
	// file was corrupt and could never replay.
	Dropped int
	// Expired entries aged past spoolMaxAge and were deleted unsent.
	Expired int
	// Skipped entries were left in place for a later run: a newer schema
	// version this binary doesn't understand, or a deployment we currently
	// hold no credential for.
	Skipped int
	// Remaining is the entry count left on disk when the run ended.
	Remaining int
	// Aborted is true when the control plane proved unreachable mid-drain;
	// the rest of the backlog is kept rather than hammered.
	Aborted bool
}

// RunDrain is the `speakeasy-hooks drain` entrypoint. Exit 1 only when the
// control plane proved unreachable mid-run — the one outcome a retry fixes —
// so a supervising caller (the device agent's recovery trigger) logs it as
// incomplete. Skipped-only leftovers (no credential, newer entry schema)
// exit 0: retrying can't deliver them until the machine's state changes, and
// a permanent exit-1 would train operators to ignore the signal. The counts
// on stdout carry the detail either way.
func RunDrain(ctx context.Context, out io.Writer) int {
	s := Drain(ctx)
	fmt.Fprintf(out, "spool drain: replayed=%d dropped=%d expired=%d skipped=%d remaining=%d aborted=%t\n",
		s.Replayed, s.Dropped, s.Expired, s.Skipped, s.Remaining, s.Aborted)
	if s.Aborted {
		return 1
	}
	return 0
}

// Drain replays the spool under the drain lock. Concurrent drains serialize;
// on Windows, where the lock is a no-op, a racing double-send is harmless
// because both carry the same Idempotency-Key.
func Drain(ctx context.Context) DrainSummary {
	// The drain is its own process, invoked without the deployment flags the
	// hook command carries, so SPEAKEASY_AI_HOOKS_DEBUG_LOG (or its deprecated
	// alias GRAM_HOOKS_DEBUG_LOG) is the only way to turn its diagnostics on.
	debugLog := envDebugLog()
	var s DrainSummary
	dir := spoolDirPath()
	if dir == "" {
		debugLogf(debugLog, "drain: no writable state dir")
		return s
	}
	if envWorkloadAuth() && !tokenCommandConfigured() {
		// The drain never runs in workload mode. Workload events are not
		// queued, and anything queued earlier was captured under a key: the
		// proxy's token outranks a key on the server, so replaying it here
		// would record it under the agent. Entries are handled by name,
		// unopened: those past the age cap are removed as in any drain, and
		// the rest are reported, so the summary does not show an empty queue.
		withFileLock(filepath.Join(dir, "drain"), func() {
			s.Expired, s.Skipped = expireSpoolByName(dir, time.Now())
			s.Remaining = len(listSpoolEntries(dir))
		})
		debugLogf(debugLog, "drain: workload authentication is on, nothing sent expired=%d skipped=%d remaining=%d", s.Expired, s.Skipped, s.Remaining)
		return s
	}
	withFileLock(filepath.Join(dir, "drain"), func() {
		s = drainSpool(ctx, dir)
	})
	debugLogf(debugLog, "drain: replayed=%d dropped=%d expired=%d skipped=%d remaining=%d aborted=%t",
		s.Replayed, s.Dropped, s.Expired, s.Skipped, s.Remaining, s.Aborted)
	return s
}

func drainSpool(ctx context.Context, dir string) DrainSummary {
	var s DrainSummary
	cutoff := time.Now().Add(-spoolMaxAge).UnixNano()
	clients := make(map[string]*client)
	auths := make(map[string]drainAuth)

	for _, name := range listSpoolEntries(dir) {
		if ctx.Err() != nil {
			s.Aborted = true
			break
		}
		path := filepath.Join(dir, name)
		if nanos, _ := spoolNanos(name); nanos < cutoff {
			if removeSpoolEntry(path) {
				s.Expired++
			} else {
				s.Skipped++
			}
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			// Gone means a concurrent trim took it; anything else leaves the
			// file for a later run.
			if !os.IsNotExist(err) {
				s.Skipped++
			}
			continue
		}
		entry, err := decodeSpoolEntry(b)
		if err != nil {
			// Unparseable to THIS binary is not corrupt: a newer binary may
			// have written an event type this one's SDK enum rejects. Never
			// delete what we couldn't read — leave it for a newer binary, or
			// the age cap.
			s.Skipped++
			continue
		}
		if entry.V != spoolEntryVersion && entry.V != spoolEntryVersionV1 {
			// A newer binary wrote it — not this one's to interpret or delete.
			s.Skipped++
			continue
		}
		key := drainAuthKey(entry)
		a := resolveDrainAuth(entry, key, auths)
		if !a.ok {
			s.Skipped++
			continue
		}
		cl := clients[entry.ServerURL]
		if cl == nil {
			cl = newReplayClient(entry.ServerURL)
			clients[entry.ServerURL] = cl
		}
		if a.c.Source == credToken && (entry.TokenProject != a.c.Project || !validHooksProjectSlug(entry.TokenProject)) {
			// A token box replays only events bound to its current configured
			// hooks project: one captured for another project, or a pre-binding
			// (v1) entry with no project at all, must not land in this one.
			if removeSpoolEntry(path) {
				s.Dropped++
			} else {
				s.Skipped++
			}
			continue
		}
		res := cl.send(ctx, a.c, entry.Envelope, entry.IdempotencyKey)
		replayCreds := a.c
		if res.authRejected {
			// A rejected credential is machine state, not event state — the
			// backlog would deliver fine after a re-login or key rotation.
			// Mirror the live path's one fallback (a rejected cached key
			// retries through the config's shared org key), then skip the
			// deployment's remaining entries. Never delete on auth rejection.
			if a.c.Source == credToken {
				// The same recovery as a live send: one fresh token and one
				// resend in the same project, else record the refusal. Never
				// fall back to a key.
				cfg := Config{ServerURL: entry.ServerURL, SiteURL: "", ProjectSlug: entry.ProjectSlug, OrgID: entry.OrgID, HooksAPIKey: "", BrowserLogin: false, Nonblocking: false, DebugLog: envDebugLog(), ConfigPath: entry.ConfigPath, ConfigError: "", InstallRoute: ""}
				res, replayCreds = recoverTokenRejection(cfg, a.c, res, func(fresh creds) ingestResult {
					return cl.send(ctx, fresh, entry.Envelope, entry.IdempotencyKey)
				})
				if !res.authRejected {
					auths[key] = drainAuth{c: replayCreds, ok: true, orgKey: ""}
				}
			}
			if a.c.Source == credCache && a.orgKey != "" {
				org := creds{ServerURL: entry.ServerURL, APIKey: a.orgKey, Project: entry.ProjectSlug, Email: "", Org: entry.OrgID, Source: credOrg}
				res = cl.send(ctx, org, entry.Envelope, entry.IdempotencyKey)
				if !res.authRejected {
					replayCreds = org
					auths[key] = drainAuth{c: org, ok: true, orgKey: a.orgKey}
				}
			}
			if res.authRejected {
				auths[key] = drainAuth{c: creds{ServerURL: "", APIKey: "", Project: "", Email: "", Org: "", Source: credEnv}, ok: false, orgKey: ""}
				s.Skipped++
				continue
			}
		}
		if replayCreds.Source == credToken && res.accepted() {
			clearTokenRejected()
		}
		switch {
		case res.accepted():
			if err := uploadSkillContent(ctx, replayCreds, res, replayedSkill(entry)); err != nil {
				s.Skipped++
				continue
			}
			if removeSpoolEntry(path) {
				s.Replayed++
			} else {
				// Delivered but not deleted: the next drain re-sends under
				// the same key and the server dedupes; count it skipped so
				// Remaining stays truthful.
				s.Skipped++
			}
		case res.unsent():
			s.Aborted = true
		default:
			if removeSpoolEntry(path) {
				s.Dropped++
			} else {
				s.Skipped++
			}
		}
		if s.Aborted {
			break
		}
	}
	s.Remaining = len(listSpoolEntries(dir))
	return s
}

func replayedSkill(entry spoolEntry) *resolvedSkill {
	if entry.Envelope.Data == nil || entry.Envelope.Data.Skill == nil || entry.Envelope.Data.Skill.RawSha256 == nil {
		return nil
	}
	skill := entry.Envelope.Data.Skill
	if content, ok := spooledSkillOutput(entry); ok {
		return &resolvedSkill{
			content:      content,
			rawSHA256:    *skill.RawSha256,
			captureReady: true,
			name:         skill.Name,
		}
	}
	// Legacy v1 entries recorded where the manifest was read from instead of
	// carrying its content in the tool output. Re-read that path, gated on the
	// stored hash: matching content is byte-identical to what the server
	// recorded at capture time, and anything else (edited, replaced) drains
	// without a content upload like any other content-less entry.
	if skill.SourcePath != nil {
		content, ok := readSpooledSkillSource(*skill.SourcePath)
		if ok {
			digest := sha256.Sum256([]byte(content))
			if hex.EncodeToString(digest[:]) == *skill.RawSha256 {
				return &resolvedSkill{
					content:      content,
					rawSHA256:    *skill.RawSha256,
					captureReady: true,
					name:         skill.Name,
				}
			}
		}
	}
	return nil
}

func spooledSkillOutput(entry spoolEntry) (string, bool) {
	if entry.Envelope.Data.ToolCall == nil {
		return "", false
	}
	var content string
	switch output := entry.Envelope.Data.ToolCall.Output.(type) {
	case string:
		content = output
	case json.RawMessage:
		if json.Unmarshal(output, &content) != nil {
			return "", false
		}
	default:
		return "", false
	}
	return content, true
}

func readSpooledSkillSource(path string) (string, bool) {
	if !filepath.IsAbs(path) {
		return "", false
	}
	// Lstat + regular-file check keeps the drain from blocking on a FIFO and
	// from following symlinks; a non-regular source drains content-less like
	// any other mismatch. The SameFile comparison pins the opened descriptor
	// to the inode Lstat classified, so a path swapped in between the two
	// calls is rejected rather than read.
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	file, err := os.Open(path)
	if err != nil {
		return "", false
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		_ = file.Close()
		return "", false
	}
	content, readErr := io.ReadAll(io.LimitReader(file, maxSkillContentBytes+1))
	closeErr := file.Close()
	if readErr != nil || closeErr != nil || len(content) > maxSkillContentBytes || !utf8.Valid(content) {
		return "", false
	}
	return string(content), true
}

// decodeSpoolEntry unmarshals an entry, restoring every any-typed envelope
// field (Raw, and the tool call's input/output/error) to the stored bytes
// verbatim: the generated decoder produces float64 maps for those fields,
// which silently mutates integers above 2^53 (nanosecond timestamps,
// snowflake ids) on re-marshal, while json.RawMessage round-trips exactly.
func decodeSpoolEntry(b []byte) (spoolEntry, error) {
	var entry spoolEntry
	if err := json.Unmarshal(b, &entry); err != nil {
		return spoolEntry{}, err
	}
	var probe struct {
		Envelope struct {
			Raw  json.RawMessage `json:"raw"`
			Data struct {
				ToolCall struct {
					Input  json.RawMessage `json:"input"`
					Output json.RawMessage `json:"output"`
					Error  json.RawMessage `json:"error"`
				} `json:"tool_call"`
			} `json:"data"`
		} `json:"envelope"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return entry, nil
	}
	if rawPresent(probe.Envelope.Raw) {
		entry.Envelope.Raw = probe.Envelope.Raw
	}
	if entry.Envelope.Data != nil && entry.Envelope.Data.ToolCall != nil {
		tc := probe.Envelope.Data.ToolCall
		if rawPresent(tc.Input) {
			entry.Envelope.Data.ToolCall.Input = tc.Input
		}
		if rawPresent(tc.Output) {
			entry.Envelope.Data.ToolCall.Output = tc.Output
		}
		if rawPresent(tc.Error) {
			entry.Envelope.Data.ToolCall.Error = tc.Error
		}
	}
	return entry, nil
}

// rawPresent reports whether a probed field carried a value worth restoring.
func rawPresent(m json.RawMessage) bool {
	return len(m) > 0 && string(m) != "null"
}

type drainAuth struct {
	c  creds
	ok bool
	// orgKey is the config file's shared key, kept aside for the
	// auth-rejection fallback (mirroring deliver's org retry).
	orgKey string
}

// drainAuthKey identifies one deployment for credential memoization. Every
// field that influences resolveDrainAuth's outcome must appear here.
func drainAuthKey(entry spoolEntry) string {
	return entry.ConfigPath + "\x00" + entry.ServerURL + "\x00" + entry.OrgID + "\x00" + entry.ProjectSlug
}

// resolveDrainAuth resolves the credential for one entry's deployment,
// memoized per identity. The entry's recorded identity is the routing truth;
// the config file it points at (when still present and still describing the
// same deployment) contributes only its baked key: the shared org-key
// fallback, or an agent's key that outranks the cache. The disk auth cache
// resolves exactly as a live send would; an env key is pinned to
// the env-configured deployment when one is named, because the drain —
// unlike a live send — batches entries recorded by other sessions and must
// not post one deployment's key to another deployment's server.
func resolveDrainAuth(entry spoolEntry, key string, memo map[string]drainAuth) drainAuth {
	if a, ok := memo[key]; ok {
		return a
	}
	a := drainAuth{c: creds{ServerURL: "", APIKey: "", Project: "", Email: "", Org: "", Source: credEnv}, ok: false, orgKey: ""}
	if entry.ConfigPath != "" && !tokenCommandConfigured() {
		// The drain never runs for a plugin in workload mode (see Drain). This
		// covers the opt-in that lives in the plugin's config, whatever
		// deployment that config names now.
		if fc, err := readFileConfig(entry.ConfigPath); err == nil && fc.WorkloadAuth {
			memo[key] = a
			return a
		}
	}
	if !insecureServerURL(entry.ServerURL) {
		cfg := Config{ServerURL: entry.ServerURL, SiteURL: "", ProjectSlug: entry.ProjectSlug, OrgID: entry.OrgID, HooksAPIKey: "", AgentKey: false, BrowserLogin: false, Nonblocking: false, DebugLog: "", ConfigPath: entry.ConfigPath, ConfigError: "", InstallRoute: ""}
		if entry.ConfigPath != "" {
			if fc, err := readFileConfig(entry.ConfigPath); err == nil &&
				sameDeployment(fc.ServerURL, fc.Org, entry.ServerURL, entry.OrgID) {
				cfg.HooksAPIKey = fc.HooksAPIKey
				cfg.AgentKey = fc.AgentKey
			}
		}
		envURL := strings.TrimRight(Env("HOOKS_SERVER_URL"), "/")
		// The org key replaces the plugin's baked key, so it applies only when
		// the environment names this entry's server. Without that, every
		// spooled deployment would look like a match.
		envNamesDeployment := envURL != "" && sameDeployment(envURL, Env("HOOKS_ORG_ID"), entry.ServerURL, entry.OrgID)
		if envURL == "" {
			envURL = entry.ServerURL
		}
		envMatchesDeployment := sameDeployment(envURL, Env("HOOKS_ORG_ID"), entry.ServerURL, entry.OrgID)
		if orgKey := Env("HOOKS_ORG_KEY"); orgKey != "" && envNamesDeployment {
			cfg.HooksAPIKey = orgKey
			cfg.AgentKey = false
		}
		a.orgKey = cfg.HooksAPIKey
		// A token box resolves through resolveAuth whatever the environment
		// names: its token is the only source, and resolveStoredAuth would
		// fall back to a cached or baked key.
		if envMatchesDeployment || tokenCommandConfigured() {
			a.c, a.ok = resolveAuth(cfg)
		} else {
			// Neither environment key may cross the deployment boundary.
			a.c, a.ok = resolveStoredAuth(cfg)
		}
		// A token's project is the box's configured hooks project; the
		// project recorded at spool time came from the plugin config and is
		// not the token's to use.
		if a.ok && entry.ProjectSlug != "" && a.c.Source != credToken {
			// The stored deployment identity is the replay routing truth: a
			// SPEAKEASY_AI_HOOKS_PROJECT_SLUG (or cached project) inherited from the
			// spawning session must not reroute another project's entries.
			a.c.Project = entry.ProjectSlug
		}
	}
	memo[key] = a
	return a
}

// removeSpoolEntry deletes an entry file, treating already-gone as success —
// a concurrent trim raced us to it.
func removeSpoolEntry(path string) bool {
	err := os.Remove(path)
	return err == nil || os.IsNotExist(err)
}

// listSpoolEntries returns the conforming entry filenames, oldest first.
// Files that don't follow the naming scheme (the drain lock, the spawn
// marker, strays) are not entries.
func listSpoolEntries(dir string) []string {
	des, err := readSpoolDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, de := range des {
		if de.IsDir() {
			continue
		}
		if _, ok := spoolNanos(de.Name()); ok {
			names = append(names, de.Name())
		}
	}
	sort.Strings(names)
	return names
}

// spawnDrainDebounce suppresses repeated spawns while a burst of successful
// sends lands on a non-empty spool: the first drain empties it; the rest
// would only contend on the drain lock.
const spawnDrainDebounce = 30 * time.Second

// startDrainProcess launches the detached drain. A package var so tests can
// intercept it — the real implementation re-execs this binary, and in a test
// process that would re-exec the test binary.
var startDrainProcess = func() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}
	cmd := exec.Command(exe, "drain")
	// Detached on purpose, matching agenthooks' --async worker: a new
	// session/process group so a provider that signals the hook's process
	// group on timeout can't kill the drain mid-run.
	cmd.SysProcAttr = drainSysProcAttr()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start drain: %w", err)
	}
	return cmd.Process.Release()
}

// maybeSpawnDrain launches a detached drain when the control plane just
// proved reachable and spooled entries exist — the first successful send
// after an outage flushes the backlog without waiting for the device agent's
// recovery trigger (which covers idle machines). Best-effort and debounced;
// never blocks the hook.
func (r *Relay) maybeSpawnDrain() {
	dir := spoolDirPath()
	if dir == "" || len(listSpoolEntries(dir)) == 0 {
		return
	}
	marker := filepath.Join(dir, "last-spawn")
	if info, err := os.Stat(marker); err == nil && time.Since(info.ModTime()) < spawnDrainDebounce {
		return
	}
	// Best-effort debounce: two hooks racing this write both spawn, and the
	// drain lock serializes them into one useful run plus a no-op.
	_ = os.WriteFile(marker, nil, 0o600)
	if err := startDrainProcess(); err != nil {
		r.debugf("spool: drain spawn failed: %v", err)
		return
	}
	r.debugf("spool: spawned detached drain")
}

// readSpoolDir lists the queue directory. A package var so tests can observe
// when a hook reads the queue.
var readSpoolDir = os.ReadDir

// expireSpoolByName removes the entries past spoolMaxAge using only their
// filenames: no entry is opened or sent. It also sweeps writer .tmp orphans
// older than spoolTmpGrace, as trimSpool does, since no keyed writer runs to
// sweep them in workload mode. Returns how many entries were removed and how
// many were left. Lock-free like trimSpool; a removal racing another is
// harmless.
func expireSpoolByName(dir string, now time.Time) (expired, kept int) {
	des, err := readSpoolDir(dir)
	if err != nil {
		return 0, 0
	}
	cutoff := now.Add(-spoolMaxAge).UnixNano()
	tmpCutoff := now.Add(-spoolTmpGrace).UnixNano()
	for _, de := range des {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if before, ok := strings.CutSuffix(name, ".tmp"); ok {
			if nanos, ok := spoolNanos(before); ok && nanos < tmpCutoff {
				_ = os.Remove(filepath.Join(dir, name))
			}
			continue
		}
		nanos, ok := spoolNanos(name)
		if !ok {
			continue
		}
		if nanos < cutoff && removeSpoolEntry(filepath.Join(dir, name)) {
			expired++
			continue
		}
		kept++
	}
	return expired, kept
}

// spoolExpiryDebounce spaces out the workload-mode expiry pass. Entries age
// out over 14 days, so an hourly pass is precise enough and keeps a burst of
// hooks from listing the queue on every event.
const spoolExpiryDebounce = time.Hour

// maybeExpireSpool is workload mode's queue upkeep. Workload events are never
// queued, so the spool writer's trim and the post-success drain never run;
// entries queued under a key before the switch would otherwise outlive the age
// cap. This removes expired entries by name and replays nothing: the rest stay
// for a keyed drain once workload mode is off. Best-effort and debounced;
// never blocks the hook.
func (r *Relay) maybeExpireSpool() {
	dir := spoolDirPath()
	if dir == "" {
		return
	}
	// The marker is checked before the queue is listed, so a hook inside the
	// debounce window never reads the directory.
	marker := filepath.Join(dir, "last-expire")
	due := func() bool {
		info, err := os.Stat(marker)
		return err != nil || time.Since(info.ModTime()) >= spoolExpiryDebounce
	}
	if !due() {
		return
	}
	if _, err := os.Stat(dir); err != nil {
		// No queue was ever written here; leave no marker behind.
		return
	}
	// Concurrent hooks can all find the window due before any of them writes
	// the marker. The upkeep lock picks one to scan; the rest skip without
	// waiting. It is not the drain lock, so a hook never waits behind replay.
	// The marker is checked again under the lock, since a pass may have
	// finished between the first check and the lock.
	withTryFileLock(filepath.Join(dir, "upkeep"), func() {
		if !due() {
			return
		}
		_ = os.WriteFile(marker, nil, 0o600)
		if expired, kept := expireSpoolByName(dir, time.Now()); expired > 0 {
			r.debugf("spool: workload mode expired=%d kept=%d, nothing replayed", expired, kept)
		}
	})
}

// finishExchange runs the spool bookkeeping for a final exchange result: an
// unsent payload is kept for replay; a healthy exchange flushes any backlog
// via a detached drain.
func (r *Relay) finishExchange(idemKey string, payload components.IngestRequestBody, res ingestResult, tokenProject string) {
	if r.workloadMode() {
		// Workload mode has no offline queue: an event that was not delivered
		// is dropped, and gated actions are blocked instead (see gateVerdict).
		if res.unsent() {
			r.debugf("spool: workload mode does not queue; event dropped status=%d", res.statusCode)
		}
		r.maybeExpireSpool()
		return
	}
	switch {
	case res.unsent():
		r.spoolUnsent(idemKey, payload, tokenProject)
	case res.accepted():
		r.maybeSpawnDrain()
	}
}

// newReplayClient is newClient plus the replay marker: every request carries
// X-Gram-Replayed so the server applies the long idempotency window and can
// distinguish downtime backlog from live traffic (DNO-499). Uses the SDK's
// typed header field, regenerated from the same Goa design the server
// decodes with — the one definition both sides share. The flag marks only
// client.send's ingest operation; a future second operation on this client
// would need its own marker (the deleted transport wrapper stamped every
// request structurally, this does not).
func newReplayClient(serverURL string) *client {
	cl := newClient(serverURL)
	cl.replayed = true
	return cl
}
