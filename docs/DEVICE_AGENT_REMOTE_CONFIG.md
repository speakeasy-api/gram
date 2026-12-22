# Device agent remote configuration

Speakeasy stores one versioned, non-secret device-agent configuration document per
organization. Enrolled agents receive it in the existing
`agent.getPlugins` response, authenticated by their `agent_user` key (or the
legacy organization `agent` install key).

The dashboard reads and updates the same document through
`agent.getConfiguration` and `agent.updateConfiguration`. Both require
`org:admin`: the fleet configuration surface is organization administration, so
viewing it — not just changing it — is admin-only.

## Version 1 settings

The configuration document supports these keys:

- `platforms`: a map from tool name to `false`, `"user"`, or `"managed"`.
  `false` disables management, `user` writes in the user's home directory, and
  `managed` uses the elevated managed writer. Tool names must be 1 through 64
  characters.
- `update_channel`: optional non-empty string of at most 128 characters naming
  the release channel agents should follow. Platform-admin-only (see below).
- `auto_update`: optional non-empty string of at most 128 characters carrying
  the update mode understood by deployed agent versions.
- `pinned_target`: optional non-empty string of at most 128 characters pinning
  the fleet to a specific agent release.
- `blocked_versions`: optional array of at most 100 non-empty strings, each at
  most 128 characters, naming agent releases that must not be installed.
  Platform-admin-only (see below).
- `sync_interval_seconds`: optional whole number of seconds between
  reconciliations, 60 through 86,400.
- `ai_scan_interval_seconds`: optional whole number of seconds between Shadow
  AI scans, 60 through 86,400. Agents apply their own default (six hours) and
  clamp when the key is absent or out of range.
- `disable_ai_scan`: optional boolean. `true` turns the Shadow AI scan off
  across the fleet. Omit the key (the dashboard deletes it when the switch is
  turned back on) to let each device's local or MDM setting apply. Agents pick
  up a change on their next configuration sync, without a restart.
- `disable_crash_reports`: optional boolean. `true` stops agents across the
  fleet from sending crash reports to Speakeasy and discards any reports still
  queued on the device. Omit the key (the dashboard deletes it when the
  switch is turned back on) to let each device's local or MDM setting apply.
  Agents pick up a change on their next configuration sync, without a restart.
- `organization_gateway`: optional string saying how the device agent offers
  the Organization Gateway to people. One of `required` (on for every user,
  who can't turn it off), `preferred` (on until the user turns it off),
  `opt_in` (off until the user turns it on), or `unavailable` (not offered).
  Any other value is rejected. An absent key means `unavailable`. Because
  this is a known setting, an update that omits it clears the saved mode, so
  a client must send the current value to keep it. Resend only one of the
  four supported values: a stored value that is no longer supported (for
  example `opt-in`) is rejected if sent back, so omit it or replace it with a
  supported mode. The dashboard drops such a value on save and deletes the key when
  `unavailable` is chosen. `agent.getPlugins` delivers the saved
  mode whether or not the gateway is served, so a poll can carry a mode
  without `organization_gateway_url`. Agents install the gateway only when
  both are present. The URL is included, on agent identity polls too, when
  Speakeasy's lookup succeeds and finds the Organization Gateway available to
  the organization; it says nothing about the caller. A missing URL can also
  mean the lookup failed while the rest of the poll succeeded, so on its own
  it does not mean an admin turned the gateway off or changed the saved mode.
  Using the gateway needs a person's MCP session: it
  refuses agent identity credentials, and agents never offer it to agent
  identities.

Every key is optional. The organization's document must stay under 64 KiB;
server-injected keys (below) are bounded separately. The envelope
carries `schema_version`; it is metadata, not a remotely editable setting.
Agents must ignore unknown document keys so additive settings remain forward
compatible. An update replaces the known settings above wholesale — omitting
one removes it — while Speakeasy preserves stored keys the serving version does not
recognize, so an older server cannot delete settings understood only by newer
agents. Speakeasy also rejects updates when the stored document carries a newer
`schema_version` than the serving version understands.

`update_channel` and `blocked_versions` are Speakeasy-internal release
controls: updates that include them are rejected unless the caller is a
Speakeasy platform administrator, and updates from org admins preserve any
stored values instead of removing them by omission. The dashboard only shows
these fields to platform administrators.

Speakeasy rejects the device-local keys `email`, `org_token`, `org_slug`, `org_name`,
and `v`. Identity, credentials, and the local configuration schema always stay
on the device.

## Server-injected keys

Some keys in the document agents receive are not organization settings at all:
Speakeasy adds them to the `config` map at serve time on `agent.getPlugins`, never
stores them, and rejects any update that tries to set them.

- `ai_scan`: the Shadow AI scan targets the organization's device agents probe
  for, with each target's on-device signatures (macOS bundle ids, PATH
  binaries, home-relative or absolute config directories, process names). The
  list is the
  Speakeasy defaults compiled into Gram overlaid with the targets the
  organization added or customized on Device Agent > Configuration; a
  customization under a default's id replaces that default, which is how an
  organization disables one. The object carries `schema_version`,
  `list_version` (which agents echo as `target_list_version` on every scan
  receipt; a receipt carries `0` when the agent scanned with the list embedded
  in its binary because it has not received one), `etag`, and `targets`.
  `list_version` is a positive 32-bit value derived from the built-in targets
  as agents receive them: the same on every replica and across restarts, but
  not ordered and not guaranteed unique. It moves only when the built-in scan
  list changes; organization edits and catalog data agents never receive do
  not move it. Agents detect a change by comparing `etag`, which covers
  `list_version` and the organization's served targets. Organization admins
  manage the list through
  `agent.listAiScanTargets`, `agent.upsertAiScanTarget`, and
  `agent.deleteAiScanTarget`; every change lands in the organization's audit
  log. The key is never part of the stored settings document, so
  `agent.updateConfiguration` rejects it. Agents validate every target before
  using it and fall back to their last cached list, then to the list embedded
  in their binary, when the key is absent or invalid.

The list is served whether or not the organization has saved settings. An
organization that has never saved settings still receives an envelope with
`is_configured: false`; agents keep their local policy for everything else and
read `ai_scan` on its own. The list's etag is folded into the document etag,
so a change to it moves the poll etag agents use to detect change.

## Resolution and offline behavior

Remote configuration is an IT-authoritative layer. After the first successful
fetch, its shareable settings override the same settings from local
`managed.json` and `local.json`; device-local identity and credentials are never
overridden.

The agent caches the last successfully fetched remote document. If Speakeasy is
temporarily unavailable, it continues using that last-known document. If the
agent has never fetched a remote document (the response omits
`configuration`), it resolves only its local sources. This preserves the
existing fail-safe local behavior without silently discarding an already
applied organization policy during a transient outage.
