$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
Set-Location $root

$mods = (go work edit -json | ConvertFrom-Json).Use | ForEach-Object { $_.DiskPath }
$failed = @()

foreach ($m in $mods) {
    $dir = if ($m -eq '.') { $root } else { Join-Path $root $m }
    Write-Host "==> $m"
    Push-Location $dir
    try {
        go vet ./...
        if ($LASTEXITCODE -ne 0) { $failed += "$m (vet)"; continue }

        go test -race -count=1 ./...
        if ($LASTEXITCODE -ne 0) { $failed += "$m (test)" }
    } finally {
        Pop-Location
    }
}

if ($failed.Count -gt 0) {
    Write-Host "FAILED: $($failed -join ', ')"
    exit 1
}
Write-Host "all modules: vet + race tests OK"
