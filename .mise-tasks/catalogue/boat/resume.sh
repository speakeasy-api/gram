#!/usr/bin/env bash

#MISE description="Start missing services in an initialised Boat catalogue stack, without reseeding"

set -euo pipefail
# shellcheck source=.mise-tasks/catalogue/boat/_stack.sh
source "${BASH_SOURCE[0]%/*}/_stack.sh"

check_guest
[[ -f $state/ready ]] || fail 'No completed bootstrap in this checkout.'
phase=ownership
[[ -s local/devidp/devidp.db && ! -L local/devidp/devidp.db ]] || fail 'Missing or linked IDP database.'
identity | cmp -s - "$state/ready" || fail 'Guest, schema, configuration or containers changed. Use a new guest.'
phase=infrastructure
compose start "${services[@]}"
wait_infra
counts | cmp -s - "$state/seed-counts" || fail 'Seed counts changed. Refusing to repair or reseed.'
start_apps resume
echo "Catalogue ready: $GRAM_SITE_URL ($(counts) projects/users)"
