# WSL tests

Tests the WSL job in `.github/workflows/windows-parity.yml` runs. The workflow
only sets up WSL and calls these scripts; the cases and assertions live here.
Each script takes the binary or paths under test as arguments.

| Script | Runs in | What it checks |
|---|---|---|
| `unit-tests.sh TESTBINS_DIR SRC_DIR` | WSL / Linux | Runs prebuilt Go test binaries listed in `TESTBINS_DIR/manifest.txt`, each in its package dir. Skips `pkg/integration`, which needs a Go toolchain. |
| `smoke.sh BREV_BIN CASES_FILE` | WSL / Linux / macOS | Runs `brev` logged out, with a fresh `HOME`, against the cases in `smoke-cases.txt`, checking exit codes and output. |
| `probe-openssh-version.ps1` | Windows | Prints the Windows OpenSSH client version. |
| `probe-match-exec.ps1 -Distro NAME` | Windows with WSL | Checks that Windows `ssh.exe` runs `wsl.exe` from `Match exec` and honors its exit code. |
| `probe-wsl-key.sh [WINDOWS_SSH_KEYGEN]` | WSL | Checks that Windows `ssh-keygen` loads a plain private key written from WSL under the Windows home. |

The probes are informational prerequisites for SSH certificate auth from
Windows editors on WSL. They don't mint a certificate, authenticate with one,
or open a VS Code / Cursor session.

## Running locally

Smoke test, against a local build:

```bash
go build -o /tmp/brev -ldflags "-X github.com/brevdev/brev-cli/pkg/cmd/version.Version=dev-wsl" .
bash tests/wsl/smoke.sh /tmp/brev tests/wsl/smoke-cases.txt
```

Unit tests from prebuilt binaries (Linux or WSL), the way CI runs them:

```bash
mkdir -p /tmp/testbins && : > /tmp/testbins/manifest.txt
for pkg in $(go list ./pkg/...); do
  rel="${pkg#github.com/brevdev/brev-cli/}"; name="$(echo "$rel" | tr / _).test"
  go test -c -o "/tmp/testbins/$name" "$pkg"
  [ -f "/tmp/testbins/$name" ] && echo "$name $rel" >> /tmp/testbins/manifest.txt
done
bash tests/wsl/unit-tests.sh /tmp/testbins "$PWD"
```

The Windows probes need a Windows machine with WSL:

```powershell
./tests/wsl/probe-openssh-version.ps1
./tests/wsl/probe-match-exec.ps1 -Distro Ubuntu-22.04
wsl.exe -d Ubuntu-22.04 -e bash tests/wsl/probe-wsl-key.sh
```

To add a smoke case, add a line to `smoke-cases.txt`; the format is described
at the top of that file.
