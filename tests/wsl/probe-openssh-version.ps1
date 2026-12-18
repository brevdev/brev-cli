# Prints the Windows OpenSSH client that Windows VS Code / Cursor use.
#
# Usage (Windows PowerShell or pwsh): tests/wsl/probe-openssh-version.ps1
# Informational: used by the WSL job in .github/workflows/windows-parity.yml.
$ErrorActionPreference = 'Stop'

Get-Command ssh | Format-List Source, Version
ssh -V
