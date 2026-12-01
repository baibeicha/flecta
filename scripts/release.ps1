param(
    [Parameter(Mandatory = $true)]
    [string]$Version,

    [switch]$Apply,
    [switch]$SkipTests
)

$ErrorActionPreference = 'Stop'

if ($Version -notmatch '^v\d+\.\d+\.\d+(-[A-Za-z0-9.-]+)?$') {
    throw "Invalid semver tag '$Version' (expected e.g. v0.1.0)"
}

$root = Split-Path -Parent $PSScriptRoot
Set-Location $root

if (-not $SkipTests) {
    Write-Host "==> Running workspace vet + race tests..."
    & (Join-Path $PSScriptRoot 'test.ps1')
    if ($LASTEXITCODE -ne 0) {
        throw "test.ps1 failed"
    }
}

$work = go work edit -json | ConvertFrom-Json
$modules = $work.Use | ForEach-Object { $_.DiskPath }

$tags = @()
foreach ($m in $modules) {
    $clean = $m -replace '^\./', ''
    if ($clean -eq '.') {
        $tags += $Version
    } elseif ($clean -like 'examples/*') {
        Write-Host "Skipping example module $clean"
    } else {
        $tags += "$clean/$Version"
    }
}

$cliNew = Join-Path $root 'internal\cli\new.go'
$cliContent = Get-Content $cliNew -Raw
$updatedCli = $cliContent -replace 'const DefaultFlectaVersion = "[^"]+"', "const DefaultFlectaVersion = `"$Version`""

if (-not $Apply) {
    Write-Host ""
    Write-Host "[DRY-RUN] Would update DefaultFlectaVersion in internal/cli/new.go -> $Version"
    Write-Host "[DRY-RUN] Would create $($tags.Count) annotated git tags:"
    $tags | ForEach-Object { Write-Host "  $_" }
    Write-Host ""
    Write-Host "Re-run with -Apply to write changes and create git tags."
    exit 0
}

$dirty = git status --porcelain
if ($dirty) {
    throw "Working tree is not clean. Commit or stash changes before running with -Apply."
}

if ($updatedCli -ne $cliContent) {
    Set-Content -Path $cliNew -Value $updatedCli -NoNewline
    git add $cliNew
    git commit -m "chore(release): bump DefaultFlectaVersion to $Version"
}

foreach ($tag in $tags) {
    git tag -a $tag -m "Release $tag"
    Write-Host "Created tag $tag"
}

Write-Host "Release $Version prepared ($($tags.Count) tags). Push with: git push origin main --tags"
