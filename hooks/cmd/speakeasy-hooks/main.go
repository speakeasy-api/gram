// Command speakeasy-hooks is the single Speakeasy hooks binary. It receives
// coding-agent hook events, relays them to the Speakeasy server, honors the server's
// blocking decisions, and can perform an interactive browser sign-in on its
// own so it doubles as the mid-session auth fallback.
//
// Invocation contract (baked into generated provider configs):
//
//	speakeasy-hooks agenthooks run --provider=claude-code   # hook event on stdin
//	speakeasy-hooks agenthooks run --provider=vibe          # Vibe hook event on stdin
//	speakeasy-hooks pi serve [--config=<path>]               # Pi extension NDJSON stdio
//	speakeasy-hooks login [--force] [--config=<path>]        # interactive sign-in
//
// The server URL, project slug, and org id come from the SPEAKEASY_AI_HOOKS_* env vars
// injected by the generated config, falling back to the production defaults.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/speakeasy-api/agenthooks"
	"github.com/speakeasy-api/gram/hooks/relay"
)

// version is stamped by goreleaser at release time.
var version = "dev"

func main() {
	relay.BinaryVersion = version
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version", "-v":
			fmt.Printf("speakeasy-hooks %s\n", version)
			os.Exit(0)
		case "login":
			// login accepts the same deployment flags as the hook path
			// (--config, --server-url, --project, --org) so the nudge can
			// point it at the plugin's identity instead of the prod defaults.
			flagCfg, rest := relay.SplitInlineFlags(relay.Config{ServerURL: "", SiteURL: "", ProjectSlug: "", OrgID: "", HooksAPIKey: "", AgentKey: false, BrowserLogin: false, Nonblocking: false, DebugLog: "", ConfigPath: "", ConfigError: "", InstallRoute: "", WorkloadAuth: false}, os.Args[2:])
			os.Exit(runLogin(relay.LoadConfig(flagCfg), rest))
		case "install":
			os.Exit(runInstall(os.Args[2:]))
		case "pi":
			// Pi drives hooks from a long-lived TypeScript extension rather
			// than a process per event, so its events arrive as NDJSON frames
			// on stdin for the lifetime of one Pi session.
			flagCfg, rest := relay.SplitInlineFlags(relay.Config{ServerURL: "", SiteURL: "", ProjectSlug: "", OrgID: "", HooksAPIKey: "", AgentKey: false, BrowserLogin: false, Nonblocking: false, DebugLog: "", ConfigPath: "", ConfigError: "", InstallRoute: "", WorkloadAuth: false}, os.Args[2:])
			os.Exit(relay.RunPiCommand(context.Background(), relay.LoadConfig(flagCfg), rest))
		case "drain":
			// Replays the offline payload spool (see relay/drain.go). Takes
			// no arguments — spool entries carry their own deployment
			// identity. Invoked by hooks opportunistically after a
			// successful send, and by the device agent when its downtime
			// detector sees the control plane recover.
			os.Exit(relay.RunDrain(context.Background(), os.Stdout))
		}
	}

	// The install packaging points the hook command at the plugin's
	// speakeasy.json via --config. Read the deployment flags without mutating
	// argv: agenthooks tolerates unknown flags, and its --async re-exec
	// forwards argv to the detached worker, which must keep --config.
	flagCfg, _ := relay.SplitInlineFlags(relay.Config{ServerURL: "", SiteURL: "", ProjectSlug: "", OrgID: "", HooksAPIKey: "", AgentKey: false, BrowserLogin: false, Nonblocking: false, DebugLog: "", ConfigPath: "", ConfigError: "", InstallRoute: "", WorkloadAuth: false}, os.Args[1:])
	cfg := relay.LoadConfig(flagCfg)

	// Vibe is decoded by the relay itself: the external agenthooks module
	// rejects --provider=vibe at parse time, so those invocations never reach
	// agenthooks.Main.
	if relay.IsVibeInvocation(os.Args[1:]) {
		os.Exit(relay.RunVibeCommand(context.Background(), cfg, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}

	agenthooks.Main(relay.NewRunner(cfg))
}

// runInstall renders a provider plugin package that drives this binary. It
// backs local end-to-end testing; production distribution is wired separately.
func runInstall(args []string) int {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	provider := fs.String("provider", "", "provider slug: claude-code, cursor, codex, opencode, openclaw, copilot, pi, vibe")
	dir := fs.String("dir", "", "output directory for the plugin package")
	serverURL := fs.String("server-url", relay.DefaultServerURL, "Speakeasy server URL to bake into the plugin")
	siteURL := fs.String("site-url", "", "dashboard origin for browser sign-in when it differs from the server URL (local dev)")
	project := fs.String("project", "default", "project slug the plugin sends with every hook; the credential must be allowed to send hooks to it")
	org := fs.String("org", "", "organization id hint")
	browserLogin := fs.Bool("browser-login", false, "enable per-user browser sign-in")
	binary := fs.String("binary", "", "path to the speakeasy-hooks binary (defaults to this executable)")
	workloadAuth := fs.Bool("workload-auth", false, "send hooks with no API key, for sandboxes whose egress proxy attaches the agent's workload token; no key is baked into the plugin")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *provider == "" || *dir == "" {
		fmt.Fprintln(os.Stderr, "speakeasy-hooks install: --provider and --dir are required")
		return 2
	}
	if *workloadAuth && strings.TrimSpace(*org) == "" {
		// The plugin cannot see whose token the proxy attaches. The
		// organization is what the server holds that token to, and a plugin
		// without one blocks every gated action.
		fmt.Fprintln(os.Stderr, "speakeasy-hooks install: --workload-auth requires --org, the organization the agent's workload belongs to")
		return 2
	}
	binaryPath := *binary
	if binaryPath == "" {
		if exe, err := os.Executable(); err == nil {
			binaryPath = exe
		} else {
			binaryPath = "speakeasy-hooks"
		}
	}
	// A workload-authenticated plugin never uses a key, so none is baked.
	orgKey := relay.Env("HOOKS_ORG_KEY")
	if *workloadAuth {
		orgKey = ""
	}
	if err := relay.WritePlugin(context.Background(), *provider, *dir, relay.PluginConfig{
		ServerURL:    *serverURL,
		SiteURL:      *siteURL,
		ProjectSlug:  *project,
		OrgID:        *org,
		HooksAPIKey:  orgKey,
		BrowserLogin: *browserLogin,
		BinaryPath:   binaryPath,
		AgentKey:     false, // the environment's org key is shared, never an agent's
		InstallRoute: relay.InstallRouteHooksInstall,
		WorkloadAuth: *workloadAuth,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "speakeasy-hooks install: %v\n", err)
		return 1
	}
	if *workloadAuth {
		fmt.Fprintln(os.Stderr, workloadInstallNote(*project))
	}
	return 0
}

// workloadEnvNote is printed after a workload plugin is rendered. The
// plugin's config carries the setting, but a config the binary cannot read
// carries nothing; the environment variable keeps the setting on regardless.
const workloadEnvNote = "speakeasy-hooks install: also set SPEAKEASY_AI_HOOKS_WORKLOAD_AUTH=1 in the sandbox environment. It keeps workload authentication on, and gated actions blocked, if the plugin config cannot be read."

// workloadInstallNote is what a workload install prints on success. It names
// the project the plugin will send, since --project defaults to "default" and
// the server refuses a project the agent may not send hooks to.
func workloadInstallNote(project string) string {
	return fmt.Sprintf("speakeasy-hooks install: this plugin sends hooks for project %q. The agent must be allowed to send hooks to that project; pass --project to name another.\n%s", project, workloadEnvNote)
}

func runLogin(cfg relay.Config, rest []string) int {
	force := false
	for _, a := range rest {
		if a == "--force" || a == "-f" {
			force = true
		}
	}
	if err := relay.NewRelay(cfg).Login(context.Background(), force); err != nil {
		fmt.Fprintf(os.Stderr, "speakeasy-hooks login: %v\n", err)
		return 1
	}
	return 0
}
