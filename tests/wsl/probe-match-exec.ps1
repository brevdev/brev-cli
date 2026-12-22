# Checks that Windows ssh.exe can run wsl.exe from a `Match exec` line and
# honors its exit code. This is a prerequisite for cert-based entries in the
# Windows ssh config. It does not mint a cert or authenticate to a server.
#
# Usage (pwsh on Windows with WSL): tests/wsl/probe-match-exec.ps1 -Distro Ubuntu-22.04
# Informational: used by the WSL job in .github/workflows/windows-parity.yml.
param(
  [Parameter(Mandatory = $true)][string]$Distro
)
$ErrorActionPreference = 'Stop'

# A real connection attempt, not `ssh -G`, so Match exec runs exactly as it
# would for VS Code. A matched host connects to a closed local port
# ("refused"). An unmatched host fails to resolve its bare alias.
$cfg = Join-Path ([IO.Path]::GetTempPath()) "probe_match_exec_ssh_config"
@"
Match host probe-yes exec "wsl.exe -d $Distro -e true"
  HostName 127.0.0.1
  Port 9
Match host probe-no exec "wsl.exe -d $Distro -e false"
  HostName 127.0.0.1
  Port 9
"@ | Set-Content -Encoding ascii $cfg

# Sanity check: wsl.exe itself runs and returns the exit codes.
wsl.exe -d $Distro -e true; Write-Host "wsl.exe -e true  -> exit $LASTEXITCODE"
wsl.exe -d $Distro -e false; Write-Host "wsl.exe -e false -> exit $LASTEXITCODE"

function Invoke-Probe($HostAlias) {
  $sw = [Diagnostics.Stopwatch]::StartNew()
  # -vvv shows how ssh runs the Match exec command and its exit status.
  $out = (ssh -vvv -F $cfg -o ConnectTimeout=5 -o BatchMode=yes $HostAlias exit 2>&1 | Out-String)
  Write-Host "===== $HostAlias ($($sw.ElapsedMilliseconds) ms incl. wsl.exe)"
  Write-Host $out
  return $out
}

$yes = Invoke-Probe probe-yes
$no = Invoke-Probe probe-no
if ($yes -notmatch 'Connecting to 127\.0\.0\.1') { throw "Match exec (true) did not match" }
if ($no -match 'Connecting to 127\.0\.0\.1') { throw "Match exec (false) matched" }
Write-Host "Match exec via wsl.exe works"
# ssh itself exits non-zero (nothing listens on port 9); the probe passed.
exit 0
