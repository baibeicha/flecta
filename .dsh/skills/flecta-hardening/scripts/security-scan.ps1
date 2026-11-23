#requires -Version 5.1
<#
.SYNOPSIS
  Flecta security+quality scan: зависимости, SAST, секреты, инварианты.
.DESCRIPTION
  Запускает только установленные инструменты: govulncheck (по модулям), gosec, staticcheck,
  gitleaks (рабочее дерево; история — при наличии git), trivy/semgrep (если есть, только full).
  Плюс быстрый структурный скан запрещённых паттернов. Код не изменяет, активных атак нет.
.EXAMPLE
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts\security-scan.ps1 -Root D:\go\flecta -Quick
  powershell -NoProfile -ExecutionPolicy Bypass -File scripts\security-scan.ps1 -Root D:\go\flecta -IncludeHistory
#>
[CmdletBinding()]
param(
    [string]$Root = 'D:\go\flecta',
    [string]$OutDir = '',
    [switch]$Quick,
    [switch]$IncludeHistory,
    [switch]$FailOnFindings
)

$ErrorActionPreference = 'Continue'
$results = [System.Collections.Generic.List[object]]::new()
$mode = 'full'
if ($Quick) { $mode = 'quick' }

if (-not (Test-Path (Join-Path $Root 'go.work'))) {
    Write-Host ('FAIL: не найден go.work в ' + $Root) -ForegroundColor Red
    exit 2
}
$timestamp = Get-Date -Format 'yyyy-MM-dd-HHmm'
if (-not $OutDir) { $OutDir = Join-Path (Join-Path $Root '.research\audits') $timestamp }
$raw = Join-Path $OutDir 'raw'
New-Item -ItemType Directory -Force $raw | Out-Null

function Add-Result {
    param([string]$Tool, [string]$Status, [string]$Count, [string]$OutFile, [string]$Note)
    $results.Add([pscustomobject]@{ Tool = $Tool; Status = $Status; Count = $Count; OutFile = $OutFile; Note = $Note })
    $color = if ($Status -like 'done*') { 'Green' } elseif ($Status -eq 'SKIPPED') { 'Yellow' } else { 'Red' }
    Write-Host ('[{0,-16}] {1,-34} {2}' -f $Status, $Tool, $Count) -ForegroundColor $color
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
if ($Quick) {
    $selected = @('', 'auth', 'auth/oidc', 'db/qb')
} else {
    $selected = @('')
    foreach ($m in $modules) { if ($m -ne '') { $selected += $m } }
}

function Invoke-GovulncheckModule {
    param([string]$ModuleRel)
    $dir = if ($ModuleRel -eq '') { $Root } else { Join-Path $Root ($ModuleRel -replace '/', '\') }
    if (-not (Test-Path (Join-Path $dir 'go.mod'))) { return }
    $slug = if ($ModuleRel -eq '') { 'root' } else { ($ModuleRel -replace '[\\/]', '-') }
    $jsonOut = Join-Path $raw ('govulncheck-' + $slug + '.json')
    $txtOut = Join-Path $raw ('govulncheck-' + $slug + '.txt')
    Push-Location $dir
    try {
        & govulncheck -json ./... 2>&1 | Set-Content -Path $jsonOut -Encoding utf8
        & govulncheck ./... 2>&1 | Set-Content -Path $txtOut -Encoding utf8
        $code = $LASTEXITCODE
    } catch {
        Add-Content -Path $txtOut -Value ('EXCEPTION: ' + $_) -Encoding utf8
        $code = -1
    } finally { Pop-Location }
    $count = @(Select-String -Path $txtOut -Pattern 'Vulnerability #' -ErrorAction SilentlyContinue).Count
    $noVulns = @(Select-String -Path $txtOut -Pattern 'No vulnerabilities found' -ErrorAction SilentlyContinue).Count
    if ($count -gt 0) {
        Add-Result ('govulncheck ' + $slug) ('done(exit ' + $code + ')') ([string]$count) $txtOut 'уязвимости — триаж'
    } elseif ($noVulns -gt 0) {
        Add-Result ('govulncheck ' + $slug) 'done(clean)' '0' $txtOut ''
    } else {
        Add-Result ('govulncheck ' + $slug) ('no-summary(exit ' + $code + ')') 'n/a' $txtOut 'см. raw/*.txt (возможна ошибка сборки)'
    }
}

Write-Host ''
Write-Host '=== flecta-hardening: security scan ===' -ForegroundColor Cyan
Write-Host ('Root:   ' + $Root) -ForegroundColor Gray
Write-Host ('Output: ' + $OutDir) -ForegroundColor Gray
Write-Host ('Mode:   ' + $mode + '; modules: ' + $selected.Count) -ForegroundColor Gray
Write-Host ''

# --- A0. Инварианты: zero-dep core / workspace ---
$invariants = @()
$rootGomod = Join-Path $Root 'go.mod'
if (Test-Path $rootGomod) {
    $reqCount = @(Select-String -Path $rootGomod -Pattern '^\s*require\b' -ErrorAction SilentlyContinue).Count
    if ($reqCount -eq 0) { $invariants += 'zero-dep core: OK' }
    else { $invariants += ('zero-dep core: НАРУШЕН (' + $reqCount + ' require)') }
}
$gomodDirs = @(Get-ChildItem $Root -Recurse -File -Filter go.mod -ErrorAction SilentlyContinue | ForEach-Object { $_.DirectoryName.Replace($Root, '').TrimStart('\') -replace '\\', '/' })
$modsNorm = @($modules | ForEach-Object { $_ -replace '\\', '/' })
$missingInWork = @($gomodDirs | Where-Object { $_ -ne '' -and $_ -ne '.' -and ($modsNorm -notcontains $_) })
if ($missingInWork.Count -eq 0) { $invariants += ('workspace: OK (' + $modsNorm.Count + ' модулей)') }
else { $invariants += ('workspace: не в go.work — ' + ($missingInWork -join ', ')) }

# --- A1. Запрещённые/рисковые паттерны (эвристика) ---
$patterns = @(
    @{ Name = 'InsecureSkipVerify'; Regex = 'InsecureSkipVerify\s*:\s*true' },
    @{ Name = 'sslmode=disable/prefer/allow'; Regex = 'sslmode=(disable|prefer|allow)' },
    @{ Name = 'tls=false / skip-verify'; Regex = 'tls\s*=\s*false|skip-verify' },
    @{ Name = 'Sprintf в Query/Exec'; Regex = '(Query|Exec)(Context)?\(\s*fmt\.Sprintf' },
    @{ Name = 'OrderBy с не-литералом'; Regex = 'OrderBy\(\s*[A-Za-z_]' }
)
$patternHits = [System.Collections.Generic.List[string]]::new()
$goFiles = @(Get-ChildItem $Root -Recurse -File -Filter *.go -ErrorAction SilentlyContinue | Where-Object { $_.Name -notlike '*_test.go' })
foreach ($p in $patterns) {
    foreach ($f in $goFiles) {
        $hits = @(Select-String -Path $f.FullName -Pattern $p.Regex -ErrorAction SilentlyContinue)
        foreach ($h in $hits) {
            $patternHits.Add(($p.Name + '|' + $f.FullName.Replace($Root + '\', '') + ':' + $h.LineNumber))
        }
    }
}
$patternFile = Join-Path $raw 'forbidden-patterns.txt'
$patternHits | Set-Content -Path $patternFile -Encoding utf8
Add-Result 'patterns (review)' 'done' ([string]$patternHits.Count) $patternFile 'эвристика — триаж, не приговор'

# --- A2. govulncheck ---
if (Get-Command govulncheck -ErrorAction SilentlyContinue) {
    foreach ($m in $selected) { Invoke-GovulncheckModule -ModuleRel $m }
} else {
    Add-Result 'govulncheck' 'SKIPPED' '' '' 'не установлен'
}

# --- A3. gosec (root + auth; full — root) ---
if (Get-Command gosec -ErrorAction SilentlyContinue) {
    $gosecOut = Join-Path $raw 'gosec.json'
    $gosecLog = Join-Path $raw 'gosec.log'
    Push-Location $Root
    try {
        & gosec -no-fail -fmt=json "-out=$gosecOut" ./... *> $gosecLog
        $gosecExit = $LASTEXITCODE
    } finally { Pop-Location }
    if (Test-Path $gosecOut) {
        $g = Get-Content $gosecOut -Raw | ConvertFrom-Json
        $gc = @($g.Issues).Count
        Add-Result 'gosec (root)' 'done' ([string]$gc) $gosecOut ('exit ' + $gosecExit + '; AST; SSA для Go1.27 generic ограничен')
    } else {
        Add-Result 'gosec (root)' ('no-output(exit ' + $gosecExit + ')') '' $gosecLog 'см. raw/gosec.log'
    }
} else {
    Add-Result 'gosec' 'SKIPPED' '' '' 'не установлен'
}

# --- A4. staticcheck (root) ---
if (Get-Command staticcheck -ErrorAction SilentlyContinue) {
    $scOut = Join-Path $raw 'staticcheck.txt'
    Push-Location $Root
    try { & staticcheck ./... 2>&1 | Set-Content -Path $scOut -Encoding utf8 } finally { Pop-Location }
    $scLines = @(Get-Content $scOut -ErrorAction SilentlyContinue)
    $scCompat = @($scLines | Where-Object { $_ -match 'package requires newer Go version|method must have no type parameters' }).Count
    $scCount = @($scLines | Where-Object { $_ -match '^\S+\.go:\d+' -and $_ -notmatch 'package requires newer Go version' -and $_ -notmatch 'method must have no type parameters' }).Count
    if ($scCompat -gt 0) {
        Add-Result 'staticcheck (root)' 'WARN(compat)' ([string]$scCount) $scOut ('staticcheck не понимает Go1.27 generic-методы (строк: ' + $scCompat + ') — обновить инструмент или опираться на go vet/gosec')
    } else {
        Add-Result 'staticcheck (root)' 'done' ([string]$scCount) $scOut ''
    }
} else {
    Add-Result 'staticcheck' 'SKIPPED' '' '' 'не установлен'
}

# --- A5. gitleaks ---
if (Get-Command gitleaks -ErrorAction SilentlyContinue) {
    $glOut = Join-Path $raw 'gitleaks-worktree.json'
    & gitleaks dir $Root --redact --report-format json --report-path $glOut --exit-code 0 *> (Join-Path $raw 'gitleaks-worktree.log')
    if (-not (Test-Path $glOut)) {
        & gitleaks detect --source $Root --no-git --redact --report-format json --report-path $glOut --exit-code 0 *> (Join-Path $raw 'gitleaks-worktree.log')
    }
    if (Test-Path $glOut) {
        $parsed = Get-Content $glOut -Raw | ConvertFrom-Json
        $itemList = @()
        if ($parsed -is [System.Array]) { $itemList = @($parsed) }
        elseif ($parsed.PSObject.Properties['findings']) { $itemList = @($parsed.findings) }
        else { $itemList = @($parsed) }
        $before = $itemList.Count
        $outPrefix = ($OutDir -replace '\\', '/')
        $filtered = @($itemList | Where-Object { $fn = ([string]$_.File).Replace('\', '/'); $keep = ($fn -ne '') -and ($fn -notlike '*/.research/*') -and ($fn -notlike '*/.dsh/*') -and ($fn -notlike '*/.git/*') -and ($fn -notlike '*/.idea/*') -and ($fn -notlike '*/node_modules/*') -and ($fn -notlike '*.exe') -and ($fn -notlike '*/cover'); if ($fn.StartsWith($outPrefix)) { $keep = $false }; $keep })
        $filteredPath = Join-Path $raw 'gitleaks-filtered.json'
        ConvertTo-Json -InputObject @($filtered) -Depth 8 | Set-Content -Path $filteredPath -Encoding utf8
        Add-Result 'gitleaks(dir)' 'done' ([string]$filtered.Count) $filteredPath ('исключены артефакты; исходно ' + $before + ' (redacted)')
    } else { Add-Result 'gitleaks(dir)' 'no-output' '' '' 'см. raw/gitleaks-worktree.log' }
    if ($IncludeHistory -and (Test-Path (Join-Path $Root '.git'))) {
        $glHist = Join-Path $raw 'gitleaks-history.json'
        & gitleaks git $Root --redact --report-format json --report-path $glHist --exit-code 0 *> (Join-Path $raw 'gitleaks-history.log')
        if (Test-Path $glHist) {
            $parsed = Get-Content $glHist -Raw | ConvertFrom-Json
            $itemList = @()
            if ($parsed -is [System.Array]) { $itemList = @($parsed) }
            elseif ($parsed.PSObject.Properties['findings']) { $itemList = @($parsed.findings) }
            else { $itemList = @($parsed) }
            $before = $itemList.Count
            $outPrefix = ($OutDir -replace '\\', '/')
            $filtered = @($itemList | Where-Object { $fn = ([string]$_.File).Replace('\', '/'); $keep = ($fn -ne '') -and ($fn -notlike '*/.research/*') -and ($fn -notlike '*/.dsh/*') -and ($fn -notlike '*/.git/*') -and ($fn -notlike '*/.idea/*') -and ($fn -notlike '*/node_modules/*') -and ($fn -notlike '*.exe') -and ($fn -notlike '*/cover'); if ($fn.StartsWith($outPrefix)) { $keep = $false }; $keep })
            $filteredPath = Join-Path $raw 'gitleaks-history-filtered.json'
            ConvertTo-Json -InputObject @($filtered) -Depth 8 | Set-Content -Path $filteredPath -Encoding utf8
            Add-Result 'gitleaks(git)' 'done' ([string]$filtered.Count) $filteredPath ('исключены артефакты; исходно ' + $before + ' (redacted)')
        } else { Add-Result 'gitleaks(git)' 'no-output' '' '' 'см. raw/gitleaks-history.log' }
    }
} else {
    Add-Result 'gitleaks' 'SKIPPED' '' '' 'не установлен'
}

# --- A6. trivy / semgrep (только full и только если установлены) ---
if (-not $Quick) {
    if (Get-Command trivy -ErrorAction SilentlyContinue) {
        $tvOut = Join-Path $raw 'trivy.json'
        & trivy fs --scanners vuln,secret,misconfig --format json --output $tvOut --quiet $Root *> (Join-Path $raw 'trivy.log')
        if (Test-Path $tvOut) {
            $tv = Get-Content $tvOut -Raw | ConvertFrom-Json
            $tvCount = 0
            if ($tv.Results) { foreach ($r in $tv.Results) { if ($r.Vulnerabilities) { $tvCount += @($r.Vulnerabilities).Count } } }
            Add-Result 'trivy' 'done' ([string]$tvCount) $tvOut 'vuln/secret/misconfig'
        } else { Add-Result 'trivy' 'no-output' '' '' 'см. raw/trivy.log' }
    }
    if (Get-Command semgrep -ErrorAction SilentlyContinue) {
        $sgOut = Join-Path $raw 'semgrep.json'
        Push-Location $Root
        try { & semgrep --config p/golang --json --output $sgOut --metrics=off --disable-version-check --quiet . 2>&1 | Out-Null } finally { Pop-Location }
        if (Test-Path $sgOut) {
            $sg = Get-Content $sgOut -Raw | ConvertFrom-Json
            Add-Result 'semgrep' 'done' ([string](@($sg.results).Count)) $sgOut 'p/golang, metrics off'
        } else { Add-Result 'semgrep' 'no-output' '' '' '' }
    }
}

# --- SUMMARY ---
$summaryPath = Join-Path $OutDir 'SUMMARY.md'
$lines = [System.Collections.Generic.List[string]]::new()
$lines.Add('# Flecta security scan — SUMMARY')
$lines.Add('')
$lines.Add(('- Дата: ' + (Get-Date -Format 'yyyy-MM-dd HH:mm')))
$lines.Add(('- Root: `' + $Root + '`'))
$lines.Add(('- Режим: ' + $mode + '; history: ' + [bool]$IncludeHistory))
$lines.Add('')
$lines.Add('## Инварианты')
$lines.Add('')
foreach ($i in $invariants) { $lines.Add(('- ' + $i)) }
$lines.Add('')
$lines.Add('## Инструменты')
$lines.Add('')
$lines.Add('| Инструмент | Статус | Находок | Файл | Примечание |')
$lines.Add('|---|---|---|---|---|')
foreach ($r in $results) {
    $rel = ''
    if ($r.OutFile) { $rel = '`raw/' + (Split-Path $r.OutFile -Leaf) + '`' }
    $lines.Add(('| {0} | {1} | {2} | {3} | {4} |' -f $r.Tool, $r.Status, $r.Count, $rel, $r.Note))
}
$lines.Add('')
$lines.Add('## Примечания')
$lines.Add('')
$lines.Add('- govulncheck: по модулям; счёт — количество `Vulnerability #` в текстовом выводе.')
$lines.Add('- gosec: AST-правила; SSA для generic-методов Go 1.27 ограничен (известное ограничение).')
$lines.Add('- gitleaks выполнен с `--redact`; значения секретов не выведены.')
$lines.Add('- `patterns (review)` — эвристика (SSRF/TLS/динамический SQL): триаж вручную, не приговор.')
$lines.Add('- Триаж и severity — `references/08-reporting.md`; чеклисты — `02-web-security.md`, `03-auth-security.md`.')
$lines | Set-Content -Path $summaryPath -Encoding utf8

$findingsPath = Join-Path $OutDir 'FINDINGS.csv'
if (-not (Test-Path $findingsPath)) {
    'id,severity,module,file_line,invariant,title,misuse,impact,evidence,fix,breaking,regression_test,status,owner,notes' |
        Set-Content -Path $findingsPath -Encoding utf8
}

Write-Host ''
Write-Host ('SUMMARY: ' + $summaryPath) -ForegroundColor Green
Write-Host ('FINDINGS: ' + $findingsPath) -ForegroundColor Gray
Write-Host ('RAW: ' + $raw) -ForegroundColor Gray
$total = 0
foreach ($r in $results) { if ($r.Count -match '^\d+$') { $total += [int]$r.Count } }
Write-Host ('Суммарно событий/находок по счётчикам: ' + $total) -ForegroundColor Yellow

if ($FailOnFindings -and $total -gt 0) { exit 1 }
exit 0
