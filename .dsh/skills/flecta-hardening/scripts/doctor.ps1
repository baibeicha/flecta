#requires -Version 5.1
<#
.SYNOPSIS
  Flecta: проверка среды и архитектурных инвариантов (read-only).
.DESCRIPTION
  Проверяет Go 1.27, go.work и консистентность модулей, zero-dep core, наличие
  LICENSE/CI/CHANGELOG/git, инструменты, Docker, тестовую/бенчмарк-инфраструктуру.
  Ничего не изменяет и не устанавливает.
.EXAMPLE
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts\doctor.ps1 -Root D:\go\flecta
#>
[CmdletBinding()]
param(
    [string]$Root = 'D:\go\flecta',
    [string]$OutDir = ''
)

$ErrorActionPreference = 'Continue'
$fail = 0
$warn = 0
$rows = [System.Collections.Generic.List[object]]::new()

function Add-Check {
    param([string]$Area, [string]$Name, [string]$Status, [string]$Detail)
    $rows.Add([pscustomobject]@{ Area = $Area; Check = $Name; Status = $Status; Detail = $Detail })
    $color = switch ($Status) { 'PASS' { 'Green' } 'WARN' { 'Yellow' } 'FAIL' { 'Red' } default { 'Gray' } }
    Write-Host ('[{0,-4}] {1,-14} {2,-26} {3}' -f $Status, $Area, $Name, $Detail) -ForegroundColor $color
}

function Get-WorkModules {
    param([string]$RootPath)
    Push-Location $RootPath
    try {
        $raw = & go work edit -json 2>$null | Out-String
        if (-not $raw) { return @() }
        $obj = $raw | ConvertFrom-Json
        $out = @()
        foreach ($u in $obj.Use) {
            $p = [string]$u.DiskPath
            $p = $p.TrimStart('.', '\', '/')
            $out += $p
        }
        return $out
    } finally { Pop-Location }
}

Write-Host ''
Write-Host '=== flecta-hardening: doctor ===' -ForegroundColor Cyan
Write-Host ('Root: ' + $Root) -ForegroundColor Gray
Write-Host ''

# --- Root / Go ---
if (Test-Path $Root) {
    Add-Check 'Root' 'directory' 'PASS' $Root
} else {
    Add-Check 'Root' 'directory' 'FAIL' ('не найден: ' + $Root)
    $fail++
}
$goCmd = Get-Command go -ErrorAction SilentlyContinue
if (-not $goCmd) {
    Add-Check 'Go' 'toolchain' 'FAIL' 'go не найден в PATH'
    $fail++
    Write-Host 'Дальнейшие проверки невозможны.' -ForegroundColor Red
    exit 1
}
$goVersionRaw = (& go version 2>$null)
$goVer = [regex]::Match([string]$goVersionRaw, 'go(\d+\.\d+(?:\.\d+)?)').Groups[1].Value
$goOk = $false
if ($goVer) { try { $goOk = ([version]('0.' + $goVer)) -ge [version]'0.1.27' } catch { $goOk = $false } }
if ($goOk) { Add-Check 'Go' 'version' 'PASS' ([string]$goVersionRaw).Trim() }
else { Add-Check 'Go' 'version' 'FAIL' (([string]$goVersionRaw).Trim() + ' — требуется Go 1.27+'); $fail++ }

# --- go.work / modules ---
$workPath = Join-Path $Root 'go.work'
if (-not (Test-Path $workPath)) {
    Add-Check 'Workspace' 'go.work' 'FAIL' 'нет go.work'
    $fail++
    $mods = @()
} else {
    $mods = @(Get-WorkModules -RootPath $Root)
    Add-Check 'Workspace' 'modules' 'PASS' ('go.work: ' + $mods.Count + ' модулей')
}

$gomodDirs = @()
Get-ChildItem $Root -Recurse -File -Filter go.mod -ErrorAction SilentlyContinue | ForEach-Object {
    $rel = $_.DirectoryName.Replace($Root, '').TrimStart('\')
    $gomodDirs += $rel
}
$normalizedMods = @()
foreach ($m in $mods) { $normalizedMods += ($m -replace '\\', '/') }
$normalizedGomods = @()
foreach ($d in $gomodDirs) { $normalizedGomods += ($d -replace '\\', '/') }
$missingInWork = @($normalizedGomods | Where-Object { $_ -ne '' -and $_ -ne '.' -and ($normalizedMods -notcontains $_) })
$missingOnDisk = @($normalizedMods | Where-Object { $_ -ne '' -and ($normalizedGomods -notcontains $_) })
if ($missingInWork.Count -eq 0 -and $missingOnDisk.Count -eq 0) {
    Add-Check 'Workspace' 'go.work ↔ go.mod' 'PASS' 'множества совпадают'
} else {
    if ($missingInWork.Count -gt 0) { Add-Check 'Workspace' 'go.mod не в go.work' 'FAIL' ($missingInWork -join ', '); $fail++ }
    if ($missingOnDisk.Count -gt 0) { Add-Check 'Workspace' 'go.work без go.mod' 'FAIL' ($missingOnDisk -join ', '); $fail++ }
}

# --- zero-dep core ---
$rootGomod = Join-Path $Root 'go.mod'
if (Test-Path $rootGomod) {
    $req = @(Select-String -Path $rootGomod -Pattern '^\s*require\b' -ErrorAction SilentlyContinue)
    if ($req.Count -eq 0) {
        Add-Check 'Инварианты' 'zero-dep core' 'PASS' 'root go.mod без require'
    } else {
        Add-Check 'Инварианты' 'zero-dep core' 'FAIL' ('root go.mod содержит require (' + $req.Count + ')')
        $fail++
    }
} else {
    Add-Check 'Инварианты' 'root go.mod' 'FAIL' 'нет go.mod в корне'; $fail++
}

# --- go.sum у модулей с зависимостями ---
$sumProblems = @()
foreach ($m in $normalizedMods) {
    if ($m -eq '') { continue }
    $dir = Join-Path $Root ($m -replace '/', '\')
    $gm = Join-Path $dir 'go.mod'
    if (-not (Test-Path $gm)) { continue }
    $extDeps = @()
    foreach ($line in Get-Content $gm -ErrorAction SilentlyContinue) {
        if ($line -match '^\s*(?:require\s+)?([^\s]+)\s+v\d') {
            $dep = $Matches[1]
            if ($dep -notmatch '^github\.com/baibeicha/flecta') { $extDeps += $dep }
        }
    }
    if ($extDeps.Count -gt 0 -and -not (Test-Path (Join-Path $dir 'go.sum'))) { $sumProblems += $m }
}
if ($sumProblems.Count -eq 0) { Add-Check 'Инварианты' 'go.sum' 'PASS' 'у модулей с require есть go.sum' }
else { Add-Check 'Инварианты' 'go.sum' 'WARN' ('нет go.sum: ' + ($sumProblems -join ', ')); $warn++ }

# --- Репозиторий/релизные файлы ---
$gitPath = Join-Path $Root '.git'
if (Test-Path $gitPath) { Add-Check 'Релиз' 'git' 'PASS' '.git есть' }
else { Add-Check 'Релиз' 'git' 'WARN' 'нет git — нет истории/тегов/CI-diff (см. 07-release-ci.md)'; $warn++ }
foreach ($f in @('LICENSE', 'CHANGELOG.md', 'SECURITY.md')) {
    if (Test-Path (Join-Path $Root $f)) { Add-Check 'Релиз' $f 'PASS' 'есть' }
    else { Add-Check 'Релиз' $f 'WARN' ('нет ' + $f); $warn++ }
}
if (Test-Path (Join-Path $Root '.github\workflows')) { Add-Check 'Релиз' 'CI workflows' 'PASS' '.github\workflows' }
else { Add-Check 'Релиз' 'CI workflows' 'WARN' 'нет .github/workflows'; $warn++ }

# --- Инструменты ---
$toolSpecs = @(
    @{ Name = 'govulncheck'; Args = @('-version') },
    @{ Name = 'gosec'; Args = @('-version') },
    @{ Name = 'staticcheck'; Args = @('-version') },
    @{ Name = 'benchstat'; Args = @('-h') },
    @{ Name = 'golangci-lint'; Args = @('--version') },
    @{ Name = 'gitleaks'; Args = @('version') },
    @{ Name = 'trivy'; Args = @('--version') },
    @{ Name = 'semgrep'; Args = @('--version') }
)
foreach ($t in $toolSpecs) {
    $cmd = Get-Command $t.Name -ErrorAction SilentlyContinue
    if ($cmd) {
        $ver = ''
        try { $ver = [string]((& $t.Name @($t.Args) 2>&1 | Select-Object -First 1)).Trim() } catch { $ver = '' }
        if ($ver.Length -gt 60) { $ver = $ver.Substring(0, 60) + '...' }
        Add-Check 'Инструменты' $t.Name 'PASS' $ver
    } else {
        Add-Check 'Инструменты' $t.Name 'WARN' 'не установлен (install-tools.ps1 / 01-toolchain: см. install-tools.ps1)'
        $warn++
    }
}

# --- Docker ---
$docker = Get-Command docker -ErrorAction SilentlyContinue
if ($docker) {
    Add-Check 'Инфраструктура' 'docker' 'PASS' ([string]((& docker --version 2>&1 | Select-Object -First 1)).Trim())
    Push-Location $Root
    try { $composeOk = (& docker compose version 2>&1 | Select-Object -First 1) } catch { $composeOk = $null } finally { Pop-Location }
    if ($composeOk) { Add-Check 'Инфраструктура' 'docker compose' 'PASS' ([string]$composeOk).Trim() }
    else { Add-Check 'Инфраструктура' 'docker compose' 'WARN' 'compose-плагин недоступен'; $warn++ }
} else {
    Add-Check 'Инфраструктура' 'docker' 'WARN' 'Docker не найден — интеграционные тесты требуют внешних сервисов'; $warn++
}

# --- Тесты/бенчмарки/покрытие ---
$goFiles = @(Get-ChildItem $Root -Recurse -File -Filter *.go -ErrorAction SilentlyContinue)
$testFiles = @($goFiles | Where-Object Name -like '*_test.go')
$benchFiles = @($testFiles | Select-String -Pattern 'func Benchmark' -List -ErrorAction SilentlyContinue)
$fuzzFiles = @($testFiles | Select-String -Pattern 'func Fuzz' -List -ErrorAction SilentlyContinue)
Add-Check 'Качество' 'go/test files' 'PASS' ('go=' + $goFiles.Count + ', test=' + $testFiles.Count)
if ($benchFiles.Count -gt 0) { Add-Check 'Качество' 'benchmark files' 'PASS' ([string]$benchFiles.Count) }
else { Add-Check 'Качество' 'benchmark files' 'WARN' 'бенчмарков нет'; $warn++ }
if ($fuzzFiles.Count -gt 0) { Add-Check 'Качество' 'fuzz targets' 'PASS' ([string]$fuzzFiles.Count) }
else { Add-Check 'Качество' 'fuzz targets' 'WARN' '0 Fuzz-функций (см. assets/fuzz-targets.md)'; $warn++ }

# --- Документация: расхождение с go.work ---
$modulesDoc = Join-Path $Root 'docs\modules.md'
if (Test-Path $modulesDoc) {
    $docText = [System.IO.File]::ReadAllText($modulesDoc, [System.Text.Encoding]::UTF8)
    $staleCount = $false
    if ($docText -match '20 модулей') { $staleCount = $true }
    if ($staleCount -and $mods.Count -ne 20) {
        Add-Check 'Документация' 'docs/modules.md' 'WARN' ('упоминает 20 модулей, фактически ' + $mods.Count + ' — обновить')
        $warn++
    } else {
        Add-Check 'Документация' 'docs/modules.md' 'PASS' 'есть'
    }
} else {
    Add-Check 'Документация' 'docs/modules.md' 'WARN' 'нет docs/modules.md'; $warn++
}

# --- Отчёты ---
foreach ($d in @('.research\audits', '.research\perf')) {
    $p = Join-Path $Root $d
    Add-Check 'Отчёты' $d 'PASS' ('каталог: ' + $p)
}

Write-Host ''
$passCount = @($rows | Where-Object { $_.Status -eq 'PASS' }).Count
Write-Host ('Итог: PASS=' + $passCount + ' WARN=' + $warn + ' FAIL=' + $fail) -ForegroundColor Cyan
if ($fail -gt 0) { Write-Host 'Есть FAIL — исправьте инварианты до аудита/релиза.' -ForegroundColor Red }
elseif ($warn -gt 0) { Write-Host 'Есть WARN: часть гейтов будет недоступна (нормально для pre-1.0, но см. 07-release-ci.md).' -ForegroundColor Yellow }
else { Write-Host 'Окружение и инварианты в порядке.' -ForegroundColor Green }

if ($OutDir) {
    New-Item -ItemType Directory -Force $OutDir | Out-Null
    $jsonPath = Join-Path $OutDir 'doctor.json'
    $rows | ConvertTo-Json -Depth 4 | Set-Content -Path $jsonPath -Encoding utf8
    Write-Host ('JSON: ' + $jsonPath) -ForegroundColor Gray
}

if ($fail -gt 0) { exit 1 } else { exit 0 }
