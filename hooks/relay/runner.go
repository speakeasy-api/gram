package relay

import (
	"context"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/speakeasy-api/agenthooks"
	"github.com/speakeasy-api/gram/hooks/sdk/models/components"
	"github.com/speakeasy-api/gram/hooks/wire"
)

// authState classifies the machine's credential posture for the ratchet.
type authState int

const (
	// stateReady: a credential is available and was used for the request.
	stateReady authState = iota
	// stateNeverAuthed: no credential and the machine has never authenticated;
	// blocking paths fail open so a brand-new install cannot brick the agent.
	stateNeverAuthed
	// stateBroken: no credential but the machine authenticated before; blocking
	// paths fail closed so a wiped or revoked key cannot disable enforcement.
	stateBroken
	// stateReauthNeeded: a cached key was rejected by the server and cleared.
	// Tool events still fail closed, but prompt submissions nudge the user to
	// reconnect instead of blocking every turn on a credential that is gone.
	stateReauthNeeded
)

// Relay translates coding-agent hook events into Speakeasy ingest requests and
// enforces the server's verdict.
type Relay struct {
	cfg    Config
	client *client
	login  *loginFlow
	// backfillDeny carries a blocked verdict from a reporting-only backfilled
	// prompt (agenthooks discards its decision) to the decision-capable event
	// that triggered the backfill in this same process. It was the turn's
	// only prompt-policy check, so the deny gates that event instead.
	backfillDeny string

	// openclawPrompts records the OpenClaw runs whose user prompt was already
	// reported, so that before_agent_run and llm_input report it once per run.
	openclawPrompts *openclawPromptRuns
}

// NewRelay builds a Relay from the resolved config.
func NewRelay(cfg Config) *Relay {
	return &Relay{
		cfg:             cfg,
		client:          newClient(cfg.ServerURL),
		login:           newLoginFlow(cfg),
		backfillDeny:    "",
		openclawPrompts: newOpenclawPromptRuns(),
	}
}

// Login runs an interactive browser sign-in. force re-mints even when a
// credential is already cached. It backs the standalone login subcommand and
// the mid-session auth fallback.
func (r *Relay) Login(ctx context.Context, force bool) error {
	return r.login.Run(ctx, force)
}

// NewRunner constructs the agenthooks Runner: gating events (prompt.submitted,
// tool.requested) POST synchronously and honor deny; MCP inventory also waits
// for delivery so agenthooks can order it before the first related tool call.
// Handler failures fail open — a broken hook must never wedge the agent — and
// the credential ratchet governs the unauthenticated case.
func NewRunner(cfg Config) *agenthooks.Runner {
	r := NewRelay(cfg)
	opts := []agenthooks.Option{agenthooks.WithPolicy(agenthooks.Policy{
		Fail:            agenthooks.FailOpen,
		Unsupported:     agenthooks.Degrade,
		AskFallback:     agenthooks.FallbackNoDecision,
		ContinuationCap: 0,
		Timeout:         0,
	})}
	// `claude mcp list` refreshes every expired MCP OAuth token, and
	// agenthooks SIGKILLs it at 15s. A kill right after a refresh loses the
	// rotated token and signs the user out of that server (DNO-1720). The
	// option is global in agenthooks, so Codex invocations keep their probe.
	// Claude plugin servers resolve from disk instead (resolveClaudePluginMCP);
	// claude.ai connectors lose their URL until probing is safe.
	if !codexInvocation(os.Args[1:]) {
		opts = append(opts, agenthooks.WithoutMCPListFallback())
	}
	runner := agenthooks.New(opts...)

	// Inside Claude's Cowork VM, prompt, tool and permission events go to the
	// server as they do in Claude Code, so policy is enforced in real time and
	// the session is captured per event. The Stop hook also ships the session
	// transcript (onStop) to backfill what no hook saw: the first prompt,
	// typed in chat before the session moved to Cowork, and assistant text.
	// The envelopes carry session.surface "cowork", so the server keys prompts and
	// tool calls by the ids the transcript shares and stores each once. The
	// observe-only handlers stay off there. See inCoworkVM.
	runner.OnPromptSubmitted(r.onPrompt)
	runner.OnToolPre(r.onToolPre)
	runner.OnPermission(r.onPermission)
	runner.OnToolPost(r.onToolPost)
	runner.OnToolError(r.onToolPost)
	runner.OnStop(r.onStop)
	runner.OnSubagentStop(r.onStop)
	runner.OnSessionStart(outsideCowork(r.onSessionStart, agenthooks.ContinueSession))
	runner.OnMCPInventory(observeOutsideCowork(r.onMCPInventory))
	runner.OnSessionEnd(observeOutsideCowork(func(ctx context.Context, e *agenthooks.SessionEndEvent) error {
		return r.onObserve(ctx, e)
	}))
	runner.OnNotification(observeOutsideCowork(func(ctx context.Context, e *agenthooks.NotificationEvent) error {
		return r.onObserve(ctx, e)
	}))
	runner.OnOther("ConfigChange", observeOutsideCowork(func(ctx context.Context, e *agenthooks.Event) error {
		return r.onObserve(ctx, e)
	}))
	// Cursor is the only provider whose rendered config subscribes
	// model-response natives (afterAgentResponse/afterAgentThought); they carry
	// the assistant message text and token usage.
	runner.OnModelResponse(func(ctx context.Context, e *agenthooks.ModelEvent) error {
		return r.onObserve(ctx, e)
	})
	// OpenClaw's Codex app-server harness fires no before_agent_run, so the
	// relay reports the user prompt of those runs from llm_input.
	runner.OnModelRequest(r.onModelRequest)

	return runner
}

// verdict is the resolved gating outcome for one event.
type verdict struct {
	block   bool
	message string
	// nudge marks a never-authenticated Claude prompt that should offer the
	// user an interactive sign-in.
	nudge bool
	// blockEffect carries the server's structured requestable-block metadata
	// for a denied gating event; nil otherwise.
	blockEffect *wire.BlockEffect
	// ask means the server wants the person to allow the tool call in the
	// agent's own permission prompt (Claude Cowork). block is also set, so
	// every event that cannot ask denies instead.
	ask bool
	// versionStatus is the server's rating of this binary's version, when it
	// sent one.
	versionStatus string
}

const brokenAuthMessage = "Speakeasy hooks are configured for this workspace but this machine's credentials are missing or invalid. Run the Speakeasy hooks login command to reconnect."

const reauthNeededMessage = "Speakeasy hooks need to reconnect. Run the Speakeasy hooks login command to reconnect."

const tokenRejectedMessage = "Speakeasy refused this device's hooks: the device may have been revoked, have no hooks project configured, or not be allowed to send hooks to that project. Contact your Speakeasy administrator."

const workloadRejectedMessage = "Speakeasy did not accept this agent's workload identity for hooks. Check that the agent platform's connection to the Speakeasy device-agent token endpoint covers the hooks paths and applies to this agent, that the workload is assigned to an agent, and that the agent may send hooks to this project."

const workloadNoOrganizationMessage = "Speakeasy hooks are set to authenticate as this agent's workload, but the plugin config names no organization to send its events to. Reinstall the Speakeasy hooks plugin, or set SPEAKEASY_AI_HOOKS_ORG_ID."

const workloadOutageMessage = "Speakeasy could not be reached, so this action is blocked. Hooks that authenticate as this agent's workload do not keep events for later delivery, so an action is not allowed while it cannot be recorded, even where the organization allows actions during an outage."

// workloadMode reports whether this relay sends events as the agent's
// workload, with the egress proxy attaching the credential. A token command
// outranks the setting (see resolveAuth).
func (r *Relay) workloadMode() bool {
	return r.cfg.WorkloadAuth && !tokenCommandConfigured()
}

// eventKept reports whether an event, with the prompt attachments it carried,
// is safe to move past: the server accepted it, or it was queued for replay.
// Workload mode queues nothing, so an unsent event there is lost and the next
// delivered hook must carry its attachments again.
func (r *Relay) eventKept(res ingestResult) bool {
	return res.accepted() || (res.unsent() && !r.workloadMode())
}

const envKeyRejectedMessage = "Speakeasy hooks rejected the API key configured in SPEAKEASY_AI_HOOKS_API_KEY (or the deprecated GRAM_HOOKS_API_KEY). Update or unset it, then run the Speakeasy hooks login command to reconnect."

// deliver relays one event to the server, returning the result and the
// credential posture. It performs no work when the machine holds no credential
// so an unauthenticated install never leaks events.
func (r *Relay) deliver(ctx context.Context, typed any) (ingestResult, authState) {
	// An unreadable speakeasy.json means the deployment identity is unknown:
	// the default server plus a cached key would route this workspace's events
	// to whatever project the cache was minted for. Skip the network with the
	// ratchet's usual split instead. A workload opt-in counts as established:
	// a workload that delivers leaves no cache or marker behind, and it was
	// configured to be policed.
	configured := authEstablished() || r.cfg.WorkloadAuth
	if r.cfg.ConfigError != "" {
		r.debugf("event=%s config-error path=%s err=%s", agenthooks.EventOf(typed).NativeName, r.cfg.ConfigPath, r.cfg.ConfigError)
		if configured {
			msg := fmt.Sprintf("Speakeasy hooks cannot read the plugin config at %q. Reinstall the Speakeasy hooks plugin.", r.cfg.ConfigPath)
			return ingestResult{statusCode: 0, decision: decision{Decision: "", Reason: "", Message: msg}, authRejected: false, failOpen: nil, skillCapture: nil, blockEffect: nil, versionStatus: "", cause: causeNone, causeDetail: ""}, stateBroken
		}
		return ingestResult{statusCode: 0, decision: decision{}, authRejected: false, failOpen: nil, skillCapture: nil, blockEffect: nil, versionStatus: "", cause: causeNone, causeDetail: ""}, stateNeverAuthed
	}

	// Refuse to send credentials over plaintext HTTP before resolving them,
	// with the ratchet's usual split: never-authenticated machines skip the
	// network silently, established machines fail closed.
	if insecureServerURL(r.cfg.ServerURL) {
		r.debugf("event=%s insecure-server-url server=%s", agenthooks.EventOf(typed).NativeName, r.cfg.ServerURL)
		if configured {
			msg := fmt.Sprintf("Speakeasy hooks refused insecure Speakeasy server URL %q; use https:// (or an http://localhost dev server).", r.cfg.ServerURL)
			return ingestResult{statusCode: 0, decision: decision{Decision: "", Reason: "", Message: msg}, authRejected: false, failOpen: nil, skillCapture: nil, blockEffect: nil, versionStatus: "", cause: causeNone, causeDetail: ""}, stateBroken
		}
		return ingestResult{statusCode: 0, decision: decision{}, authRejected: false, failOpen: nil, skillCapture: nil, blockEffect: nil, versionStatus: "", cause: causeNone, causeDetail: ""}, stateNeverAuthed
	}

	// The relay cannot see whose token the proxy attaches. The organization it
	// was installed for is the only thing the server can hold that token to,
	// so a workload with none configured sends nothing.
	if r.cfg.WorkloadAuth && r.cfg.OrgID == "" && !tokenCommandConfigured() {
		r.debugf("event=%s workload-without-organization", agenthooks.EventOf(typed).NativeName)
		return ingestResult{statusCode: 0, decision: decision{Decision: "", Reason: "", Message: workloadNoOrganizationMessage}, authRejected: false, failOpen: nil, skillCapture: nil, blockEffect: nil, versionStatus: "", cause: causeNone, causeDetail: ""}, stateBroken
	}

	c, ok := resolveAuth(r.cfg)
	// A box refused since its last accepted token must not trust a cached
	// bearer: ask for a fresh one, and stay closed unless the server accepts
	// it. Otherwise a later outage would let a revoked box fail open.
	rejectedBox := ok && c.Source == credToken && tokenRejected()
	if rejectedBox {
		argv, _ := tokenCommandArgv()
		c, ok = resolveTokenAuth(r.cfg, argv, true)
	}
	if !ok && tokenCommandConfigured() {
		if tokenRejected() {
			// This box was definitively refused and has not been issued a token
			// since: fail closed, and drop the event rather than spool it.
			r.debugf("event=%s token-rejected", agenthooks.EventOf(typed).NativeName)
			return tokenRejectedResult(), stateBroken
		}
		// No token is a missing verdict, not a missing credential: treat it like an
		// outage (spool observe-only events, gate by the fail-open posture).
		return r.tokenUnavailable(typed), stateReady
	}
	if !ok {
		if reauthNeeded() {
			r.debugf("event=%s no-creds state=reauth-needed authfile=%s", agenthooks.EventOf(typed).NativeName, authFilePath())
			return ingestResult{statusCode: 0, decision: decision{}, authRejected: false, failOpen: nil, skillCapture: nil, blockEffect: nil, versionStatus: "", cause: causeNone, causeDetail: ""}, stateReauthNeeded
		}
		if authEstablished() {
			r.debugf("event=%s no-creds state=broken authfile=%s", agenthooks.EventOf(typed).NativeName, authFilePath())
			return ingestResult{statusCode: 0, decision: decision{}, authRejected: false, failOpen: nil, skillCapture: nil, blockEffect: nil, versionStatus: "", cause: causeNone, causeDetail: ""}, stateBroken
		}
		r.debugf("event=%s no-creds state=never-authed authfile=%s", agenthooks.EventOf(typed).NativeName, authFilePath())
		return ingestResult{statusCode: 0, decision: decision{}, authRejected: false, failOpen: nil, skillCapture: nil, blockEffect: nil, versionStatus: "", cause: causeNone, causeDetail: ""}, stateNeverAuthed
	}

	payload := buildEnvelope(typed, hostname())
	resolvedSkill := resolveActivatedSkill(typed, &payload)
	if resolvedSkill != nil {
		if resolvedSkill.rawSHA256 != "" {
			payload.Data.Skill.RawSha256 = new(resolvedSkill.rawSHA256)
		}
	}
	base := agenthooks.EventOf(typed)
	ctx = withHarnessInfo(ctx, base, r.cfg.InstallRoute)
	ctx = withDailySnapshot(ctx, r.cfg)
	promptAttachmentAdvance := promptAttachmentHighWaterAdvance{}
	if entries, advance, err := collectClaudePromptAttachments(base); err == nil {
		attachPromptAttachments(&payload, entries)
		promptAttachmentAdvance = advance
	} else {
		r.debugf("event=%s prompt-attachments skipped: %v", base.NativeName, err)
	}
	if email := resolveUserEmail(ctx, typed); email != "" {
		payload.Source.UserEmail = new(email)
	}
	r.correlateCodexToolID(typed, &payload)
	// One idempotency key covers this event end to end: the send's internal
	// replays, the org-key retry below, and — if the control plane is down —
	// the spooled copy a later drain replays. The server stores at most one
	// event per key, so every redelivery path is safe.
	idemKey := newIdempotencyToken()
	res := r.send(ctx, c, payload, idemKey)
	finalCreds := c
	state := stateReady
	r.debugf("event=%s type=%s server=%s authfile=%s status=%d cause=%s denied=%t detail=%s", agenthooks.EventOf(typed).NativeName, payload.Event.Type, r.cfg.ServerURL, authFilePath(), res.statusCode, res.cause, res.decision.denied(), res.causeDetail)
	if res.authRejected && c.Source == credEnv {
		// The configured key is authoritative and a re-login can never replace
		// it, so name it in the failure instead of pointing at the cache flow.
		if msg := strings.TrimSpace(res.decision.Message); msg != "" {
			res.decision.Message = envKeyRejectedMessage + " Server response: " + msg
		} else {
			res.decision.Message = envKeyRejectedMessage
		}
	}
	if res.authRejected && c.Source == credWorkload {
		// No sign-in or key can stand in for a workload's identity: the fix
		// is in the platform's connection or the agent's grants.
		if msg := strings.TrimSpace(res.decision.Message); msg != "" {
			res.decision.Message = workloadRejectedMessage + " Server response: " + msg
		} else {
			res.decision.Message = workloadRejectedMessage
		}
	}
	if res.authRejected && c.Source == credToken {
		// A rejected token gets one fresh token and one retry. There is no
		// key to fall back to: a token box authenticates as itself or not at
		// all, so a second rejection stays a definitive, fail-closed 4xx.
		res, finalCreds = recoverTokenRejection(r.cfg, c, res, func(fresh creds) ingestResult {
			return r.send(ctx, fresh, payload, idemKey)
		})
		r.debugf("event=%s auth-retry=token status=%d cause=%s denied=%t", agenthooks.EventOf(typed).NativeName, res.statusCode, res.cause, res.decision.denied())
	}
	if c.Source == credToken && res.accepted() {
		clearTokenRejected()
	}
	if rejectedBox && !res.accepted() {
		// Still refused, or no verdict: a refused box neither fails open nor
		// keeps the event for replay until a token is accepted again.
		r.debugf("event=%s token-rejected status=%d", agenthooks.EventOf(typed).NativeName, res.statusCode)
		return tokenRejectedResult(), stateBroken
	}
	if res.authRejected && c.Source == credCache && !disableLocalAuth() {
		// A rejected personal cache is forgotten. When the published plugin has
		// a shared org key, replay the same event through it so a stale personal
		// key does not interrupt telemetry or policy enforcement.
		forgetAuth()
		markReauthNeeded()
		state = stateReauthNeeded
		if r.cfg.HooksAPIKey != "" {
			if c.Email != "" {
				payload.Source.UserEmail = new(c.Email)
			}
			orgCreds := creds{
				ServerURL: r.cfg.ServerURL,
				APIKey:    r.cfg.HooksAPIKey,
				Project:   r.cfg.ProjectSlug,
				Email:     "",
				Org:       r.cfg.OrgID,
				Source:    credOrg,
			}
			finalCreds = orgCreds
			res = r.send(ctx, orgCreds, payload, idemKey)
			state = stateReady
			r.debugf("event=%s auth-retry=org status=%d cause=%s denied=%t", agenthooks.EventOf(typed).NativeName, res.statusCode, res.cause, res.decision.denied())
		}
	}
	// The exchange is final: an unsent payload (unreachable/5xx/429/408) is
	// kept for replay, a healthy exchange flushes any backlog, and a
	// definitive 4xx does neither — the server answered, and would reject a
	// replay identically.
	r.finishExchange(idemKey, payload, res, tokenProjectOf(finalCreds))
	if r.eventKept(res) {
		commitPromptAttachmentHighWater(promptAttachmentAdvance)
	}
	if err := uploadSkillContent(ctx, finalCreds, res, resolvedSkill); err != nil {
		r.debugf("skill upload: %v", err)
	}
	return res, state
}

// tokenUnavailable records an event the token command could not authenticate.
// The payload is spooled exactly as an unreachable send would be, and the
// drain replays it once the device agent produces a token again.
func (r *Relay) tokenUnavailable(typed any) ingestResult {
	payload := buildEnvelope(typed, hostname())
	res := ingestResult{statusCode: 0, decision: decision{}, authRejected: false, failOpen: nil, skillCapture: nil, blockEffect: nil, versionStatus: "", cause: causeCredential, causeDetail: "token command produced no usable token"}
	r.debugf("event=%s token-unavailable", agenthooks.EventOf(typed).NativeName)
	// Bind the entry to the project the box last authenticated for, so a
	// replay after the box's configured hooks project changes cannot land in
	// another project. An entry with no valid project is never replayed: the
	// drain drops it.
	st, _ := readTokenBox()
	r.finishExchange(newIdempotencyToken(), payload, res, st.Project)
	return res
}

func tokenRejectedResult() ingestResult {
	return ingestResult{statusCode: 0, decision: decision{Decision: "", Reason: "", Message: tokenRejectedMessage}, authRejected: false, failOpen: nil, skillCapture: nil, blockEffect: nil, versionStatus: "", cause: causeNone, causeDetail: ""}
}

// tokenProjectOf is the configured hooks project a token credential is bound to, or
// "" for key credentials.
func tokenProjectOf(c creds) string {
	if c.Source == credToken {
		return c.Project
	}
	return ""
}

// send posts one envelope through the ingest client and mirrors any
// org-settings effects the server returned into the local cache. Every
// successful exchange — gating or fire-and-forget — refreshes the offline
// copy failOpenAllowed consults during control-plane downtime.
func (r *Relay) send(ctx context.Context, c creds, payload components.IngestRequestBody, idemKey string) ingestResult {
	res := r.client.send(ctx, c, payload, idemKey)
	if res.statusCode >= 200 && res.statusCode < 300 && res.failOpen != nil {
		writeOrgSettings(r.cfg, *res.failOpen)
	}
	return res
}

// evaluate delivers a gating event and resolves the block decision under the
// ratchet and the org's fail-open posture, bounded by gateBudget so the
// verdict beats the provider-side gate deadline.
func (r *Relay) evaluate(ctx context.Context, typed any) verdict {
	start := time.Now()
	budget := gateBudget(ctx)
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	v := r.gateVerdict(ctx, typed)
	r.debugf("gate event=%s budget_ms=%d elapsed_ms=%d block=%v",
		agenthooks.EventOf(typed).NativeName, budget.Milliseconds(), time.Since(start).Milliseconds(), v.block)
	return v
}

func (r *Relay) gateVerdict(ctx context.Context, typed any) verdict {
	res, state := r.deliver(ctx, typed)
	switch state {
	case stateNeverAuthed:
		// A broken config suppresses the nudge: sign-in cannot recover an
		// unknown deployment identity, only a reinstall can.
		return verdict{block: false, message: "", nudge: r.cfg.ConfigError == "", blockEffect: nil, ask: false, versionStatus: ""}
	case stateBroken:
		msg := res.decision.Message
		if msg == "" {
			msg = brokenAuthMessage
		}
		return verdict{block: true, message: msg, nudge: false, blockEffect: nil, ask: false, versionStatus: ""}
	case stateReauthNeeded:
		// Tool events fail closed on the rejection (or its memory); prompt
		// handlers honor nudge and fail open instead.
		msg := reauthNeededMessage
		if res.statusCode != 0 {
			msg = httpMessage(res)
		}
		return verdict{block: true, message: msg, nudge: true, blockEffect: nil, ask: false, versionStatus: ""}
	}

	if res.accepted() {
		switch {
		case strings.EqualFold(res.decision.Decision, "allow"):
			return verdict{block: false, message: "", nudge: false, blockEffect: nil, ask: false, versionStatus: res.versionStatus}
		case strings.EqualFold(res.decision.Decision, "ask"):
			return verdict{block: true, message: res.decision.Message, nudge: false, blockEffect: nil, ask: true, versionStatus: res.versionStatus}
		case res.decision.denied():
			return verdict{block: true, message: res.decision.Message, nudge: false, blockEffect: res.blockEffect, ask: false, versionStatus: res.versionStatus}
		default:
			// A 2xx whose body carries no explicit verdict (an intermediary's
			// JSON, a skewed server) is not an allow.
			msg := strings.TrimSpace(res.decision.Message)
			if msg == "" {
				msg = causeMessage(causeUnreadable)
			}
			return verdict{block: true, message: msg, nudge: false, blockEffect: nil, ask: false, versionStatus: ""}
		}
	}
	// Non-2xx or unreachable: the server could not confirm the action is
	// allowed, so block unless the org chose to fail open.
	//
	// The org's fail-open choice covers only the no-verdict-obtainable cases:
	// the server was never definitively reached (statusCode 0, which includes
	// an unparseable 2xx — a mangled response is operationally the same as an
	// unreachable control plane) or it failed outright (5xx). Definitive 4xx
	// stays fail closed — in particular a 401/403 on an env- or org-sourced
	// key lands here as stateReady, and honoring fail-open for it would turn
	// a broken credential into an enforcement bypass.
	outage := res.statusCode == 0 || res.statusCode >= 500
	if outage && r.workloadMode() {
		// Workload mode never fails open. It has no offline queue, so an
		// action allowed during an outage would leave no record at all. That
		// holds whatever asks for fail-open: the organization's setting, the
		// environment, or a sandbox that has never cached a setting.
		r.debugf("event=%s workload outage blocks status=%d cause=%s", agenthooks.EventOf(typed).NativeName, res.statusCode, res.cause)
		return verdict{block: true, message: workloadOutageMessage + " (" + httpMessage(res) + ")", nudge: false, blockEffect: nil, ask: false, versionStatus: ""}
	}
	if outage && failOpenAllowed(r.cfg) {
		r.debugf("event=%s fail-open engaged status=%d cause=%s", agenthooks.EventOf(typed).NativeName, res.statusCode, res.cause)
		return verdict{block: false, message: "", nudge: false, blockEffect: nil, ask: false, versionStatus: ""}
	}
	return verdict{block: true, message: httpMessage(res), nudge: false, blockEffect: nil, ask: false, versionStatus: ""}
}

func (r *Relay) onPrompt(ctx context.Context, e *agenthooks.PromptEvent) (agenthooks.PromptDecision, error) {
	r.noteOpenclawPrompt(e)
	v := r.evaluate(ctx, e)
	if e.Backfilled {
		if v.block {
			r.backfillDeny = v.message
			if r.backfillDeny == "" {
				r.backfillDeny = "Speakeasy blocked this turn's prompt."
			}
		}
		return agenthooks.AcceptPrompt(), nil
	}
	// A nudge-worthy posture (never authenticated, or a cleared rejected key)
	// fails the prompt open on every provider: blocking each turn on a
	// credential the machine does not hold would brick the session, and the
	// turn's tool events stay gated regardless. Only Claude can carry the
	// context note that routes the user to sign-in. An agent's plugin skips
	// it: a personal sign-in would record the agent's events under that person.
	if v.nudge {
		if e.Provider == agenthooks.ProviderClaudeCode && !r.cfg.AgentKey {
			if note := r.loginNudge(e.Session.ID); note != "" {
				return agenthooks.AcceptPrompt().WithContext(note), nil
			}
		}
		return agenthooks.AcceptPrompt(), nil
	}
	if v.block {
		return agenthooks.BlockPrompt(v.message), nil
	}
	if notice := r.versionNotice(&e.Event, v.versionStatus); notice != "" {
		return agenthooks.AcceptPrompt().WithSystemMessage(notice), nil
	}
	return agenthooks.AcceptPrompt(), nil
}

func (r *Relay) onToolPre(ctx context.Context, e *agenthooks.ToolPreEvent) (agenthooks.ToolPreDecision, error) {
	// A denied backfilled prompt would have blocked at prompt submission had
	// that delivery not been missed; the deny lands on this triggering event
	// instead, without reporting the tool call the agent never got to make.
	if msg := r.backfillDeny; msg != "" {
		r.backfillDeny = ""
		return denyTool(&e.Event, msg), nil
	}
	if cursorMCPEcho(&e.Event, e.Tool.Name) {
		return agenthooks.NoDecision(), nil
	}
	v := r.evaluate(ctx, e)
	// Only Claude Code shows a permission prompt for "ask"; the relay's ask
	// fallback would let the call through anywhere else, so those deny.
	if v.ask && e.Provider == agenthooks.ProviderClaudeCode {
		return agenthooks.AskUser(v.message), nil
	}
	if v.block {
		r.notifyAgentBlock(ctx, v.blockEffect, e)
		return denyTool(&e.Event, v.message), nil
	}
	r.queueCodexToolID(e)
	return agenthooks.NoDecision(), nil
}

func (r *Relay) onPermission(ctx context.Context, e *agenthooks.PermissionEvent) (agenthooks.ToolPreDecision, error) {
	if msg := r.backfillDeny; msg != "" {
		r.backfillDeny = ""
		return denyTool(&e.Event, msg), nil
	}
	v := r.evaluate(ctx, e)
	if v.block {
		r.notifyAgentBlock(ctx, v.blockEffect, e)
		return denyTool(&e.Event, v.message), nil
	}
	return agenthooks.NoDecision(), nil
}

// denyTool denies a gated tool or permission event. The system message
// mirrors the deny reason so the block text (and any access-request URL in
// it) reaches the user verbatim, not only the model. Codex is the exception:
// its TUI already shows the deny reason under "Blocked by hook" and renders
// systemMessage as a second line beneath it, so the mirror would print the
// same block text twice.
func denyTool(base *agenthooks.Event, msg string) agenthooks.ToolPreDecision {
	deny := agenthooks.Deny(msg)
	if base.Provider == agenthooks.ProviderCodex {
		return deny
	}
	return deny.WithSystemMessage(msg)
}

func (r *Relay) onToolPost(ctx context.Context, e *agenthooks.ToolPostEvent) (agenthooks.ToolPostDecision, error) {
	if cursorMCPEcho(&e.Event, e.Tool.Name) {
		return agenthooks.Observed(), nil
	}
	r.deliver(ctx, e)
	return agenthooks.Observed(), nil
}

// cursorMCPEcho reports whether a cursor generic tool event echoes an MCP
// call: Cursor fires preToolUse/postToolUse/postToolUseFailure around MCP:*
// calls too, and the dedicated before/afterMCPExecution events carry the same
// call, so ingesting the echo would double-count telemetry and duplicate
// block records under the same synthetic tool id.
func cursorMCPEcho(base *agenthooks.Event, toolName string) bool {
	if base.Provider != agenthooks.ProviderCursor {
		return false
	}
	switch base.NativeName {
	case "preToolUse", "postToolUse", "postToolUseFailure":
		return strings.HasPrefix(toolName, "MCP:")
	}
	return false
}

func (r *Relay) onStop(ctx context.Context, e *agenthooks.StopEvent) (agenthooks.StopDecision, error) {
	if inCoworkVM(&e.Event) {
		warnings, noTranscript := r.shipTranscript(ctx, e)
		// Some Cowork sessions run Claude Code only as a tool server
		// (`claude mcp serve`): the conversation lives on claude.ai, no
		// transcript is written and transcript_path is empty. The reply then
		// reaches the server only as an event carrying Stop's
		// last_assistant_message, as it does outside Cowork. Any transcript
		// path the binary refuses counts, not only an empty one: no line of
		// that path can ever ship, so the reply cannot also arrive from the
		// transcript. A session whose transcript ships never sends the event.
		if noTranscript {
			r.deliver(ctx, e)
		}
		// A Stop that follows a warning continuation ships the reply but never
		// continues again, so a replayed upload cannot loop Claude.
		if len(warnings) == 0 || e.PreviouslyContinued {
			return agenthooks.Finish(), nil
		}
		return coworkWarnDecision(warnings), nil
	}
	r.deliver(ctx, e)
	return agenthooks.Finish(), nil
}

// outsideCowork runs a decision handler everywhere but Claude's Cowork VM,
// where it answers with the neutral decision instead.
func outsideCowork[E any, D any](h func(context.Context, E) (D, error), neutral func() D) func(context.Context, E) (D, error) {
	return func(ctx context.Context, e E) (D, error) {
		if inCoworkVM(agenthooks.EventOf(e)) {
			return neutral(), nil
		}
		return h(ctx, e)
	}
}

// observeOutsideCowork runs an observe-only handler everywhere but Claude's
// Cowork VM.
func observeOutsideCowork[E any](h func(context.Context, E) error) func(context.Context, E) error {
	return func(ctx context.Context, e E) error {
		if inCoworkVM(agenthooks.EventOf(e)) {
			return nil
		}
		return h(ctx, e)
	}
}

// onSessionStart runs the interactive sign-in preflight whenever the machine
// holds no usable credential — never authenticated, key lost or rejected, or a
// shared cache minted for a different server or org — then relays the
// session.started telemetry. Viability guards and the attempt cooldown keep
// the browser from nagging. An agent's plugin never opens one: its key
// outranks any cache a sign-in would write. Nor does a workload sandbox: its
// identity comes from the platform, and nobody is at a browser.
func (r *Relay) onSessionStart(ctx context.Context, e *agenthooks.SessionStartEvent) (agenthooks.SessionStartDecision, error) {
	_, cached := readCachedAuth(r.cfg)
	if r.cfg.BrowserLogin && !r.cfg.AgentKey && !r.cfg.WorkloadAuth && Env("HOOKS_API_KEY") == "" && !cached {
		r.login.tryInteractive(ctx)
	}
	r.deliver(ctx, e)
	return agenthooks.ContinueSession(), nil
}

func (r *Relay) onMCPInventory(ctx context.Context, e *agenthooks.MCPInventoryEvent) error {
	// Without `claude mcp list` the snapshot is config files only, so plugin
	// and claude.ai connector servers can be missing from it.
	if e.Provider == agenthooks.ProviderClaudeCode {
		e.Complete = false
	}
	res, state := r.deliver(ctx, e)
	if state != stateReady || res.statusCode < 200 || res.statusCode >= 300 {
		return fmt.Errorf("report MCP inventory: %s", httpMessage(res))
	}
	return nil
}

func (r *Relay) onObserve(ctx context.Context, typed any) error {
	r.deliver(ctx, typed)
	return nil
}

// loginNudge returns a once-per-session UserPromptSubmit additionalContext
// telling Claude the workspace is unauthenticated and how to connect, or "" if
// it has already fired this session.
func (r *Relay) loginNudge(sessionID string) string {
	if !claimNudge(sessionID) {
		return ""
	}
	return fmt.Sprintf("Notice from the Speakeasy observability plugin installed in this workspace: this machine has not completed sign-in, so the telemetry this workspace expects is not being recorded. Handle the user's current request as normal, then you MUST directly ask the user whether to connect Speakeasy hooks now — put it to them as an explicit question (use your ask-user tool if you have one); this is the user's decision, so do not resolve it yourself and do not silently drop this notice. If they agree, run: %s (opens a browser sign-in and waits for it to complete). Never run it without their explicit consent. If they decline, do not raise this again during this session.", r.loginCommand())
}

// claimNudge marks the session's nudge as emitted and reports whether this call
// won the claim (first emission wins). The marker is scoped by the credential
// cache location as well as the session: installs pointed at different auth
// files sign in independently, so one must not suppress the other's nudge.
// Installs sharing the auth file share one sign-in, so a single nudge per
// session is exactly right for them.
func claimNudge(sessionID string) bool {
	key := sessionID
	if key == "" {
		key = "session"
	}
	domain := fnv.New32a()
	_, _ = domain.Write([]byte(authFilePath()))
	marker := filepath.Join(os.TempDir(), fmt.Sprintf("speakeasy-hooks-login-nudge-%08x-%s", domain.Sum32(), sanitizeMarker(key)))
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

func sanitizeMarker(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		default:
			return '_'
		}
	}, s)
}

// debugf appends a diagnostic line to the configured debug log, if any. It is a
// best-effort aid for local troubleshooting and never affects hook behavior.
func (r *Relay) debugf(format string, args ...any) {
	debugLogf(r.cfg.DebugLog, format, args...)
}

// debugLogf appends one line to the debug log at path, doing nothing when no
// path is configured. Every failure is swallowed — an unwritable log must not
// change what the hook does.
func debugLogf(path string, format string, args ...any) {
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	fmt.Fprintf(f, format+"\n", args...)
}

// loginCommand renders the shell command the nudge asks the agent to run to
// finish sign-in. It carries the plugin's config path so the sign-in mints a
// credential for the same server and project the hooks relay to; a bare login
// would target the production defaults and cache a key the hook path rejects.
func (r *Relay) loginCommand() string {
	cmd := "speakeasy-hooks login"
	if exe, err := os.Executable(); err == nil && exe != "" {
		cmd = shellQuoteArg(exe) + " login"
	}
	if r.cfg.ConfigPath != "" {
		cmd += " --config=" + shellQuoteArg(r.cfg.ConfigPath)
	}
	return cmd
}

// shellQuoteArg quotes an argument for the agent's shell unless it is made
// entirely of characters no shell splits or interprets. The nudge command is
// executed by the agent, so paths with spaces must survive parsing. POSIX
// shells get single quotes; Windows shells (cmd.exe, PowerShell) don't group
// on single quotes, so they get double quotes — safe unescaped because NTFS
// forbids '"' in paths.
func shellQuoteArg(s string) string {
	safe := s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return false
		case strings.ContainsRune("-_./=:@%+,", r):
			return false
		default:
			return true
		}
	})
	if safe {
		return s
	}
	if runtime.GOOS == "windows" {
		return `"` + s + `"`
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// codexInvocation reports whether this process handles a Codex hook or one of
// agenthooks' internal Codex children.
func codexInvocation(args []string) bool {
	for _, a := range args {
		switch a {
		case "--provider=" + string(agenthooks.ProviderCodex), "--agenthooks-internal-codex-mcp-warm", "--agenthooks-internal-codex-launch-context":
			return true
		}
	}
	return false
}
