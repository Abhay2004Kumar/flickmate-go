# Run from a terminal with an authorized Android device and local replica.
$ErrorActionPreference = 'Stop'
$adb = Join-Path $env:LOCALAPPDATA 'Android/Sdk/platform-tools/adb.exe'
if (-not (Test-Path -LiteralPath $adb)) { $adb = (Get-Command adb -ErrorAction Stop).Source }
$previous = @{}
foreach ($name in 'ALLOWED_ORIGINS','DATABASE_URL','LISTEN_ADDR','INIT_INDEXES','PUSH_ENABLED','GOOGLE_REDIRECT_URI','PAYMENT_RETURN_ORIGIN') {
    $previous[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
}
Push-Location (Join-Path $PSScriptRoot '..')
try {
    $env:ALLOWED_ORIGINS = 'http://localhost:8081,http://127.0.0.1:8081,http://localhost:8082,http://127.0.0.1:8082'
    $env:DATABASE_URL = 'mongodb://127.0.0.1:27018/flickmate_go?replicaSet=flickmate'
    $env:LISTEN_ADDR = '127.0.0.1:4100'
    $env:INIT_INDEXES = 'true'
    $env:PUSH_ENABLED = 'true'
    $env:GOOGLE_REDIRECT_URI = 'http://localhost:3000/api/auth/callback/google'
    $env:PAYMENT_RETURN_ORIGIN = 'http://127.0.0.1:4100'
    $ports = (& $adb -d reverse --list) -join ' '
    foreach ($port in 3000,4100,8082) {
        if ($ports -match "tcp:$port tcp:$port\b") { continue }
        & $adb -d reverse --no-rebind "tcp:$port" "tcp:$port"
        if ($LASTEXITCODE) { throw "Could not forward $port to the device" }
    }
    go run ./cmd/api
    if ($LASTEXITCODE) { throw "FlickMate API exited with code $LASTEXITCODE" }
} finally {
    foreach ($name in $previous.Keys) {
        [Environment]::SetEnvironmentVariable($name, $previous[$name], 'Process')
    }
    Pop-Location
}
