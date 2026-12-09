#!/usr/bin/env bash

#MISE description="Run the platform's public OAuth discovery against MCP endpoints and print a catalogue entry's auth fields (read-only, no credentials)"
#MISE dir="{{ config_root }}"

set -euo pipefail

# Exit 0: paste the printed fields into _meta."com.speakeasy.ai/catalog".
# Exit 2: leave the auth fields out. Exit 1: usage or build error.
# See the authoring-catalogue-entries skill.
#
# Build then exec, because `go run` turns every non-zero child status into 1.
bin_dir="$(mktemp -d)"
trap 'rm -rf "$bin_dir"' EXIT
go build -o "$bin_dir/catalogue_discover" ./server/cmd/tools/catalogue_discover
status=0
"$bin_dir/catalogue_discover" "$@" || status=$?
exit "$status"
