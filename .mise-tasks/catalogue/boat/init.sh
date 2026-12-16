#!/usr/bin/env bash

#MISE description="Build and seed a catalogue stack once in an empty disposable Boat guest"

set -euo pipefail
# shellcheck source=.mise-tasks/catalogue/boat/_stack.sh
source "${BASH_SOURCE[0]%/*}/_stack.sh"

check_guest
[[ ! -e $state && ! -e mise.local.toml && ! -e local/devidp && ! -e local/ssl ]] || fail 'Existing or partial stack. Use resume or a new guest.'
require_empty_docker
mkdir -p local/cache
mkdir -m 700 "$state"

# Do not pass checkout credentials, provider keys or the calling shell's env to builds.
phase=dependencies
clean mise install aube nodejs go gomigrate github:FiloSottile/mkcert npm:@playwright/cli
clean mise run install:aube
phase=build
cat /proc/sys/kernel/random/uuid >"$state/owner"
build_inputs >"$state/build-inputs"
clean mise exec -- go build -buildvcs=false -o "$state/db-ready" .mise-tasks/catalogue/boat/db-ready.go
clean mise exec -- go build -buildvcs=false -o "$state/idp" ./dev-idp
clean mise exec -- go build -buildvcs=false -o "$state/api" ./server

phase=configuration
clean mise set --file mise.local.toml \
  CLICKHOUSE_MIGRATION_ENGINE=golang-migrate \
  CLICKHOUSE_READ_CA_FILE="$state/certs/ca-cert.pem" \
  GRAM_ASSISTANT_RUNTIME_PROVIDER=local \
  GRAM_ASSISTANT_RUNTIME_OCI_IMAGE=gram-assistant-runtime:dev
for task in encryption tunnel-identity network-ingress devidp tls; do
  clean mise run "zero:$task" >"$state/$task.log" 2>&1
done
# Mount fresh TLS material without modifying the checked-in local development keys.
mkdir -m 755 "$state/certs"
clean mise exec -- mkcert -cert-file "$state/certs/server-cert.pem" -key-file "$state/certs/server-key.pem" localhost 127.0.0.1
cp "$(clean mise exec -- mkcert -CAROOT)/rootCA.pem" "$state/certs/ca-cert.pem"
chmod 644 "$state/certs/"*cert.pem
sudo -n chown 101:101 "$state/certs/server-key.pem"
cat >"$state/certs.yml" <<'YAML'
services:
  clickhouse:
    volumes:
      - ./local/cache/boat/certs:/etc/clickhouse-server/certs:ro
YAML

phase=infrastructure
# Installation can take minutes. Refuse any state that appeared in the meantime.
require_empty_docker
compose up -d --no-deps "${services[@]}"
wait_infra
[[ $(pg -Atc 'SELECT count(*) FROM pg_tables WHERE schemaname=current_schema()') == 0 ]] || fail 'PostgreSQL is not empty.'
tables=$(ch 'SHOW TABLES')
[[ -z $tables ]] || fail 'ClickHouse is not empty.'
phase=schema
pg --stdin -1 -q -f - < server/database/schema.sql
clean mise run clickhouse:migrate --engine golang-migrate
# The seed stores OAuth values only under organization keys, so the credential must exist first.
clean COMPOSE_PROJECT_NAME="$project" mise run zero:org-encryption >"$state/org-encryption.log" 2>&1
phase=seed
(
  cd server
  clean mise exec -- "$state/api" demo-seed --local --database-url "$GRAM_DATABASE_URL"
  clean mise exec -- "$state/api" app-seed --database-url "$GRAM_DATABASE_URL"
) >"$state/seed.log" 2>&1
counts >"$state/seed-counts"
grep -Eq '^[1-9][0-9]*\|[1-9][0-9]*$' "$state/seed-counts" || fail 'Missing local seed data.'
start_apps init
identity >"$state/ready.tmp"
build_inputs | cmp -s - "$state/build-inputs" || fail 'Build inputs changed during init.'
mv "$state/ready.tmp" "$state/ready"
echo "Catalogue ready: $GRAM_SITE_URL ($(counts) projects/users)"
