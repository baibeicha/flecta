#requires -Version 5.1
<#
.SYNOPSIS
  Flecta: агрегированный релизный гейт.
.DESCRIPTION
  Проверяет инварианты (zero-dep core, workspace, go.sum), обязательные файлы
  (LICENSE/SECURITY/CHANGELOG/CI/git), расхождения docs, затем запускает
  security-scan -Quick и test-suite -Fast. Пишет RELEASE-GATE.md, exit 1 при FAIL.
.EXAMPLE
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts\release-gate.ps1 -Root D:\go\flecta
#>
[CmdletBinding()]
param(
    [string]$Root = 'D:\go\flecta',
    [string]$OutDir = '',
    [switch]$Full
)

$ErrorActionPreference = 'Continue'
$fail = 0
$warn = 0
$rows = [System.Collections.Generic.List[object]]::new()

function Add-Gate {
    param([string]$Name, [string]$Status, [string]$Detail)
    $rows.Add([pscustomobject]@{ Gate = $Name; Status = $Status; Detail = $Detail })
    $color = switch ($Status) { 'PASS' { 'Green' } 'WARN' { 'Yellow' } 'FAIL' { 'Red' } default { 'Gray' } }
    Write-Host ('[{0,-4}] {1,-32} {2}' -f $Status, $Name, $Detail) -ForegroundColor $color
}

function Get-WorkModules {
    param([string]$RootPath)
    Push-Location $RootPath
    try {
        $rawJson = & go work edit -json 2>$null | Out-String
        if (-not $rawJson) { return @() }
        $obj = $rawJson | ConvertFrom-Json
        $out = @()
        foreach ($u in $obj.Use) { $out += ([string]$u.DiskPath).TrimStart('.', '\', '/') }
        return $out
    } finally { Pop-Location }
}

$timestamp = Get-Date -Format 'yyyy-MM-dd-HHmm'
if (-not $OutDir) { $OutDir = Join-Path (Join-Path $Root '.research\release') $timestamp }
New-Item -ItemType Directory -Force $OutDir | Out-Null

Write-Host ''
Write-Host '=== flecta-hardening: release gate ===' -ForegroundColor Cyan
Write-Host ('Root: ' + $Root) -ForegroundColor Gray
Write-Host ''

# --- Инварианты ---
$mods = @(Get-WorkModules -RootPath $Root)
if ($mods.Count -gt 0) { Add-Gate 'go.work' 'PASS' ([string]$mods.Count + ' модулей') } else { Add-Gate 'go.work' 'FAIL' 'не найден/пуст'; $fail++ }

$rootGomod = Join-Path $Root 'go.mod'
$reqCount = 0
if (Test-Path $rootGomod) { $reqCount = @(Select-String -Path $rootGomod -Pattern '^\s*require\b' -ErrorAction SilentlyContinue).Count }
if ($reqCount -eq 0) { Add-Gate 'zero-dep core' 'PASS' 'root go.mod без require' }
else { Add-Gate 'zero-dep core' 'FAIL' ([string]$reqCount + ' require в root go.mod'); $fail++ }

$gomodDirs = @(Get-ChildItem $Root -Recurse -File -Filter go.mod -ErrorAction SilentlyContinue | ForEach-Object { $_.DirectoryName.Replace($Root, '').TrimStart('\') -replace '\\', '/' })
$modsNorm = @($mods | ForEach-Object { $_ -replace '\\', '/' })
$missing = @($gomodDirs | Where-Object { $_ -ne '' -and $_ -ne '.' -and ($modsNorm -notcontains $_) })
if ($missing.Count -eq 0) { Add-Gate 'workspace matrix' 'PASS' 'go.work ↔ go.mod совпадают' }
else { Add-Gate 'workspace matrix' 'FAIL' ('вне go.work: ' + ($missing -join ', ')); $fail++ }

# --- Обязательные файлы ---
foreach ($f in @('LICENSE', 'SECURITY.md', 'CHANGELOG.md')) {
    if (Test-Path (Join-Path $Root $f)) { Add-Gate ('file ' + $f) 'PASS' 'есть' }
    else { Add-Gate ('file ' + $f) 'FAIL' ('нет ' + $f + ' — публичный релиз невозможен'); $fail++ }
}
if (Test-Path (Join-Path $Root '.git')) { Add-Gate 'git' 'PASS' '.git есть' }
else { Add-Gate 'git' 'FAIL' 'нет git — нет тегов/истории'; $fail++ }
if (Test-Path (Join-Path $Root '.github\workflows')) { Add-Gate 'CI' 'PASS' '.github/workflows' }
else { Add-Gate 'CI' 'FAIL' 'нет CI workflow'; $fail++ }

# --- Документация ---
$readme = Join-Path $Root 'README.md'
$design = Join-Path $Root 'DESIGN.md'
$audit = Join-Path $Root 'SECURITY_AUDIT.md'
foreach ($d in @($readme, $design, $audit)) {
    if (Test-Path $d) { Add-Gate ('doc ' + (Split-Path $d -Leaf)) 'PASS' 'есть' }
    else { Add-Gate ('doc ' + (Split-Path $d -Leaf)) 'FAIL' 'нет'; $fail++ }
}
$modulesDoc = Join-Path $Root 'docs\modules.md'
if (Test-Path $modulesDoc) {
    $docText = [System.IO.File]::ReadAllText($modulesDoc, [System.Text.Encoding]::UTF8)
    if ($docText -match '20 модулей' -and $mods.Count -ne 20) { Add-Gate 'docs/modules sync' 'FAIL' ([string]$mods.Count + ' модулей против "20" в docs'); $fail++ }
    else { Add-Gate 'docs/modules sync' 'PASS' 'количество не противоречит' }
}

# --- security scan (quick) ---
$skillDir = Split-Path $PSScriptRoot -Parent
$scanScript = Join-Path $PSScriptRoot 'security-scan.ps1'
$scanOut = Join-Path $OutDir 'security-scan'
Write-Host ''
Write-Host '--- security-scan -Quick ---' -ForegroundColor Cyan
& powershell -NoProfile -ExecutionPolicy Bypass -File $scanScript -Root $Root -Quick -OutDir $scanOut *> (Join-Path $OutDir 'security-scan.log')
$scanExit = $LASTEXITCODE
$scanSummary = Join-Path $scanOut 'SUMMARY.md'
$govulns = 0
$gosecCount = 0
if (Test-Path $scanSummary) {
    foreach ($line in Get-Content $scanSummary) {
        if ($line -match '^\|\s*govulncheck\s+\|\s*[^|]+\|\s*(\d+)\s*\|') { $govulns += [int]$Matches[1] }
        if ($line -match '^\|\s*gosec[^|]*\|[^|]*\|\s*(\d+)\s*\|') { $gosecCount += [int]$Matches[1] }
    }
}
if ($scanExit -ne 0) { Add-Gate 'security-scan' 'FAIL' ('exit ' + $scanExit); $fail++ }
elseif ($govulns -gt 0) { Add-Gate 'govulncheck' 'FAIL' ([string]$govulns + ' уязвимостей — триаж'); $fail++ }
else { Add-Gate 'govulncheck' 'PASS' '0 достижимых' }
if ($gosecCount -gt 0) { Add-Gate 'gosec' 'WARN' ([string]$gosecCount + ' срабатываний — триаж (AST/FP)'); $warn++ }
else { Add-Gate 'gosec' 'PASS' '0' }

# --- tests (fast) ---
$testScript = Join-Path $PSScriptRoot 'test-suite.ps1'
$testOut = Join-Path $OutDir 'tests'
Write-Host ''
Write-Host '--- test-suite -Fast ---' -ForegroundColor Cyan
& powershell -NoProfile -ExecutionPolicy Bypass -File $testScript -Root $Root -Fast -OutDir $testOut *> (Join-Path $OutDir 'test-suite.log')
if ($LASTEXITCODE -ne 0) { Add-Gate 'test-suite -Fast' 'FAIL' 'см. logs'; $fail++ }
else { Add-Gate 'test-suite -Fast' 'PASS' 'unit/vet/build зелёные' }
if ($Full) {
    Write-Host '--- test-suite -Race (полный) ---' -ForegroundColor Cyan
    & powershell -NoProfile -ExecutionPolicy Bypass -File $testScript -Root $Root -Race -Integration -OutDir (Join-Path $OutDir 'tests-full') *> (Join-Path $OutDir 'test-suite-full.log')
    if ($LASTEXITCODE -ne 0) { Add-Gate 'test-suite -Race' 'FAIL' 'см. logs'; $fail++ }
    else { Add-Gate 'test-suite -Race' 'PASS' 'race-прогон зелёный' }
}

# --- Summary ---
$passCount = @($rows | Where-Object { $_.Status -eq 'PASS' }).Count
$gatePath = Join-Path $OutDir 'RELEASE-GATE.md'
$lines = [System.Collections.Generic.List[string]]::new()
$lines.Add('# Flecta release gate')
$lines.Add('')
$lines.Add(('- Дата: ' + (Get-Date -Format 'yyyy-MM-dd HH:mm')))
$lines.Add(('- Root: `' + $Root + '`'))
$lines.Add(('- Итог: PASS=' + $passCount + ' WARN=' + $warn + ' FAIL=' + $fail + '; Full=' + [bool]$Full))
$lines.Add('')
$lines.Add('| Гейт | Статус | Детали |')
$lines.Add('|---|---|---|')
foreach ($r in $rows) { $lines.Add(('| {0} | {1} | {2} |' -f $r.Gate, $r.Status, $r.Detail)) }
$lines.Add('')
$lines.Add('Блокирующие критерии и порядок исправления — `references/07-release-ci.md`.')
$lines | Set-Content -Path $gatePath -Encoding utf8

Write-Host ''
Write-Host ('RELEASE-GATE: ' + $gatePath) -ForegroundColor Green
Write-Host ('Итог: PASS=' + $passCount + ' WARN=' + $warn + ' FAIL=' + $fail) -ForegroundColor Cyan
if ($fail -gt 0) {
    Write-Host 'Релиз заблокирован: исправьте FAIL (см. 07-release-ci.md).' -ForegroundColor Red
    exit 1
}
Write-Host 'Гейт пройден (WARN — триаж, но не блокер).' -ForegroundColor Green
exit 0
