---
name: implementing-mcp-provider-setup
description: Use when adding, integrating, changing, or reviewing a provider's MCP catalog setup page, onboarding wizard, app-registration instructions, credential form, or setup save/sign-in/test flow in the dashboard.
---

# Implementing MCP provider setup

Extend the approved Catalog Add → server Setup → verified connection flow. Slack, GitHub, Salesforce, Snowflake and Okta are implemented; choose the relevant existing implementation before adding another.

## Read the owning reference

| Task                                                                 | Reference                                                                                                          |
| -------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------ |
| Locate components, installers, state and focused tests               | [Developer code map and extension checklist](../../../client/dashboard/src/pages/catalog/provider-setup/README.md) |
| Resolve provider endpoint, app, scopes or authentication differences | [Provider contracts](references/provider-contracts.md), relevant provider section                                  |
| Change credential saving, authorization or connection testing        | [Backend contract](../../../server/internal/remotesessions/SETUP.md)                                               |
| Change shared components or styling                                  | `frontend` skill                                                                                                   |

## 1. Establish scope and evidence

Read the provider issue, acceptance criteria and reviewed decisions. Inspect Git status, branch/base and existing implementation; treat dirty reference checkouts as read-only. State the exact catalog integration, reuse files, supported branches and missing contracts. Keep provider work separate from backend, catalog publication and rollout work.

Use current user instructions and approvals, then reviewed decisions to establish intended behavior. Use owning APIs and merged code for implemented behavior, current provider documentation for upstream requirements, and approved design lineage for appearance. Published product guides may describe an older manual flow: identify conflicts rather than replacing merged behavior or silently dropping approved choices. Read linked sources directly before asserting support or absence. Documented settings, controlled checks and live verification are distinct evidence.

**Approval gate:** changes to approved layout, navigation, sequence, interactions, controls or provider behavior require a concrete proposal and explicit approval. Silence is not approval. Wiring verified actions and fixing defects within approved behavior need no renewed approval. Continue independent work when one path is blocked. This gate overrides generic frontend guidance to choose a design without the user.

Use the merged React implementation located by the code map as the presentation baseline. Historical design files may exist only in reference worktrees; when supplied, follow their reviewed lineage and keep rejected research excluded unless explicitly authorized. Missing artifacts do not authorize substitute UI. Designs establish presentation, not provisioning or activation capabilities.

### Factory-built wizards

The software factory builds wizards for catalogue entries (see the `authoring-catalogue-entries` skill). For the factory, the approval gate works through review: the draft PR is the proposal, and a human reviewer approving it is the explicit approval. Keep it reviewable:

- Design each wizard for its MCP. Start from what that vendor's setup actually involves and give it the best experience you can, not the shape of an existing wizard. Reuse shared code, components and concepts (step rail, connection steps, `useProviderConnection`) where they fit that experience, and extend them cleanly when a vendor needs more. Don't bend a vendor's setup into an existing structure when that makes it awkward: a new layout or control is fine when it's clearly better, and the PR should say why.
- Keep the engineering sound: a vendor's specifics live in its own modules, shared behaviour stays shared, and the backend contract and recovery boundaries below still apply.
- Write each vendor-side instruction from the vendor's current docs and link the page next to the step. Leave out any step you can't support with a vendor source. Link the specific setup article, not the vendor's homepage or marketing site: admins usually reach their account on their own subdomain, so a homepage link lands them nowhere useful.
- **Walk the rendered wizard against the guide.** Run Catalogue Add → Setup in the browser and go through every step, including conditional branches, with the vendor's setup guide in `mcp-setup-docs` (or its open PR) beside it. Check what the user sees, not the source:
  - every heading and step title is this vendor's copy or an intentionally neutral shared heading (such as "Setup plan" or "Connect and test"), never another provider's. Shared title logic can fall back to another provider's copy, which is how three NetSuite steps ended up headed "Create your Slack app".
  - every endpoint or option the wizard offers matches the entry's `remotes` and the guide.
  - every console path (menu, page, setting) matches the guide and the vendor's current docs.
  - every capability claim (read-only, which tools exist, plan requirements) matches the guide.

  The wizard hides the written guide's callout, so a step that's only in the guide is one the user never sees. Show a conditional step as a short "if …" note, using the guide's wording. Fix mismatches on the wizard side. When the guide is wrong, fix it only if you own the guide (`authoring-catalogue-entries` step 7). Otherwise, raise it on the guide PR or with its owner, and list it in the PR. If no published guide or open guide PR exists, say in the PR that the walkthrough was not checked against a guide. List in the PR what you compared.

- **Check other providers whenever you touch shared code.** Shared code includes the URL matchers and install lookup (`account-provider.ts`, `provider-setup.ts`, `catalogInstall.ts`), the titles and copy in `provider-data.ts`, `useProviderConnection`, shared step components, and the backend provider-setup guards. After changing any of it:
  - **Matcher table test.** Load every `server.remotes[].url` from `server/internal/mcpregistry/catalogue/entries/*/*/versions/*.json` and fail the test if none load. Add the account templates that aren't code catalogue entries (`oktaRemoteTemplate` in `provider-setup/okta.ts` and `snowflakeRemoteTemplate` in `snowflake-install.ts`) as catalogue candidates. Okta's `https://{yourOktaDomain}/mcp` puts the whole host in a placeholder, so a generic template match claims every URL ending in `/mcp`. Keep three kinds of input apart, because the functions treat them differently: catalogue remotes (including templates), concrete account URLs (such as `https://example.okta.com/mcp`), and pending setup markers (`accountSetupUrls`). Assert each function's own contract, not one rule for all:
    - URL fallback (`setupProviderForUrl`): a fixed endpoint and a provider's concrete account URL or pending marker route to that provider's wizard. A literal template (`oktaRemoteTemplate`) routes nowhere, even though Okta has a wizard. A fixed endpoint without a wizard routes nowhere (Intercom correctly gets `null`), and no URL routes to another provider's wizard.
    - routing by recorded entry (`setupProviderFor`): an install that recorded a catalogue entry in `setupProviderEntries` routes to that entry's wizard even when its URL no longer matches (see the moved GitHub URL test in `provider-setup.test.ts`), and one with no recorded entry falls back to the URL rules above.
    - account recognition (`accountCatalogProvider`, which takes the catalogue server, not a bare URL): only the account-template entries are recognised, each as its own provider.
    - installed-instance lookup (`catalogServerInstallState`, `catalogInstances`): an install of one entry's URL, a concrete account URL or a pending marker counts as Added, and is listed as an instance, for its own entry only.
  - **Local install check.** On the local stack, install two unrelated fixed-endpoint entries (for example GitHub and Intercom). Check which catalogue entries now show **Added** and which instances each entry lists. Only the entries you installed should change.
  - **Active headings.** The step rail renders every step title from `steps(s)` up front, but the heading on the current step comes separately from `taskTitle(s)`, so a correct rail can hide a wrong heading. When shared title logic changes, cover each provider's steps in a `taskTitle` test (`provider-data.test.ts`), or advance through each affected wizard's steps and branches and check the heading on each one.

  Say in the PR which shared files changed and what these checks showed.

- **Rerun both checks on every follow-up commit.** Review fixes are where cross-provider regressions get in: the NetSuite heading fix also changed install matching and made Okta show as Added. Before replying to review feedback, rerun the walkthrough for the steps you touched, and the cross-provider checks if the fix touched shared code. Say in the reply that you did.
- **Carry recorded contradictions through.** If research or the guide's Dossier notes that a vendor contradicts itself (for example a FAQ that says access is read-only while the same page lists tools that invite users), don't repeat either side as fact in the wizard, the entry description or the PR. Describe what the tools can do from the most specific evidence (the tool list beats a summary claim) and match the guide's wording.
- Open one draft AICP PR against `main` for the catalogue entry and its wizard. If the entry PR is already open, add the wizard to that PR's branch instead of stacking a second PR. Keep the combined PR in draft until a human approves the design, and run the entry and wizard checks together. Wizard-only changes also target `main` directly.
- Attach screenshots of each step, including a narrow viewport (`pull-request-demo` skill). If you can't run the browser, say so in the PR.
- The factory has no provider credentials, so report live sign-in and tool discovery as not verified, and list them for the reviewer.

## 2. Preserve the installed-server journey

Trace actual Catalog Add through name, identity and optional guardrails to the installed server's Setup page. Provider configuration belongs there; preserve external app-registration and support handoffs. Guided setup applies to User Identity. Preserve other identity modes and bulk/headless callers; an unconfigured guided server may initially derive identity mode `none`.

Treat creation, configuration, verification and serving as separate transitions: create guided catalog servers disabled, open their Setup page, then configure them. Account-specific endpoints additionally use the existing temporary-endpoint installation path. Before declaring a missing final URL a creation blocker, inspect create/update APIs and disabled-state guards. An approved temporary endpoint must skip probing, automatic identity configuration and icon discovery. Replace it before OAuth or testing; backend guards must reject enabled creation and enablement while it remains. Cover direct routes, reload, Settings and gateway entry. Preserve installer guardrails, rollback and catalog authentication metadata.

If the contract cannot safely preserve this sequence, identify the exact missing behavior and ask for guidance. A pre-creation wizard or extra Add-modal fields require approval.

## 3. Reuse connection actions and write usable instructions

Extend shared behavior when another provider needs it; keep provider contracts isolated. Use the backend contract for save/read/sign-in/test semantics. Preserve dedicated-issuer safeguards, exact-server/user checks, API-provided callbacks and the generated `testServerConnectionRequestBody` binding. Setup is available to every organization; there is no rollout switch.

Persist only non-secret choices and navigation. Configuration/source changes invalidate authorization and test results; stale operations cannot restore readiness. Returning from OAuth is not authorization evidence. Reopening requires fresh verification. Complete only after `ready` with a tool count, to the approved Overview, gateway or policy destination. Salesforce's support branch terminates at its documented handoff.

Use numbered actions beside the relevant fields or SQL, after prerequisites. Explain who supplies each value. Show instructions and headings before inputs are filled; incomplete SQL can withhold copying with a reason while instructions remain visible. Preserve inline correction, cancellation and retry. Distinguish save failure, partial configuration and post-save handoff failure. Follow the [current recovery boundaries](../../../client/dashboard/src/pages/catalog/provider-setup/README.md#recovery-boundaries): gateway retry can repeat credential commit, so do not promise handoff-only recovery.

## 4. Verify and hand off

Use the code map's verification matrix for affected behavior and shared-provider regressions. Cover empty, invalid, loading, failure, retry and completed states, plus supported new/existing app branches. Test actual entry paths, changed configuration, interrupted progress, correction destinations and retained values, not just standalone task rendering. Use `gram-playwright-cli` for browser checks, including narrow layouts. Report controlled API/OAuth checks separately from live provider authorization and authenticated discovery; never execute upstream tools to verify setup.

Assess Platform MCP, Command K and demo seed through their skills. Registration or stored authorization is not a live connection test. Existing inspect/register tools can provide secure dashboard continuation; owner-run SQL and browser secret entry do not imply agent provisioning. Command K indexes canonical Overview; reassess exclusions when navigation changes. Seed new stored data when needed, never secrets or grants.

Compare the diff to its intended base. Account for each changed surface, criterion, verification result, blocker and catalog publication requirement. Commit, push, change Linear or attach demos within user authorization. Customer guides and FDE enablement remain rollout work under GRW-331.
