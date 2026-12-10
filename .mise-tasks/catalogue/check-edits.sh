#!/usr/bin/env bash

#MISE description="Fail when a catalogue version file that exists on the base ref has its server URLs or auth fields changed in place (default base: origin/main)"
#MISE dir="{{ config_root }}"

set -euo pipefail

# Usage: mise run catalogue:check-edits [-base <git ref>]
# See server/internal/mcpregistry/catalogue/README.md, Versions.
exec go run ./server/cmd/tools/catalogue_check_edits "$@"
