#!/usr/bin/env bash
# GitHub Actions step shell that runs a step's script inside WSL.
#
# Used from .github/workflows/windows-parity.yml as
#   shell: wsl.exe -d <distro> --exec /usr/local/bin/wsl-gh-shell {0}
# The runner passes {0} as a Windows path (e.g. D:\a\_temp\abc), so convert it
# with wslpath, strip any CRLF the runner wrote, and run it with bash -eo
# pipefail like the runner's built-in bash shell.
set -euo pipefail

src="$(wslpath -u "$1")"
script="$(mktemp)"
trap 'rm -f "$script"' EXIT
tr -d '\r' < "$src" > "$script"
bash --noprofile --norc -eo pipefail "$script"
