# Pre-bootstrap historical hooks reference

## Original flat layout (02712dc3df)

`flat/` freezes the complete two-platform output of the actual renderer at
`02712dc3df`, using the same synthetic organization, key, server and project
inputs listed above. These are six small files, not reconstructed versions of
modern runtime assets. The historical `generate.go` was compiled intact in a
temporary standalone package (only its package clause changed); its
`generateClaudeObservabilityPlugin` and `generateCursorObservabilityPlugin`
functions were called directly. There were no separate adapter assets.

Both packages live at the repository root:

- `synthetic-example-observability/{.claude-plugin/plugin.json,hooks.json,hook.sh}`
- `synthetic-example-observability-cursor/{.cursor-plugin/plugin.json,hooks.json,hook.sh}`

Metadata versions are exactly `0.1.0`. There is no Codex hooks package, nested
`hooks/`, org pin, authentication helper, bootstrap, or runtime config. The
sender is the literal short `exec curl` wrapper. Historical annotations marked
`brand-ok: literal historical fixture 02712dc3df` are stripped only from reference
bytes, never from repository artifacts. No scripts are executed during proof.

Allowed substitutions are organization name/slug, shell-inert baked hooks key
(and its exact derived prefix comment), nonempty project slug and server URL.
Both platform packages must match the complete frozen output, allowing JSON key
order/whitespace only and rejecting all extra files within either package root.

Format matching alone cannot prove organization identity for this release.
Reconciliation additionally looks up the baked credential with the existing
live-key hash query: it must be active, hooks-scoped, owned by the bound
organization, and scoped to the exact bound project. The baked project header
must equal that project's authoritative slug, and the server must equal its
organization's resolved platform server URL. Missing, revoked, expired,
foreign-organization, foreign-project, unscoped, or non-hooks keys fail closed.
Recorded flat layouts repeat this live validation; an artifact digest binds
subsequent carry reads to the runtime that passed it. No plaintext credential
is persisted in publication evidence.

A held publish carries both packages unchanged, without introducing Codex or
later providers. A marketplace rename does not change their commands because
they reference plugin roots. This does not repair the old runtime: commit
`f65466bedf` moved both packages to nested paths and documented that the flat
registrations did not fire hooks in those clients. Repair remains an explicit
runtime upgrade, not a side effect of an unrelated MCP publish or rename.

These are synthetic outputs of the actual `generateHooksFiles` renderer in
`server/internal/plugins/generate.go` at git commit `33ac912385`, including its
`hook_adapters.go` render helpers. They are intentionally independent of the
current generator. No runtime test reads git or requires the historical commit.

Generation inputs:

- OrgName: `Synthetic Example`
- OrgID: `org-synthetic-example`
- ServerURL: `https://hooks.example.invalid`
- HooksAPIKey: `synthetic-hooks-key` (not a credential)
- ProjectSlug: `synthetic-project`
- MarketplaceName: `synthetic-marketplace`
- Version: `1700000000`
- ObservabilityMode / BrowserLogin: all four combinations, as directory names
  indicate. `default` means both false.

`default/` is the complete generated hooks subtree. The other three directories
contain only files whose bytes differ from `default/`; overlay one directory on
`default/` to reconstruct that configuration's complete output. This avoids
repeating unchanged authentication and HTTP libraries for every mode.

To produce these fixtures, the historical `generate.go` and `hook_adapters.go`
were read with `git show` and compiled in a temporary standalone Go package.
Only package/import bindings were adapted: `conv.Default`, `conv.ToSlug`, and
`naming` functions were bound to standalone equivalents of their existing
formulas. The fixture input uses explicit MarketplaceName and a simple ASCII
OrgName, so naming fallback differences cannot affect the output. No renderer
body, command, event, metadata, or shell helper was reimplemented for the
fixtures. `generateHooksFiles` was invoked directly and its map written out.

## Layout and trust boundary

All three platforms are required:

- `synthetic-example-observability/`: `.claude-plugin/plugin.json`,
  `hooks/hooks.json`, `hooks/{identity,http,auth,login,auth_preflight,hook}.sh`
- `cursor-plugins/synthetic-example-observability-cursor/`:
  `.cursor-plugin/plugin.json`, `hooks/hooks.json`, the same six shell filenames
- `synthetic-example-observability-codex/`: `.codex-plugin/plugin.json`,
  `hooks/hooks.json`, the same six shell filenames plus `hooks/hook_async.sh`

Claude and Cursor use `$CLAUDE_PLUGIN_ROOT` and `$CURSOR_PLUGIN_ROOT` commands,
respectively. Codex commands use the historical
`$HOME/.codex/.tmp/marketplaces/<marketplace>/<plugin>/hooks/<script>` location.
Codex SessionStart/PostToolUse/Stop use `hook_async.sh`; its other senders use
`hook.sh`. SessionStart/sessionStart also registers `auth_preflight.sh`.

There is no `speakeasy.json`, bootstrap script, or newer-provider requirement.
All source imports and declared assets are present in this reference. The
validator checks every file against these outputs, not just filenames or a
substring that resembles a pin. Every generated sender, login, and preflight
must contain the exact single-quoted authoritative org pin for the caller's
manifest identity. The validation never evaluates shell.

Supported variable substitutions are org name/slug/id, consistent `0.13.<digits>`
version, marketplace identifier, server URL, project slug, hooks key, and the
four known mode combinations. Shell-inert URL/project/key/marketplace forms
are deliberately bounded; unknown generator versions, scripts, declarations,
extra files within a proved platform subtree, and unsafe parameter syntax fail
closed. Other marketplace/MCP trees are outside this helper's scope. This is
static historical-format proof, not a signature or a claim that a supplied
manifest is authorized; callers must independently bind identity and provenance.

Literal retired-brand text in shell fixtures has a trailing `brand-ok` provenance
annotation so it can coexist with the repository's brand ratchet. The reference
loader and test fixture loaders strip exactly that annotation before use,
restoring the byte-for-byte historical renderer output. Repository artifacts
being verified are never normalized this way.

## Generators 12 and 14

Generator 14 (`c8cefbc6ca`) has byte-identical renderer bodies to the generator-13
reference at `33ac912385`; only the generator-version constant changes. Its
three metadata versions are parameterized together by the proof.

Generator 12 was independently rendered from `b10e52d020^` using the same inputs
and standalone procedure above. `generator12-reference-patches.json` stores the
five unique exact deltas from the frozen generator-13 reference, keyed by source
layer/file. They remove the generator-13 transcript-attribution additions and
Claude's SubagentStop registration. Metadata versions are still parameterized
separately. These patches modify only the embedded reference, never downloaded
repository files. Every repository artifact must still match the resulting
reference byte-for-byte (JSON is compared structurally), with the same narrowly
allowed configuration substitutions and prohibition on extra runtime files.

`generator12-reference-sha256.json` contains independent whole-package SHA-256
hashes of the actual generator-12 renderer output for all four modes. The digest
input is each complete package's sorted relative filenames, each followed by a
NUL byte and its exact content. `TestHistoricalReferencesMatchIndependentRenderers`
checks the compact reference reconstruction against these independent hashes.
Both historical versions require exactly Claude, Cursor and Codex; they do not
acquire OpenCode, Copilot or any later provider during a held publication.

## Generators 15 and 16

Generator 15 (`52aaf58aec`) still shipped exactly Claude, Cursor, and Codex,
using shell senders. It removed observability mode and changed the sender and
HTTP failure handling. `generator15-reference-patches.json` contains exact,
reference-only deltas from the generator-13 fixtures for `default` and
`browser-login`. Its publish timestamp is normalized back to the reference
`0.13.1700000000` before applying the common version substitution; it is not
accepted as generator 13. No historical repository bytes are patched.

Generator 16 (`82869db327`) was a genuinely different three-platform layout:

- Each platform contains its plugin metadata, `hooks/hooks.json`,
  `hooks/bootstrap.sh`, and `speakeasy.json`.
- Codex additionally contains `hooks/bootstrap.ps1`; its commands use
  `${PLUGIN_ROOT}` and declare `commandWindows`, not the old marketplace path.
- Shell senders, authentication libraries, preflight, and async shell wrappers
  are absent. The bootstrappers pin `speakeasy-hooks` **0.1.1**, all six release
  SHA-256 values, and downloads through `/hooks/releases/` on the configured
  server. Browser login lives in `speakeasy.json`; install-fail-open changes
  both bootstrap scripts. There are four browser-login/install-fail-open modes.

`generator16-reference.json` records every complete artifact but stores each
identical content blob only once (the Bash bootstrap is shared by all three
platforms). Tiny, uniquely anchored deltas represent browser login and install
failure policy instead of copying scripts for each mode. This is a frozen
historical reference, not today's bootstrap renderer or a prefix/signature
allowlist. Every declared command, config field, byte of script, and metadata
field must match, allowing JSON whitespace/key order only. Extra files under
any of the three platform roots invalidate proof. Later providers are not
required or inferred. Other marketplace/MCP trees remain the caller's concern.

Both historical renderers were invoked directly in temporary standalone Go
packages, using the same bindings described above. Generator 15 used historical
`generate.go` and `hook_adapters.go`; generator 16 used historical `generate.go`
and `hooks_bootstrap.go`. Generator 16's `relay.FileConfig` was bound to its
exact historical six-field struct and `HooksReleaseRoutePrefix` to its historical
`/hooks/releases/` constant. `conv.Ternary` used its ordinary conditional formula.
No renderer body or asset was rewritten. Inputs are the synthetic values above,
with observability mode absent and generator 16's `InstallFailOpen` tested both
false and true. `generator{15,16}-reference-sha256.json` contains independently
computed complete-package hashes from those actual renderer outputs, using the
same sorted filename/NUL/content digest convention as generator 12. Tests check
all modes against these independent hashes and reject removal or mutation of
any artifact, including valid-JSON additions and bootstrap version tampering.
