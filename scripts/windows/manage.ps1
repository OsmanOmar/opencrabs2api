#Requires -Version 5.1
param(
    [ValidateSet('start', 'stop', 'restart', 'status')][string]$Action = 'status',
    [switch]$Foreground
)
$ErrorActionPreference = 'Stop'
$DeployDir = Split-Path -Parent $PSScriptRoot
$GatewayExe = Join-Path $DeployDir 'bin\opencrabs2api.exe'
$GatewayConfig = Join-Path $DeployDir 'config.json'
$StateDir = Join-Path $DeployDir 'state'
$ConfigObject = Get-Content -LiteralPath $GatewayConfig -Raw | ConvertFrom-Json
$Listen = $ConfigObject.listen
if ($env:OPENCRABS2API_LISTEN) { $Listen = $env:OPENCRABS2API_LISTEN }
$Endpoint = [Uri]('http://' + $Listen)
$HealthHost = $Endpoint.Host
if ($HealthHost -eq '0.0.0.0') { $HealthHost = '127.0.0.1' }
if ($HealthHost -eq '[::]' -or $HealthHost -eq '::') { $HealthHost = '[::1]' }
$ApiUrl = 'http://{0}:{1}' -f $HealthHost, $Endpoint.Port

function Get-GatewayProcesses {
    @(Get-CimInstance Win32_Process -Filter "Name='opencrabs2api.exe'" |
        Where-Object { $_.ExecutablePath -eq $GatewayExe })
}

function Test-GatewayHealth {
    param([int[]]$ProcessIds)
    if (-not $ProcessIds) { return $false }
    # An unrelated instance on the same port must never count as our startup.
    $Listeners = @(Get-NetTCPConnection -LocalPort $Endpoint.Port -State Listen -ErrorAction SilentlyContinue |
        Where-Object { $ProcessIds -contains $_.OwningProcess })
    if ($Listeners.Count -eq 0) { return $false }
    $Body = & curl.exe --noproxy '*' --silent --max-time 2 ($ApiUrl + '/healthz') 2>$null
    if ($LASTEXITCODE -ne 0) { return $false }
    try {
        $Health = $Body | ConvertFrom-Json
        return ($Health.status -eq 'ok' -and $Health.service -eq 'opencrabs2api')
    } catch { return $false }
}

if ($Action -eq 'stop' -or $Action -eq 'restart') {
    foreach ($GatewayProcess in (Get-GatewayProcesses)) {
        Stop-Process -Id $GatewayProcess.ProcessId -Force
        Wait-Process -Id $GatewayProcess.ProcessId -Timeout 10 -ErrorAction SilentlyContinue
    }
    if ($Action -eq 'stop') { Write-Output 'opencrabs2api stopped.'; exit 0 }
}

if ($Action -eq 'start' -or $Action -eq 'restart') {
    $Existing = @(Get-GatewayProcesses)
    if ($Existing.Count -gt 0) {
        if (Test-GatewayHealth -ProcessIds @($Existing | ForEach-Object { $_.ProcessId })) {
            Write-Output "opencrabs2api already running ($Listen)."
            exit 0
        }
        throw 'The deployment process exists but is unhealthy. Run opencrabs2api-restart.'
    }
    if (-not (Test-Path -LiteralPath $GatewayExe -PathType Leaf)) { throw "Missing $GatewayExe" }
    $null = New-Item -ItemType Directory -Path $StateDir -Force
    if ($Foreground) {
        Write-Output "Starting opencrabs2api in foreground ($Listen). Press Ctrl+C to stop."
        Push-Location -LiteralPath $DeployDir
        try { & $GatewayExe -config $GatewayConfig; $GatewayExit = $LASTEXITCODE }
        finally { Pop-Location }
        exit $GatewayExit
    }
    # Match the reference deployment's native append redirection, with log
    # handles independent of this short-lived PowerShell command.
    $Command = '""{0}" -config "{1}" >> "{2}" 2>> "{3}""' -f $GatewayExe, $GatewayConfig, `
        (Join-Path $StateDir 'gateway.stdout.log'), (Join-Path $StateDir 'gateway.stderr.log')
    $Child = Start-Process -FilePath $env:ComSpec -ArgumentList @('/d', '/v:off', '/s', '/c', $Command) `
        -WorkingDirectory $DeployDir -WindowStyle Hidden -PassThru
    $Deadline = [DateTime]::UtcNow.AddSeconds(45)
    while ([DateTime]::UtcNow -lt $Deadline) {
        $Child.Refresh()
        if ($Child.HasExited) { throw 'Gateway exited during startup; inspect state\gateway.stderr.log.' }
        $GatewayProcesses = @(Get-GatewayProcesses)
        $ProcessIds = @($GatewayProcesses | ForEach-Object { $_.ProcessId })
        if (Test-GatewayHealth -ProcessIds $ProcessIds) {
            Write-Output "opencrabs2api started (PID $($ProcessIds -join ', '), $Listen)."
            exit 0
        }
        Start-Sleep -Milliseconds 500
    }
    # Do not leave a failed start behind and make the next start ambiguous.
    foreach ($GatewayProcess in (Get-GatewayProcesses)) {
        Stop-Process -Id $GatewayProcess.ProcessId -Force
    }
    if (-not $Child.HasExited) { $Child.Kill(); $null = $Child.WaitForExit(10000) }
    throw 'Gateway health check timed out; inspect state\gateway.stderr.log.'
}

$Processes = @(Get-GatewayProcesses)
$Healthy = Test-GatewayHealth -ProcessIds @($Processes | ForEach-Object { $_.ProcessId })
[pscustomobject]@{
    running = ($Processes.Count -gt 0)
    healthy = $Healthy
    pids = @($Processes | ForEach-Object { $_.ProcessId })
    api = $ApiUrl
    executable = $GatewayExe
    config = $GatewayConfig
    logs = $StateDir
} | ConvertTo-Json
if (-not $Healthy) { exit 1 }
