#requires -Version 5.1
<#
.SYNOPSIS
  Flecta: gofmt/vet/build/unit(+race/integration/fuzz smoke) по модулям go.work.
.DESCRIPTION
  Fast — только ключевые модули, без race/интеграций/фаззинга.
  Полный режим — все 24 модуля, опционально -Race/-Integration/-FuzzSmoke.
  Код не изменяет.
.EXAMPLE
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts\test-suite.ps1 -Root D:\go\flecta -Fast
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts\test-suite.ps1 -Root D:\go\flecta -Race
#>
[CmdletBinding()]
param(
    [string]$Root = 'D:\go\flecta',
    [switch]$Fast,
    [switch]$Race,
    [switch]$Integration,
    [switch]$FuzzSmoke,
    [string]$OutDir = ''
)

$ErrorActionPreference = 'Continue'
$steps = [System.Collections.Generic.List[object]]::new()
$failed = 0

if (-not (Test-Path (Join-Path $Root 'go.work'))) {
    Write-Host ('FAIL: не найден go.work в ' + $Root) -ForegroundColor Red
    exit 2
}
$timestamp = Get-Date -Format 'yyyy-MM-dd-HHmm'
if (-not $OutDir) { $OutDir = Join-Path (Join-Path $Root '.research\audits') (Join-Path $timestamp 'tests') }
New-Item -ItemType Directory -Force $OutDir | Out-Null
$logDir = Join-Path $OutDir 'logs'
New-Item -ItemType Directory -Force $logDir | Out-Null

function Get-WorkModules {
    param([string]$RootPath)
    Push-Location $RootPath
    try {
        $rawJson = & go work edit -json 2>$null | Out-String
        if (-not $rawJson) { return @() }
        $obj = $rawJson | ConvertFrom-Json
        $out = @()
        foreach ($u in $obj.Use) {
            $p = [string]$u.DiskPath
            $p = $p.TrimStart('.', '\', '/')
            $out += $p
        }
        return $out
    } finally { Pop-Location }
}

function Invoke-Step {
    param([string]$Module, [string]$Name, [scriptblock]$Action, [string]$WorkDir)
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    $safe = ($Module -replace '[\\/]', '-')
    if (-not $safe) { $safe = 'root' }
    $log = Join-Path $logDir ($safe + '-' + ($Name -replace '[^A-Za-z0-9]+', '-') + '.log')
    Push-Location $WorkDir
    try {
        $out = (& $Action 2>&1 | Out-String)
        $code = $LASTEXITCODE
    } catch {
        $out = ('EXCEPTION: ' + $_)
        $code = 1
    } finally { Pop-Location }
    $sw.Stop()
    $out | Set-Content -Path $log -Encoding utf8
    $ok = ($code -eq 0)
    $status = 'PASS'
    if (-not $ok) { $status = 'FAIL'; $script:failed++ }
    $steps.Add([pscustomobject]@{ Module = $Module; Step = $Name; Status = $status; Seconds = [math]::Round($sw.Elapsed.TotalSeconds, 1) })
    $color = if ($ok) { 'Green' } else { 'Red' }
    Write-Host ('[{0,-4}] {1,-24} {2,-10} {3,6}s' -f $status, ($Module + ':' + $Name), $code, [math]::Round($sw.Elapsed.TotalSeconds, 1)) -ForegroundColor $color
    if (-not $ok) {
        $tail = @($out -split "`r?`n" | Where-Object { $_ -ne '' } | Select-Object -Last 8)
        foreach ($l in $tail) { Write-Host ('       ' + $l) -ForegroundColor DarkGray }
    }
}

$allModules = @(Get-WorkModules -RootPath $Root)
if ($Fast) {
    $fastSet = @('', 'auth', 'auth/oidc', 'db/qb', 'web/websocket')
    $modules = @($fastSet)
    Write-Host 'Fast: gofmt/vet/build/unit по ключевым модулям (без race/integration/fuzz).' -ForegroundColor Yellow
} else {
    $modules = $allModules
}
if ($Integration) {
    $envNames = @('FLECTA_TEST_POSTGRES_DSN', 'FLECTA_TEST_MYSQL_DSN', 'FLECTA_TEST_REDIS_ADDR', 'FLECTA_TEST_RABBITMQ_URL', 'FLECTA_TEST_MONGO_URI', 'FLECTA_TEST_KAFKA_BROKERS', 'FLECTA_TEST_NATS_URL')
    $present = @()
    foreach ($n in $envNames) { if (Test-Path ('Env:\' + $n)) { $present += $n } }
    Write-Host ('Integration env: ' + $(if ($present.Count -gt 0) { $present -join ', ' } else { 'нет (тесты будут skip)' })) -ForegroundColor Yellow
}

Write-Host ''
Write-Host '=== flecta-hardening: test-suite ===' -ForegroundColor Cyan
Write-Host ('Root: ' + $Root) -ForegroundColor Gray
Write-Host ('Modules: ' + $modules.Count + '; race=' + [bool]$Race + '; integration=' + [bool]$Integration) -ForegroundColor Gray
Write-Host ''

foreach ($m in $modules) {
    $dir = if ($m -eq '') { $Root } else { Join-Path $Root ($m -replace '/', '\') }
    if (-not (Test-Path (Join-Path $dir 'go.mod'))) {
        Write-Host ('[SKIP] ' + $m + ': нет go.mod') -ForegroundColor DarkGray
        continue
    }
    $display = if ($m -eq '') { '(root)' } else { $m }
    Write-Host ('--- ' + $display) -ForegroundColor Cyan

    # gofmt: пакетно по файлам, чтобы не превысить лимит командной строки
    Invoke-Step -Module $display -Name 'gofmt' -WorkDir $dir -Action {
        $files = @(Get-ChildItem -Recurse -File -Filter *.go -ErrorAction SilentlyContinue | ForEach-Object { $_.FullName })
        $bad = @()
        for ($i = 0; $i -lt $files.Count; $i += 40) {
            $batch = $files[$i..([math]::Min($i + 39, $files.Count - 1))]
            $bad += @(& gofmt -l @batch)
        }
        if ($bad.Count -gt 0) { $bad | ForEach-Object { Write-Output ('UNFORMATTED: ' + $_) }; $global:LASTEXITCODE = 1 } else { $global:LASTEXITCODE = 0 }
    }

    Invoke-Step -Module $display -Name 'vet' -WorkDir $dir -Action { & go vet ./...; $global:LASTEXITCODE = $LASTEXITCODE }
    Invoke-Step -Module $display -Name 'build' -WorkDir $dir -Action { & go build ./...; $global:LASTEXITCODE = $LASTEXITCODE }
    Invoke-Step -Module $display -Name 'test' -WorkDir $dir -Action { & go test -count=1 ./...; $global:LASTEXITCODE = $LASTEXITCODE }
    if ($Race -and -not $Fast) {
        Invoke-Step -Module $display -Name 'test-race' -WorkDir $dir -Action { & go test -race -count=1 ./...; $global:LASTEXITCODE = $LASTEXITCODE }
    }
}

# --- Fuzz smoke ---
if ($FuzzSmoke -and -not $Fast) {
    Write-Host ''
    Write-Host '=== Fuzz smoke (10s на цель) ===' -ForegroundColor Cyan
    $fuzzFiles = @(Get-ChildItem $Root -Recurse -File -Filter *_test.go -ErrorAction SilentlyContinue | Select-String -Pattern 'func (Fuzz\w+)' -AllMatches)
    $targets = @()
    foreach ($hit in $fuzzFiles) {
        foreach ($m in $hit.Matches) {
            $targets += [pscustomobject]@{ Name = $m.Groups[1].Value; PackageDir = (Split-Path $hit.Path -Parent) }
        }
    }
    if ($targets.Count -eq 0) {
        Write-Host '[SKIP] Fuzz-функций нет. Добавьте цели из assets/fuzz-targets.md.' -ForegroundColor Yellow
    } else {
        foreach ($t in $targets) {
            $pkg = './...'
            Push-Location $t.PackageDir
            try {
                $sw = [System.Diagnostics.Stopwatch]::StartNew()
                & go test -run '^$' -fuzz ('^' + $t.Name + '$') -fuzztime=10s . 2>&1 | Out-Null
                $code = $LASTEXITCODE
                $sw.Stop()
            } finally { Pop-Location }
            $status = if ($code -eq 0) { 'PASS' } else { 'FAIL'; $failed++ }
            $steps.Add([pscustomobject]@{ Module = 'fuzz'; Step = $t.Name; Status = $status; Seconds = [math]::Round($sw.Elapsed.TotalSeconds, 1) })
            $color = if ($code -eq 0) { 'Green' } else { 'Red' }
            Write-Host ('[{0,-4}] fuzz:{1,-24} {2,4}s' -f $status, $t.Name, [math]::Round($sw.Elapsed.TotalSeconds, 1)) -ForegroundColor $color
        }
    }
}

# --- Summary ---
$summaryPath = Join-Path $OutDir 'TEST-SUITE.md'
$lines = [System.Collections.Generic.List[string]]::new()
$lines.Add('# Flecta test-suite')
$lines.Add('')
$lines.Add(('- Дата: ' + (Get-Date -Format 'yyyy-MM-dd HH:mm')))
$lines.Add(('- Root: `' + $Root + '`'))
$lines.Add(('- Режим: Fast=' + [bool]$Fast + ', Race=' + [bool]$Race + ', Integration=' + [bool]$Integration + ', FuzzSmoke=' + [bool]$FuzzSmoke))
$lines.Add('')
$lines.Add('| Module | Step | Status | Seconds |')
$lines.Add('|---|---|---|---|')
foreach ($s in $steps) { $lines.Add(('| {0} | {1} | {2} | {3} |' -f $s.Module, $s.Step, $s.Status, $s.Seconds)) }
$lines | Set-Content -Path $summaryPath -Encoding utf8

Write-Host ''
Write-Host ('Отчёт: ' + $summaryPath) -ForegroundColor Green
if ($failed -gt 0) {
    Write-Host ('FAIL: ' + $failed + ' шаг(ов) упало — см. logs/.' ) -ForegroundColor Red
    exit 1
}
Write-Host 'Все проверки зелёные.' -ForegroundColor Green
exit 0
