#!/usr/bin/env bash

#MISE description="Export an environment's MCP registry entries and icons into catalogue entry files (read-only; staff with database and bucket access)"
#MISE dir="{{ config_root }}"

set -euo pipefail

# Offline operator tool: not part of the server binary. Flags have no
# environment fallbacks; see server/internal/mcpregistry/catalogue/README.md.
exec go run ./server/cmd/tools/catalogue_export "$@"
