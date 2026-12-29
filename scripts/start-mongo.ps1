param([string]$MongoD)
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$database = Join-Path $root '.local\mongo'
if (Get-NetTCPConnection -LocalPort 27018 -State Listen -ErrorAction SilentlyContinue) {
    Write-Output 'Port 27018 is already occupied. Check the running MongoDB instance.'
    return
}
if (!$MongoD) {
    $cached = Join-Path $env:USERPROFILE '.cache\mongodb-binaries\mongod-x64-win32-7.0.24.exe'
    if (Test-Path -LiteralPath $cached) { $MongoD = $cached }
    else { $MongoD = (Get-Command mongod.exe).Source }
}
New-Item -ItemType Directory -Force -Path $database | Out-Null
$log = Join-Path $root '.local\mongo.log'
$process = Start-Process -FilePath $MongoD -ArgumentList '--dbpath',('"'+$database+'"'),'--bind_ip','127.0.0.1','--port','27018','--replSet','flickmate','--logpath',('"'+$log+'"') -WindowStyle Hidden -PassThru
Start-Sleep -Seconds 3
if ($process.HasExited) { throw "MongoDB could not start. See $log" }
Write-Output "MongoDB process $($process.Id) started on loopback. Initialize the replica once for an empty database as described in README.md."
