# Builds dist\NoodleSetup.exe (x64). Usage:  .\build.ps1   or   .\build.ps1 -Install   or   .\build.ps1 -Version 0.11.2
# -Repo owner/name   which GitHub repository the app checks for updates (default: read from this folder's git "origin")
param([string]$Version = "0.11.2", [string]$Repo = "", [switch]$Install, [switch]$Arm64)
$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot
if (-not (Get-Command go -ErrorAction SilentlyContinue)) { throw "Go isn't installed. Run: winget install -e --id GoLang.Go  (then reopen PowerShell)" }

if (-not $Repo) {
  $remote = (git remote get-url origin 2>$null)
  if ($remote -match 'github\.com[:/]+([^/\s]+/[^/\s]+?)(\.git)?\s*$') { $Repo = $Matches[1] }
}
if ($Repo) { Write-Host "Update checks will use github.com/$Repo" } else { Write-Host "No GitHub repo found: this build won't be able to check for updates." -ForegroundColor Yellow }

$arch = if ($Arm64) { "arm64" } else { "amd64" }
$out  = if ($Arm64) { "NoodleSetup-arm64.exe" } else { "NoodleSetup.exe" }
$ld   = "-s -w -H windowsgui -X main.version=$Version -X noodle/internal/update.Repo=$Repo"
$env:GOOS = "windows"; $env:GOARCH = $arch; $env:CGO_ENABLED = "0"
New-Item -ItemType Directory -Force dist, cmd\noodle-setup\payload | Out-Null

# Run the portable tests with the host settings, not the cross-compile ones
$env:GOOS = $null; $env:GOARCH = $null
go test -count=1 ./internal/hooks ./internal/engine ./internal/store ./internal/webui ./internal/update ./internal/settingsapi ./internal/achievements
if ($LASTEXITCODE) { throw "tests failed" }
$env:GOOS = "windows"; $env:GOARCH = $arch

try {
  go build -trimpath -ldflags $ld -o "dist\noodle-$arch.exe" .\cmd\noodle
  if ($LASTEXITCODE) { throw "app build failed" }
  Copy-Item "dist\noodle-$arch.exe" cmd\noodle-setup\payload\noodle.exe -Force
  go build -trimpath -ldflags $ld -o "dist\$out" .\cmd\noodle-setup
  if ($LASTEXITCODE) { throw "installer build failed" }
} finally {
  Set-Content cmd\noodle-setup\payload\noodle.exe -Value $null   # reset so git stays clean
  Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue
}
Write-Host "Built dist\$out" -ForegroundColor Green
if ($Install) { & ".\dist\$out" }
