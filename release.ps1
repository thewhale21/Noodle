# Publishes a Noodle release in one go:  .\release.ps1 0.3.2
#
#   .\release.ps1 0.3.2            bump the version, update CHANGELOG.md, test, commit, tag v0.3.2, push
#   .\release.ps1 0.3.2 -DryRun    show what it would do and change nothing
#   .\release.ps1 0.3.2 -NoPush    do everything except push (push later with: git push; git push origin v0.3.2)
#
# Pushing the tag is what makes GitHub build the installers and publish the Release, using the matching
# section of CHANGELOG.md as the release notes.
param(
  [Parameter(Mandatory = $true, Position = 0)][string]$Version,
  [switch]$DryRun,
  [switch]$NoPush
)
$ErrorActionPreference = "Stop"
Set-Location $PSScriptRoot
$Version = $Version.TrimStart("v")
$Tag = "v$Version"

function Fail($m) { Write-Host "Stopped: $m" -ForegroundColor Red; exit 1 }
function Run($what, [scriptblock]$do) {
  if ($DryRun) { Write-Host "  (dry run) $what" -ForegroundColor DarkGray } else { & $do }
}
function Invoke-Git { & git.exe @args; if ($LASTEXITCODE -ne 0) { Fail "git $($args -join ' ') failed" } }
function Write-Text($path, $text) { [IO.File]::WriteAllText((Join-Path $PSScriptRoot $path), $text, (New-Object Text.UTF8Encoding $false)) }
function Read-Text($path) { [IO.File]::ReadAllText((Join-Path $PSScriptRoot $path)) }

if ($Version -notmatch '^\d+\.\d+\.\d+$') { Fail "the version should look like 0.3.2" }
if (-not (Get-Command git -ErrorAction SilentlyContinue)) { Fail "git isn't installed" }

$branch = (git rev-parse --abbrev-ref HEAD).Trim()
if ($branch -notin @("main", "master")) { Fail "you're on '$branch'. Releases are made from main." }
if (git tag --list $Tag) { Fail "the tag $Tag already exists. Pick a new version (or delete the tag first)." }
$dirty = git status --porcelain --untracked-files=no -- . ":(exclude)dist"
if ($dirty) { Fail "there are uncommitted changes. Commit or stash them first:`n$dirty" }

$prev = (git describe --tags --abbrev=0 2>$null)
Write-Host "Releasing Noodle $Version (previous: $(if ($prev) { $prev } else { 'none' }))" -ForegroundColor Cyan

# 1. CHANGELOG: make sure there is a section for this version, drafting one from the commit titles if not.
$cl = Read-Text "CHANGELOG.md"
if ($cl -notmatch "(?m)^## $([regex]::Escape($Version))\s*$") {
  $range = if ($prev) { "$prev..HEAD" } else { "HEAD" }
  $subjects = @(git log $range --no-merges --pretty="- %s") | Where-Object { $_ -and $_ -notmatch "^- (Release|v?\d+\.\d+\.\d+)" }
  if (-not $subjects) { $subjects = @("- Maintenance release.") }
  $section = "## $Version`n`n" + ($subjects -join "`n") + "`n`n"
  Write-Host "CHANGELOG.md has no '## $Version' section. Drafting one from the commits:" -ForegroundColor Yellow
  Write-Host $section
  $m = [regex]::Match($cl, "(?m)^## ")
  $cl = if ($m.Success) { $cl.Insert($m.Index, $section) } else { $cl.TrimEnd() + "`n`n" + $section }
  Run "write CHANGELOG.md" { Write-Text "CHANGELOG.md" $cl }
}

# 2. Version numbers.
$edits = @(
  @{ File = "build.ps1"; Find = '(\[string\]\$Version = ")[\d.]+(")'; With = "`${1}$Version`${2}" },
  @{ File = "build.ps1"; Find = '(-Version )\d+\.\d+\.\d+'; With = "`${1}$Version" },
  @{ File = "build.sh"; Find = '(VERSION:-)[\d.]+(\})'; With = "`${1}$Version`${2}" },
  @{ File = "cmd/noodle/main.go"; Find = '(var version = ")[\d.]+-dev(")'; With = "`${1}$Version-dev`${2}" },
  @{ File = "cmd/noodle-setup/main.go"; Find = '(var version = ")[\d.]+-dev(")'; With = "`${1}$Version-dev`${2}" }
)
foreach ($e in $edits) {
  if (-not (Test-Path $e.File)) { continue }
  $t = Read-Text $e.File
  $n = [regex]::Replace($t, $e.Find, $e.With)
  if ($n -ne $t) { Run "update $($e.File)" { Write-Text $e.File $n } }
}

# 3. Tests, so a broken build isn't tagged.
if (Get-Command go -ErrorAction SilentlyContinue) {
  Write-Host "Running tests..." -ForegroundColor Cyan
  $pk = "./internal/hooks", "./internal/engine", "./internal/store", "./internal/webui", "./internal/update", "./internal/settingsapi", "./internal/achievements"
  if (-not $DryRun) { & go test -count=1 @pk; if ($LASTEXITCODE -ne 0) { Fail "tests failed. Nothing was committed (undo the version edits with: git checkout .)" } }
} else { Write-Host "Go isn't installed here, skipping tests (GitHub runs them too)." -ForegroundColor Yellow }

# 4. Commit, tag, push.
Run "git commit + tag $Tag" {
  Invoke-Git add CHANGELOG.md build.ps1 build.sh cmd/noodle/main.go cmd/noodle-setup/main.go
  & git diff --cached --quiet
  if ($LASTEXITCODE -ne 0) { Invoke-Git commit -m "Release $Version" }
  Invoke-Git tag -a $Tag -m "Noodle $Version"
}
if ($NoPush) {
  Write-Host "Done, not pushed. When ready:  git push; git push origin $Tag" -ForegroundColor Green
} else {
  Run "git push + push $Tag" { Invoke-Git push; Invoke-Git push origin $Tag }
  $remote = ((git remote get-url origin) -replace '\.git$', '') -replace '^git@github.com:', 'https://github.com/'
  Write-Host "Pushed. GitHub is building it now. The release will appear at:" -ForegroundColor Green
  Write-Host "  $remote/releases/tag/$Tag"
  Write-Host "  (progress: $remote/actions)"
}
