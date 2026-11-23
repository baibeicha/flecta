#requires -Version 5.1
<#
.SYNOPSIS
  Установка Go-инструментов для аудита flecta (пользовательский GOBIN).
.DESCRIPTION
  Идемпотентно ставит govulncheck, gosec, staticcheck, benchstat через `go install`.
  Для gitleaks/trivy/semgrep/golangci-lint печатает варианты установки.
.EXAMPLE
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts\install-tools.ps1
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts\install-tools.ps1 -CheckOnly
#>
[CmdletBinding()]
param(
    [switch]$CheckOnly
)

$ErrorActionPreference = 'Continue'
$tools = @(
    [pscustomobject]@{ Name = 'govulncheck'; Package = 'golang.org/x/vuln/cmd/govulncheck@latest'; Args = @('-version') },
    [pscustomobject]@{ Name = 'gosec'; Package = 'github.com/securego/gosec/v2/cmd/gosec@latest'; Args = @('-version') },
    [pscustomobject]@{ Name = 'staticcheck'; Package = 'honnef.co/go/tools/cmd/staticcheck@latest'; Args = @('-version') },
    [pscustomobject]@{ Name = 'benchstat'; Package = 'golang.org/x/perf/cmd/benchstat@latest'; Args = @('-h') }
)

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    Write-Host 'FAIL: go не найден в PATH. Нужен Go 1.27+.' -ForegroundColor Red
    exit 1
}
$goBin = (& go env GOBIN 2>$null)
if (-not $goBin) { $goBin = Join-Path (& go env GOPATH 2>$null) 'bin' }
Write-Host ('GOBIN: ' + $goBin) -ForegroundColor Gray
Write-Host ('CheckOnly: ' + [bool]$CheckOnly) -ForegroundColor Gray
Write-Host ''

$failed = 0
foreach ($t in $tools) {
    $binPath = Join-Path $goBin ($t.Name + '.exe')
    $inPath = [bool](Get-Command $t.Name -ErrorAction SilentlyContinue)
    if ($inPath -or (Test-Path $binPath)) {
        if (-not $inPath) {
            Write-Host ('[PASS] {0,-12} есть в GOBIN, но GOBIN не в PATH — добавьте {1}' -f $t.Name, $goBin) -ForegroundColor Yellow
        } else {
            Write-Host ('[PASS] {0,-12} уже установлен' -f $t.Name) -ForegroundColor Green
        }
        continue
    }
    if ($CheckOnly) {
        Write-Host ('[MISS] {0,-12} отсутствует -> {1}' -f $t.Name, $t.Package) -ForegroundColor Yellow
        continue
    }
    Write-Host ('[INST] {0,-12} go install {1}' -f $t.Name, $t.Package) -ForegroundColor Cyan
    & go install $t.Package 2>&1 | ForEach-Object { Write-Host ('       ' + $_) -ForegroundColor DarkGray }
    $presentNow = ([bool](Get-Command $t.Name -ErrorAction SilentlyContinue)) -or (Test-Path $binPath)
    if ($LASTEXITCODE -ne 0 -or -not $presentNow) {
        Write-Host ('[FAIL] {0,-12} не установился (exit {1})' -f $t.Name, $LASTEXITCODE) -ForegroundColor Red
        $failed++
    } else {
        Write-Host ('[ OK ] {0,-12} установлен' -f $t.Name) -ForegroundColor Green
        if (-not (Get-Command $t.Name -ErrorAction SilentlyContinue)) {
            Write-Host ('       добавьте {0} в PATH' -f $goBin) -ForegroundColor Yellow
        }
    }
}

Write-Host ''
Write-Host '=== Дополнительные инструменты (по согласию) ===' -ForegroundColor Cyan
$optional = @(
    [pscustomobject]@{ Name = 'gitleaks'; How = 'winget install gitleaks | scoop/choco | Docker zricethezav/gitleaks' },
    [pscustomobject]@{ Name = 'trivy'; How = 'winget install AquaSecurity.Trivy | scoop/choco | Docker aquasec/trivy' },
    [pscustomobject]@{ Name = 'semgrep'; How = 'pipx install semgrep | Docker semgrep/semgrep (только локальные правила/--metrics=off)' },
    [pscustomobject]@{ Name = 'golangci-lint'; How = 'go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest (GPL-3.0, только dev/CI)' }
)
foreach ($o in $optional) {
    $present = [bool](Get-Command $o.Name -ErrorAction SilentlyContinue)
    if ($present) { Write-Host ('[PASS] ' + $o.Name) -ForegroundColor Green }
    else { Write-Host ('[MISS] ' + $o.Name + ' — ' + $o.How) -ForegroundColor Yellow }
}

Write-Host ''
if ($failed -gt 0) {
    Write-Host ('Итог: ' + $failed + ' инструмент(ов) не установилось.') -ForegroundColor Red
    exit 1
}
Write-Host 'Go-инструменты готовы. Если GOBIN не в PATH — перезапустите терминал.' -ForegroundColor Green
exit 0
