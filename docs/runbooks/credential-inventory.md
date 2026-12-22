# Credential revocation and irreversible-erasure inventory

Use this inventory when disabling an organization. It identifies credential stores, readers and the order of revocation and erasure. It describes source code, not the state of any deployment.

## When to revoke credentials

**Whenever an organization is disabled, revoke its credentials immediately.** This applies to manual and automatic disablement. Verify denial separately from erasure: a stored copy does not prove a credential still works, and a denied credential does not prove its copies are gone.

For scheduled account deletion, count from the **actual account lock at the end of Day 90**. The lock operation will record its timestamp on the account; that field is planned, not implemented. Until the timestamp is available, do not infer a cutoff from an unrelated date or use an estimated date to authorize deletion.

- **Day 90 — disable access and revoke credentials.** Retain account data. Physical erasure of every credential copy is not a condition of lock. Support recovery requires fresh credentials; pre-lock credentials must remain unusable after recovery.
- **Day 105 (15 days after lock) — support recovery closes.** Data retained until Day 120 is no longer available for account recovery.
- **Day 120 (30 days after lock) — delete account data from active systems.** Anonymize any records that must be retained. Verify backup expiry separately; deletion from active systems does not establish that backup copies are gone.

If provider revocation fails or cannot be verified, record it as incomplete. Do not keep a token for retry or include it in the failure record. Report upstream denial and local erasure separately.

## Reading the inventory

Table and column names refer to the [database schema](../../server/database/schema.sql). Family links point to related storage or reader code.

Notation: **P** recoverable plaintext; **H** hash/prefix/digest (not recoverable plaintext, but still credential-related retained material); **C** ciphertext (still retained, including both platform and organization copies); **T** revocation/deletion/consumption tombstone retaining material; **R** public key, resource reference or non-secret metadata, not interchangeable with a secret. Some values are capabilities even when named `value`, `target`, `blob_url`, or `state`.

Scope: **O** organization; **Pj** project; **U** user/principal; **S** shared/global platform or customer resource. Always resolve the owning O/Pj through parents **including deleted parents**, not only rows visible to a current principal. A NULL owner is not permission to delete a global resource. The stores below include current, replaced, rotated, expired, consumed, revoked and soft-deleted records. Normal list APIs frequently filter those out.

## Credential families

For each family, identify the owner and copies before revoking or erasing anything. The verification steps describe what to check, not what has already passed. Also check [secondary locations](#secondary-locations-and-historical-sweep-rules) and follow the [revocation order](#secret-dependent-ordering).

### Platform/API/agent, plugin/hooks and assistant-issued keys

Source: [`platform-agent`](../../server/internal/keys/queries.sql)

**Owner and storage:** O, optional Pj/U/agent; `api_keys.key_hash`, `key_prefix` **H**. No recoverable key plaintext in this table. The [member enrollment exchange](../../server/internal/tokenexchange/impl.go) returns a project-bound API key without expiry. It authenticates a distinct organization-wide install key distributed through [device setup](../../client/dashboard/src/pages/device-agent/device-agent-setup.tsx), MDM profiles and enrolled devices. Fence and drain enrollment before the final key count. Revoke both the install key and its issued member keys; verify both remain denied after recovery. Count retained hashes and prefixes separately from customer-held copies; report unconfirmed disposal as unknown.

**Readers and copies:** `server/internal/keys/{impl.go,agent_keys.go,queries.sql}`; principal authentication; issued bearer copies in callers, hooks and assistant runtimes.

**Hooks relay browser sign-in:** The [dashboard callback](../../client/dashboard/src/pages/cli/CliCallback.tsx) issues a member-attributed organization hooks key directly, independently of Redis-backed CLI enrollment. Fence and drain this issuance path and include its keys in the final denial check. The [relay auth cache](../../hooks/relay/auth.go) stores plaintext in `hooks-auth.env`. Have the authorized device owner verify disposal in both current and legacy default locations and attributable current or historical custom paths. The [override lookup](../../hooks/relay/env.go) accepts `SPEAKEASY_AI_HOOKS_AUTH_FILE` or, when empty, legacy `GRAM_HOOKS_AUTH_FILE`. Clearing only the active location may leave a fallback copy. Record unverified custody separately from key denial; do not collect cache contents.

The [current relay](../../hooks/relay/login.go) requests form POST. With legacy GET delivery, the [dashboard callback](../../client/dashboard/src/pages/cli/CliCallback.tsx) puts issued fields in the browser navigation URL. Account for browser-held copies on affected legacy flows; record unverified custody separately from key denial without collecting URLs or history exports.

**Headless relay and interrupted writes:** The [token-command path](../../hooks/relay/tokencommand.go) can cache a plaintext device-agent bearer in the same auth file without browser sign-in. Verify its expiry or independent denial at [hooks ingest](../../server/internal/hooks/impl.go); API-key revocation does not deny a device bearer. Preserve the separate fail-closed state when clearing credentials. For both sign-in and headless devices, stop or drain cache writers before checking the final files at default and historical custom paths and their attributable `.tmp.<pid>` siblings: an interrupted [atomic write](../../hooks/relay/auth.go) can leave plaintext even if the final file was never created. Verify disposition without reading credential contents into the report.

**Observability ZIPs:** The [direct download](../../server/internal/plugins/impl.go) issues a project hooks key and returns it in plaintext in the archive’s `speakeasy.json`. The [Claude web download](../../server/internal/plugins/claude_web.go) issues a separate member-attributed hooks key for a plugin that can be uploaded to Claude.ai. Fence and drain both download paths. Include both key variants in the final denial check; stale-plugin revocation alone does not cover the web variant, and neither GitHub cleanup nor marketplace URL denial revokes these keys. Have authorized owners verify disposal of downloaded archives, extracted files and uploaded plugins separately, or record custody as unknown. If the direct Codex ZIP’s [bundled installer](../../server/internal/plugins/generate.go) configured telemetry, its own hooks key also persists in OTLP exporter headers in `~/.codex/config.toml`. Have the authorized owner remove or replace the affected entries, or record custody as unknown. Neither archive disposal nor key denial verifies configuration cleanup. Do not collect key-bearing files. The [OpenClaw installation](./openclaw-install.md) can copy the ZIP’s key-bearing configuration into a gateway profile or bake it into an image. Include attributable build copies, current and older image layers, and installed profiles in the owner’s sweep. A runtime override does not rewrite the package: verify denial of the baked key independently of override rotation.

**Standalone observability rotation:** [Rotation](../../server/internal/plugins/rotate_observability.go) can commit a replacement and return its plaintext to the dashboard without a GitHub publish. Block new rotations and drain admitted ones before the final key inventory. Verify denial of replacements and previous keys still in grace; track recipient-held replacement plaintext separately from server-side denial.

**OpenClaw runtime secrets:** The [deployment guide](./openclaw-install.md) supports a per-deployment organization hooks key and an optional project gateway agent key. Inventory their current and historical deployment secret sources independently of package and image copies. Verify denial of the hooks override at ingestion and the agent key at the project gateway, separately from denial of the baked key. Have authorized owners verify secret-version disposal or record custody as unknown. The [retired installer](https://github.com/speakeasy-api/aicp/blob/c609d5a051efdd5e7bf79aa3545847ada8a87b60/server/internal/mcp/agentinstall/script.go#L239-L246) embedded the literal agent bearer and applied it to the gateway configuration via a temporary batch file. For affected installations, have the authorized owner verify disposal of the old header, saved installer copies and any batch file left by an interrupted run. The [legacy hooks install](https://github.com/speakeasy-api/aicp/blob/c609d5a051efdd5e7bf79aa3545847ada8a87b60/server/internal/mcp/agentinstall/script.go#L261-L305) ran even without gateway setup and packaged the same agent bearer, not a separate download key. Include the base64 staging file, decoded ZIP and installed hook `speakeasy.json` in the owner’s sweep. Verify denial of that bearer at both the project gateway and hooks ingestion. Record unknown custody separately; do not collect file contents.

**Legacy installer handoff:** The [retired server handler](https://github.com/speakeasy-api/aicp/blob/c609d5a051efdd5e7bf79aa3545847ada8a87b60/server/internal/mcp/agent_install.go) cached the plaintext agent bearer and organization ID in Redis for 15 minutes. Redemption read the record without consuming it or rechecking organization or key status. The [dashboard setup command](https://github.com/speakeasy-api/aicp/blob/c609d5a051efdd5e7bf79aa3545847ada8a87b60/client/dashboard/src/pages/agents/credentials/gateway.ts#L37-L63) contained the code, and [request logging](https://github.com/speakeasy-api/aicp/blob/c609d5a051efdd5e7bf79aa3545847ada8a87b60/server/internal/middleware/logging.go#L280-L299) recorded the redemption path without masking that code. Even after route retirement, verify scoped log retention and recipient command disposal or record unknown custody separately from redemption denial. Do not collect commands or request URLs. On deployments that still serve this flow, block and drain issuance and redemption before checking the cache. Verify removal or expiry of records belonging to the retiring organization and verify outstanding codes cannot deliver another installer. Neither check is implied by denial at the gateway or hooks endpoint. Leave unrelated records untouched and record unknown deployment or restore coverage without collecting codes, bearers or rendered scripts.

**Codex hook runtime copies (ZIP and published plugin):** On Unix and Windows, the [hook bootstrap](../../server/internal/plugins/hooks_bootstrap.go) copies `speakeasy.json` into `$PLUGIN_DATA/speakeasy-hooks/runtime-v1/generations`. It can load this stable copy after the installed payload is gone; advancing the current pointer does not erase earlier generations. Have the authorized device owner stop the affected hook. First verify removal of key-bearing payloads in the configured installed root and attributable sibling cache versions: the launcher can use either to recreate stable data. Then verify disposal of current and superseded stable generations containing the project’s key. Record unknown custody without collecting the files. Check these copies independently of archive disposal, exporter configuration cleanup and server-side key denial.

**Published plugin keys:** [Plugin publication](../../server/internal/plugins/impl.go) embeds project consumer and hooks keys in generated files and pushes them before committing their SQL records. [Publication commits](../../server/internal/thirdparty/github/repo.go) retain their previous head as a parent. Fence and drain publication, then reconcile affected repositories and revisions independently of SQL, including a successful push followed by a failed database write. Verify denial of every issued generation. Replacing current files does not erase earlier commits or distributed clones. Coordinate authorized repository cleanup with the owner and record clone disposal or unknown custody separately; do not collect key-bearing file contents.

**Revocation and erasure:** `DeleteAPIKey`, `DeleteAgentAPIKey`, project/plugin/member/stale revocation queries set timestamps: **T retains H**. Fence use/issuance; revoke every subject variant, then remove hash/prefix records after resolving dependents. [CLI profiles](../../cli/internal/profile/writer.go) can hold an issued key on the caller’s machine. Deny the old value; do not claim to erase caller storage. For [LiteLLM ingestion](../../server/internal/litellm/lifecycle.go), include rotated and revoked project keys, not just the instance’s current key. Resolve the scoped instance-to-key reference (a restrictive foreign key) before hard deletion.

**Verify:** Count retained credential fields for all owned keys without `deleted IS FALSE`; attempt old key and new issuance under disabled O; recovery rejects old keys.

### Retired customer model-provider keys

Source: [`byok`](../../server/database/schema.sql)

**Owner and storage:** Historical Pj/O; **current schema still retains** `model_provider_keys.api_key_encrypted` and `api_key_org_encrypted` **C+C**, including `deleted_at` rows. Upstream key belongs to customer and may be shared.

**Readers and copies:** The historical customer-key API and BYOK resolver were removed by `65296eb651`; the current `aiproviderkeys` package still opens AI integration secrets, but no current runtime reader established for this table. Historical readers, backups and pre-upgrade runtime caches remain in scope. Current inference uses federation below.

**Revocation and erasure:** Historical `SoftDeleteKeyByID` / `SoftDeleteKeyBySlot` retained ciphertext; these are no longer available erasure endpoints. Reader removal is **not erasure**. Explicitly erase both persisted copies including replacements/deleted rows; stop older readers/runtimes before cleanup. **Do not revoke/delete customer upstream keys.**

**Verify:** Count both ciphertext columns across all owned historical rows; verify older deployments are quiesced and recovery cannot restore old keys. No current BYOK-to-managed fallback is asserted.

### Historical dedicated OpenRouter keys

Source: [`managed-provider`](../../server/migrations/20261203124213_openrouter-drop-key-columns.sql)

**Owner and storage:** O; current `openrouter_api_keys.key` **P** remains nullable, retired from application SQL via `sqlc_retired_columns.sql`. `key_encrypted` / `key_org_encrypted` **C+C** and `key_hash` **H/management identifier** were removed from current schema by migration `20261203124213_openrouter-drop-key-columns.sql`. Older deployments/backups may still contain all four.

**Readers and copies:** Current policy-row reader does not read/write legacy `key`. Prior `openrouterkeys`/organization provisioning and reconciliation readers were removed by `309d09c7df`. Legacy upstream dedicated keys, old runtimes and archived copies remain unverified.

**Revocation and erasure:** Current `chat`/`internal` rows hold local limits/disable causes, **not dedicated upstream keys**. Local `DisableAPIKey` now records policy; it is not proof old provider keys were disabled. Erase surviving plaintext and historical ciphertext; separately verify/revoke dedicated legacy upstream keys. No current management-write helper is established. Do not re-enable old keys on recovery.

**Verify:** Verify migration application, legacy populations/backups and upstream-only orphans for both historical types. A dropped column or removed reader is not provider revocation or physical erasure proof.

### Current OpenRouter workload identities

Source: [`federated-provider`](../../server/internal/thirdparty/openrouter/federation/federation.go)

**Owner and storage:** **S platform workload**, not tenant-owned: projected subject-token file (typically Kubernetes service-account JWT), federation policy IDs **R**, inference/internal and management-read exchanged access tokens **P in process memory**, upstream target API keys shared across organizations. Policy-row O/key-type scope is separate from token identity.

**Readers and copies:** `server/internal/thirdparty/openrouter/{openrouter.go,policy_rows.go}` and `federation/federation.go`: `federatedInferenceToken` checks local disable/limit policy then calls `Source.Token`; cache keyed by identity, not O, refresh reads subject-token file. Valid cached token can survive exchange failure until expiry. Live model clients receive token copies. `generationLookupBearer` independently obtains the inference identity for usage reconciliation and intentionally ignores its O argument; it does not run the local inference policy gate. Inventory this reader separately, not as proof every token acquisition is tenant-gated.

**Revocation and erasure:** Current inference requires federation; no dedicated-key fallback. Fence O admission and both policy types before requesting/using shared tokens; stop tenant in-flight consumers. **Do not revoke shared subject token, federation policy, target key or identity-wide cached token merely to offboard one O.** Management bearer is read-only; do not claim it can revoke legacy upstream keys. Shared identity rotation is separate authorized platform work.

**Verify:** Verify disabled O is denied even on cache hit while another O remains served; expired/refreshing token cannot bypass tenant gate. Deployment policy ownership, mounted-file/host copies, already-issued tokens and upstream effects are unknown, not proved by source.

### Inference, gateway and assistant OAuth

Source: [`assistant-runtime`](../../server/internal/assistants/queries.sql)

**Owner and storage:** O/Pj through assistant; `assistant_inference_credentials.api_key_id` **R**, `assistant_kit_gateway_credentials.token_ciphertext` **C**, `assistant_mcp_oauth_clients.client_secret_encrypted` **C**.

**Readers and copies:** Assistant/gateway services, underlying API-key authenticator, local/hosted runner processes; injected environment and live requests.

**Revocation and erasure:** `revoked_at` and assistant deletion alone are not erasure of referenced API keys or gateway/client secrets. Revoke references and underlying keys; stop/drain runtimes and erase all token/client-secret copies, including old credentials.

**Verify:** Join all assistant credentials to their owner without active-only filters; zero retained ciphertext and usable underlying keys; old runtime denied after disable, no reconnect after restore.

**Turn credentials:** [Turn issuance](../../server/internal/assistants/execution_credentials.go) returns a signed, one-hour principal bearer and writes a separate [Redis binding](../../server/internal/auth/assistanttokens/runtime_credential.go) keyed by credential ID for the organization, project, assistant, thread and chat. Runtime routes require the binding; MCP can admit the bearer without it under ordinary principal authorization. Fence and drain issuance. Verify scoped binding removal or expiry separately from bearer denial. Before restoring access, confirm the old bearer has expired or remains independently denied on both paths. Preserve the shared signer.

The [runner](../../agents/runner/src/runtime.rs) queues the bearer in the thread inbox. HTTP clients read it from a shared per-thread [token registry](../../agents/runner/src/http_layer.rs), which is not cleared when the turn goes idle. The [MCP actor](../../agents/runner/src/mcp_actor.rs) instead pins a bearer in each session transport, including for protocol cleanup. Registry rotation does not release that copy: verify the old actor, transports and outstanding protocol work ended, or confirm the old runner process exited. For each affected assistant, thread and runtime generation, verify that its inbox drained or was discarded and its old thread task and clients stopped. Neither bearer expiry nor Redis binding removal proves those in-memory copies were released.

### Inbound session clients, sessions and sign-in revocation deliveries

Source: [`downstream-oauth`](../../server/internal/usersessions/queries.sql)

**Owner and storage:** O/Pj through issuer, U; `user_session_clients.client_secret_hash` **H**, `user_sessions.refresh_token_hash` **H**, `jti` **R/capability tracking**; `sign_in_revocation_deliveries.target` secret-classified JTI, WorkOS session ID or user ID (revocation-delivery reference, not necessarily a bearer secret). Clients/issuers may be S.

**Readers and copies:** User-session auth/exchange/refresh and revocation-delivery workers; bearer JWTs at callers; signing keys may be shared.

**Revocation and erasure:** Session/client revoke/delete metadata does not erase hashes or recall already issued JWTs. Revoke tenant sessions and exchanges, erase owned hashes and secret-bearing delivery targets after ordered delivery handling. Before deleting SQL linkage, map delivered JTIs to their [24-hour Redis revocation markers](../../server/internal/auth/chatsessions/manager.go). A marker is a denial reference, not a bearer token: removing it early can let a still-valid token pass this check. Verify expiry or independent denial first, then confirm scoped removal and continued denial without flushing shared state. Do not delete shared client/signing material or global user.

**Verify:** Old access/refresh/client credentials denied; all generations and queued target copies counted. Test tenant boundary against another O sharing issuer/client.

### Remote, trusted issuer and EMA

Source: [`upstream-oauth`](../../server/internal/remotesessions/queries.sql)

**Owner and storage:** O/Pj/U with client `credential_owner` and issuer reachability; `remote_session_clients` client secret **C+C**; `remote_sessions` access/refresh **C+C each**; `trusted_issuer_sessions` assertion/refresh/nonce/upstream subject **C+C each**, config hashes **H**; `remote_session_ema_credentials` access **C+C**.

**Readers and copies:** `server/internal/remotesessions/{queries.sql,upstreamrevoke.go}`; refresh/exchange workers and upstream revoker; caller/upstream copies.

**Revocation and erasure:** `RevokeRemoteSession` explicitly retains token ciphertext in **T** for upstream revocation. Client deletion and other session soft-delete paths are not erasure. [`RevokeAllDetached`](../../server/internal/remotesessions/upstreamrevoke.go) emits telemetry for attempts, not a durable per-grant ledger. A batch timeout can report an aggregate dropped count; distinguish unattempted grants from acknowledged requests. The revoker submits one token, preferring refresh over access when both exist. A 2xx acknowledges that request, not denial of every derived access token. Record access-token invalidation, denial or expiry separately; otherwise record unknown without retaining material for retry. Revoke **before** erasing tokens, client auth and decrypt access; then erase every dual copy/tombstone and stop refresh. Never destroy shared/global client credentials needed by other O.

**Verify:** Zero owned token/client/assertion/nonce copies including tombstones; stale refresh cannot repopulate; per-grant provider result recorded, failure not reported as successful revocation. Shared-client fixture survives.

**EMA credentials:** The resource authorization server issues the vendor access token. The provider discriminator identifies the trust path, not who issued the token. Internal [issuer disable and compromised rotation](../../server/internal/internalsessionissuers/impl.go) trigger a best-effort [local purge](../../server/internal/internalsessionissuers/token_purge.go) for the Speakeasy trust path. It clears both ciphertext columns, including on retired rows, but excludes external-provider slots. Neither that purge nor [individual slot retirement](../../server/internal/remotesessions/queries.sql) revokes the vendor token. During planned shutdown, block tenant use without triggering the purge until any immediate authorized vendor action needing the token is attempted. If emergency containment already purged it, record vendor denial as unknown unless independently confirmed. Count both ciphertext columns separately by provider; issuer operation success is not proof the purge succeeded.

### First-party MCP OAuth

Source: [`platform-mcp`](../../server/internal/platformmcp)

**Owner and storage:** O/Pj connections; client secrets, authorization codes and refresh **H**, PKCE challenge and session JTI capability metadata. Stores: `platform_mcp_oauth_clients`, `platform_mcp_authorization_grants`, `platform_mcp_sessions`. The retired `platform_mcp_setup_handoffs` table (handoff **H**) has no reader or writer left and is being dropped; older deployments/backups may still contain it.

**Readers and copies:** Platform MCP OAuth/session handlers and client access tokens.

**Revocation and erasure:** Revocation, rotation, expiry, redemption and invalidation flags retain hashes/capability records (**T**). Invalidate connection generation and outstanding codes/sessions; erase owned hashes across generations. The [client registry](../../server/internal/platformmcp/queries.sql) is global, outside tenant erasure. Client-wide revocation affects connections across organizations. Seeing only one tenant in a connection inventory does not establish ownership. Preserve the registration and verify another organization’s connections using it are unaffected.

**Verify:** Deny code redemption, token refresh and old bearer; count old/replaced/consumed records, not just open flows.

### Staff OAuth and connections

Source: [`admin-mcp`](../../server/internal/adminmcp)

**Owner and storage:** **S staff**, not tenant-owned merely because staff operated on O. `admin_mcp_oauth_clients`, `admin_mcp_authorization_grants`, `admin_mcp_sessions` **H/capability tracking**, `admin_mcp_connections.admin_session_id_enc` **C**.

**Readers and copies:** Staff Admin MCP auth and encrypted staff-session linkage.

**Revocation and erasure:** Revoke/rotate timestamps are **T**, not erasure. **Do not globally revoke staff sessions/client material during tenant offboarding.** Identify tenant-bearing payload copies separately; staff lifecycle handles actual staff credential removal.

**Verify:** Ownership-negative fixture: tenant cleanup leaves shared staff auth intact while tenant operations are denied and tenant evidence is handled by its policy.

### OAuth grant, channel access and resume

Source: [`channels`](../../server/internal/channels)

**Owner and storage:** O/Pj via grants/instances; `channels_instances.resume_hash`; `channels_oauth_clients.secret_hash`; `channels_oauth_credentials.token_hash` and PKCE challenge; `channels_oauth_challenges` browser/CSRF hashes, state/challenge; `channels_oauth_grants`, `channels_oauth_access_tokens.jti`. **H + opaque capability material**.

**Readers and copies:** `server/internal/channels/authn/queries.sql`; channel OAuth, browser challenge, resume/access handlers and connected clients.

**Revocation and erasure:** Credential revocation query is not O-wide erasure. Used/revoked/expired grants and challenges can retain capability material (**T**). Fence and drain mint and refresh operations, then revoke tenant grants without deleting their ownership links. For each organization, project and grant, erase matching `channels_oauth_credentials` and `channels_oauth_access_tokens` rows across all statuses. Verify both sets are empty before hard-deleting the grant, as required by [grant cleanup](../../server/internal/channels/authn/queries.sql). Remove attributable pending challenges and tracking records. The [channel client registry](../../server/internal/channels/authn/queries.sql) is global: a grant identifies its tenant, not the owner of the registration. Preserve the registration and verify other organizations’ grants using it remain usable.

**Pending consent:** [Channel authorization](../../server/internal/channels/authn/authorize.go) stores the tenant challenge in SQL; the browser receives a ten-minute proof cookie and a consent form containing the challenge ID and CSRF value. Fence challenge creation and consent, and drain both before the final grant and challenge sweep. Verify that a pre-lock consent cannot issue a grant. Record browser custody or expiry separately: erasing the SQL challenge does not erase the browser copies.

**Instance resume:** The caller holds a separate resume secret; the [instance store](../../server/internal/channels/store.go) validates its hash and the authenticated subject, not the original OAuth grant. Fence and drain instance creation and resume. Invalidate pre-lock resume hashes or retire their instances, including those with expired leases. [Soft deletion](../../server/internal/channels/queries.sql) can deny resume while retaining the verifier. Clear pre-lock verifiers even when non-secret instance history is retained. Verify zero non-null pre-lock `resume_hash` values for the organization and project across live, expired and soft-deleted rows. Before restoring access, verify that an old secret cannot resume the instance even when the same subject has fresh authorization.

**Verify:** Deny authorization-code exchange, resume and access/refresh; count used/expired credentials and challenges, including through deleted grants/instances.

### Redis dashboard and identity sessions

Source: [`dashboard-workos`](../../server/internal/auth/sessions/sessions.go)

**Owner and storage:** U/session with O membership; Redis session and issuance marker, WorkOS session ID. Shared WorkOS service API key is **S**, not O storage.

**Readers and copies:** `server/internal/auth/sessions/sessions.go`, `server/internal/thirdparty/workos/user.go`; browser cookies, Redis replicas and WorkOS. WorkOS/directory IDs in organization/sync bookkeeping are **R**, not service secrets.

**Revocation and erasure:** `ClearSession` calls WorkOS revoke then removes Redis session/issuance marker, treating upstream failure as nonfatal. Check whether the user has active sessions or memberships in another organization before making a global change. Fence directory/login events against access recreation; do not delete global user, other memberships, or shared service API key.

**Verify:** Count matched session/issuance keys using a scoped adapter, never raw Redis dumps; separately verify WorkOS revoke outcome and multi-O access. [WorkOS directory and connection listings](../../server/internal/thirdparty/workos/connection.go) are separate provider evidence; losing a local link is not upstream decommissioning. [Organization setup](../../server/internal/organizations/impl.go) can also return an organization- and intent-bound [provider portal URL](../../server/internal/thirdparty/workos/portal.go). Fence new issuance. The service cannot erase a recipient’s copy; verify expiry or invalidation with WorkOS rather than inferring it from Redis logout. Preserve provider identifiers for authorized final reconciliation.

### Slack, directories, AI/device, GitHub marketplace/App

Source: [`integrations`](../../server/internal/deviceintegrations/queries.sql)

**Owner and storage:** O/Pj; `slack_apps` client/signing/bot secret fields (stored TEXT; protection must be verified at writer); `slack_directory_connections.credentials_encrypted` **C**; AI key **C+C**; device credentials **C**; `plugin_github_connections` marketplace **P/H/C+C**; `mcp_auth_client_github_apps.private_key_encrypted` **C**. Dedicated grants versus customer/shared apps require explicit ownership.

**Claude inference hook:** Claude issues the signing secret for the organization/project hook. The [resolver](../../server/internal/aiintegrations/anthropic_inference.go) opens the platform and organization ciphertext representations in `ai_integration_configs` and accepts the current secret plus unexpired previous and overlap generations. Coordinate disabling the provider-side hook with its authorized Claude owner so a blocking hook does not interrupt inference. [Local disconnect](../../server/internal/aiintegrations/queries.sql) disables and soft-deletes the config but does not clear either ciphertext. Verify local denial of every pre-lock signing generation, disposal of both stored representations including deleted configs, and provider teardown separately. Record unconfirmed provider state as unknown.

**Readers and copies:** Integration handlers, directory/device sync jobs, GitHub App signing, webhooks and provider APIs; SDK memory/runtime copies. Current Slack tools/triggers read encrypted typed auth-client headers via `server/internal/authclients/slack_app.go` (see `headers`), not proof of a live reader for legacy `slack_apps`; legacy population/protection remains unknown.

**Revocation and erasure:** Parent `deleted_at`/revoked configuration is not proof of secret erasure. Revoke authorized dedicated bot/install/grant credentials before erasure if secret-dependent; erase legacy and current representations and historical configs. **Do not delete customer Slack/GitHub apps or shared installations without ownership authorization.** Per-provider revoke APIs/failure semantics remain follow-up.

**Verify:** Per-table count of each representation across deleted configs; old webhook/bot/sync auth denied; provider revoke result tracked separately; unrelated app/install survives.

### Remote/tunneled MCP, auth-client and telemetry headers

Source: [`headers`](../../server/internal/remotemcp)

**Owner and storage:** O/Pj through server/client/destination; `remote_mcp_server_headers`, `tunneled_mcp_server_headers`, `mcp_auth_client_headers` `value` (opaque, secret-configured values may be encrypted); `otel_forwarding_configs`/`otel_destinations.headers_encrypted` **C**.

**Readers and copies:** MCP/auth proxies, telemetry forwarders, request-derived header injection and live connections.

**Revocation and erasure:** Parent soft-delete alone need not remove header rows. Treat headers as credentials irrespective of `is_secret` labeling; inspect values only in authorized eraser, never in reports. Stop forwarding, revoke owned upstream grants where applicable, erase stored headers and discard injected values.

**Verify:** Count all header rows/fields scoped through deleted parents; established proxy/forwarder cannot use old auth; no header values in verification output.

### Environment and function access secrets

Source: [`environments-functions`](../../server/internal/environments/queries.sql)

**Owner and storage:** Pj/O through environment/deployment/function; `environment_entries.value` **C when `is_secret`, otherwise P** (`server/internal/environments/shared.go` encrypts/decrypts secret entries); `is_secret` is not an erasure control; `functions_access.encryption_key` and `encryption_key_org_encrypted` **key material/C**.

**Readers and copies:** `server/internal/environments/{impl.go,queries.sql}`; function deploy/execution and access-token handling; source/toolset environment links, hosted/local runtime env, deployment versions.

**Revocation and erasure:** `DeleteEnvironment` soft-deletes parent and retains entries; `DeleteEnvironmentEntry` deletes an individual entry. Function access has `deleted_at` retaining key material (**T**). Erase secret entries and function-access copies across historical deployments; stop injected runtimes. Do not assume all non-secret-labeled values are safe.

**Verify:** Count entries through all deleted environment parents and access rows through all deployments; old function token rejected; stopped runtime not resumable with old env. Non-secret recovery config must be separately classified.

**Runner bearer secret:** Scope runtime copies by project, deployment and function. The [local runner](../../server/internal/functions/deploy_local.go) writes the secret in plaintext to per-function `deployment.json` and reads it on invocation. Stopping the process does not delete the file. Verify removal of the deployment directory and applicable retained volumes separately from SQL, without reading or printing the secret.

The [Fly runner](../../server/internal/functions/deploy_fly.go) installs the bearer as a provider app secret. A failed provider deletion can leave `reap_error` alongside `reaped_at` and return success locally. Fence and drain deployments before reconciling failed and superseded apps: [redeployment](../../server/internal/functions/queries.sql) can overwrite the old app name even when no reap error was recorded. Confirm ownership using restricted deployment records or provider metadata, not just the current SQL row. Record unverified ownership or disposal as unknown without retrieving secret values.

**Invocation and callback tokens:** The [API](../../server/internal/functions/auth.go) checks organization status and SQL key material for runner-to-API calls. In the opposite direction the Fly runner validates ten-minute invocation tokens locally using its injected secret. Fence invocation issuance and verify that old runners cannot serve traffic, including via autostart. On the local backend, fence the affected function’s loopback proxy and drain its handlers: it can reload the saved deployment and start a replacement child without consulting SQL. Verify the old deployment cannot launch a runner or accept an outstanding invocation token. A stopped process or a denied API callback is not proof of runner-side denial. Verify containment, outstanding token expiry and provider secret disposal separately.

**Bootstrap asset URL:** [GetSignedAssetURL](../../server/internal/functions/impl.go) checks runner access to the project, deployment, function and asset, then issues a ten-minute object-storage read URL. The runner can use that URL without another API check. Fence and drain issuance; verify outstanding URLs expired or the object store independently denies reads. Account for in-flight downloads separately. A [failed bootstrap download](../../functions/internal/bootstrap/prepare.go) can put the signed URL in runner stderr. Where stderr was retained, verify disposal in configured log sinks by project, deployment and function, or record retention as unknown. Expiry ends access, not log retention. Do not return raw errors, expose the URLs or rotate shared storage credentials for one tenant.

### External IAM/KMS, local wrapping and signing, workload identity

Source: [`cloud-encryption`](../../server/internal/externalcredentials/queries.sql)

**Owner and storage:** O/Pj or S; `external_credentials` → `aws_iam_credentials.external_id` (sensitive configuration), `gcp_iam_credentials` keyless configuration; `external_keys`/AWS/GCP key references **R**; `json_web_keys.public_jwk` **public R**, managed-key disable markers; `data_encryption_keys`, `data_encryption_key_wraps.wrapped_key` **C**, organization encryption config/unreadable-value ciphertext digest **H**; workload issuers/admissions authorize keyless minting.

**Readers and copies:** `server/internal/externalcredentials/impl.go`, `server/internal/orgencryption/service.go`, `server/internal/workloadpolicy/impl.go`; KMS/provider SDKs and cached unwrapped DEKs.

**Revocation and erasure:** External-credential soft-delete retains config and refuses live key dependents. JWK revoked/`kms_disabled_at` markers support retry; public keys are not private secrets. Fence tenant signing and admissions immediately. Retire owned signing keys and dedicated grants only after dependent provider revocation attempts; remove secret-only wraps only after dependent revocation. **Never delete customer IAM roles/KMS keys or shared platform keys.** Preserve decryptability of approved non-secret recovery data, not credentials.

**Verify:** Deny new exchanges/signatures; confirm owned key/grant disable separately; zero secret-only wraps and cleared DEK caches; other tenants/customer resources survive. GCP WIF resolver returns unsupported mode; schema support is not proof of deployed WIF or stored service-account JSON.

### Ingress, tunnel, node and certificate

Source: [`network`](../../server/internal/tailnetgateway/provisioner.go)

**Owner and storage:** O/Pj; ingress credentials **C+C**; `network_ingress_nodes.auth_key_encrypted` **C**; node machine/key/profile state and TLS/private/ACME certificate state **C**; tunnel `key_hash`/prefix **H**; `custom_domains.openai_apps_challenge_token` **P**, DNS routing token and certificate secret reference **R**. [Domain deletion](../../server/internal/customdomains/queries.sql) clears `dns_target_token` but leaves the OpenAI verification token on the deleted row. Count non-null verification tokens across live and deleted domains by organization; test [serving denial](../../server/internal/mcp/impl.go) separately and preserve the deployment-wide platform-host token. Customer tailnet is shared/customer-owned.

**Readers and copies:** `server/internal/networkingress/{impl.go,queries.sql}`, `server/internal/tailnetgateway/provisioner.go`; gateway/tsnet memory, hosted slots, cert secret store and upstream nodes/services.

**Revocation and erasure:** Disable ingress serving separately from deleting the ingress. For planned shutdown, use the authorized disable-only update while it is available. The [gateway’s desired-state query](../../server/internal/tailnetgateway/queries.sql) can still select enabled slots after organization disablement; stopping a host once is insufficient. For an already-disabled organization, use an authorized ingress-specific control or record containment as incomplete. Confirm old slots stay stopped across reconciliation before erasing their state. The ordinary [DeleteIngress](../../server/internal/networkingress/impl.go) endpoint requires a dashboard session; [session authentication](../../server/internal/auth/sessions/sessions.go) rejects a disabled organization. Never re-enable it to invoke Delete. Local cleanup after disablement needs a separately authorized internal path; customer authority over the tailnet does not queue local work. Record incomplete outcomes where no path is established.

Before queuing teardown, capture restricted non-secret ownership references and confirm authority over the owning tailnet. Delete soft-deletes the row and queues reconciliation; the [worker](../../server/internal/networkingress/reconcile.go) decrypts the saved management credential later. Preserve its narrowly authorized decrypt access through the immediate attempt. If the organization key is temporarily unavailable, the provider call is not attempted. Check both ciphertext copies separately and use an independently authorized provider or owner path if available; do not retain secrets for retry. Successful reconciliation [clears provider references and both credential copies](../../server/internal/networkingress/credential_queries.sql). [Workflow retries and the scheduled sweep](../../server/internal/background/network_ingress_activities.go) can resume destructive teardown later: deleted ingresses with credential copies or provider references remain candidates. Before independent provider cleanup or recovery, prevent further teardown for this ingress, drain in-flight attempts and confirm it cannot be re-enqueued. If local work cannot be stopped or ciphertext removed through an authorized path, record local cleanup as incomplete. Verify provider teardown separately; do not delete the customer’s tailnet.

**Certificate custody:** The [certificate store](../../server/internal/tailnetgateway/CERTIFICATES.md) holds TLS and ACME account keys in encrypted Postgres on Kubernetes, or in an ingress-specific state directory on filesystem-backed gateways. Stop the runtimes and verify disposal in the deployed directory or volume separately from SQL. A stopped node or zero SQL count does not prove file removal; report unknown deployment or volume retention separately.

**Verify:** Count ingress plus retired nodes/states/certs even after parent deletion; confirm no live slot/device/service and no accepted tunnel hash. Upstream confirmation distinct from local count.

**Tailscale enrollment keys:** The provisioner creates a single-use, preauthorized key before storing its ciphertext and expiry. A failed write can leave an unpublished key; renewal can replace a still-valid one. The slot does not store the provider key ID. Fence and drain issuance. Verify revocation or expiry of independently attributable current, replaced and unpublished keys with the provider or customer owner. Node and service teardown is not evidence of key revocation. Record unknowns without retaining the enrollment secret.

**Tailscale management credentials:** The [management client cache](../../server/internal/thirdparty/tailscaleapi/client.go) is keyed by client ID and secret digest, not ingress. Each cached client holds the plaintext secret and can mint another bearer after its current token expires. Before clearing linkage, confirm the cleanup credential covers the owning tailnet for each generation. A missing slot or node ID, or a not-found response under replacement credentials, is not proof of deletion. Ask the provider or customer owner to verify independently attributable resources; otherwise record the outcome as incomplete without retaining old secrets. Preserve authentication through immediate authorized teardown, then verify scoped disposal in each applicable server and worker process separately from SQL erasure and provider denial or expiry. Preserve registrations still needed by other owners.

**Tunnel agent key:** The dashboard receives the plaintext key on creation or rotation. [Agent setup](../../client/dashboard/src/pages/sources/tunneled-mcp/TunneledMcpSetupTabs.tsx) puts it in a customer-managed Kubernetes Secret or Docker environment, and the agent reuses it to reconnect. The [gateway](../../tunnel/gateway/pgkeystore.go) admits agents using the tunnel’s key hash, status and deletion state, not organization disablement or public consent. Fence new agent connections and tenant traffic separately from key rotation. An open socket alone cannot carry tunnel-bound revocation: forwarding still checks the active tunnel record and current key hash. If cleanup traffic can be isolated, preserve that record, verifier, route and any required session mapping through the immediate authorized attempt; the authorized server or worker also needs the shared [forwarding credential](../../server/internal/mcp/tunnelrouting/httpclient.go) accepted by the gateway. Preserve matching gateway authentication through the attempt; it is not a tenant key to erase. Only then retire the agent key and close the connection. Otherwise keep access closed and record upstream revocation as incomplete unless independently confirmed. Verify the retired key cannot reconnect or start another diagnostics poller. [Soft deletion](../../server/internal/tunneledmcp/queries.sql) retains the hash and prefix: check their erasure separately from gateway verifier disposal and authentication denial. Report customer-held copies separately; server cleanup cannot erase them.

**Tunnel diagnostics:** When enabled, the [agent](../../tunnel/agent/agent.go) and [gateway poller](../../tunnel/gateway/diagnostics.go) hold a control token for that agent connection. It authorizes diagnostics, not public sessions. After any immediate authorized termination that needs the route, verify the old connection and poller have ended. Withdrawing public consent or purging Redis does not close the connection. Record customer-side custody separately; do not infer erasure on the agent host.

**Anonymous tunnel sessions:** The [public gateway](../../server/internal/mcp/tunnelpublic.go) gives the client a session credential distinct from the tunnel key. The [Redis session store](../../server/internal/mcp/tunnelsessions/store.go) includes it in both a mapping key and a live-set member. The mapping holds the customer backend session ID and a gateway session reference. Active requests can extend its lifetime.

Block public traffic and drain initialization and renewal. The gateway needs consent, the Redis mapping and a live route to forward termination to the right backend session. If an isolated, authorized cleanup path exists, preserve the mapping and route only through the immediate termination attempt. Otherwise keep public access closed; do not reopen it to try a termination. [Withdrawing consent](../../server/internal/tunneledmcp/impl.go) attempts a local purge, not backend termination. Verify both Redis copies are gone without returning identifiers. Before restoring public access, verify old client sessions have expired or remain independently denied.

A backend can also create a session before the gateway rechecks consent and commits the mapping. An initialization that loses this race can leave a backend session absent from Redis. Reconcile independently attributable sessions through the authorized backend or its owner, including those without committed mappings. Proceed with local erasure and record backend termination or expiry as unknown wherever it cannot be confirmed.

### Invitation, enrollment, sharing, approval and handoff

Source: [`capabilities`](../../server/internal/sessionhandoff)

**Owner and storage:** O/Pj/U via parent; `organization_invitations.token_hash`, `workload_device_join_tokens.token_hash` **H**, `workload_device_keys` **public R**; `skill_share_links.token`, `risk_policy_approvals.token`, `session_handoff_links.token`/`blob_url` **P/capability**.

**Readers and copies:** Invitation/enrollment and device auth; skill sharing, approval and session-transfer handlers; handoff blob/object copies, URLs at recipients.

**Revocation and erasure:** Consumed/expired/revoked records are not erased capabilities (**T**). Invalidate all outstanding grants and device admissions, remove retained token/hash/URL copies, remove or invalidate handoff object access. Public device keys need loss of authorization, not a false claim of secret destruction.

**Verify:** Replay old invitation/join/share/approval/handoff fails, including consumed/replaced records and disabled-device join replay; verify handoff object removal independently of SQL pointers.

**Organization invitations:** SQL stores the invitation token hash. When email delivery is enabled, the [invitation service](../../server/internal/organizations/impl.go) sends the bearer link to the delivery provider. A pending, unexpired invitation can trigger WorkOS Magic Auth and a user upsert before the membership transaction rejects a disabled organization. Fence redemption or invalidate invitations before provider authentication and drain callbacks already in flight. Verify that a pending link causes neither a new provider authentication nor a membership; an error redirect alone proves neither. A callback already past Magic Auth can leave a WorkOS session even if acceptance fails before sign-in recording or dashboard session storage. Reconcile denial or expiry for independently attributable provider sessions; record the rest as unknown rather than revoking every session of a user shared across organizations. Verify local invalidation separately from recipient and email-provider retention.

**Handoff documents:** [Minting](../../server/internal/sessionhandoff/mint.go) writes the object before the SQL row; its name contains the bearer token. A failed mint can leave an unlinked object. [Redemption](../../server/internal/agent/queries.sql) clears the pointer before best-effort object deletion. Fence and drain minting and redemption, resolve ownership before clearing linkage, and include consumed rows with empty pointers. Count independently identified tenant objects as well as referenced objects. Report unlinked objects with unverified ownership as unknown; never output object names or URLs. Failed mint cleanup and [redemption cleanup](../../server/internal/agent/handoffs.go) log deletion errors. With a filesystem store, the error can include the token-bearing path. Check configured log sinks separately for that deployment; report aggregate evidence or unknown retention, not filenames or raw errors.

### Secret-bearing payloads rather than auth records

Source: [`evidence`](../../server/internal/risk/queries.sql)

**Owner and storage:** O/Pj/request/session; `risk_exclusions.match_value`, `risk_results.match`/`spans` potentially **P**; encrypted risk finding/execution evidence **C**; `chat_message_transcripts.ciphertext` **C**.

**Readers and copies:** Risk evaluators/reviewers, transcript readers, artifact/export pipelines; logs, object versions and workflow histories may duplicate material.

**Revocation and erasure:** Soft-deleting an owner or deleting an original key does not erase a captured secret. At lock, verify denial for captured credentials whose ownership and revocation authority are established. Control of an evidence record does not confer authority over a shared or independently owned credential: verify containment of the retiring tenant, record external denial as unverified unless confirmed through an authorized path, and do not retain the credential for retry. Identify secret-bearing evidence and its copies for redaction or erasure; record their disposition separately from denial. Audit retention is not a reason to preserve a usable secret. Exact payload discovery/coverage and approved non-secret retention remain gaps.

**Verify:** Synthetic secret injection through evidence pipelines should prove secret does not survive redaction/erasure in any store; count affected payloads without returning matches, plaintext, ciphertext or hashes. Source test is not that pipeline test.

### Non-SQL secondary copies across families

Source: [`cache-runtime`](../../server/internal/orgencryption/service.go)

**Owner and storage:** O/Pj-associated material in process caches, DEKs, provider clients, active requests/streams and local/hosted runtimes. Federation token cache is **S**, not O-owned (see `federated-provider`).

**Readers and copies:** `server/internal/orgencryption/service.go` (unwrapped DEK cache five minutes, config ten seconds); tailnet gateway and assistant processes. Retired BYOK reader caches may exist only in older deployments; current provider token cache is in `thirdparty/openrouter/federation/federation.go`.

**Revocation and erasure:** TTL expiry is not immediate erasure. Fence tenant consumers before lookup/exchange, invalidate tenant caches, cancel/drain work and stop credential-bearing tenant runtimes. Do not destroy shared workload credentials or indiscriminately stop shared services for one O. Already accepted upstream calls cannot be recalled by SQL deletion.

**Verify:** Disable across cache hits/misses and in-flight exchange; show no old-generation tenant consumer, credential rehydration or restore replay. Shared identities remain usable by other O. Process/heap/host copy coverage remains unverified.

## Secondary locations and historical sweep rules

Apply these to **every family**, not just `cache-runtime` or `evidence`:

1. **Postgres current and historical:** both encryption columns, legacy plaintext, hashes/prefixes, replaced credentials, old deployment/config versions, revoked/consumed token tombstones, credential links and rows beneath soft-deleted parents. Do not use ordinary list endpoints or `deleted IS FALSE` as inventory bounds. SQL deletion also does not prove removal from WAL, replicas, snapshots or PITR.
2. **Read replicas, backups and restore:** database replicas/WAL/PITR, managed analytics backups, exports and backup key-recovery windows. Locations, retention, encryption scope and restore procedure are **unknown deployment facts**. Restore must replay fences and erasure before admitting traffic.
3. **Redis and process memory:** dashboard sessions/issuance markers, resolved provider keys, unwrapped DEKs/config, upstream access/refresh client state and cache replicas. Cache TTLs are evidence of possible survival, not a guarantee that only that TTL applies.
4. **Runtime injection:** assistant/function/ingress runners, container environment and mounted secrets, deployment secrets/config history, live proxy/model calls, streams and local development equivalents. Stop admission and old generations before clearing storage; inspect host/orchestrator copies without dumping env.
5. **Payload copies:** risk evidence, chat/transcripts/session-transfer blobs, function artifacts, object versions/soft-delete, attachments, telemetry/logs/traces, customer telemetry destinations, workflow/activity inputs/history, retry queues, outboxes, dead letters, support exports and crash dumps. These are possible secret locations, **not confirmed secret populations**. Index all sinks and their owners; secret content cannot be excluded simply because the store is called audit/analytics.
6. **External and recipient copies:** upstream issued grants/keys, customer-owned credentials outside our custody, browser/client token storage and recipient capability URLs. We can revoke authorized grants and eliminate our copies; cannot promise deletion of customer-owned originals or recall a request already accepted upstream. Verify provider status without printing tokens.

### Copies that survive a primary-session or key sweep

#### Outbound client_credentials tokens

**Where it lives:** The [gateway](../../server/internal/gateway/security.go) reuses plaintext access tokens cached in Redis by project, client, secret hash, token URL and scopes. The [remote-session minter](../../server/internal/remotesessions/clientcredentials/cache.go) separately caches encrypted tokens under a digest of organization, registration, credential configuration and resource.

**Cleanup and verification:** Fence minting and reuse, drain writers, and resolve tenant linkage across old configurations before deleting it. Rotation changes the cache key; absence under the current key is insufficient. Verify both caches separately from SQL absence and provider denial. Report unowned or unresolvable entries without flushing shared Redis.

#### Pending risk decisions

**Where it lives:** Recipient-held [acknowledgement](../../server/internal/risk/policy_ack_token.go) and [bypass-request](../../server/internal/risk/policy_bypass_token.go) links in the current format each have a distinct organization- and project-bound Redis record. Unexpired legacy bypass links instead carry encrypted claims inline; preview and redemption can read them without Redis. Neither requires a SQL approval token to exist.

**Cleanup and verification:** Fence issuance and redemption. Verify scoped removal from both caches and denial of outstanding links independently of SQL approval cleanup. For legacy links, verify expiry or tenant-scoped denial at both preview and redemption. Cache deletion cannot erase a recipient copy; preserve shared cryptographic keys. Report counts, not links or cached payloads.

#### CLI enrollment

**Where it lives:** [CLI authorization](../../server/internal/cliauth/impl.go) issues a recipient-held code backed by a five-minute Redis record bound to organization, project and user. Redemption can create a platform API key without the dashboard session that authorized enrollment.

**Cleanup and verification:** Fence both issuance and redemption, drain in-flight key writes, then count retained SQL keys. Separately verify scoped cache removal and that a pending code cannot issue a key. Never return codes.

#### Assistant MCP OAuth callback

**Where it lives:** The [assistant authorization handler](../../server/internal/assistants/mcp_auth_handler.go) sends signed browser state valid for 15 minutes. It carries an encrypted PKCE verifier and, for confidential clients, encrypted client-secret material scoped to the organization, project and assistant. The callback decrypts the state for provider exchange without rereading the SQL secret.

**Assistant-managed dynamic registration:** The [authorization handler](../../server/internal/assistants/mcp_auth_handler.go) can create a provider client before validating and encrypting its response and publishing under the SQL claim. Fence and drain authorization initiation, registration and publication. A failed write or lost claim can leave a provider registration without a completed local row. Reconcile provider records independently; retire only registrations attributable to this assistant and tenant. Record unverified ownership or disposal as unknown.

**Cleanup and verification:** Fence callbacks before provider exchange and drain in-flight requests before revoking grants or erasing credentials. Verify a pending callback cannot exchange a code, not just that it cannot enqueue an assistant event. Track outstanding browser state until expiry separately from SQL erasure; preserve shared signing material. A successful assistant exchange reads the provider response without storing or revoking the issued tokens. Neither callback completion nor status-event delivery proves denial. Reconcile completed exchanges with independently attributable provider evidence; verify denial or expiry separately from local erasure, or record the provider outcome as unknown. Do not retain token responses for retry.

**Runner and chat copies:** The [MCP actor](../../agents/runner/src/mcp_actor.rs) caches the authorization URL and queues it in a notice for model input; [tool search](../../agents/runner/src/tools/tool_search.rs) can also return it in a structured result. The signed state can therefore enter captured history without anyone opening the link. After fencing initiation, drain or discard affected actor state, notices and tool results. Apply the [chat row and object checks](#signed-attachment-urls) to original and compacted generations, including attributable objects without row pointers. Verify disposal independently of callback denial or expiry; report only scoped counts or unknowns.

**Inference provider copies:** When the [runner](../../agents/runner/src/runtime.rs) submits a notice as user content, the [completion proxy](../../server/internal/chat/impl.go) can forward the authorization URL through OpenRouter to the routed inference provider, even with local capture off. Drain affected completions. Use authorized request metadata, not prompt bodies or URLs, to establish applicable provider retention or disposal; record it as unknown if it cannot be verified.

**Provider error telemetry:** The [handler](../../server/internal/assistants/mcp_auth_handler.go) can include a registration error body in detailed logs and span status. Callback logs can include a token-exchange response body when it lacks a structured OAuth error. Credential content and deployed retention are not established by those writes. Use authorized tenant and assistant linkage to verify disposal or record unknown retention in configured logs and sampled trace sinks; do not return bodies or span attributes.

#### Tenant support login

**Where it lives:** The [one-minute support handoff](../../server/internal/supporthandoff/supporthandoff.go) is a recipient-held URL backed by a digest-keyed, organization-bound grant. [Redemption and callback](../../server/internal/auth/impl.go) set a browser binding cookie, store its nonce-keyed Redis counterpart, and separately store the ten-minute organization-bound intent before issuing a support session. If the intent write fails, the callback cannot authorize support access, but the cookie and Redis binding can remain. After writers drain, resolve the nonce-to-organization link before deleting the intent. Verify scoped disposal or expiry of all three copies; if a binding cannot be attributed, record its disposal as unknown until expiry rather than clearing shared login state.

**Cleanup and verification:** Fence handoff issuance, redemption and callback for the target organization before provider code exchange. Drain or cancel work already admitted at each stage before the final sweep and recovery check: consuming a handoff or intent does not mean its successor cannot still be written. Verify that provider exchange is prevented separately from verifying that no tenant session is issued. Verify unused links, pending logins and existing [support command sessions](../../server/internal/auth/sessions/support_command.go) cannot authorize the disabled organization. Before re-enabling access, verify that pre-lock handoffs, pending logins and issued support sessions have been invalidated for this organization or have expired. Denial based only on the [current disabled state](../../server/internal/auth/sessions/sessions.go) is insufficient: the old credentials must remain unusable after recovery. Verify disposal of tenant-bound issuance and session records separately; preserve unrelated staff sessions and shared WorkOS state.

After callbacks drain and before deleting the [cached support session](../../server/internal/auth/impl.go), resolve its restricted link from the support target to the WorkOS session for the immediate ownership check and any authorized provider action. Do not log that link or retain it for retry. Invalidate tenant support sessions and their issuance markers locally regardless of the provider outcome. Do not use ordinary [dashboard logout](../../server/internal/auth/sessions/sessions.go): it attempts to revoke the cached WorkOS session as well. Reconcile completed provider exchanges even when the callback stored no tenant session. The provider sign-in organization need not be the support target. Check for cross-organization use and revoke only provider sessions independently attributable to the target; otherwise preserve shared staff state and record the provider outcome as unknown.

Where the [directory-role command](../../server/cmd/directory-roles/main.go) was used, its process environment holds a separate operator-side copy of the bearer for that support session and organization. Verify affected commands have ended; record disposal of the operator-held copy separately from Redis erasure or bearer denial. Do not collect environment contents.

#### Recipient-held chat tokens

**Where it lives:** The [chat-session service](../../server/internal/chatsessions/impl.go) issues an organization- and project-scoped bearer JWT. Dashboard-issued tokens include the parent dashboard session ID; API-key-issued tokens do not. The recipient holds the JWT independently of the parent session.

**Cleanup and verification:** Fence chat-token issuance. [Chat authentication](../../server/internal/auth/chatsessions/manager.go) checks token revocation and, for dashboard-derived tokens, the user’s session epoch rather than the live parent session. Before restoring access, verify old tokens of both kinds have expired or remain independently denied. Preserve required denial markers and other tenants’ state. Clearing the dashboard session neither revokes the chat token nor erases its recipient-held copy.

#### Shared denial and staff state

**Where it lives:** The [user-wide session epoch](../../server/internal/auth/sessions/sessions.go) is a Redis cutoff (400-day TTL), not an organization-owned token. [Admin MCP browser challenges](../../server/internal/adminmcp/oauth_authorize.go) hold staff-session hash, state, PKCE, browser proof and CSRF data for ten minutes before any SQL grant.

**Cleanup and verification:** Preserve the cutoff: a missing epoch removes that denial check. Test continued denial of old dashboard and derived chat tokens. Preserve staff challenges during single-tenant cleanup; fence access to the disabled tenant instead.

#### Signed attachment URLs

**Where it lives:** The [assets service](../../server/internal/assets/signed_url.go) and [assistant attachment delivery](../../server/internal/assistants/turn_attachments.go) issue stateless signed URLs scoped to asset and project. Recipients and runtimes hold bearer copies; there is no per-token row. When delivery cannot fully inline an attachment, it can add the signed URL as prompt text. The [runner](../../agents/runner/src/runtime.rs) submits that text as user content. The [completion proxy](../../server/internal/chat/impl.go) can route it through OpenRouter to the inference provider even when local capture is off. Drain affected completions and use authorized request metadata to verify provider retention or disposal, or mark it unknown. Neither local erasure nor URL expiry or denial establishes provider disposal; do not retrieve prompts or URLs. When completion capture is enabled, the [chat writer](../../server/internal/chat/message_store.go) can retain it in `chat_messages` and in a backing JSON object.

[Runner compaction](../../agents/runner/src/compaction.rs) can preserve recent user text. Its [persistence endpoint](../../server/internal/assistants/compaction_persist.go) writes a new transcript generation independently of completion capture. Fence and drain URL issuance, completion capture and compaction persistence before the final sweep. Verify disposal across original and compacted generations before restoring retained chat history. The [capture writer](../../server/internal/chat/message_store.go) uploads message JSON before inserting its SQL row. A failed insert can leave an object with no row pointing to it. For each affected project and chat generation, verify row disposal and independently inventory its object-storage scope, including uploads with no message row. Verify disposal of objects whose ownership is established; record unresolved ownership or coverage as unknown. Expiry, serving denial and runner shutdown do not erase captured text. Report aggregate counts and unknowns, not object names, URLs or contents.

**Cleanup and verification:** The [lookup](../../server/internal/assets/queries.sql) rejects disabled organizations. Disablement suspends access; it does not revoke the URL. The [re-enable test](../../server/internal/assets/signedchatattachment_test.go) demonstrates that the same unexpired URL works again. Verify denial both during disable and after recovery. Do not rotate the shared signing secret or claim to erase recipients’ URLs.

#### Device integration probes and syncs

**Where it lives:** The [Jamf](../../server/internal/deviceintegrations/providers/jamf/jamf.go) and [Intune](../../server/internal/deviceintegrations/providers/intune/intune.go) inventory sources and the [Vanta](../../server/internal/deviceintegrations/providers/vanta/vanta.go) evidence sink cache provider-issued bearer tokens on the instance used by an API probe or worker run.

**Cleanup and verification:** Scope each run through its organization and provider configuration. Block new probes, inventory pulls and evidence pushes; drain in-flight runs before erasing their stored credentials. Verify the old runs ended, the SQL copies were removed, and the provider tokens were denied or expired as separate outcomes. Stopping a schedule does not establish any of the three.

#### Managed signing keys before database publication

**Where it lives:** The [managed-key provisioner](../../server/internal/identityproviderconnections/provisioner.go), also used by the [EMA issuer](../../server/internal/identityproviderconnections/emaissuer.go), creates a KMS key and grants signer access before committing its SQL mappings. Failed publication triggers best-effort cleanup; an uncertain commit can leave both provider resources in place.

**Cleanup and verification:** Fence and drain provisioning and rotation. Reconcile uncertain commits and independently attributable unpublished keys through authorized provider records, not only historical JWK rows. Verify key-version disablement and dedicated signer-grant removal separately. Report unverified ownership or provider state as unknown; do not retire an unattributed key.

#### Okta management tokens

**Where it lives:** The [Okta client factory](../../server/internal/thirdparty/okta/factory.go) is process-local. The [identity-provider API](../../server/internal/identityproviderconnections/impl.go) and [application-sync worker](../../server/internal/background/activities.go) use separate factories whose clients cache minted access tokens.

**Cleanup and verification:** Resolve the organization-linked connection, remote-session client and credential generation before removing SQL linkage. Fence and drain verification and sync without calling Revoke. The [local provisioner](../../server/internal/identityproviderconnections/provisioner.go) clears the Basic client secret or revokes the managed JWKs and attempts key retirement; it does not revoke the Okta registration or its tokens. Perform any immediate authorized provider action needing those credentials before local Revoke. For active and parked JWKs, local revocation commits before best-effort KMS retirement. Preserve the non-deleted backing-key mappings and live platform cleanup credential until retirement is checked. Verify KMS key-version disablement and removal of the dedicated signer grant separately: a lookup or KMS failure can be logged without failing local Revoke. Include previously revoked and soft-deleted Okta key generations: repeating connection Revoke selects only live JWKs, and the [internal-issuer KMS retry path](../../server/internal/identityproviderconnections/emaissuer.go) does not cover connection keys. Reconcile historical versions and dedicated grants through separately authorized checks; otherwise record each unverified effect as incomplete. Do not remove the shared platform credential. Verify cached tokens are gone from both API and worker processes: forgetting a client in one does not evict it from the other. Check provider denial or expiry separately.

#### GitHub installation tokens

**Where it lives:** The [GitHub client](../../server/internal/thirdparty/github/client.go) caches plaintext installation-wide and repository-scoped bearer tokens by installation and repository, not organization. [Marketplace clients](../../server/internal/marketplace/db_resolver.go) receive token copies.

**Cleanup and verification:** Fence minting and resolution, drain consumers, and establish installation/repository sharing before invalidation. Verify local cache disposal and provider denial independently; removing an app key does not recall issued tokens.

**Codex installer telemetry key:** The [download handler](../../server/internal/plugins/impl.go) persists a separate project-scoped hooks key before returning the installer. The [generator](../../server/internal/plugins/generate.go) embeds it in the script and, when configuring Codex telemetry, writes it into OTLP exporter authentication headers. Apply the [API-key revocation checks](#platformapiagent-pluginhooks-and-assistant-issued-keys) to download-issued keys. Verify denial independently of the marketplace URL and track disposal of script and client configuration copies separately.

**Marketplace proxy URL:** This bearer authorizes access through Speakeasy; it is not a GitHub installation token. The [downloadable install script](../../server/internal/plugins/generate.go) embeds the URL and registers it with Codex. [Agent policy](../../server/internal/agent/impl.go) also delivers it. Account for downloaded scripts, client marketplace registrations and device-cached policy even if a device stops polling. If Codex is missing, the installer prints a manual command containing the URL. Terminal transcripts or deployment job logs can retain that output even if no client registration was created. The [Claude Code settings dialog](../../client/dashboard/src/components/claude-code-settings-install.tsx) also embeds the URL in configuration that admins can distribute through the Claude admin console, MDM or system `managed-settings.json`. Have the authorized owner remove or replace the old policy entry and verify downstream copies separately. Record disposal or unknown custody for managed settings and captured output independently of proxy denial, without collecting URLs or log contents. Block URL issuance and delivery for the affected connection and drain in-flight work before erasure.

The [proxy resolver](../../server/internal/marketplace/db_resolver.go) checks organization disablement and looks up the token by hash, falling back to legacy plaintext when the hash is absent. Before removing project linkage, [select owned connections through the project](../../server/internal/plugins/queries.sql): join `plugin_github_connections.project_id` to `projects.id` and match `projects.organization_id`. Include legacy connections whose own `organization_id` is null. Clear and verify absence of `marketplace_token`, `marketplace_token_hash`, `marketplace_token_encrypted` and `marketplace_token_org_encrypted` for that entire set. Verify that pre-lock URLs remain denied after recovery independently of GitHub installation revocation. Record recipient disposal or unknown custody separately; local erasure does not remove downloaded scripts or cached policy. Do not collect URLs.

#### Cloud tokens and managed wrapping keys

**Where it lives:** [GCP token sources](../../server/internal/thirdparty/gcp/gcpauth/resolver.go) supply ambient or impersonated access tokens to provider clients. `managed_encryption_keys` tracks managed wrapping keys separately from signing keys.

**Cleanup and verification:** Stop tenant consumers and reminting without destroying shared platform or customer identities. For an owned, unused key, [verify KMS disable and platform-grant removal](../../server/internal/orgencryption/health.go) separately: the database marker may be absent after partial external success. Preserve keys needed for authorized non-secret recovery.

#### Assistant runtime bootstrap

**Where it lives:** The [local Kit runtime](../../server/internal/assistants/runtime_kit_local.go) stores its gateway credential in a named HOME volume; stopping the container retains it. The [GKE bootstrap Secret](../../server/internal/assistants/runtime_kit_gke.go) contains a gateway credential and TLS private key and can survive a stopped generation.

**Cleanup and verification:** Resolve assistant, runtime lineage and retained generations before removing SQL links. Fence and drain cold provisioning and restores before verifying bootstrap Secret disposal. A [failed first start](../../server/internal/assistants/runtime_kit_gke_backend.go) can create the Secret without ever starting a pod or persisting its UID. Before removing lineage, reconcile incomplete first starts against provider metadata as well. An [interrupted restore](../../server/internal/assistants/runtime_kit_gke_backend_checkpoint.go) can leave either the new Secret or its predecessor outside current metadata. Reconcile Secrets from interrupted and superseded restores against independent lineage evidence. Verify disposal of attributable Secrets by metadata without retrieving their contents; record uncertain ownership or retention as unknown. Verify owned volume disposal separately from runtime denial. Rebuild with fresh credentials; never recover by reusing an old credential-bearing bootstrap.

**GKE checkpoints:** [GKE bootstrap](../../server/internal/assistants/runtime_kit_gke.go) copies the gateway token onto the writable root filesystem. Where [managed checkpointing](../../server/internal/assistants/runtime_kit_gke_backend.go) is enabled, stopping the runtime can preserve that file in a provider snapshot. Replacing it on restore does not change the source snapshot. Inventory the root filesystem and checkpoints by assistant, runtime lineage and checkpoint generation. Before removing linkage, preserve restricted source-pod and trigger names and UIDs: an [interrupted checkpoint](../../server/internal/assistants/runtime_kit_gke_backend_checkpoint.go) can leave a provider snapshot before its UID is saved. Fence new checkpoint requests. Drain or authoritatively cancel admitted and retryable checkpoint operations, including shutdown-generated Stops that have not yet created a provider trigger. Then confirm outstanding [provider triggers](../../server/internal/assistants/runtime_kit_gke_managed_snapshots.go) completed or were authoritatively canceled before the final snapshot inventory. A pending trigger can create a snapshot after an empty sweep; record retention as unknown if its outcome cannot be established. Reconcile provider snapshots against the preserved evidence, including interrupted attempts. An empty list of recorded UIDs is not proof of disposal. Verify disposal of attributable snapshots independently of Secret deletion and runtime denial; leave uncertain ownership or retention marked unknown.

**Kit workload assertion:** Configured Kit uses the projected assertion, not the turn bearer, for [inference and Project Gateway exchanges](../../server/internal/assistants/runtime_kit_local_bootstrap.go). The [GKE sidecar](../../server/internal/assistants/runtime_kit_gke.go) refreshes the assertion in a memory-backed volume outside the checkpointed root filesystem; [local Kit](../../server/internal/assistants/runtime_kit_local_docker.go) mounts a host assertion directory. Fence refresh and exchange for the affected assistant and runtime generation. Verify withdrawal of the generation-owned admission. The [workload revoker](../../server/internal/assistants/runtime_kit_workload.go) removes the agent assignment only if no live admission at either policy tier still references its organization, issuer, match kind and subject. Preserve shared assignments and issuers; independently verify the retired runtime cannot exchange an assertion. Mark revocation incomplete if denial cannot be established. Verify disposal of the old projection (including the local host copy) and denial or expiry of already-issued service tokens separately.

**Local Kit recovery:** Project a fresh assertion for a **new subject**; verify the retired subject remains unadmitted before restoring access. [Provisioning](../../server/internal/assistants/runtime_kit_workload.go) rejects previously admitted subjects even after issuer recreation. Dispose of assertion copies, not the non-secret admission and issuer history that prevents reuse.

#### Telemetry staging and replay

**Where it lives:** [ClickHouse staging and final logs](../../server/clickhouse/schema.sql) both hold bodies and attributes. [Promotion](../../server/internal/background/activities/promote_staged_telemetry.go) can copy staged payloads into final logs. These are confirmed stores, not confirmed credential contents.

**Cleanup and verification:** Fence ingestion and drain promotion across all owned projects, including deleted ones. Verify staged, final and downstream copies independently without returning raw payloads. The two-day staging and 90-day final TTLs are not evidence of immediate erasure.

#### Dashboard sessions

**Where it lives:** The [challenge logger](../../server/internal/authz/challenge_logger.go) publishes the session ID in an organization-scoped event. Its serialized body in [`publish_outbox.message`](../../server/internal/outbox/queries.sql) and its Pub/Sub delivery precede the [writer](../../server/internal/authz/challenge_writer.go) and [ClickHouse `authz_challenges.session_id`](../../server/clickhouse/schema.sql) (90-day table TTL). Independently, [deployment creation](../../server/internal/deployments/impl.go) writes the authenticated session ID, organization and project to the current span. If tracing is enabled and sampled, that copy can be exported to configured trace sinks.

**Cleanup and verification:** After session revocation, fence publication of that credential, settle retries and in-flight moves to [`publish_outbox_dead_letters.message`](../../server/internal/background/activities/queries.sql). Permanent failures retain the message and organization ID without an organization foreign key. Count live outbox, dead letters and ClickHouse separately by organization; neither organization deletion nor age-based GC proves erasure. A zero sink count before redelivery is not final; report unverified broker retention separately. Where deployment tracing was enabled, account for pending export and verify scoped disposal at each configured sink independently of challenge-store counts. Report unknown sink retention without emitting span attributes or identifiers.

#### Inbound OAuth (MCP sign-in)

**Where it lives:** Before consent, a ten-minute [`AuthnChallengeState`](../../server/internal/mcp/authnchallenge.go) cache record holds endpoint and browser state, sometimes without a subject; federation adds organization binding, nonce and upstream PKCE verifier. Consent then caches a separate short-lived authorization grant in Redis before a SQL session exists. The [token endpoint](../../server/internal/mcp/authnchallenge_token.go) consumes it. After SQL refresh rotation commits, Redis can hold encrypted successor access and refresh tokens until access-token expiry or the replay grace period, whichever is later.

**Cleanup and verification:** Scope pending challenges by endpoint or federation ownership. Fence callback and consent; verify scoped removal and that a pending flow cannot issue a grant. Before deleting SQL linkage, scope grants by subject and endpoint across ordinary, gateway, catalog and agent grant namespaces, and replay entries by associated session, not shared issuer alone. Redis grant keys contain the authorization code; report counts, never raw keys. Fence and drain consent and rotation writers; verify both scoped cache removal and denial of code exchange/replay. Preserve other tenants' grants.

**Issuance policy and liveness:** The [gateway authorization reader](../../server/internal/mcp/toolselection.go) retains the token identifier (JTI) and a credential reference in a five-minute Redis policy cache. Each gateway process also caches the session’s liveness verdict by issuer and JTI for five seconds. These are neither denial markers nor refresh-token replay entries. Resolve tenant linkage before deleting SQL rows. Verify scoped removal or expiry in both stores separately from bearer denial. Keep the denial marker or an independent tenant fence in force until stale positive verdicts can no longer admit a request.

#### Platform MCP browser consent

**Where it lives:** The [authorization flow](../../server/internal/platformmcp/oauthhttp.go) caches a ten-minute challenge with browser authorization state, CSRF token and PKCE challenge. Callback, workspace selection and consent use it before a SQL grant exists; the organization may initially be unset.

**Cleanup and verification:** Invalidate challenges bound to the disabled organization. For unbound challenges, enforce the fence at selection and consent: verify pending consent cannot mint a grant for the disabled workspace but still works for an eligible one.

#### WorkOS sign-ins

**Where it lives:** [Sign-in queries](../../server/internal/signins/queries.sql) retain `sign_ins.workos_session_id` on revoked rows and can create a sign-out tombstone before a sign-in exists. This is a restricted provider reference, not a bearer token.

**Cleanup and verification:** Check whether another organization uses the session before provider logout. Fence and drain in-flight exchanges before clearing the reference; otherwise an exchange can miss the sign-out marker. Include revoked rows in the final scoped count.

#### Cross-host dashboard transfers

**Where it lives:** A [one-time transfer](../../server/internal/auth/sessions/transfer.go) has a browser-held code and a separate digest-keyed cache record (60 seconds) with active organization and WorkOS session reference. Redemption can mint a destination session.

**Cleanup and verification:** Clearing the source session does not remove pending transfers. Invalidate the organization's records and verify a pending transfer cannot mint a session after disable, while another organization's transfer still works.

#### Slack directory authorization

**Where it lives:** Before a connection exists, [authorization](../../server/internal/slackdirectoryconnections/impl.go) caches organization, user and dashboard session ID in Redis for ten minutes. The callback consumes the state and checks its session binding before exchanging the code.

**Cleanup and verification:** Block new authorization starts and callbacks for the retiring organization, including first installs with no connection ID. Drain admitted starts before sweeping Redis state. The shared `slack-directory-oauth:` key prefix identifies the flow, not the tenant. Select entries by exact `OrganizationID` in the decoded value, including entries with no connection ID. Remove only matches and verify zero live matches. Leave unrelated or unattributable entries untouched; report unresolved coverage without logging cached values or dashboard session IDs. Wait for admitted callbacks to finish the exchange and local write or failure before the final grant inventory: a consumed Redis record does not mean the exchange has finished. For each affected connection, also block scheduled and queued directory sync and [notification and routing token renewals](../../server/internal/slackdirectoryconnections/messaging.go). The shared refresh lock serializes calls but does not prevent the next one. Drain admitted work through its local write or failure before inventorying grants; leave other organizations’ routing intact. Slack can issue credentials before callback workspace validation or commit, and the [sync worker](../../server/internal/slackdirectoryconnections/sync.go) can receive rotated tokens before its generation-guarded update. An absent or stale local bundle is not a provider inventory. Reconcile independently attributable grants and rotations even if publication failed. If denial or expiry cannot be established, mark upstream revocation incomplete; do not retain response tokens for retry or revoke the shared app. Verify scoped removal separately from session denial; a pending callback must not create or replace the disabled organization's grant. Do not use Disconnect as the fence: it advances the generation and [clears the encrypted bundle](../../server/internal/slackdirectoryconnections/queries.sql) without revoking the Slack grant. Attempt any authorized upstream revocation needing that bundle first, record its outcome, then disconnect locally. Preserve shared app credentials.

#### Connection recovery

**Where it lives:** A recipient-held [recovery link](../../server/internal/mcp/connection_recovery.go) points to a 15-minute cache record bound to user, organization, project and client. Redemption consumes the record and creates a second, server-held login record for completion.

**Cleanup and verification:** Cross-host recovery also caches ten-minute bind, confirm and confirmed records with browser-binding material and an authorization URL; the browser holds a binding cookie. Resolve these through the parent login before deleting it, fence and drain hop handlers, then verify the hop records are gone separately from denial. Remove both recovery stages for the disabled organization's projects. Verify an unused link cannot start login and an in-progress recovery cannot complete, without invalidating other organizations' links.

#### Provider client registration

**Where it lives:** The [registration proxy](../../server/internal/remotesessions/proxyregister.go) creates an external OAuth client and returns its registration, including any secret, to the [dashboard](../../client/dashboard/src/lib/proxyRegisterUpstreamClient.ts). Saving the client locally is a separate request. The provider registration and browser copy can therefore exist without a database row.

**Cleanup and verification:** Fence and drain external registration as well as local client creation. Reconcile provider registrations by confirmed owner, not SQL count; report unmatched or unobservable registrations as unknown. Do not revoke shared registrations or claim to erase a browser copy.

#### Binding refresh

**Where it lives:** Before an OAuth challenge exists, a ten-minute [Redis attachment-refresh attempt](../../server/internal/remotesessions/bindingrefresh.go) records organization, project, principal and subject. The popup claims it, the callback records the grant generation, and completion consumes it to attach the grant.

**Cleanup and verification:** Fence and drain issuance, popup authorization and attachment completion. Verify scoped cache removal separately from SQL cleanup; an unused attempt must not start and an in-progress attempt must not attach a grant after disable.

#### Outbound OAuth (Authorization Servers)

**Where it lives:** Before any SQL session exists, [remote login](../../server/internal/remotesessions/challenge.go) caches project-bound state in Redis for ten minutes. The callback uses its PKCE verifier for token exchange.

**Cleanup and verification:** Invalidate state for the disabled organization's projects. Verify a pending callback cannot exchange a token or create a session after disable; callbacks for other organizations remain unaffected.

#### Transcript evidence

**Where it lives:** The optional [transcript shadow writer](../../server/internal/chat/transcriptstore/queries.sql) reads plaintext message fields from `chat_messages` and inserts or updates both ciphertext and `chat_message_transcripts.source_hash`. This unkeyed digest can confirm guessed content after key destruction.

**Cleanup and verification:** Fence and drain shadow writers for the affected projects. Check current and historical rows for non-null digests separately from ciphertext. Inspect the plaintext source for credential-bearing content under the applicable content policy; deleting the shadow does not clear the source. Return counts, not content or digest values.

#### Device keys

**Where it lives:** [`GetWorkloadDeviceKey`](../../server/internal/workloadidentity/queries.sql) reads `workload_device_keys.public_jwk` and `thumbprint` to verify device assertions scoped by organization, issuer and subject. Both are public references, not private keys. The [workload assertion exchange](../../server/internal/mcp/authnchallenge_workloadgrant_deviceagent.go) also returns a distinct [15-minute bearer token](../../server/internal/auth/deviceagenttoken/deviceagenttoken.go) bound to the organization and workload principal. It remains with the caller. The [assertion verifier](../../server/internal/usersessions/assertion/workload/verifier.go) separately reserves a digest-keyed Redis replay reference scoped to the organization’s authorization server, issuer, subject and assertion identifier. Where reuse is prohibited, preserve that hold through assertion expiry plus clock skew unless the assertion is independently denied. Before restoring exchange access, verify scoped expiry or disposal without flushing shared Redis.

**Cleanup and verification:** Fence new exchanges and test the old bearer separately from the join token and device registration. The reader checks current organization state, workload admission and agent assignment; denial while disabled can lapse after re-enable. Before restoring access, establish expiry or independent tenant-scoped denial. Do not rotate the shared signer, invalidate other organizations’ registrations or claim to erase caller-held tokens.

For a later authorized database verifier, return aggregate counts/booleans only, with explicit organization scope derived from all parent rows. Count each plaintext/hash/ciphertext column independently and count every representation retained in tombstones. A NULL tenant foreign key, ownership ambiguity, failed provider check or unenumerated external copy is **unknown**, not zero. Never return `SELECT *`, token suffixes, secret hashes, encrypted values, signed URLs or raw JSON evidence.

## Secret-dependent ordering

1. **Establish ownership and fence.** Bind cleanup to this specific disablement. Block tenant authentication, minting, refresh, provisioning, credential writes, ingress and scheduled work. Preserve the narrowly authorized revoker’s dependencies. Capture non-secret owner/resource identifiers and cleanup outcomes. A disabled organization must not be recreated by WorkOS sync, login, cache miss or queued worker. Keep internal lifecycle audit writable without customer publication.
2. **Quiesce consumers.** Drain/cancel requests and streams, stop tenant workloads while preserving any tunnel required solely for authorized revocation, prevent worker side effects and invalidate caches. Database erasure alone is not this barrier. Fence federated inference before requesting or reusing shared access tokens; stop keyless admissions as well as static keys. BYOK/organization-key provisioning readers no longer exist in current source; quiesce older deployments rather than assuming their removal is already deployed.
3. **Use necessary secrets only for immediate authorized revocation.** Keep both the remote OAuth client and issuer rows addressable until the attempt: the [revocation target lookup](../../server/internal/remotesessions/queries.sql) accepts soft-deleted rows but requires both to resolve the provider endpoint and routing. Fence [remote refresh](../../server/internal/remotesessions/refreshservice.go) and drain admitted rotations, including work that outlives its caller, before taking the final revocation inventory. The provider can issue replacement tokens before the conditional SQL update; if publication fails, saved ciphertext does not account for them. Verify denial using independently attributable provider evidence or record it as incomplete, without keeping token responses for retry. Block new provider exchanges and drain admitted [callbacks](../../server/internal/remotesessions/challenge.go) through their immediate [unstored-grant revocation attempts](../../server/internal/remotesessions/upstreamrevoke.go). An exchange can issue tokens before a session row commits. Keep the issuing client, issuer, authentication and route available through those attempts. An empty SQL inventory does not prove upstream denial: reconcile uncertain outcomes with independently attributable provider evidence or record revocation as incomplete, without retaining tokens for retry. Fence and drain client edits and rotation. Coordinate issuer edits and metadata refreshes through the callback and revocation drain without disabling shared issuers: the revoker reads the current endpoint. Before sending credentials, verify the endpoint and route are authorized for the provider that issued the grant. A replacement endpoint’s acknowledgement is not proof. If attribution is uncertain, use an independently authorized provider path or mark revocation incomplete. A live client row can now identify a different registration: [edits](../../server/internal/remotesessions/clienthandlers.go) snapshot the issuing authentication configuration, whereas [rotation](../../server/internal/remotesessions/rotation.go) can replace it before detached revocation. Use the configuration that actually obtained the grant for the immediate attempt. If unavailable, mark upstream revocation incomplete unless provider denial is independently established; do not retain old secrets for retries. Defer hard deletion. A missing target skips the provider request; record upstream revocation as incomplete. Remote OAuth also needs the token, client authentication, decrypt access and, for a bound issuer, its [persisted tunnel route](../../server/internal/remotesessions/upstreamrevoke.go). For `private_key_jwt`, preserve the active JWK and the [revoker’s narrowly scoped GCP KMS signing access](../../server/internal/remotesessions/clientassertion.go) to create a fresh assertion. Record the provider outcome before retiring owned signing dependencies. Keep tenant traffic blocked while attempting revocation through the bound route; there is no direct fallback. Record the outcome before tearing down the route. An unavailable route is not successful revocation. Integration/provider grants may need current token/private key; Tailscale dedicated-node/service teardown needs ingress credentials and stopped slots. WorkOS session logout needs the session identifier and shared service control credential. Current OpenRouter disable is local policy enforcement for federated inference, not upstream dedicated-key revocation. Legacy dedicated-key cleanup needs a separately authorized provider control path and ownership-confirmed identifiers; the current management-read token is not write authority. Never retain legacy tenant secrets just to make a later cleanup convenient. Do not erase these dependencies first and then claim upstream completion.
4. **Dispose of accessible credential material promptly after authorized revocation attempts.** Record the actual lock without waiting for historical or secondary copies to be erased or backups to expire. Track outstanding disposal and backup expiry separately from Day 120 deletion in active systems. Destroy secret-only encryption material only after dependent operations. Revocation failure is an explicit incomplete outcome, **not permission to retain customer secrets through recovery**. Keep non-secret completion/error metadata; never include token-bearing provider responses in logs. Shared control credentials and customer infrastructure survive.
5. **Recover only non-secret configuration/content permitted by policy.** Serialize re-enable with cleanup for the same disablement: the [staff enable operation](../../server/internal/admin/queries.sql) clears the disabled flag, which is not evidence that cleanup has stopped. Drain or cancel destructive work before admitting fresh credentials, and prevent stale retries from acting on replacement grants. An unknown provider outcome may remain recorded after destructive work stops. Require fresh credentials, new sessions and reconnection. Keep attachment access fenced until every pre-disable signed URL has expired, unless an independent tenant-scoped cutoff rejects those URLs. Re-enabling the organization alone does neither. Disabling an organization also suspends unused handoff links without consuming them. Before restoring handoff access, verify that pre-disable links have expired or been independently invalidated, and that they remain denied after recovery. Do not undelete old tokens, re-enable legacy dedicated OpenRouter keys, replay secret-bearing backup payloads or resume a stopped runtime with its prior env. Restoring authorized local federation policy must not resurrect historical key material. Destroying all O KMS material prematurely could also destroy recoverable non-secret data; separate secret-specific key use cases first.
6. **Verify each store and external effect separately.** Primary-row absence, provider denial, no live consumer and backup/restore guarantees are different evidence. Record unknowns rather than one blanket “erased” flag. External resource destruction at final purge must respect ownership and recovery; existing function `Reap` deletes the app and is not a reversible pause.
