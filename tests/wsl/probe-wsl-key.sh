#!/usr/bin/env bash
# Checks that Windows ssh-keygen loads a plain private key written from WSL
# under the Windows user's home. ssh-keygen -y applies the same permission
# check ssh uses for IdentityFile. This is a prerequisite for cert files
# written by `brev mint-cert`; it does not load a certificate.
#
# Usage (inside WSL): tests/wsl/probe-wsl-key.sh [WINDOWS_SSH_KEYGEN]
#   WINDOWS_SSH_KEYGEN defaults to /mnt/c/Windows/System32/OpenSSH/ssh-keygen.exe
# Informational: used by the WSL job in .github/workflows/windows-parity.yml.
set -euo pipefail

win_keygen="${1:-/mnt/c/Windows/System32/OpenSSH/ssh-keygen.exe}"

winhome="$(wslpath "$(cmd.exe /c 'echo %USERPROFILE%' 2>/dev/null | tr -d '\r')")"
dir="$winhome/.brev/probe"
key="$dir/id_ed25519"
mkdir -p "$dir"
trap 'rm -f "$key" "$key.pub"' EXIT

rm -f "$key" "$key.pub"
ssh-keygen -q -t ed25519 -N '' -f "$key"
chmod 600 "$key"
echo "wrote $key"

"$win_keygen" -y -f "$(wslpath -w "$key")" > /dev/null
echo "Windows ssh-keygen loaded the WSL-written key"
