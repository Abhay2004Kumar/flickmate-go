# Start only the Go API and the project's local MongoDB replica.
[CmdletBinding()]
param([switch]$EnableDelivery)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$null = Get-Command go -ErrorAction Stop
if (Get-NetTCPConnection -LocalPort 3000 -State Listen -ErrorAction SilentlyContinue) {
    throw 'Port 3000 is already in use. Stop the existing API before starting another.'
}
if (-not (Get-NetTCPConnection -LocalPort 27018 -State Listen -ErrorAction SilentlyContinue)) {
    & (Join-Path $PSScriptRoot 'start-mongo.ps1')
}

$settings = @{
    ALLOWED_ORIGINS = 'http://localhost:8081,http://127.0.0.1:8081,http://localhost:8082,http://127.0.0.1:8082'
    DATABASE_URL = 'mongodb://127.0.0.1:27018/flickmate_go?replicaSet=flickmate'
    LISTEN_ADDR = '127.0.0.1:3000'
    INIT_INDEXES = 'true'
    GOOGLE_REDIRECT_URI = 'http://localhost:3000/api/auth/callback/google'
    PAYMENT_RETURN_ORIGIN = 'http://127.0.0.1:3000'
    STRIPE_LIVE = 'false'
}
if (-not $EnableDelivery) {
    $settings.PUSH_ENABLED = 'false'
    # An out-of-range port disables SMTP even when .env holds real credentials.
    $settings.SMTP_PORT = '-1'
}
$previous = @{}
Push-Location -LiteralPath $root
try {
    foreach ($key in $settings.Keys) {
        $previous[$key] = [Environment]::GetEnvironmentVariable($key, 'Process')
        [Environment]::SetEnvironmentVariable($key, $settings[$key], 'Process')
    }
    Write-Host 'Starting FlickMate at http://127.0.0.1:3000 with local MongoDB. Press Ctrl+C to stop the API.'
    go run ./cmd/api
    if ($LASTEXITCODE) { throw "FlickMate API exited with code $LASTEXITCODE. For a new replica, see Local MongoDB in README.md." }
} finally {
    foreach ($key in $previous.Keys) {
        [Environment]::SetEnvironmentVariable($key, $previous[$key], 'Process')
    }
    Pop-Location
}
