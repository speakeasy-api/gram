#!/usr/bin/env bash

#MISE description="Export unattributed ClickHouse risk findings to a CSV, or backfill their attribution from one"
#MISE dir="{{ config_root }}"

# Takes the step (export or backfill) followed by its flags, for example
# `mise run backfill:risk-finding-attribution backfill -in findings.csv`.
# GRAM_DATABASE_URL and CLICKHOUSE_PASSWORD are read from the environment;
# see server/cmd/tools/migrations/RISK_FINDING_ATTRIBUTION_BACKFILL.md.

set -euo pipefail

exec go run ./server/cmd/tools/migrations risk-finding-attribution "$@"
