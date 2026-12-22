#!/usr/bin/env bash
# Runs smoke cases against a brev binary and reports every failure.
#
# Usage: tests/wsl/smoke.sh BREV_BIN CASES_FILE
# See tests/wsl/smoke-cases.txt for the case format. Used by the WSL job in
# .github/workflows/windows-parity.yml, but runs anywhere.
set -uo pipefail

brev="${1:?usage: smoke.sh BREV_BIN CASES_FILE}"
cases="${2:?usage: smoke.sh BREV_BIN CASES_FILE}"

# Isolate both saved credentials and environment-based authentication.
HOME="$(mktemp -d)"
export HOME
unset BREV_API_KEY
trap 'rm -rf "$HOME"' EXIT

trim() {
  local s="$1"
  s="${s#"${s%%[![:space:]]*}"}"
  s="${s%"${s##*[![:space:]]}"}"
  printf '%s' "$s"
}

fail=0
count=0
lineno=0
while IFS= read -r line || [ -n "$line" ]; do
  lineno=$((lineno + 1))
  [[ "$line" =~ ^[[:space:]]*(#|$) ]] && continue

  IFS='|' read -r name want pattern args extra <<< "$line"
  name="$(trim "$name")"
  want="$(trim "$want")"
  pattern="$(trim "$pattern")"
  args="$(trim "${args:-}")"
  if [ -z "$name" ] || [ -z "$pattern" ] || [ -n "${extra:-}" ] ||
     { [ "$want" != 0 ] && [ "$want" != nonzero ]; }; then
    echo "::error::$cases:$lineno: malformed case: $line"
    fail=1
    continue
  fi
  count=$((count + 1))

  # Word splitting of args is intended: cases hold plain brev arguments.
  # shellcheck disable=SC2086
  out="$("$brev" $args 2>&1 < /dev/null)"
  code=$?

  if { [ "$want" = 0 ] && [ "$code" -ne 0 ]; } || { [ "$want" = nonzero ] && [ "$code" -eq 0 ]; }; then
    echo "::error::$name: exit $code, want $want"
  elif ! grep -qE -- "$pattern" <<< "$out"; then
    echo "::error::$name: output missing /$pattern/"
  else
    echo "ok: $name (exit $code)"
    continue
  fi
  fail=1
  echo "$out" | head -20
done < "$cases"

if [ "$count" -eq 0 ]; then
  echo "::error::no smoke cases found in $cases"
  fail=1
fi
exit "$fail"
