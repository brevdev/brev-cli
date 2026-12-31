#!/usr/bin/env bash
# Runs prebuilt Go test binaries and reports every failing package.
#
# Usage: tests/wsl/unit-tests.sh TESTBINS_DIR SRC_DIR
#   TESTBINS_DIR  holds <name>.test binaries and manifest.txt, whose lines are
#                 "<name>.test <package dir>" (built by the build-linux job)
#   SRC_DIR       a checkout of the repo; each test runs in its package dir so
#                 testdata/ resolves
#
# Used by the WSL job in .github/workflows/windows-parity.yml, which has no Go
# toolchain inside WSL. Runs anywhere the binaries can run.
set -uo pipefail

testbins="${1:?usage: unit-tests.sh TESTBINS_DIR SRC_DIR}"
src="${2:?usage: unit-tests.sh TESTBINS_DIR SRC_DIR}"

# Packages whose tests can't run from a prebuilt binary.
# pkg/integration shells out to `go run`, which needs a Go toolchain.
skip=(pkg/integration)

failed=()
count=0
while read -r name rel; do
  [ -z "${name:-}" ] && continue
  if [[ " ${skip[*]} " == *" $rel "* ]]; then
    echo "skip $rel (needs a go toolchain)"
    continue
  fi
  count=$((count + 1))
  echo "::group::$rel"
  if (cd "$src/$rel" && "$testbins/$name" -test.count=1); then
    echo "::endgroup::"
  else
    echo "::endgroup::"
    echo "::error::unit tests failed in $rel"
    failed+=("$rel")
  fi
done < "$testbins/manifest.txt"

if [ "$count" -eq 0 ]; then
  echo "::error::no test binaries found in $testbins/manifest.txt"
  exit 1
fi
if [ ${#failed[@]} -gt 0 ]; then
  printf 'failed: %s\n' "${failed[@]}"
  exit 1
fi
echo "all $count packages passed"
