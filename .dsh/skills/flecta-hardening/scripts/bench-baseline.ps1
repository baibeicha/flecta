#requires -Version 5.1
<#
.SYNOPSIS
  Flecta: baseline/after бенчмарков по модулям + подсказка benchstat.
.DESCRIPTION
  Находит модули с func Benchmark, запускает go test -run '^$' -bench . -benchmem -count N,
  сохраняет результаты в .research/perf/<ts>/bench-<label>.txt. Если бенчмарков нет — сообщает.
.EXAMPLE
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts\bench-baseline.ps1 -Root D:\go\flecta -Label baseline
#>
[CmdletBinding()]
param(
    [string]$Root = 'D:\go\flecta',
    [string]$Label = 'baseline',
    [int]$Count = 10,
    [string]$OutDir = ''
)

$ErrorActionPreference = 'Continue'
if ($Count -lt 3) { $Count = 10 }
if (-not (Test-Path (Join-Path $Root 'go.work'))) {
    Write-Host ('FAIL: не найден go.work в ' + $Root) -ForegroundColor Red
    exit 2
}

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

$modules = @(Get-WorkModules -RootPath $Root)
$timestamp = Get-Date -Format 'yyyy-MM-dd-HHmm'
if (-not $OutDir) { $OutDir = Join-Path (Join-Path $Root '.research\perf') $timestamp }
New-Item -ItemType Directory -Force $OutDir | Out-Null

$benchModules = @()
foreach ($m in $modules) {
    $dir = if ($m -eq '') { $Root } else { Join-Path $Root ($m -replace '/', '\') }
    if (-not (Test-Path $dir)) { continue }
    $hasBench = @(Get-ChildItem $dir -Recurse -File -Filter *_test.go -ErrorAction SilentlyContinue | Select-String -Pattern 'func Benchmark' -List)
    if ($hasBench.Count -gt 0) { $benchModules += $m }
}
if ($benchModules.Count -eq 0) {
    Write-Host '[SKIP] Бенчмарков не найдено.' -ForegroundColor Yellow
    exit 0
}

Write-Host ''
Write-Host '=== flecta-hardening: bench-baseline ===' -ForegroundColor Cyan
Write-Host ('Label: ' + $Label + '; count=' + $Count + '; modules=' + $benchModules.Count) -ForegroundColor Gray
Write-Host ''

$combined = Join-Path $OutDir ('bench-' + $Label + '.txt')
('### label=' + $Label + ' count=' + $Count + ' date=' + (Get-Date -Format 'yyyy-MM-dd HH:mm')) | Set-Content -Path $combined -Encoding utf8

foreach ($m in $benchModules) {
    $dir = if ($m -eq '') { $Root } else { Join-Path $Root ($m -replace '/', '\') }
    $slug = if ($m -eq '') { 'root' } else { ($m -replace '[\\/]', '-') }
    $file = Join-Path $OutDir ('bench-' + $slug + '-' + $Label + '.txt')
    Write-Host ('--- ' + $(if ($m -eq '') { '(root)' } else { $m })) -ForegroundColor Cyan
    Push-Location $dir
    try {
        $benchOut = (& go test -run '^$' -bench . -benchmem -count $Count ./... 2>&1 | Out-String)
        $code = $LASTEXITCODE
    } finally { Pop-Location }
    $benchOut | Set-Content -Path $file -Encoding utf8
    Write-Host $benchOut
    Add-Content -Path $combined -Value ('' ) -Encoding utf8
    Add-Content -Path $combined -Value ('### ' + $m) -Encoding utf8
    if (Test-Path $file) { Get-Content $file | Add-Content -Path $combined -Encoding utf8 }
    if ($code -ne 0) { Write-Host ('[FAIL] ' + $m + ' (exit ' + $code + ')') -ForegroundColor Red }
}

Write-Host ''
Write-Host ('Результаты: ' + $OutDir) -ForegroundColor Green
Write-Host ('Сводный файл: ' + $combined) -ForegroundColor Gray
Write-Host 'Сравнение после правки:' -ForegroundColor Cyan
Write-Host ('  powershell -NoProfile -ExecutionPolicy Bypass -File scripts\bench-baseline.ps1 -Root "' + $Root + '" -Label after') -ForegroundColor Gray
Write-Host ('  benchstat "<baseline>\bench-<module>-baseline.txt" "<after>\bench-<module>-after.txt"') -ForegroundColor Gray
Write-Host 'Правило: p<0.05 и Δ≥3–5%; иначе revert (references/05-performance.md).' -ForegroundColor Yellow
exit 0
