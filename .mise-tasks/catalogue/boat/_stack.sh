#!/usr/bin/env bash

# Sourced by init and resume only. This directory is private to one disposable guest.
state=$PWD/local/cache/boat
services=(gram-db gram-cache gram-temporal clickhouse pubsub-emulator)
phase=preflight
set -E
trap 'echo "Boat catalogue failed during $phase. Check guest logs in $state." >&2' ERR

fail() { echo "$1" >&2; exit 1; }

check_guest() {
  [[ $(uname -s) == Linux && ${BOAT_ID:-} =~ ^bx_[a-z0-9]+$ ]] || fail 'Requires a disposable Boat guest.'
  [[ -z ${DOCKER_HOST:-}${DOCKER_CONTEXT:-}${ATLAS_TOKEN:-}${ATLAS_CLOUD_TOKEN:-} && ! -e $HOME/.atlas ]] || fail 'Expected local Docker and no Atlas credentials.'
  [[ ! -L local && ! -L local/cache && ! -L $state && ! -L mise.local.toml ]] || fail 'Refusing linked stack state.'
  [[ -z ${DOCKER_CONFIG:-} ]] || fail 'Expected default local Docker configuration.'
  [[ $GRAM_DATABASE_URL == 'postgres://gram:gram@127.0.0.1:5439/gram?sslmode=disable&search_path=public' &&
     $GRAM_DATABASE_READ_REPLICA_URL == "$GRAM_DATABASE_URL" && $DB_HOST == 127.0.0.1 &&
     $GRAM_CLICKHOUSE_URL == 'clickhouse://gram:gram@127.0.0.1:9440/gram?secure=true&skip_verify=true' &&
     $GRAM_CLICKHOUSE_GOMIGRATE_URL == 'clickhouse://127.0.0.1:9440?database=gram&username=gram&password=gram&secure=true&skip_verify=true&x-multi-statement=true' &&
     $CLICKHOUSE_HOST == 127.0.0.1 && $CLICKHOUSE_READ_HOST == 127.0.0.1 &&
     $GRAM_REDIS_CACHE_ADDR == 127.0.0.1:5445 && $TEMPORAL_ADDRESS == 127.0.0.1:17233 &&
     $PUBSUB_EMULATOR_HOST == localhost:8088 && $GRAM_DEVIDP_DB == "file:$PWD/local/devidp/devidp.db" &&
     $GRAM_INFRA_BIND_IP == 127.0.0.1 && $GRAM_BIND_IP == 127.0.0.1 &&
     $GRAM_SITE_URL == https://localhost:5173 && $GRAM_SERVER_URL == https://localhost:8080 &&
     $GRAM_DEVIDP_BACKEND == local && $GRAM_DEVIDP_EXTERNAL_URL == https://localhost:35291 ]] || fail 'Refusing non-default database or application targets.'
  project="catalogue_${BOAT_ID}"
  umask 077
}

require_empty_docker() {
  local containers volumes
  containers=$(docker ps -aq)
  volumes=$(docker volume ls -q)
  [[ -z $containers && -z $volumes ]] || fail 'Expected an empty Docker daemon.'
}

# Use the same daemon even when the default Docker context points elsewhere.
socket=unix:///var/run/docker.sock
docker() {
  timeout -k 1 "${probe_timeout:-30}" docker --host "$socket" "$@"
}

clean() {
  env -i HOME="$HOME" USER="$USER" PATH="$PATH" BOAT_ID="$BOAT_ID" MISE_AUTO_INSTALL=false MISE_QUIET=1 GOMAXPROCS=3 \
    GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=user.name GIT_CONFIG_VALUE_0='Catalogue Guest' \
    GIT_CONFIG_KEY_1=user.email GIT_CONFIG_VALUE_1=catalogue@example.test "$@"
}

compose() {
  clean mise exec -- docker --host "$socket" compose --env-file /dev/null -p "$project" -f compose.yml -f compose.shared.yml -f "$state/certs.yml" "$@"
}

pg() {
  local input=()
  if [[ $1 == --stdin ]]; then input=(-i); shift; fi
  docker exec "${input[@]}" "$project-gram-db-1" psql -X -v ON_ERROR_STOP=1 -U gram -d gram "$@"
}
ch() { docker exec "$project-clickhouse-1" clickhouse-client -d gram --query "$1"; }
counts() { pg -Atc 'SELECT (SELECT count(*) FROM projects), (SELECT count(*) FROM users)'; }

# Ask Go for actual source and embedded files, including untracked catalogue entries.
build_inputs() {
  local field template='{{if and .Module .Module.Main}}'
  for field in GoFiles CgoFiles CFiles HFiles SFiles EmbedFiles; do
    template+="{{range .$field}}"'{{printf "%s/%s\x00" $.Dir .}}{{end}}'
  done
  # Strip go list's package separators before sorting the absolute paths.
  sha256sum go.mod go.sum .mise-tasks/catalogue/boat/db-ready.go
  clean mise exec -- go list -buildvcs=false -deps -f "${template}{{end}}" ./server ./dev-idp |
    sed -z 's/^\n*//; /^$/d' | LC_ALL=C sort -zu | xargs -0 -r sha256sum | sha256sum
}

# Compare exact container IDs and their immutable mounts, not just reusable Compose names.
identity() {
  echo "$BOAT_ID $PWD"
  build_inputs
  sha256sum "$state/api" "$state/idp" "$state/db-ready" "$state/owner"
  stat -c '%d:%i' local/devidp/devidp.db
  sha256sum mise.toml mise.local.toml compose.yml compose.shared.yml "$state/certs.yml" server/database/schema.sql server/clickhouse/local/golang_migrate/*.sql
  local service
  for service in "${services[@]}"; do
    docker inspect --type container --format '{{.Id}}' "$project-$service-1"
  done
}

wait_for() {
  local deadline=$((SECONDS + 180)) probe_timeout
  phase=$1
  shift
  while (( SECONDS < deadline )); do
    probe_timeout=$((deadline - SECONDS))
    (( probe_timeout > 0 )) || break
    if "$@" >/dev/null; then return; fi
    (( SECONDS + 2 < deadline )) || break
    sleep 2
  done
  fail "Timed out waiting for $phase. See $state."
}

healthy() { [[ $(docker inspect -f '{{.State.Health.Status}}' "$project-$1-1") == healthy ]]; }
redis_ready() { [[ $(docker exec -e REDISCLI_AUTH="$GRAM_REDIS_CACHE_PASSWORD" "$project-gram-cache-1" redis-cli -p 35299 ping) == PONG ]]; }

wait_infra() {
  wait_for databases "$state/db-ready"
  wait_for redis redis_ready
  wait_for temporal healthy gram-temporal
  wait_for pubsub healthy pubsub-emulator
  phase=ownership
  [[ $(compose port gram-db 5432) == 127.0.0.1:5439 && $(compose port clickhouse 9440) == 127.0.0.1:9440 ]] || fail 'Unexpected database port mapping.'
  [[ $(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/var/lib/postgresql"}}{{.Name}}{{end}}{{end}}' "$project-gram-db-1") == "${project}_postgres18_data" &&
     $(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/var/lib/clickhouse"}}{{.Name}}{{end}}{{end}}' "$project-clickhouse-1") == "${project}_clickhouse_data" ]] || fail 'Unexpected database volumes.'
}

probe() { curl --noproxy '*' -fsS --max-time 3 "$1" >/dev/null 2>&1; }

# Vite is a child of the task runner, so verify the listener, not the launcher PID.
owned() {
  local port=$1 marker=$2 listeners line pid
  listeners=$(ss -H -ltnp "sport = :$port") || fail 'Cannot inspect listeners.'
  [[ -n $listeners ]] || return 1
  while IFS= read -r line; do
    [[ $line =~ pid=([0-9]+) ]] || fail "Unknown listener on $port."
    pid=${BASH_REMATCH[1]}
    grep -Fzxq "CATALOGUE_OWNER=$marker" "/proc/$pid/environ" || fail "Foreign listener on $port."
  done <<< "$listeners"
}

app_ready() {
  owned "$1" "$3" && owned "$2" "$3" && probe "$4"
}

start_app() {
  local name=$1 dir=$2 port=$3 control=$4 url=$5 marker
  shift 5
  marker="$(cat "$state/owner"):$name"
  if ! owned "$port" "$marker" && ! owned "$control" "$marker"; then
    (cd "$dir" && clean env CATALOGUE_OWNER="$marker" setsid -f mise exec -- "$@" </dev/null >"$state/$name.log" 2>&1)
  fi
  wait_for "$name" app_ready "$port" "$control" "$marker" "$url"
}

start_apps() {
  local db=$GRAM_DEVIDP_DB dir=dev-idp
  if [[ $1 == resume ]]; then
    # ParseDB strips one file: prefix. Use a basename so the IDP's MkdirAll
    # sees only '.', while SQLite receives a URI that forbids creation.
    dir=local/devidp
    db='file:file:devidp.db?mode=rw'
  fi
  start_app idp "$dir" 35291 35292 http://127.0.0.1:35292/healthz "$state/idp" --db "$db"
  start_app api server 8080 8081 http://127.0.0.1:8081/healthz "$state/api" start
  start_app dashboard . 5173 5173 "$GRAM_SITE_URL" bash .mise-tasks/start/dashboard.sh
}
