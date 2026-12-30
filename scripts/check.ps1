$ErrorActionPreference = 'Stop'

$Root = Split-Path -Parent $PSScriptRoot
Push-Location $Root
try {
    # Prefer system Go on PATH, otherwise fallback to standard install locations.
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
        foreach ($candidate in @('C:\Program Files\Go\bin', "$env:LOCALAPPDATA\Programs\Go\bin")) {
            if (Test-Path (Join-Path $candidate 'go.exe')) {
                $env:PATH = "$candidate;$env:PATH"
                break
            }
        }
    }
    if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
        throw "Go toolchain not found on PATH."
    }

    $npmCmd = if (Get-Command npm.cmd -ErrorAction SilentlyContinue) { 'npm.cmd' } else { 'npm' }

    Write-Host "==> Checking Go formatting"
    $unformatted = @(gofmt -l cmd internal web/embed.go)
    if ($unformatted.Count -gt 0) {
        Write-Host "Unformatted Go files:"
        $unformatted | ForEach-Object { Write-Host "  $_" }
        exit 1
    }

    Write-Host "==> Checking web app (typecheck, lint, test, build)"
    Push-Location (Join-Path $Root 'web')
    try {
        if (-not (Test-Path 'node_modules')) {
            & $npmCmd ci
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        }
        & $npmCmd run check
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    } finally {
        Pop-Location
    }

    Write-Host "==> Running go vet"
    $env:CGO_ENABLED = '0'
    go vet ./cmd/... ./internal/... ./web
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> Running go test"
    go test -count=1 ./cmd/... ./internal/... ./web
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> Building binaries"
    New-Item -ItemType Directory -Force -Path (Join-Path $Root 'bin') | Out-Null
    $version = 'dev'
    try { $version = (git describe --tags --always --dirty 2>$null).Trim() } catch {}
    if (-not $version) { $version = 'dev' }
    $ldflags = "-s -w -X github.com/alexdev240/havnbyte/internal/version.Version=$version"

    $env:CGO_ENABLED = '0'
    Remove-Item Env:GOOS -ErrorAction SilentlyContinue
    Remove-Item Env:GOARCH -ErrorAction SilentlyContinue
    go build -trimpath -ldflags $ldflags -o bin/havnbyte.exe ./cmd/havnbyte
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    $env:GOOS = 'linux'
    $env:GOARCH = 'amd64'
    go build -trimpath -ldflags $ldflags -o bin/havnbyte-linux-amd64 ./cmd/havnbyte
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    $env:GOOS = 'linux'
    $env:GOARCH = 'arm64'
    go build -trimpath -ldflags $ldflags -o bin/havnbyte-linux-arm64 ./cmd/havnbyte
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

    Write-Host "==> All checks passed"
} finally {
    Remove-Item Env:GOOS -ErrorAction SilentlyContinue
    Remove-Item Env:GOARCH -ErrorAction SilentlyContinue
    Pop-Location
}
