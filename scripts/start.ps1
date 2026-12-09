param([string]$Listen = '')
$ErrorActionPreference = 'Stop'
$projectRoot = Split-Path -Parent $PSScriptRoot
Push-Location -LiteralPath $projectRoot
try {
    & go build -o opencrabs2api.exe ./cmd/opencrabs2api
    if ($LASTEXITCODE -ne 0) { throw 'Build failed' }
    $serviceArgs = @('-config', (Join-Path $projectRoot 'config.json'))
    if ($Listen) { $serviceArgs += @('-listen', $Listen) }
    & (Join-Path $projectRoot 'opencrabs2api.exe') @serviceArgs
} finally { Pop-Location }
