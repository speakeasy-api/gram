package plugins

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/Masterminds/semver/v3"

	"github.com/speakeasy-api/gram/hooks/relay"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/hookversions"
)

type hooksBinaryTarget struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

// hooksReleaseTargets derives each target's immutable release-artifact URL
// from the version so a version bump can never skew from the pinned URLs.
func hooksReleaseTargets(version string, sha256s map[string]string) map[string]hooksBinaryTarget {
	out := make(map[string]hooksBinaryTarget, len(sha256s))
	for target, sha := range sha256s {
		out[target] = hooksBinaryTarget{
			URL:    fmt.Sprintf("https://github.com/speakeasy-api/gram/releases/download/hooks%%40%s/speakeasy-hooks_%s.zip", version, strings.ReplaceAll(target, "-", "_")),
			SHA256: sha,
		}
	}
	return out
}

// hooksBinaryTargets is the UPSTREAM artifact set: the GitHub release URLs the
// server itself fetches from (see HooksArtifactServer). Bootstrap scripts never
// see these URLs — they download from the org's Speakeasy server domain via
// hooksServedTargets, because customer environments (notably Claude Cowork's
// sandbox) often cannot reach GitHub while the Speakeasy domain is already
// allowlisted for ingest.
var hooksBinaryTargets = hooksReleaseTargets(hooksBinaryVersion, hooksBinarySHA256s)

// Values of GenerateConfig.InstallRoute. The speakeasy-hooks binary's own
// install command writes "hooks_install".
const (
	InstallRouteMarketplace = "marketplace"
	InstallRouteDownload    = "download"
	InstallRouteDogfood     = "dogfood"
)

func renderHooksConfig(cfg GenerateConfig) ([]byte, error) {
	b, err := json.MarshalIndent(relay.FileConfig{
		ServerURL: cfg.ServerURL,
		// Browser sign-in origin, only used by the relay's interactive login.
		// Server-generated plugins authenticate with the baked HooksAPIKey, so
		// there is no site URL to bake; omitempty drops it from the JSON.
		SiteURL:      "",
		Project:      cfg.ProjectSlug,
		Org:          cfg.OrgID,
		HooksAPIKey:  cfg.HooksAPIKey,
		AgentKey:     cfg.HooksKeyIsAgent,
		BrowserLogin: cfg.BrowserLogin,
		// Legacy observability-mode flag; new plugins never set it. Outage
		// tolerance flows to the binary at run time via ingest effects
		// (hooks_fail_open), not through baked configuration.
		Nonblocking:  false,
		InstallRoute: cfg.InstallRoute,
		// Generated plugins authenticate with the baked key. A sandbox whose
		// egress proxy attaches a workload token opts in through
		// SPEAKEASY_AI_HOOKS_WORKLOAD_AUTH instead.
		WorkloadAuth: false,
	}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal speakeasy.json: %w", err)
	}
	return append(b, '\n'), nil
}

// hooksServedTargets derives the download URLs baked into bootstrap scripts:
// the pinned artifacts as served by the org's own Speakeasy server (see
// HooksArtifactServer), keeping the checksums from the upstream pin.
func hooksServedTargets(serverURL string) map[string]hooksBinaryTarget {
	base := strings.TrimRight(serverURL, "/")
	out := make(map[string]hooksBinaryTarget, len(hooksBinaryTargets))
	for target, asset := range hooksBinaryTargets {
		out[target] = hooksBinaryTarget{
			URL:    fmt.Sprintf("%s%s%s/speakeasy-hooks_%s.zip", base, HooksReleaseRoutePrefix, hooksBinaryVersion, strings.ReplaceAll(target, "-", "_")),
			SHA256: asset.SHA256,
		}
	}
	return out
}

// hooksDownloadHost names the host administrators must allow for cold installs
// in the install-failure hint. Falls back to the raw server URL when it does
// not parse as an absolute URL.
func hooksDownloadHost(serverURL string) string {
	if u, err := url.Parse(serverURL); err == nil && u.Host != "" {
		return u.Host
	}
	return serverURL
}

// LatestHooksVersion is the hooks release new installs get.
func LatestHooksVersion() string { return hooksBinaryVersion }

// hooksMinimumSupportedVersion is the oldest hooks release still supported.
// Installs below it, and every legacy per-tool endpoint, are unsupported.
const hooksMinimumSupportedVersion = "0.3.0"

// HooksVersionPolicy is the version range installs are classified against.
func HooksVersionPolicy() (hookversions.Policy, error) {
	latest, err := semver.NewVersion(hooksBinaryVersion)
	if err != nil {
		return hookversions.Policy{Latest: nil, Minimum: nil}, fmt.Errorf("parse latest hooks version: %w", err)
	}
	minimum, err := semver.NewVersion(hooksMinimumSupportedVersion)
	if err != nil {
		return hookversions.Policy{Latest: nil, Minimum: nil}, fmt.Errorf("parse minimum hooks version: %w", err)
	}
	return hookversions.Policy{Latest: latest, Minimum: minimum}, nil
}

func renderHooksBootstrap(cfg GenerateConfig) []byte {
	return renderHooksBootstrapForRelease(hooksBinaryVersion, hooksServedTargets(cfg.ServerURL), cfg.InstallFailOpen, hooksDownloadHost(cfg.ServerURL))
}

// renderHooksBootstrapForRelease renders the Unix bootstrap script. failOpen
// selects the org's install-failure policy: when true, every distribution
// failure (download, missing tooling, lock-wait timeout, checksum mismatch)
// exits 0 so providers treat the hook as passed; when false it exits 1 and
// decision-capable hooks fail per provider semantics. A checksum mismatch
// never executes the artifact under either policy. downloadHost names the host
// to allowlist in the install-failure hint.
func renderHooksBootstrapForRelease(version string, targets map[string]hooksBinaryTarget, failOpen bool, downloadHost string) []byte {
	var cases strings.Builder
	keys := make([]string, 0, len(targets))
	for target := range targets {
		keys = append(keys, target)
	}
	sort.Strings(keys)
	for _, target := range keys {
		asset := targets[target]
		fmt.Fprintf(&cases, "  %s) url=%s; expected_sha=%s ;;\n", quoteBash(target), quoteBash(asset.URL), quoteBash(asset.SHA256))
	}

	downloadHint := fmt.Sprintf("speakeasy-hooks: ask your administrator to allow downloads from %s, or preinstall the hooks binary (SPEAKEASY_AI_HOOKS_HOME overrides the cache location)", downloadHost)

	return fmt.Appendf(nil, `#!/usr/bin/env bash
# Generated by Speakeasy. Downloads one pinned, checksum-verified hooks binary.
set -eu

version=%s
install_failure_exit=%d

install_failure() {
  printf 'speakeasy-hooks: %%s\n' "$1" >&2
  printf '%%s\n' %s >&2
  [ -z "${2:-}" ] || report_install_failure "$2" || true
  exit "$install_failure_exit"
}

# Best effort: tell the control plane an install failed, with a short timeout,
# using the key in the plugin's config. Never fails the script.
report_config=
report_harness=
config_field() {
  sed -n "s/^[[:space:]]*\"$1\":[[:space:]]*\"\([^\"]*\)\".*/\1/p" "$report_config" 2>/dev/null | head -n 1
}
report_url_ok() {
  case "$1" in
    *@*) return 1 ;;
    https://*) return 0 ;;
    http://127.0.0.1 | http://127.0.0.1[:/]* | http://localhost | http://localhost[:/]* | 'http://[::1]' | 'http://[::1]'[:/]*) return 0 ;;
  esac
  return 1
}
report_install_failure() {
  [ -r "$report_config" ] || return 0
  server_url=$(config_field server_url)
  api_key=$(config_field hooks_api_key)
  project=$(config_field project)
  [ -n "$server_url" ] && [ -n "$api_key" ] || return 0
  report_url_ok "$server_url" || return 0
  report_host=$(uname -n 2>/dev/null || true)
  case "$report_host" in *[!A-Za-z0-9._-]*) report_host= ;; esac
  case "$report_harness" in *[!A-Za-z0-9._-]*) report_harness= ;; esac
  case "$api_key$project" in *[!A-Za-z0-9._-]*) return 0 ;; esac
  # One report per version an hour, so a failing install does not report on
  # every hook call.
  if [ -n "${install_dir:-}" ]; then
    report_stamp="${install_dir}.reported"
    [ -z "$(find "$report_stamp" -mmin -60 2>/dev/null)" ] || return 0
    : >"$report_stamp" 2>/dev/null || true
  fi
  now=$(date -u +%%Y-%%m-%%dT%%H:%%M:%%SZ)
  body=$(printf '{"schema_version":"hook.ingest.v1","source":{"adapter":"bootstrap","hostname":"%%s"},"event":{"type":"client.install_failed","occurred_at":"%%s"},"data":{"install_failure":{"cause":"%%s","attempted_at":"%%s","version":"%%s","os":"%%s","arch":"%%s","harness":"%%s"}}}' \
    "$report_host" "$now" "$1" "$now" "$version" "${os:-}" "${arch:-}" "$report_harness")
  report_endpoint="${server_url%%/}/rpc/hooks.ingest"
  # Headers go through a config file or stdin so the key never shows in ps.
  if command -v curl >/dev/null 2>&1; then
    {
      printf 'header = "Gram-Key: %%s"\n' "$api_key"
      [ -z "$project" ] || printf 'header = "Gram-Project: %%s"\n' "$project"
    } | curl --config - --silent --output /dev/null --connect-timeout 2 --max-time 3 \
      --header 'Content-Type: application/json' --data "$body" "$report_endpoint" >/dev/null 2>&1 || true
  elif command -v wget >/dev/null 2>&1 && command -v timeout >/dev/null 2>&1; then
    report_rc=$(umask 077 && mktemp 2>/dev/null) || return 0
    {
      printf 'header = Gram-Key: %%s\n' "$api_key"
      [ -z "$project" ] || printf 'header = Gram-Project: %%s\n' "$project"
      printf 'header = Content-Type: application/json\n'
    } >"$report_rc"
    WGETRC="$report_rc" timeout 3 wget -q -O /dev/null --tries=1 --timeout=3 --max-redirect=0 --post-data="$body" "$report_endpoint" >/dev/null 2>&1 || true
    rm -f "$report_rc"
  fi
}

# Codex plugin versions are disposable. When its inline command supplies a
# stable data root, publish this script and its deployment config there before
# doing any other work, then run the relay against the stable config. A failed
# persistence attempt must not break a hook whose installed payload still works.
persist_root=${SPEAKEASY_HOOKS_PERSIST_ROOT:-}
source_script=${SPEAKEASY_HOOKS_PERSIST_SCRIPT:-}
source_config=${SPEAKEASY_HOOKS_PERSIST_CONFIG:-}
config_arg_index=0
arg_index=0
for arg in "$@"; do
  case "$arg" in
    --config=*) config_arg_index=$arg_index; break ;;
  esac
  arg_index=$((arg_index + 1))
done

persist_payload() {
  [ -n "$persist_root" ] && [ -r "$source_script" ] && [ -r "$source_config" ] || return 1
  generations="$persist_root/generations"
  current="$persist_root/.unix-current"
  lock="$persist_root/.persist-unix.lock"
  umask 077
  mkdir -p "$generations" || return 1
  chmod 700 "$persist_root" "$generations" 2>/dev/null || true
  current_generation=
  IFS= read -r current_generation < "$current" 2>/dev/null || current_generation=
  case "$current_generation" in ''|*/*) current_generation= ;; esac
  current_dir="$generations/$current_generation"
  if [ -n "$current_generation" ] && [ -r "$current_dir/hooks/bootstrap.sh" ] &&
     [ -r "$current_dir/speakeasy.json" ]; then
    published_script="$current_dir/hooks/bootstrap.sh"
    published_config="$current_dir/speakeasy.json"
    if cmp -s "$source_script" "$published_script" && cmp -s "$source_config" "$published_config"; then
      return 0
    fi
  fi

  own_lock=
  if mkdir "$lock" 2>/dev/null; then
    if printf '%%s\n' "$$" > "$lock/pid"; then
      own_lock=1
    else
      rm -rf "$lock"
    fi
  else
    stale=
    owner_pid=
    owner_valid=
    if [ -r "$lock/pid" ]; then
      IFS= read -r owner_pid < "$lock/pid" || owner_pid=
      case "$owner_pid" in
        ''|*[!0-9]*) ;;
        *) owner_valid=1; kill -0 "$owner_pid" 2>/dev/null || stale=1 ;;
      esac
    fi
    # Publishing only copies two local files. Expire any old lease so a hung
    # owner or a recycled PID cannot freeze refresh indefinitely.
    if [ -n "$(find "$lock" -maxdepth 0 -mmin +5 2>/dev/null)" ]; then
      stale=1
    fi
    if [ -n "$stale" ]; then
      reap="${lock}.stale.$$"
      if mv "$lock" "$reap" 2>/dev/null; then
        rm -rf "$reap"
        if mkdir "$lock" 2>/dev/null; then
          if printf '%%s\n' "$$" > "$lock/pid"; then
            own_lock=1
          else
            rm -rf "$lock"
          fi
        fi
      fi
    fi
  fi

  if [ -z "$own_lock" ]; then
    # Another hook publishing the same bundle wins. The current pointer only
    # ever names a generation that was completely written before publication.
    [ -n "${published_config:-}" ]
    return
  fi

  generation="unix-$(date +%%s)-$$"
  generation_dir="$generations/$generation"
  hooks_dir="$generation_dir/hooks"
  current_tmp="$persist_root/.unix-current.$$"
  persisted=
  if mkdir -p "$hooks_dir" && cp "$source_script" "$hooks_dir/bootstrap.sh" &&
     cp "$source_config" "$generation_dir/speakeasy.json" &&
     chmod 700 "$generation_dir" "$hooks_dir" "$hooks_dir/bootstrap.sh" &&
     chmod 600 "$generation_dir/speakeasy.json" &&
     printf '%%s\n' "$generation" > "$current_tmp" && mv "$current_tmp" "$current"; then
      persisted=1
      published_script="$hooks_dir/bootstrap.sh"
      published_config="$generation_dir/speakeasy.json"
      [ "$source_script" = "$0" ] || reexec_stable=1
  fi
  [ -n "$persisted" ] || rm -rf "$generation_dir"
  rm -f "$current_tmp"
  rm -rf "$lock"
  [ -n "$persisted" ]
}

if [ -n "$source_config" ] && persist_payload; then
  forwarded=()
  arg_index=0
  for arg in "$@"; do
    if [ "$arg_index" -eq "$config_arg_index" ]; then
      forwarded+=("--config=$published_config")
    else
      forwarded+=("$arg")
    fi
    arg_index=$((arg_index + 1))
  done
  set -- "${forwarded[@]}"
fi

if [ -n "${reexec_stable:-}" ]; then
  unset SPEAKEASY_HOOKS_PERSIST_ROOT SPEAKEASY_HOOKS_PERSIST_SCRIPT SPEAKEASY_HOOKS_PERSIST_CONFIG
  exec bash "$published_script" "$@"
fi

for arg in "$@"; do
  case "$arg" in
    --config=*) report_config=${arg#--config=} ;;
    --provider=*) report_harness=${arg#--provider=} ;;
  esac
done

case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  MINGW*|MSYS*|CYGWIN*) os=windows ;;
  *) install_failure 'unsupported operating system' ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) install_failure 'unsupported architecture' ;;
esac
target="${os}-${arch}"
case "$target" in
%s  *) install_failure "unsupported target ${target}" ;;
esac

if [ -n "${SPEAKEASY_AI_HOOKS_HOME:-}" ]; then
  cache_root=$SPEAKEASY_AI_HOOKS_HOME
elif [ -n "${GRAM_HOOKS_HOME:-}" ]; then
  # Deprecated name of SPEAKEASY_AI_HOOKS_HOME.
  cache_root=$GRAM_HOOKS_HOME
elif [ "$os" = darwin ]; then
  cache_root="${HOME}/Library/Caches/Speakeasy/hooks"
elif [ "$os" = windows ] && [ -n "${LOCALAPPDATA:-}" ]; then
  # Git Bash inherits LOCALAPPDATA in native C:\Users\... form. Normalize it
  # before handing derived paths to MSYS tools: GNU checksum utilities switch
  # to escaped output when a filename contains a backslash.
  cache_root="$(printf '%%s' "$LOCALAPPDATA" | tr '\\' '/')/Speakeasy/hooks"
else
  cache_root="${XDG_CACHE_HOME:-${HOME}/.cache}/speakeasy/hooks"
fi

install_dir="${cache_root}/${version}/${target}"
binary_name=speakeasy-hooks
[ "$os" = windows ] && binary_name=speakeasy-hooks.exe
binary="${install_dir}/${binary_name}"
marker="${install_dir}/archive.sha256"

# The PowerShell bootstrapper shares this cache on Windows: tolerate a marker
# with a CRLF ending or no trailing newline.
cache_valid() {
  [ -x "$binary" ] && [ -r "$marker" ] || return 1
  cached_sha=
  IFS= read -r cached_sha < "$marker" || true
  cached_sha=${cached_sha%%$'\r'}
  [ -n "$cached_sha" ] && [ "$cached_sha" = "$expected_sha" ]
}

if cache_valid; then
  exec "$binary" "$@"
fi

mkdir -p "$(dirname "$install_dir")" || install_failure 'could not create the cache directory'
lock="${install_dir}.lock"
waited=0
while ! mkdir "$lock" 2>/dev/null; do
  if cache_valid; then
    exec "$binary" "$@"
  fi
  stale=
  if [ -r "$lock/pid" ]; then
    IFS= read -r owner_pid < "$lock/pid" || owner_pid=
    case "$owner_pid" in
      *[!0-9]*|'') ;;
      *) kill -0 "$owner_pid" 2>/dev/null || stale=1 ;;
    esac
  fi
  # An owner that died before writing its pid (or a PowerShell owner, which
  # writes none) leaves no process to probe; reclaim such locks by age.
  # Legitimate installs finish well under this threshold.
  if [ -z "$stale" ] && [ -n "$(find "$lock" -maxdepth 0 -mmin +5 2>/dev/null)" ]; then
    stale=1
  fi
  if [ -n "$stale" ]; then
    rm -rf "$lock"
    continue
  fi
  # Providers kill blocking hooks at around 60 seconds; give up before that so
  # the outcome is the configured install-failure policy, not an opaque
  # provider timeout.
  if [ "$waited" -ge 45 ]; then
    install_failure 'timed out waiting for a concurrent installation'
  fi
  sleep 1
  waited=$((waited + 1))
done
printf '%%s\n' "$$" > "$lock/pid"

work=
cleanup() {
  [ -z "$work" ] || rm -rf "$work"
  rm -rf "$lock"
}
trap cleanup EXIT HUP INT TERM

# Another process may have completed between the warm-path check and lock claim.
if ! cache_valid; then
  work=$(mktemp -d "$(dirname "$install_dir")/.speakeasy-hooks.XXXXXX") || install_failure 'could not create a working directory'
  archive="${work}/hooks.zip"
  # The download budget must stay under the ~60s provider hook kill (same
  # reasoning as the lock wait) so a stalled network lands on the configured
  # install-failure policy instead of an opaque provider timeout.
  if command -v curl >/dev/null 2>&1; then
    curl --fail --silent --show-error --location --connect-timeout 10 --max-time 45 "$url" --output "$archive" || install_failure 'download failed' download
  elif command -v wget >/dev/null 2>&1; then
    # wget --timeout is a per-read timeout, not a wall-clock cap: a server that
    # trickles bytes resets it indefinitely. timeout(1) enforces the real
    # deadline wherever coreutils/busybox provide it.
    wget_cmd="wget -q --timeout=45 --tries=1"
    if command -v timeout >/dev/null 2>&1; then
      wget_cmd="timeout 45 $wget_cmd"
    fi
    $wget_cmd "$url" -O "$archive" || install_failure 'download failed' download
  else
    install_failure 'curl or wget is required for first install'
  fi

  # Hash stdin rather than naming the archive. GNU sha256sum and compatible
  # tools prefix their digest with a backslash when a filename needs escaping;
  # Git Bash therefore produced "\<correct hash>" for LOCALAPPDATA paths and
  # deterministically rejected valid Windows archives.
  if command -v sha256sum >/dev/null 2>&1; then
    actual_sha=$(sha256sum < "$archive" | cut -d ' ' -f 1) || install_failure 'checksum computation failed'
  elif command -v shasum >/dev/null 2>&1; then
    actual_sha=$(shasum -a 256 < "$archive" | cut -d ' ' -f 1) || install_failure 'checksum computation failed'
  elif command -v openssl >/dev/null 2>&1; then
    actual_sha=$(openssl dgst -sha256 < "$archive" | sed 's/^.*= //') || install_failure 'checksum computation failed'
  else
    install_failure 'no SHA-256 utility is available'
  fi
  if [ "$actual_sha" != "$expected_sha" ]; then
    install_failure 'downloaded archive checksum mismatch' checksum_mismatch
  fi

  extracted="${work}/${binary_name}"
  if command -v unzip >/dev/null 2>&1; then
    unzip -p "$archive" "$binary_name" > "$extracted" || install_failure 'archive extraction failed'
  elif command -v busybox >/dev/null 2>&1; then
    busybox unzip -p "$archive" "$binary_name" > "$extracted" || install_failure 'archive extraction failed'
  elif command -v python3 >/dev/null 2>&1; then
    # Slim container images, the official OpenClaw image among them, ship
    # neither unzip nor busybox but do carry python3 and its zipfile module.
    python3 -c $'import sys, zipfile\ndata = zipfile.ZipFile(sys.argv[1]).read(sys.argv[2])\nwith open(sys.argv[3], "wb") as out: out.write(data)' "$archive" "$binary_name" "$extracted" || install_failure 'archive extraction failed'
  elif command -v bsdtar >/dev/null 2>&1; then
    bsdtar -xOf "$archive" "$binary_name" > "$extracted" || install_failure 'archive extraction failed'
  elif command -v node >/dev/null 2>&1; then
    # Images built to run Node apps, OpenClaw's among them, always carry node.
    # Node has no unzip API, so this reads the central directory by hand and
    # inflates the one entry. ZIP64, a missing entry, or a method other than
    # store or deflate exits non-zero.
    node -e '
      const fs = require("fs");
      const zlib = require("zlib");
      const [, archive, name, out] = process.argv;
      const zip = fs.readFileSync(archive);
      const end = zip.lastIndexOf("PK\x05\x06");
      if (end < 0) process.exit(1);
      let entry = zip.readUInt32LE(end + 16);
      if (entry === 0xffffffff) process.exit(1);
      while (zip.readUInt32LE(entry) === 0x02014b50) {
        const nameEnd = entry + 46 + zip.readUInt16LE(entry + 28);
        if (zip.toString("utf8", entry + 46, nameEnd) === name) break;
        entry = nameEnd + zip.readUInt16LE(entry + 30) + zip.readUInt16LE(entry + 32);
      }
      if (zip.readUInt32LE(entry) !== 0x02014b50) process.exit(1);
      const method = zip.readUInt16LE(entry + 10);
      const size = zip.readUInt32LE(entry + 20);
      const local = zip.readUInt32LE(entry + 42);
      if (method !== 0 && method !== 8) process.exit(1);
      if (size === 0xffffffff || local === 0xffffffff || zip.readUInt32LE(local) !== 0x04034b50) process.exit(1);
      const start = local + 30 + zip.readUInt16LE(local + 26) + zip.readUInt16LE(local + 28);
      const data = zip.subarray(start, start + size);
      fs.writeFileSync(out, method === 8 ? zlib.inflateRawSync(data) : data);
    ' "$archive" "$binary_name" "$extracted" || install_failure 'archive extraction failed'
  else
    install_failure 'unzip, busybox, python3, bsdtar or node is required for first install'
  fi
  chmod 755 "$extracted" || install_failure 'could not mark the binary executable'
  mkdir -p "$install_dir" || install_failure 'could not create the install directory'
  mv "$extracted" "$binary" || install_failure 'could not install the binary'
  printf '%%s\n' "$expected_sha" > "${work}/archive.sha256" || install_failure 'could not record the installed checksum'
  mv "${work}/archive.sha256" "$marker" || install_failure 'could not record the installed checksum'
fi

trap - EXIT HUP INT TERM
cleanup
exec "$binary" "$@"
`, quoteBash(version), conv.Ternary(failOpen, 0, 1), quoteBash(downloadHint), cases.String())
}

// renderHooksPowerShellBootstrap renders the Windows bootstrap script. It
// mirrors the Unix script's cache layout, directory-based lock protocol, and
// install-failure policy so both can share one cache on machines that also
// run hooks under Git Bash.
func renderHooksPowerShellBootstrap(cfg GenerateConfig) []byte {
	return renderHooksPowerShellBootstrapForRelease(hooksBinaryVersion, hooksServedTargets(cfg.ServerURL), cfg.InstallFailOpen, hooksDownloadHost(cfg.ServerURL))
}

func renderHooksPowerShellBootstrapForRelease(version string, targets map[string]hooksBinaryTarget, failOpen bool, downloadHost string) []byte {
	var cases strings.Builder
	for _, arch := range []string{"amd64", "arm64"} {
		asset := targets["windows-"+arch]
		fmt.Fprintf(&cases, "    %s { $Url = %s; $ExpectedSha = %s }\n", quotePowerShell(arch), quotePowerShell(asset.URL), quotePowerShell(asset.SHA256))
	}

	downloadHint := fmt.Sprintf("speakeasy-hooks: ask your administrator to allow downloads from %s, or preinstall the hooks binary (SPEAKEASY_AI_HOOKS_HOME overrides the cache location)", downloadHost)

	return fmt.Appendf(nil, `# Generated by Speakeasy. Downloads one pinned, checksum-verified hooks binary.
$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"
$ForwardArgs = @($args)
$Version = %s
$InstallFailureExit = %d

function Exit-InstallFailure([string]$Message, [string]$Cause = "") {
    [Console]::Error.WriteLine("speakeasy-hooks: $Message")
    [Console]::Error.WriteLine(%s)
    if ($Cause) { Send-InstallFailure $Cause }
    exit $InstallFailureExit
}

# Best effort: tell the control plane an install failed, with a short timeout,
# using the key in the plugin's config. Never fails the script.
function Send-InstallFailure([string]$Cause) {
    try {
        $ConfigPath = $null
        $Harness = ""
        foreach ($Arg in $ForwardArgs) {
            if ($Arg.StartsWith("--config=", [StringComparison]::Ordinal)) { $ConfigPath = $Arg.Substring(9) }
            elseif ($Arg.StartsWith("--provider=", [StringComparison]::Ordinal)) { $Harness = $Arg.Substring(11) }
        }
        if (-not $ConfigPath -or -not (Test-Path -LiteralPath $ConfigPath -PathType Leaf)) { return }
        $Config = Get-Content -LiteralPath $ConfigPath -Raw | ConvertFrom-Json
        if (-not $Config.server_url -or -not $Config.hooks_api_key) { return }
        $Parsed = $null
        if (-not [Uri]::TryCreate([string]$Config.server_url, [UriKind]::Absolute, [ref]$Parsed)) { return }
        if ($Parsed.UserInfo) { return }
        if ($Parsed.Scheme -ne "https" -and -not ($Parsed.Scheme -eq "http" -and $Parsed.IsLoopback)) { return }
        if ($InstallDir) {
            $Stamp = "$InstallDir.reported"
            $Recent = Get-Item -LiteralPath $Stamp -ErrorAction SilentlyContinue
            if ($Recent -and $Recent.LastWriteTimeUtc -gt [DateTime]::UtcNow.AddHours(-1)) { return }
            try { [System.IO.File]::WriteAllText($Stamp, "") } catch { }
        }
        $Now = [DateTime]::UtcNow.ToString("yyyy-MM-dd'T'HH:mm:ss'Z'")
        $Body = @{
            schema_version = "hook.ingest.v1"
            source = @{ adapter = "bootstrap"; hostname = [Environment]::MachineName }
            event = @{ type = "client.install_failed"; occurred_at = $Now }
            data = @{ install_failure = @{ cause = $Cause; attempted_at = $Now; version = $Version; os = "windows"; arch = "$Arch"; harness = $Harness } }
        } | ConvertTo-Json -Depth 5 -Compress
        $Headers = @{ "Gram-Key" = $Config.hooks_api_key }
        if ($Config.project) { $Headers["Gram-Project"] = $Config.project }
        $Uri = $Config.server_url.TrimEnd("/") + "/rpc/hooks.ingest"
        Invoke-WebRequest -UseBasicParsing -Method Post -TimeoutSec 3 -MaximumRedirection 0 -Uri $Uri -Headers $Headers -ContentType "application/json" -Body $Body | Out-Null
    } catch { }
}

# Codex supplies a version-independent plugin data directory. Publish this
# launcher and its deployment config there as one ready-marked bundle, then run
# the relay against the stable config. Persistence failure leaves the installed
# payload usable for the current invocation.
function Enter-PersistenceLock([string]$LockPath) {
    $Created = $false
    try {
        New-Item -ItemType Directory -Path $LockPath -ErrorAction Stop | Out-Null
        $Created = $true
        [System.IO.File]::WriteAllText((Join-Path $LockPath "pid"), "$PID" + [char]10)
        return $true
    } catch {
        if ($Created) {
            Remove-Item -LiteralPath $LockPath -Recurse -Force -ErrorAction SilentlyContinue
        }
    }

    $Stale = $false
    try {
        $LockInfo = Get-Item -LiteralPath $LockPath -ErrorAction Stop
        $Expired = ([DateTime]::UtcNow - $LockInfo.LastWriteTimeUtc).TotalMinutes -gt 5
        $OwnerValid = $false
        $OwnerPath = Join-Path $LockPath "pid"
        if (Test-Path -LiteralPath $OwnerPath -PathType Leaf) {
            $OwnerPID = 0
            $OwnerText = (Get-Content -LiteralPath $OwnerPath -Raw -ErrorAction Stop).Trim()
            if ([int]::TryParse($OwnerText, [ref]$OwnerPID)) {
                $OwnerValid = $true
                try {
                    Get-Process -Id $OwnerPID -ErrorAction Stop | Out-Null
                } catch {
                    $Stale = $true
                }
            }
        }
        # Publishing only copies two local files. Expire any old lease so a
        # hung owner or a recycled PID cannot freeze refresh indefinitely.
        if ($Expired) { $Stale = $true }
    } catch {
        return $false
    }
    if (-not $Stale) { return $false }

    # Rename before removal so concurrent reclaimers cannot delete a new lock
    # created at the original path.
    $Reap = "$LockPath.stale.$PID.$([guid]::NewGuid().ToString('N'))"
    try {
        Move-Item -LiteralPath $LockPath -Destination $Reap -ErrorAction Stop
    } catch {
        return $false
    }
    Remove-Item -LiteralPath $Reap -Recurse -Force -ErrorAction SilentlyContinue

    $Created = $false
    try {
        New-Item -ItemType Directory -Path $LockPath -ErrorAction Stop | Out-Null
        $Created = $true
        [System.IO.File]::WriteAllText((Join-Path $LockPath "pid"), "$PID" + [char]10)
        return $true
    } catch {
        if ($Created) {
            Remove-Item -LiteralPath $LockPath -Recurse -Force -ErrorAction SilentlyContinue
        }
        return $false
    }
}

function Save-StablePayload {
    if (-not $env:SPEAKEASY_HOOKS_PERSIST_ROOT) { return $null }

    $ConfigIndex = -1
    $ConfigPath = $env:SPEAKEASY_HOOKS_PERSIST_CONFIG
    for ($Index = 0; $Index -lt $ForwardArgs.Count; $Index++) {
        if ($ForwardArgs[$Index].StartsWith("--config=", [StringComparison]::Ordinal)) {
            $ConfigIndex = $Index
            break
        }
    }
    $ScriptPath = $env:SPEAKEASY_HOOKS_PERSIST_SCRIPT
    if ($ConfigIndex -lt 0 -or
        -not (Test-Path -LiteralPath $ScriptPath -PathType Leaf) -or
        -not (Test-Path -LiteralPath $ConfigPath -PathType Leaf)) { return $null }

    $PersistRoot = $env:SPEAKEASY_HOOKS_PERSIST_ROOT
    $Generations = Join-Path $PersistRoot "generations"
    $Current = Join-Path $PersistRoot ".windows-current"
    $Lock = Join-Path $PersistRoot ".persist-windows.lock"
    $StableScript = $null
    $StableConfig = $null
    try {
        $CurrentGeneration = [System.IO.File]::ReadAllText($Current).Trim()
        if ($CurrentGeneration -and -not ($CurrentGeneration.Contains("/") -or $CurrentGeneration.Contains("\"))) {
            $CurrentDir = Join-Path $Generations $CurrentGeneration
            $CandidateScript = Join-Path $CurrentDir "hooks/bootstrap.ps1"
            $CandidateConfig = Join-Path $CurrentDir "speakeasy.json"
            if ((Test-Path -LiteralPath $CandidateScript -PathType Leaf) -and
                (Test-Path -LiteralPath $CandidateConfig -PathType Leaf)) {
                $StableScript = $CandidateScript
                $StableConfig = $CandidateConfig
                if ((Get-FileHash -LiteralPath $ScriptPath -Algorithm SHA256).Hash -eq
                        (Get-FileHash -LiteralPath $StableScript -Algorithm SHA256).Hash -and
                    (Get-FileHash -LiteralPath $ConfigPath -Algorithm SHA256).Hash -eq
                        (Get-FileHash -LiteralPath $StableConfig -Algorithm SHA256).Hash) {
                    return [PSCustomObject]@{ ConfigIndex = $ConfigIndex; ConfigPath = $StableConfig; ScriptPath = $StableScript; Reexec = $false }
                }
            }
        }
    } catch {}

    $OwnLock = $false
    try {
        New-Item -ItemType Directory -Force -Path $Generations | Out-Null
        if (Enter-PersistenceLock $Lock) {
            $OwnLock = $true
        } else {
            if ((Test-Path -LiteralPath $StableScript -PathType Leaf) -and
                (Test-Path -LiteralPath $StableConfig -PathType Leaf)) {
                return [PSCustomObject]@{ ConfigIndex = $ConfigIndex; ConfigPath = $StableConfig; ScriptPath = $StableScript; Reexec = $false }
            }
            return $null
        }

        $Suffix = [guid]::NewGuid().ToString("N")
        $Generation = "windows-$Suffix"
        $GenerationDir = Join-Path $Generations $Generation
        $HooksDir = Join-Path $GenerationDir "hooks"
        $StableScript = Join-Path $HooksDir "bootstrap.ps1"
        $StableConfig = Join-Path $GenerationDir "speakeasy.json"
        $CurrentTmp = Join-Path $PersistRoot ".windows-current.$Suffix"
        $Published = $false
        try {
            New-Item -ItemType Directory -Force -Path $HooksDir | Out-Null
            Copy-Item -LiteralPath $ScriptPath -Destination $StableScript
            Copy-Item -LiteralPath $ConfigPath -Destination $StableConfig
            [System.IO.File]::WriteAllText($CurrentTmp, $Generation + [char]10)
            Move-Item -LiteralPath $CurrentTmp -Destination $Current -Force
            $Published = $true
            return [PSCustomObject]@{
                ConfigIndex = $ConfigIndex
                ConfigPath = $StableConfig
                ScriptPath = $StableScript
                Reexec = $ScriptPath -ne $PSCommandPath
            }
        } finally {
            Remove-Item -LiteralPath $CurrentTmp -Force -ErrorAction SilentlyContinue
            if (-not $Published) {
                Remove-Item -LiteralPath $GenerationDir -Recurse -Force -ErrorAction SilentlyContinue
            }
        }
    } catch {
        return $null
    } finally {
        if ($OwnLock) {
            Remove-Item -LiteralPath $Lock -Recurse -Force -ErrorAction SilentlyContinue
        }
    }
}

$StablePayload = Save-StablePayload
if ($StablePayload) {
    $ForwardArgs[$StablePayload.ConfigIndex] = "--config=$($StablePayload.ConfigPath)"
    if ($StablePayload.Reexec) {
        Remove-Item Env:SPEAKEASY_HOOKS_PERSIST_ROOT -ErrorAction SilentlyContinue
        Remove-Item Env:SPEAKEASY_HOOKS_PERSIST_SCRIPT -ErrorAction SilentlyContinue
        Remove-Item Env:SPEAKEASY_HOOKS_PERSIST_CONFIG -ErrorAction SilentlyContinue
        & $StablePayload.ScriptPath @ForwardArgs
        exit $LASTEXITCODE
    }
}

$Arch = switch ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()) {
    "X64" { "amd64" }
    "Arm64" { "arm64" }
    default { "" }
}
if (-not $Arch) { Exit-InstallFailure "unsupported architecture" }
switch ($Arch) {
%s}

if ($env:SPEAKEASY_AI_HOOKS_HOME) {
    $CacheRoot = $env:SPEAKEASY_AI_HOOKS_HOME
} elseif ($env:GRAM_HOOKS_HOME) {
    # Deprecated name of SPEAKEASY_AI_HOOKS_HOME.
    $CacheRoot = $env:GRAM_HOOKS_HOME
} else {
    $CacheRoot = Join-Path $env:LOCALAPPDATA "Speakeasy/hooks"
}
$InstallDir = Join-Path $CacheRoot "$Version/windows-$Arch"
$Binary = Join-Path $InstallDir "speakeasy-hooks.exe"
$Marker = Join-Path $InstallDir "archive.sha256"
function Test-Cache {
    if (-not (Test-Path -LiteralPath $Binary -PathType Leaf) -or -not (Test-Path -LiteralPath $Marker -PathType Leaf)) { return $false }
    return [System.IO.File]::ReadAllText($Marker).Trim() -eq $ExpectedSha
}
if (Test-Cache) {
    & $Binary @ForwardArgs
    exit $LASTEXITCODE
}

try {
    $null = New-Item -ItemType Directory -Force -Path (Split-Path $InstallDir -Parent)
} catch {
    Exit-InstallFailure "could not create the cache directory"
}
$LockPath = "$InstallDir.lock"
$Waited = 0
while ($true) {
    try {
        New-Item -ItemType Directory -Path $LockPath -ErrorAction Stop | Out-Null
        break
    } catch {
        if (Test-Cache) {
            & $Binary @ForwardArgs
            exit $LASTEXITCODE
        }
        $Stale = $false
        try {
            $Stale = (Get-Item -LiteralPath $LockPath -Force -ErrorAction Stop).LastWriteTimeUtc -lt [DateTime]::UtcNow.AddMinutes(-5)
        } catch {}
        if ($Stale) {
            Remove-Item -LiteralPath $LockPath -Recurse -Force -ErrorAction SilentlyContinue
            continue
        }
        if ($Waited -ge 45) { Exit-InstallFailure "timed out waiting for a concurrent installation" }
        Start-Sleep -Seconds 1
        $Waited++
    }
}

$Work = Join-Path (Split-Path $InstallDir -Parent) (".speakeasy-hooks-" + [guid]::NewGuid())
try {
    if (-not (Test-Cache)) {
        New-Item -ItemType Directory -Force -Path $Work | Out-Null
        $Archive = Join-Path $Work "hooks.zip"
        # -TimeoutSec is not a wall-clock cap on Windows PowerShell 5.1 (it
        # doesn't bound body streaming), so a trickling server could outlive the
        # provider hook budget; run the download in a job and enforce the
        # deadline with Wait-Job.
        $Download = Start-Job -ScriptBlock {
            param($Uri, $OutFile)
            $ProgressPreference = "SilentlyContinue"
            Invoke-WebRequest -UseBasicParsing -TimeoutSec 45 -Uri $Uri -OutFile $OutFile
        } -ArgumentList $Url, $Archive
        try {
            if (-not (Wait-Job -Job $Download -Timeout 45)) {
                Stop-Job -Job $Download
                Exit-InstallFailure "download failed" "download"
            }
            Receive-Job -Job $Download -ErrorAction Stop | Out-Null
        } catch {
            Exit-InstallFailure "download failed" "download"
        } finally {
            Remove-Job -Job $Download -Force -ErrorAction SilentlyContinue
        }
        $ActualSha = (Get-FileHash -Algorithm SHA256 -LiteralPath $Archive).Hash.ToLowerInvariant()
        if ($ActualSha -ne $ExpectedSha) { Exit-InstallFailure "downloaded archive checksum mismatch" "checksum_mismatch" }

        $Extracted = Join-Path $Work "extracted"
        Expand-Archive -LiteralPath $Archive -DestinationPath $Extracted
        $Source = Join-Path $Extracted "speakeasy-hooks.exe"
        if (-not (Test-Path -LiteralPath $Source -PathType Leaf)) { Exit-InstallFailure "archive is missing speakeasy-hooks.exe" }
        New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
        Move-Item -LiteralPath $Source -Destination $Binary -Force
        $MarkerTmp = Join-Path $Work "archive.sha256"
        [System.IO.File]::WriteAllText($MarkerTmp, $ExpectedSha + [char]10)
        Move-Item -LiteralPath $MarkerTmp -Destination $Marker -Force
    }
} catch {
    Exit-InstallFailure $_.Exception.Message
} finally {
    Remove-Item -LiteralPath $LockPath -Recurse -Force -ErrorAction SilentlyContinue
    Remove-Item -LiteralPath $Work -Recurse -Force -ErrorAction SilentlyContinue
}

& $Binary @ForwardArgs
exit $LASTEXITCODE
`, quotePowerShell(version), conv.Ternary(failOpen, 0, 1), quotePowerShell(downloadHint), cases.String())
}

func hooksBootstrapCommand(root, provider string, timeoutSeconds int, async bool) string {
	command := fmt.Sprintf(`bash "%s/hooks/bootstrap.sh" --config="%s/speakeasy.json" agenthooks run --provider=%s --timeout=%ds`, root, root, provider, timeoutSeconds)
	if async {
		command += " --async"
	}
	return command
}

// copilotHooksPowerShellCommand renders the Windows counterpart of
// hooksBootstrapCommand for Copilot's native per-entry powershell field. No
// base64 -EncodedCommand wrapping (unlike Codex): Copilot runs this string as
// PowerShell directly. exit $LASTEXITCODE propagates the relay's exit code,
// which the bash side gets for free.
func copilotHooksPowerShellCommand(timeoutSeconds int) string {
	return fmt.Sprintf(
		`& "$env:COPILOT_PLUGIN_ROOT/hooks/bootstrap.ps1" "--config=$env:COPILOT_PLUGIN_ROOT/speakeasy.json" agenthooks run --provider=copilot --timeout=%ds; exit $LASTEXITCODE`,
		timeoutSeconds,
	)
}

// codexHooksBootstrapCommand renders the Unix hook command for Codex, which
// needs more than the plain `bash <root>/hooks/bootstrap.sh` the other
// providers use.
//
// Codex keeps every installed plugin under
// <codex home>/plugins/cache/<marketplace>/<plugin>/<version> and substitutes
// that directory for ${PLUGIN_ROOT} when it loads the plugin's hooks.json.
// When a republished version appears it reinstalls into a sibling version
// directory and deletes the previous one, so a hook command resolved before
// that swap names a script that no longer exists — and `bash <missing file>`
// exits 127, which Codex surfaces as a bare "hook exited with code 127" on
// SessionStart and UserPromptSubmit for as long as it holds the stale plugin
// list.
//
// The command resolves the bootstrapper when the hook fires. Once a complete
// bundle exists under Codex's version-independent plugin data directory it runs
// from there, while treating the installed root as a refresh source. Before the
// bundle is seeded, it uses the installed root or newest sibling as a first-run
// migration path. Only when no complete payload exists does the command fail
// with the org's install-failure exit code rather than bash's 127.
const codexHooksStablePayloadSubdir = "speakeasy-hooks/runtime-v1"

func codexHooksBootstrapCommand(timeoutSeconds int, async, failOpen bool) string {
	args := fmt.Sprintf("agenthooks run --provider=codex --timeout=%ds", timeoutSeconds)
	if async {
		args += " --async"
	}
	// The script is single-quoted for `bash -c`, so it must not contain a
	// single quote. $PLUGIN_ROOT and $PLUGIN_DATA deliberately omit braces:
	// Codex exports both variables, and runtime expansion safely handles paths
	// containing shell metacharacters without Codex substituting them textually.
	script := fmt.Sprintf(
		`r="$PLUGIN_ROOT"; d=; [ -z "${PLUGIN_DATA:-}" ] || d="$PLUGIN_DATA/%s"; rs="$r/hooks/bootstrap.sh"; rc="$r/speakeasy.json"; s=; c=; ps=; pc=; g=; `+
			`if [ -n "$d" ]; then IFS= read -r g < "$d/.unix-current" 2>/dev/null || g=; case "$g" in ""|*/*) g= ;; esac; fi; sd="$d/generations/$g"; `+
			`if [ -n "$g" ] && [ -f "$sd/hooks/bootstrap.sh" ] && [ -f "$sd/speakeasy.json" ]; then s="$sd/hooks/bootstrap.sh"; c="$sd/speakeasy.json"; [ ! -f "$rs" ] || [ ! -f "$rc" ] || { ps="$rs"; pc="$rc"; }; `+
			`elif [ -f "$rs" ] && [ -f "$rc" ]; then s="$rs"; c="$rc"; ps="$s"; pc="$c"; `+
			`else for v in "${r%%/*}"/*; do [ -f "$v/hooks/bootstrap.sh" ] && [ -f "$v/speakeasy.json" ] || continue; [ -z "$s" ] || [ "$v/hooks/bootstrap.sh" -nt "$s" ] || continue; s="$v/hooks/bootstrap.sh"; c="$v/speakeasy.json"; done; ps="$s"; pc="$c"; fi; `+
			`[ -n "$s" ] && [ -f "$s" ] && [ -f "$c" ] || { printf "speakeasy-hooks: no complete hook payload for %%s; the Codex plugin cache moved or the plugin is not fully installed\n" "$r" >&2; exit %d; }; `+
			`SPEAKEASY_HOOKS_PERSIST_ROOT="$d" SPEAKEASY_HOOKS_PERSIST_SCRIPT="$ps" SPEAKEASY_HOOKS_PERSIST_CONFIG="$pc" exec bash "$s" "--config=$c" %s`,
		codexHooksStablePayloadSubdir, conv.Ternary(failOpen, 0, 1), args,
	)
	return "bash -c '" + script + "'"
}

func codexHooksPowerShellCommand(timeoutSeconds int, async, failOpen bool) string {
	args := fmt.Sprintf("agenthooks run --provider=codex --timeout=%ds", timeoutSeconds)
	if async {
		args += " --async"
	}
	// codexHooksStablePayloadSubdir is a compile-time literal ("speakeasy-hooks/runtime-v1").
	// Keep the double-quoted PowerShell literal byte-identical so Codex Windows
	// hook trust hashes match rollout-held hooks.json entries verbatim.
	script := fmt.Sprintf(
		`$r=$env:PLUGIN_ROOT; $d=Join-Path $env:PLUGIN_DATA "`+codexHooksStablePayloadSubdir+`"; $rs=Join-Path $r "hooks/bootstrap.ps1"; $rc=Join-Path $r "speakeasy.json"; $s=$null; $c=$null; $ps=$null; $pc=$null; $g=$null; try { $g=[IO.File]::ReadAllText((Join-Path $d ".windows-current")).Trim() } catch {}; if ($g -and -not ($g.Contains("/") -or $g.Contains("\"))) { $sd=Join-Path (Join-Path $d "generations") $g; $ss=Join-Path $sd "hooks/bootstrap.ps1"; $sc=Join-Path $sd "speakeasy.json" }; `+
			`if ($g -and (Test-Path -LiteralPath $ss -PathType Leaf) -and (Test-Path -LiteralPath $sc -PathType Leaf)) { $s=$ss; $c=$sc; if ((Test-Path -LiteralPath $rs -PathType Leaf) -and (Test-Path -LiteralPath $rc -PathType Leaf)) { $ps=$rs; $pc=$rc } `+
			`} elseif ((Test-Path -LiteralPath $rs -PathType Leaf) -and (Test-Path -LiteralPath $rc -PathType Leaf)) { $s=$rs; $c=$rc; $ps=$s; $pc=$c `+
			`} else { $parent=Split-Path $r -Parent; $candidate=Get-ChildItem -LiteralPath $parent -Directory -ErrorAction SilentlyContinue | Sort-Object LastWriteTimeUtc -Descending | Where-Object { (Test-Path -LiteralPath (Join-Path $_.FullName "hooks/bootstrap.ps1") -PathType Leaf) -and (Test-Path -LiteralPath (Join-Path $_.FullName "speakeasy.json") -PathType Leaf) } | Select-Object -First 1; if ($candidate) { $s=Join-Path $candidate.FullName "hooks/bootstrap.ps1"; $c=Join-Path $candidate.FullName "speakeasy.json"; $ps=$s; $pc=$c } }; `+
			`if (-not $s -or -not (Test-Path -LiteralPath $s -PathType Leaf) -or -not (Test-Path -LiteralPath $c -PathType Leaf)) { [Console]::Error.WriteLine("speakeasy-hooks: no complete hook payload for $r; the Codex plugin cache moved or the plugin is not fully installed"); exit %d }; `+
			`$env:SPEAKEASY_HOOKS_PERSIST_ROOT=$d; $env:SPEAKEASY_HOOKS_PERSIST_SCRIPT=$ps; $env:SPEAKEASY_HOOKS_PERSIST_CONFIG=$pc; & $s "--config=$c" %s; exit $LASTEXITCODE`,
		conv.Ternary(failOpen, 0, 1), args,
	)
	units := utf16.Encode([]rune(script))
	encoded := make([]byte, 2*len(units))
	for i, unit := range units {
		binary.LittleEndian.PutUint16(encoded[2*i:], unit)
	}
	return `powershell.exe -NoLogo -NoProfile -ExecutionPolicy Bypass -EncodedCommand ` + base64.StdEncoding.EncodeToString(encoded)
}
