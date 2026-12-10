#!/usr/bin/env bash

#MISE description="Test gateway code mode through the real Rust/Monty runtime"
#MISE depends=["build:code-runner"]
#MISE dir="{{ config_root }}"

#USAGE flag "--monty-bin <path>" env="GRAM_MONTY_TEST_BIN" help="Executable built from the pinned OSS Monty revision"
#USAGE arg "[args]..." help="Additional go test arguments"

set -euo pipefail
export GRAM_CODE_RUNNER_TEST_BIN="$MISE_PROJECT_ROOT/agents/code-runner/target/debug/gram-code-runner"
export GRAM_MONTY_TEST_BIN="${usage_monty_bin:-$MISE_PROJECT_ROOT/agents/code-runner/target/monty/bin/monty}"
if [ "${1:-}" = "--monty-bin" ]; then
  shift 2
elif [[ "${1:-}" == --monty-bin=* ]]; then
  shift
fi
test -x "$GRAM_MONTY_TEST_BIN" || { echo "Run mise run build:monty or supply --monty-bin" >&2; exit 1; }

# Run only the tests that the codemodeintegration tag adds. Server CI already
# runs the rest of these packages' tests, which do not use the runtime.
packages=(./internal/codemode ./internal/mcp ./cmd/gram)
test_files() {
  go -C server list "$@" -f '{{$dir := .Dir}}{{range .TestGoFiles}}{{$dir}}/{{.}}{{"\n"}}{{end}}{{range .XTestGoFiles}}{{$dir}}/{{.}}{{"\n"}}{{end}}' "${packages[@]}" | sort
}
untagged="$(test_files)"
tagged="$(test_files -tags=codemodeintegration)"
added="$(comm -13 <(echo "$untagged") <(echo "$tagged") | sed '/^$/d')"
tests=""
while IFS= read -r file; do
  [ -n "$file" ] || continue
  names="$(sed -nE '/^func TestMain\(/d; s/^func (Test[^(]*)\(.*/\1/p' "$file")"
  [ -n "$names" ] || continue # a tagged file may hold only helpers
  tests+="${tests:+|}${names//$'\n'/|}"
done <<<"$added"
[ -n "$tests" ] || { echo "No codemodeintegration tests found" >&2; exit 1; }

exec mise run test:server -tags=codemodeintegration "${packages[@]}" -run "^($tests)\$" "$@"
