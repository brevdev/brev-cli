#!/usr/bin/env bash
# Run the opt-in certificate connection test on a disposable Linux/WSL host.
# Usage: sudo bash tests/wsl/ssh-cert.sh BREV_BIN TESTBINS_DIR native|windows
set -euo pipefail

brev="$(realpath "${1:?usage: ssh-cert.sh BREV_BIN TESTBINS_DIR native|windows}")"
testbins="$(realpath "${2:?usage: ssh-cert.sh BREV_BIN TESTBINS_DIR native|windows}")"
mode="${3:?usage: ssh-cert.sh BREV_BIN TESTBINS_DIR native|windows}"
[[ "$mode" == native || "$mode" == windows ]] || { echo 'mode must be native or windows' >&2; exit 1; }
[[ "$EUID" == 0 ]] || { echo 'run as root on a disposable test host' >&2; exit 1; }

# The account has no authorized keys and the fixture sshd disables passwords.
# Give it an unlocked account so sshd can accept certificates with UsePAM=no.
if ! id brev-wsl-ci >/dev/null 2>&1; then
  useradd --create-home --shell /bin/sh brev-wsl-ci
fi
passwd -d brev-wsl-ci >/dev/null
mkdir -p /run/sshd

BREV_SSH_CERT_E2E="$mode" BREV_TEST_BINARY="$brev" \
  "$testbins/pkg_ssh.test" -test.v -test.count=1 -test.timeout=3m \
  -test.run '^TestSSHCertificateConnection$'
