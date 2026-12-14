#!/usr/bin/env bash
# Shared local authentication helper for Gram hook senders. # brand-ok: literal historical fixture 33ac912385

gram_hooks_auth_file() {
  if [ -n "${GRAM_HOOKS_AUTH_FILE:-}" ]; then
    printf '%s' "$GRAM_HOOKS_AUTH_FILE"
    return 0
  fi
  local config_home="${XDG_CONFIG_HOME:-$HOME/.config}"
  printf '%s/gram/hooks-auth.env' "$config_home"
}

gram_hooks_auth_value() {
  local path="$1"
  local key="$2"
  sed -n "s/^${key}=//p" "$path" 2>/dev/null | sed -n '1p'
}

gram_hooks_read_auth() {
  local server_url="$1"
  local path
  path="$(gram_hooks_auth_file)"
  if [ ! -r "$path" ]; then
    return 1
  fi
  GRAM_HOOKS_CACHED_SERVER_URL="$(gram_hooks_auth_value "$path" "server_url")"
  GRAM_HOOKS_CACHED_API_KEY="$(gram_hooks_auth_value "$path" "api_key")"
  GRAM_HOOKS_CACHED_PROJECT="$(gram_hooks_auth_value "$path" "project")"
  GRAM_HOOKS_CACHED_EMAIL="$(gram_hooks_auth_value "$path" "email")"
  GRAM_HOOKS_CACHED_ORG="$(gram_hooks_auth_value "$path" "org")"
  [ "$GRAM_HOOKS_CACHED_SERVER_URL" = "$server_url" ] || return 1
  [ -n "$GRAM_HOOKS_CACHED_API_KEY" ] || return 1
  # A cache minted for another organization must not authenticate this
  # plugin: with shared project slugs like "default", its events would land
  # in — and enforce policies from — the wrong org. Caches from before org
  # stamping carry no org and stay usable.
  if [ -n "${gram_hooks_org_hint:-}" ] && [ -n "$GRAM_HOOKS_CACHED_ORG" ] &&
    [ "$GRAM_HOOKS_CACHED_ORG" != "${gram_hooks_org_hint:-}" ]; then
    return 1
  fi
}

gram_hooks_write_auth() {
  local server_url="$1"
  local api_key="$2"
  local project="$3"
  local email="${4:-}"
  local org="${5:-}"
  local path
  path="$(gram_hooks_auth_file)"
  mkdir -p "$(dirname "$path")" || return 1
  chmod 700 "$(dirname "$path")" 2>/dev/null || true
  local tmp="${path}.tmp.$$"
  local old_umask
  old_umask="$(umask)"
  umask 077
  {
    printf 'server_url=%s\n' "$server_url"
    printf 'api_key=%s\n' "$api_key"
    printf 'project=%s\n' "$project"
    printf 'email=%s\n' "$email"
    printf 'org=%s\n' "$org"
  } >"$tmp" || {
    rm -f "$tmp"
    umask "$old_umask"
    return 1
  }
  umask "$old_umask"
  mv "$tmp" "$path" || return 1
  gram_hooks_mark_auth_established
  gram_hooks_clear_reauth_needed
}

gram_hooks_forget_auth() {
  local path
  path="$(gram_hooks_auth_file)"
  rm -f "$path"
}

gram_hooks_mark_reauth_needed() {
  : >"$(gram_hooks_auth_file).reauth-needed" 2>/dev/null || true
}

gram_hooks_reauth_needed() {
  [ -e "$(gram_hooks_auth_file).reauth-needed" ]
}

gram_hooks_clear_reauth_needed() {
  rm -f "$(gram_hooks_auth_file).reauth-needed" 2>/dev/null || true
}

# gram_hooks_auth_established reports whether this machine has EVER cached
# hook credentials — the fail-closed ratchet: before the first successful
# auth, blocking hook paths warn and fail open; afterwards they fail closed.
# The marker survives gram_hooks_forget_auth so a forgotten or invalidated
# key cannot silently disable enforcement.
gram_hooks_auth_established() {
  [ -e "$(gram_hooks_auth_file).established" ] && return 0
  [ -r "$(gram_hooks_auth_file)" ]
}

gram_hooks_mark_auth_established() {
  : >"$(gram_hooks_auth_file).established" 2>/dev/null || true
}

gram_hooks_env_key_source() {
  if [ -n "${GRAM_HOOKS_API_KEY:-}" ]; then
    printf 'GRAM_HOOKS_API_KEY'
    return 0
  fi
  return 1
}

gram_hooks_env_key_rejected_message() {
  local source
  source="$(gram_hooks_env_key_source)" || return 1
  printf 'Speakeasy hooks rejected the API key configured in %s. Update or unset %s, then run hooks/login.sh to reconnect hooks.' "$source" "$source"
}

gram_hooks_manual_auth_instructions() {
  local server_url="$1"
  local project_hint="$2"
  echo "Speakeasy hooks need a Gram hooks API key before events can be recorded." >&2 # brand-ok: literal historical fixture 33ac912385
  echo "Set GRAM_HOOKS_API_KEY and GRAM_HOOKS_PROJECT_SLUG, or cache a key by sourcing hooks/auth.sh and running:" >&2
  echo "  gram_hooks_write_auth '$server_url' '<hooks-api-key>' '${project_hint}' '<email>'" >&2
}

# gram_hooks_urldecode decodes URL-encoded values (+ as space, %XX escapes).
# Literal backslashes are routed through %5C so printf %b cannot interpret
# them as escape sequences.
gram_hooks_urldecode() {
  local data="${1//+/ }"
  data="${data//\\/%5C}"
  printf '%b' "${data//%/\\x}"
}

# gram_hooks_nc_listen_styles orders candidate nc invocation styles by a
# usage-text sniff: host_port = BSD/OpenBSD (nc -l 127.0.0.1 PORT), dash_p_local
# and dash_p = GNU/busybox (-p PORT, loopback-bound when -s is accepted). The
# sniff only ranks; each style is verified with a live HTTP self-probe before
# the browser opens.
gram_hooks_nc_listen_styles() {
  local help_text
  help_text="$(nc -h 2>&1 || true)"
  case "$help_text" in
    *--local-port* | *"-p PORT"*) printf 'dash_p_local dash_p host_port' ;;
    *) printf 'host_port dash_p_local dash_p' ;;
  esac
}

gram_hooks_nc_listen() {
  case "$1" in
    dash_p_local) nc -l -p "$2" -s 127.0.0.1 2>/dev/null ;;
    dash_p) nc -l -p "$2" 2>/dev/null ;;
    *) nc -l 127.0.0.1 "$2" 2>/dev/null ;;
  esac
}

gram_hooks_login_http_response() {
  local status="$1"
  local body="$2"
  local reason="OK"
  if [ "$status" = "204" ]; then
    reason="No Content"
  elif [ "$status" = "403" ]; then
    reason="Forbidden"
  fi
  printf 'HTTP/1.1 %s %s\r\nContent-Type: text/html; charset=utf-8\r\nContent-Length: %s\r\nConnection: close\r\n\r\n%s' \
    "$status" "$reason" "${#body}" "$body"
}

gram_hooks_login_success_html() {
  printf '<!doctype html><html><head><title>Speakeasy hooks connected</title></head><body style="font-family:sans-serif;text-align:center;padding-top:4rem"><h1>Authentication successful</h1><p>Speakeasy hooks are connected. You can close this tab.</p><script>window.close()</script></body></html>'
}

# gram_hooks_login_handle_request reads one HTTP request from stdin (the nc
# pipe), captures the credential fields into a file, and writes the response
# to stdout (piped back to the client through the fifo). Dashboards honoring
# callback_method=post deliver the credentials as a form POST body so the API
# key never appears in a URL; older dashboards send them in the /callback
# query string, and both shapes are accepted. The probe path echoes a
# per-attempt marker so the readiness check can tell this listener apart from
# whatever else answers on the port; other requests without api_key (favicon)
# get a 204 so the serve loop keeps waiting for the dashboard's real
# response. The callback must echo the unguessable state token minted for
# this attempt — anyone on this machine can reach the listener, and without
# the token a racing local process could inject its own key and reroute
# telemetry to an attacker-controlled project.
gram_hooks_login_handle_request() {
  local dir="$1"
  local state="$2"
  local probe="$3"
  local request_line="" line="" path_query="" method="" content_length=""
  # This read is what waits for the browser to hit the callback. nc has already
  # accepted a connection (or is about to on a reused socket), but the countdown
  # starts the instant the serve loop iteration begins — before the user has
  # clicked through the dashboard, minted the key, and been redirected back,
  # which routinely takes far longer than a few seconds. A short timeout here
  # fires first, the handler returns with no HTTP response, and the browser
  # renders ERR_EMPTY_RESPONSE on the reused connection. Wait the full login
  # window so the callback is actually caught. Once the first line arrives the
  # rest of the request follows immediately, so the header/body reads below stay
  # short.
  IFS= read -r -t "${GRAM_HOOKS_LOGIN_TIMEOUT_SECONDS:-240}" request_line || request_line=""
  request_line="${request_line%$'\r'}"
  if [ -z "$request_line" ]; then
    return 0
  fi
  method="${request_line%% *}"
  while IFS= read -r -t 10 line; do
    line="${line%$'\r'}"
    if [ -z "$line" ]; then
      break
    fi
    case "$line" in
      [Cc][Oo][Nn][Tt][Ee][Nn][Tt]-[Ll][Ee][Nn][Gg][Tt][Hh]:*)
        content_length="${line#*:}"
        content_length="${content_length//[[:space:]]/}"
        # A malformed length must be rejected, not digit-stripped into a
        # different valid number that would truncate or garble the body.
        case "$content_length" in
          '' | *[!0-9]*) content_length="" ;;
        esac
        ;;
    esac
  done
  path_query="${request_line#* }"
  path_query="${path_query%% *}"
  case "$path_query" in
    /callback\?*)
      local cb_query="${path_query#*\?}" creds=""
      if [ "$method" = "POST" ]; then
        # read -n, not -N: macOS ships bash 3.2, which lacks -N, and -n reads
        # the exact count anyway because the urlencoded body is newline-free
        # ASCII. The length-of-length guard keeps oversized values out of the
        # arithmetic tests, and the size cap plus timeout keep a hostile
        # local client from ballooning or stalling the capture.
        if [ -n "$content_length" ] && [ "${#content_length}" -le 5 ] && [ "$content_length" -gt 0 ] && [ "$content_length" -le 16384 ]; then
          IFS= read -r -t 10 -n "$content_length" creds || true
        fi
      else
        creds="$cb_query"
      fi
      case "$creds" in
        *api_key=*)
          case "&${cb_query}&" in
            *"&state=${state}&"*)
              printf '%s' "$creds" >"$dir/query.tmp"
              mv "$dir/query.tmp" "$dir/query"
              gram_hooks_login_http_response 200 "$(gram_hooks_login_success_html)"
              ;;
            *)
              gram_hooks_login_http_response 403 ""
              ;;
          esac
          ;;
        *)
          gram_hooks_login_http_response 204 ""
          ;;
      esac
      ;;
    /gram-probe*)
      gram_hooks_login_http_response 200 "gram-hooks-probe-ok:${probe}"
      ;;
    *)
      gram_hooks_login_http_response 204 ""
      ;;
  esac
}

# gram_hooks_login_serve accepts connections one at a time until the callback
# query is captured, a stop file appears, or the request budget runs out. The
# fifo's read (nc stdin) and write (handler stdout) ends open symmetrically
# within each pipeline, and the handler exiting closes the write end — that
# EOF is what makes netcat flavors without socket-close exit (busybox) finish
# the cycle so the next iteration can listen again. A failed nc bind degrades
# to a fast, bounded loop that the probe below detects instead of a hung
# orphan process.
gram_hooks_login_serve() {
  local style="$1"
  local dir="$2"
  local port="$3"
  local state="$4"
  local probe="$5"
  local requests=0
  while [ "$requests" -lt 32 ] && [ ! -e "$dir/stop" ] && [ ! -s "$dir/query" ]; do
    gram_hooks_nc_listen "$style" "$port" <"$dir/fifo" | gram_hooks_login_handle_request "$dir" "$state" "$probe" >"$dir/fifo"
    requests=$((requests + 1))
  done
}

# The probe must see this attempt's marker, not just any HTTP response: if the
# random port is already bound by another local service, nc's bind fails while
# a bare connectivity check against that service would still succeed — and the
# browser would then deliver the freshly minted key to the wrong process.
gram_hooks_login_probe() {
  local port="$1"
  local probe="$2"
  local i=0 body=""
  while [ "$i" -lt 3 ]; do
    i=$((i + 1))
    body="$(curl -s --max-time 2 "http://127.0.0.1:${port}/gram-probe" 2>/dev/null)" || body=""
    case "$body" in
      *"gram-hooks-probe-ok:${probe}"*)
        return 0
        ;;
    esac
    sleep 1
  done
  return 1
}

# gram_hooks_login_stop_server unblocks a listening nc with a loopback poke so
# the serve loop can observe the stop file, then reaps the background job.
gram_hooks_login_stop_server() {
  local port="$1"
  local pid="$2"
  local dir="$3"
  : >"$dir/stop" 2>/dev/null || true
  curl -s -o /dev/null --max-time 1 "http://127.0.0.1:${port}/gram-stop" 2>/dev/null || true
  if [ -n "$pid" ]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
}

gram_hooks_open_browser() {
  local url="$1"
  case "$(uname -s 2>/dev/null)" in
    Darwin)
      if command -v open >/dev/null 2>&1; then
        open "$url" 2>/dev/null && return 0
      fi
      ;;
    *)
      if command -v xdg-open >/dev/null 2>&1; then
        xdg-open "$url" >/dev/null 2>&1 && return 0
      fi
      ;;
  esac
  return 1
}

gram_hooks_cleanup_login() {
  if [ -n "${GRAM_HOOKS_LOGIN_TMPDIR:-}" ]; then
    : >"$GRAM_HOOKS_LOGIN_TMPDIR/stop" 2>/dev/null || true
  fi
  if [ -n "${GRAM_HOOKS_LOGIN_PORT:-}" ]; then
    curl -s -o /dev/null --max-time 1 "http://127.0.0.1:${GRAM_HOOKS_LOGIN_PORT}/gram-stop" 2>/dev/null || true
  fi
  if [ -n "${GRAM_HOOKS_LOGIN_SERVER_PID:-}" ]; then
    kill "$GRAM_HOOKS_LOGIN_SERVER_PID" 2>/dev/null || true
  fi
  if [ -n "${GRAM_HOOKS_LOGIN_TMPDIR:-}" ]; then
    rm -rf "$GRAM_HOOKS_LOGIN_TMPDIR"
  fi
}

# gram_hooks_login mints a hooks-scoped API key via the dashboard browser flow:
# start a one-shot localhost listener, open the dashboard with cli_callback_url
# pointing at it, wait for the api_key redirect, and cache the result with
# gram_hooks_write_auth. Only interactive entry points run this —
# auth_preflight.sh and login.sh export GRAM_HOOKS_INTERACTIVE=1; per-event
# hook senders never block on a browser.
gram_hooks_login() {
  local server_url="$1"
  local project_hint="$2"

  if [ "${GRAM_HOOKS_DISABLE_LOCAL_AUTH:-}" = "1" ]; then
    return 1
  fi
  if [ "${GRAM_HOOKS_INTERACTIVE:-}" != "1" ]; then
    gram_hooks_manual_auth_instructions "$server_url" "$project_hint"
    return 1
  fi
  if [ -n "${CI:-}" ] || [ -n "${SSH_CONNECTION:-}" ] || [ -n "${SSH_TTY:-}" ]; then
    echo "Speakeasy hooks: no local browser available for login. Set GRAM_HOOKS_API_KEY and GRAM_HOOKS_PROJECT_SLUG instead." >&2
    return 1
  fi
  case "$(uname -s 2>/dev/null)" in
    Darwin) ;;
    *)
      if [ -z "${DISPLAY:-}${WAYLAND_DISPLAY:-}" ]; then
        echo "Speakeasy hooks: no graphical session detected; skipping browser login. Set GRAM_HOOKS_API_KEY and GRAM_HOOKS_PROJECT_SLUG instead." >&2
        return 1
      fi
      ;;
  esac
  local dep
  for dep in nc mkfifo curl date; do
    if ! command -v "$dep" >/dev/null 2>&1; then
      echo "Speakeasy hooks: this machine is missing '$dep' for browser login." >&2
      gram_hooks_manual_auth_instructions "$server_url" "$project_hint"
      return 1
    fi
  done

  # A dismissed or failed browser attempt is not retried for a cooldown period
  # (login.sh sets GRAM_HOOKS_LOGIN_FORCE=1 to bypass), so an unattended
  # machine is not spammed with browser tabs on every session start.
  local now last attempt_marker
  attempt_marker="$(gram_hooks_auth_file).login-attempt"
  now="$(date +%s)"
  if [ "${GRAM_HOOKS_LOGIN_FORCE:-}" != "1" ] && [ -r "$attempt_marker" ]; then
    last="$(cat "$attempt_marker" 2>/dev/null)"
    if [ -n "$last" ] && [ "$((now - last))" -lt "${GRAM_HOOKS_LOGIN_COOLDOWN_SECONDS:-21600}" ] 2>/dev/null; then
      echo "Speakeasy hooks: browser login was attempted recently; run the plugin's hooks/login.sh to retry now." >&2
      return 1
    fi
  fi
  mkdir -p "$(dirname "$attempt_marker")" 2>/dev/null || true
  printf '%s' "$now" >"$attempt_marker" 2>/dev/null || true

  # Unguessable per-attempt token: the dashboard echoes it back on the
  # callback and the listener rejects anything without it, so a local
  # process racing the redirect cannot inject its own credentials. Without a
  # cryptographic source the guard would be enumerable, so browser login is
  # refused entirely rather than run with a guessable token.
  local state
  state="$(od -An -N16 -tx1 /dev/urandom 2>/dev/null | tr -d ' \n')"
  if [ -z "$state" ]; then
    state="$(openssl rand -hex 16 2>/dev/null)"
  fi
  if [ -z "$state" ]; then
    echo "Speakeasy hooks: no secure random source for browser login on this machine." >&2
    gram_hooks_manual_auth_instructions "$server_url" "$project_hint"
    return 1
  fi
  # Separate marker for the readiness probe: it is echoed to anyone who asks,
  # so it must never be the state token.
  local probe
  probe="$(od -An -N8 -tx1 /dev/urandom 2>/dev/null | tr -d ' \n')"
  if [ -z "$probe" ]; then
    probe="$(openssl rand -hex 8 2>/dev/null)"
  fi

  GRAM_HOOKS_LOGIN_TMPDIR="$(mktemp -d "${TMPDIR:-/tmp}/gram-hooks-login.XXXXXX")" || return 1
  local dir="$GRAM_HOOKS_LOGIN_TMPDIR"
  if ! mkfifo "$dir/fifo"; then
    rm -rf "$dir"
    GRAM_HOOKS_LOGIN_TMPDIR=""
    return 1
  fi

  local style port tries started=""
  for style in $(gram_hooks_nc_listen_styles); do
    tries=0
    while [ "$tries" -lt 2 ]; do
      tries=$((tries + 1))
      port=$(( (${RANDOM:-17} % 45000) + 20000 ))
      rm -f "$dir/query" "$dir/stop"
      gram_hooks_login_serve "$style" "$dir" "$port" "$state" "$probe" &
      GRAM_HOOKS_LOGIN_SERVER_PID=$!
      GRAM_HOOKS_LOGIN_PORT="$port"
      if gram_hooks_login_probe "$port" "$probe"; then
        started=1
        break 2
      fi
      gram_hooks_login_stop_server "$port" "$GRAM_HOOKS_LOGIN_SERVER_PID" "$dir"
      GRAM_HOOKS_LOGIN_SERVER_PID=""
      GRAM_HOOKS_LOGIN_PORT=""
    done
  done
  if [ -z "$started" ]; then
    rm -rf "$dir"
    GRAM_HOOKS_LOGIN_TMPDIR=""
    echo "Speakeasy hooks: could not start a localhost login listener." >&2
    gram_hooks_manual_auth_instructions "$server_url" "$project_hint"
    return 1
  fi

  # The callback URL carries the state token as its own query parameter; the
  # dashboard preserves it whether it appends the credentials to the query
  # string (legacy) or, per callback_method=post, delivers them as a form
  # body that keeps the API key out of URLs.
  local auth_url="${server_url%/}/?from_cli=true&cli_callback_url=http%3A%2F%2F127.0.0.1%3A${port}%2Fcallback%3Fstate%3D${state}&key_scope=hooks&callback_method=post"
  # Project slugs are URL-safe by construction; anything else would need
  # percent-encoding, so it is dropped rather than corrupt the query string.
  case "$project_hint" in
    "" | *[!A-Za-z0-9._-]*) ;;
    *) auth_url="${auth_url}&project=${project_hint}" ;;
  esac
  # Pin the mint to the plugin's organization (callers set gram_hooks_org_hint
  # from the generated config): in a multi-org browser session the dashboard
  # refuses to mint a key when the active org differs, instead of silently
  # binding this machine's telemetry to whichever org happens to be active.
  case "${gram_hooks_org_hint:-}" in
    "" | *[!A-Za-z0-9._-]*) ;;
    *) auth_url="${auth_url}&organization_id=${gram_hooks_org_hint}" ;;
  esac
  echo "Speakeasy hooks: opening your browser to connect observability hooks." >&2
  echo "If nothing opens, visit: $auth_url" >&2
  # Hand the opener a 0600 file:// redirect instead of the URL itself:
  # process arguments are world-readable (ps, /proc/<pid>/cmdline), and the
  # state token must not leak to other local users who can also reach the
  # loopback listener. The stderr copy above is same-user-only and is the
  # manual completion path, which needs the token to work.
  local launch_url="$auth_url"
  local escaped_url="${auth_url//&/&amp;}"
  if printf '<!doctype html><meta http-equiv="refresh" content="0;url=%s"><title>Speakeasy sign-in</title><a href="%s">Continue to Speakeasy sign-in</a>\n' "$escaped_url" "$escaped_url" >"$dir/open.html" 2>/dev/null; then
    chmod 600 "$dir/open.html" 2>/dev/null || true
    launch_url="$dir/open.html"
  fi
  gram_hooks_open_browser "$launch_url" || true

  local waited=0
  local wait_limit="${GRAM_HOOKS_LOGIN_TIMEOUT_SECONDS:-240}"
  while [ "$waited" -lt "$wait_limit" ] && [ ! -s "$dir/query" ]; do
    sleep 1
    waited=$((waited + 1))
  done

  gram_hooks_login_stop_server "$port" "$GRAM_HOOKS_LOGIN_SERVER_PID" "$dir"
  GRAM_HOOKS_LOGIN_SERVER_PID=""
  GRAM_HOOKS_LOGIN_PORT=""

  local query=""
  if [ -r "$dir/query" ]; then
    query="$(cat "$dir/query" 2>/dev/null)"
  fi
  rm -rf "$dir"
  GRAM_HOOKS_LOGIN_TMPDIR=""
  if [ -z "$query" ]; then
    echo "Speakeasy hooks: browser login did not complete. Run the plugin's hooks/login.sh to try again." >&2
    return 1
  fi

  local api_key="" project="" email="" org="" pair pairs
  IFS='&' read -r -a pairs <<<"$query"
  for pair in "${pairs[@]}"; do
    case "$pair" in
      api_key=*) api_key="$(gram_hooks_urldecode "${pair#api_key=}")" ;;
      project=*) project="$(gram_hooks_urldecode "${pair#project=}")" ;;
      email=*) email="$(gram_hooks_urldecode "${pair#email=}")" ;;
      organization_id=*) org="$(gram_hooks_urldecode "${pair#organization_id=}")" ;;
    esac
  done
  if [ -z "$api_key" ]; then
    echo "Speakeasy hooks: login callback did not include an API key." >&2
    return 1
  fi
  if [ -z "$project" ]; then
    project="$project_hint"
  fi
  # Older dashboards omit organization_id on the callback; the login URL
  # pinned the mint to the plugin's org, so fall back to that hint.
  if [ -z "$org" ]; then
    org="${gram_hooks_org_hint:-}"
  fi
  if ! gram_hooks_write_auth "$server_url" "$api_key" "$project" "$email" "$org"; then
    echo "Speakeasy hooks: could not cache the new hooks API key." >&2
    return 1
  fi
  rm -f "$attempt_marker" 2>/dev/null || true
  echo "Speakeasy hooks: connected${email:+ as $email} (project ${project:-unset})." >&2
  return 0
}

gram_hooks_write_curl_config() {
  local api_key="$1"
  local project="$2"
  gram_hooks_cleanup_auth_config
  auth_config=""
  auth_config_arg=()
  auth_config=$(mktemp "${TMPDIR:-/tmp}/gram-hooks-curl.XXXXXX") || return 1
  chmod 600 "$auth_config" || true
  # curl config quoted strings treat backslash and double quote specially,
  # and the config file is line-oriented; escape the metacharacters and strip
  # CR/LF so a hostile or corrupted cached value cannot break out of the
  # header directive or inject additional config lines.
  api_key="${api_key//\\/\\\\}"
  api_key="${api_key//\"/\\\"}"
  api_key="${api_key//$'\n'/}"
  api_key="${api_key//$'\r'/}"
  project="${project//\\/\\\\}"
  project="${project//\"/\\\"}"
  project="${project//$'\n'/}"
  project="${project//$'\r'/}"
  printf 'header = "Gram-Key: %s"\n' "$api_key" >"$auth_config" # brand-ok: literal historical fixture 33ac912385
  printf 'header = "Gram-Project: %s"\n' "$project" >>"$auth_config" # brand-ok: literal historical fixture 33ac912385
  auth_config_arg=(--config "$auth_config")
}

gram_hooks_cleanup_auth_config() {
  if [ -n "${auth_config:-}" ]; then
    rm -f "$auth_config"
  fi
}
# Installed at source time: scripts sourcing this library must not set their
# own EXIT trap, or it would be overwritten here.
trap 'gram_hooks_cleanup_auth_config; gram_hooks_cleanup_login' EXIT

gram_hooks_prepare_auth() {
  local server_url="$1"
  local project_hint="$2"
  local failure_exit="$3"
  local force="${4:-}"
  local api_key project email

  # Refuse to send credentials over plaintext HTTP; only loopback hosts
  # (local dev servers) are exempt. Same ratchet as auth failures: machines
  # that never authenticated fail open (return 3 also skips the network
  # entirely, so no key can leak), established machines fail closed.
  case "$server_url" in
    https://*) ;;
    http://127.0.0.1 | http://127.0.0.1[:/]* | http://localhost | http://localhost[:/]* | http://\[::1\] | http://\[::1\][:/]*) ;;
    *)
      echo "Speakeasy hooks refused insecure Gram server URL '$server_url'; use https:// (or an http://localhost dev server)." >&2 # brand-ok: literal historical fixture 33ac912385
      if gram_hooks_auth_established; then
        exit "$failure_exit"
      fi
      return 3
      ;;
  esac

  api_key=""
  project=""
  email=""
  GRAM_HOOKS_AUTH_SOURCE=""
  if [ "$force" != "force" ]; then
    api_key="${GRAM_HOOKS_API_KEY:-}"
    project="${GRAM_HOOKS_PROJECT_SLUG:-}"
    if [ -n "$api_key" ]; then
      GRAM_HOOKS_AUTH_SOURCE="env"
    fi
  fi

  if [ -z "$api_key" ]; then
    GRAM_HOOKS_CACHED_API_KEY=""
    GRAM_HOOKS_CACHED_PROJECT=""
    GRAM_HOOKS_CACHED_EMAIL=""
    if [ "$force" != "force" ] && ! gram_hooks_read_auth "$server_url" 2>/dev/null; then
      # gram_hooks_read_auth populates the CACHED_* fields before validating
      # them; a cache rejected for a server or organization mismatch must not
      # leak into the send path below.
      GRAM_HOOKS_CACHED_API_KEY=""
      GRAM_HOOKS_CACHED_PROJECT=""
      GRAM_HOOKS_CACHED_EMAIL=""
    fi
    if [ -n "${GRAM_HOOKS_CACHED_API_KEY:-}" ]; then
      GRAM_HOOKS_AUTH_SOURCE="cache"
    elif [ -n "${gram_hooks_org_key:-}" ]; then
      # No per-user credentials on this machine: fall back to the org-wide
      # hooks key baked into the published plugin so events keep flowing,
      # attributed via the payload's self-reported user_email, instead of
      # degrading to the unauthenticated pass-through. Never cached: a later
      # browser login upgrades this machine to per-user attribution, and a
      # republished plugin swaps the key without stale local state.
      #
      # Interactive entry points (auth_preflight.sh/login.sh of a
      # browser-sign-in-enabled render) offer the browser login FIRST, or
      # fresh installs would silently stay on shared-key attribution
      # forever. The org key doubles as the safety net: a declined,
      # cooled-down, or failed login falls through to it instead of nudging
      # or blocking, and gram_hooks_login's attempt marker keeps session
      # starts from re-opening browser tabs.
      if [ "${GRAM_HOOKS_INTERACTIVE:-}" = "1" ] &&
        gram_hooks_login "$server_url" "$project_hint" &&
        gram_hooks_read_auth "$server_url" 2>/dev/null; then
        GRAM_HOOKS_AUTH_SOURCE="login"
      else
        GRAM_HOOKS_AUTH_SOURCE="org"
        api_key="$gram_hooks_org_key"
        project="$project_hint"
      fi
    else
      if ! gram_hooks_login "$server_url" "$project_hint"; then
        if [ "${GRAM_HOOKS_INTERACTIVE:-}" != "1" ] && gram_hooks_reauth_needed; then
          GRAM_HTTP_CODE=""
          GRAM_HTTP_BODY='{"message":"Speakeasy hooks need to reconnect. Run hooks/login.sh to reconnect hooks."}'
          return 79
        fi
        if gram_hooks_auth_established; then
          echo "Speakeasy hooks could not authenticate with Gram. Run the plugin's hooks/login.sh to reconnect, or set GRAM_HOOKS_API_KEY." >&2 # brand-ok: literal historical fixture 33ac912385
          exit "$failure_exit"
        fi
        echo "Speakeasy hooks are not connected on this machine yet; events are not being recorded. Run the plugin's hooks/login.sh to connect." >&2
        return 3
      fi
      if ! gram_hooks_read_auth "$server_url" 2>/dev/null; then
        echo "Speakeasy hooks could not read Gram authentication after login." >&2 # brand-ok: literal historical fixture 33ac912385
        exit "$failure_exit"
      fi
      GRAM_HOOKS_AUTH_SOURCE="login"
    fi
    if [ "$GRAM_HOOKS_AUTH_SOURCE" != "org" ]; then
      api_key="${GRAM_HOOKS_CACHED_API_KEY:-}"
      # An explicit env project selection outranks the project the key was
      # cached with; the cached project only outranks the baked default, so a
      # login-time project choice survives sends but GRAM_HOOKS_PROJECT_SLUG
      # still switches projects without forcing a re-login.
      project="${GRAM_HOOKS_PROJECT_SLUG:-${GRAM_HOOKS_CACHED_PROJECT:-}}"
      email="${GRAM_HOOKS_CACHED_EMAIL:-}"
    fi
  fi

  if [ -z "$project" ]; then
    project="$project_hint"
  fi
  if [ -z "$api_key" ] || [ -z "$project" ]; then
    echo "Speakeasy hooks are missing Gram authentication or project selection." >&2 # brand-ok: literal historical fixture 33ac912385
    exit "$failure_exit"
  fi

  if ! gram_hooks_write_curl_config "$api_key" "$project"; then
    echo "Speakeasy hooks could not prepare Gram authentication." >&2 # brand-ok: literal historical fixture 33ac912385
    exit "$failure_exit"
  fi

  if [ -n "$email" ]; then
    export GRAM_HOOKS_AUTH_EMAIL="$email"
  fi
}

gram_hooks_post_authenticated() {
  local server_url="$1"
  local payload="$2"
  local max_time="$3"
  local project_hint="$4"
  local failure_exit="$5"
  shift 5

  # Return 78 when this machine has never authenticated (ratchet fail-open):
  # callers emit a pass-through response instead of blocking. Return 79 when a
  # rejected cached key was cleared and the caller should surface reconnect.
  # Other established-auth failures still fail closed by exiting from within.
  gram_hooks_prepare_auth "$server_url" "$project_hint" "$failure_exit"
  local prepare_status=$?
  if [ "$prepare_status" -ne 0 ]; then
    GRAM_HTTP_CODE=""
    if [ "$prepare_status" -ne 79 ]; then
      GRAM_HTTP_BODY=""
    fi
    if [ "$prepare_status" -eq 79 ]; then
      return 79
    fi
    return 78
  fi
  gram_http_post "${server_url}/rpc/hooks.ingest" "$payload" "$max_time" \
    "$@" \
    ${auth_config_arg[@]+"${auth_config_arg[@]}"}
  local first_status="$GRAM_HTTP_CODE"
  # Retry through the browser-login cache only when the rejected credentials
  # came from it. Explicit GRAM_HOOKS_API_KEY values take
  # precedence over the cache on every send, so a re-login can never replace
  # them: a rejected configured key must fall through to the caller's non-2xx
  # handling (fail closed) rather than wipe the cache and downgrade to the
  # never-authenticated pass-through. The baked org-wide key is the same
  # class: there is no cache to wipe and re-preparing would retry the very
  # key that was just rejected. When the rejected key DID come from the
  # cache, the force retry below resolves through the org-wide fallback, so
  # one broken personal key does not stop events flowing.
  if { [ "$first_status" = "401" ] || [ "$first_status" = "403" ]; } \
    && [ -z "${GRAM_HOOKS_API_KEY:-}" ] \
    && [ "${GRAM_HOOKS_AUTH_SOURCE:-}" != "org" ] \
    && [ "${GRAM_HOOKS_DISABLE_LOCAL_AUTH:-}" != "1" ]; then
    gram_hooks_forget_auth
    gram_hooks_mark_reauth_needed
    # Noninteractive senders surface the reconnect nudge only when there is
    # no org-wide key to retry through; with one baked in, the forced
    # re-prepare below resolves to it and the event still goes out.
    if [ "${GRAM_HOOKS_INTERACTIVE:-}" != "1" ] && [ -z "${gram_hooks_org_key:-}" ]; then
      GRAM_HTTP_CODE="$first_status"
      return 79
    fi
    if ! gram_hooks_prepare_auth "$server_url" "$project_hint" "$failure_exit" force; then
      GRAM_HTTP_CODE="$first_status"
      return 78
    fi
    # The wiped cache held this machine's authenticated identity: the org
    # key never attributes to its owner, and the canonical payload was built
    # before the cache was cleared. The first prepare_auth exported the
    # cached login email, so stamp it into source.user_email — replacing a
    # self-reported provider email, not just filling an absent one. Under
    # the personal key an unresolvable self-reported email fell back to the
    # key owner (this same login identity); the shared org key has no owner
    # fallback, so deferring to a provider email that resolves to no Gram # brand-ok: literal historical fixture 33ac912385
    # user would run user-scoped policies with an empty user exactly on
    # stale-cache recovery. The source object is machine-built by
    # gram_hooks_build_canonical_payload with user_email as its final
    # member, so the rewrite is positional, not a payload-wide search: the
    # raw section keeps the provider's own user_email untouched.
    if [ -n "${GRAM_HOOKS_AUTH_EMAIL:-}" ]; then
      local stamped_email stamped_rest stamped_source stamped_head
      stamped_email="$(printf '%s' "$GRAM_HOOKS_AUTH_EMAIL" | gram_hooks_json_escape_string)"
      stamped_source="${payload%%'},"event":{'*}"
      case "$stamped_source" in
        *'"user_email":"'*)
          stamped_head="${stamped_source%',"user_email":"'*}"
          if [ "$stamped_head" != "$stamped_source" ]; then
            stamped_rest="${payload#"$stamped_source"}"
            payload="${stamped_head}"',"user_email":"'"$stamped_email"'"'"$stamped_rest"
          else
            echo "Speakeasy hooks: unexpected canonical source; org-key retry keeps the self-reported user_email." >&2
          fi
          ;;
        *)
          stamped_rest="${payload#'{"schema_version":"hook.ingest.v1","source":{'}"
          if [ "$stamped_rest" != "$payload" ]; then
            payload='{"schema_version":"hook.ingest.v1","source":{"user_email":"'"$stamped_email"'",'"$stamped_rest"
          else
            echo "Speakeasy hooks: unexpected canonical envelope; org-key retry sent without stamped user_email." >&2
          fi
          ;;
      esac
    fi
    gram_http_post "${server_url}/rpc/hooks.ingest" "$payload" "$max_time" \
      "$@" \
      ${auth_config_arg[@]+"${auth_config_arg[@]}"}
  fi
}
