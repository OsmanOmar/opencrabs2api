#Requires -Version 5.1
param([string]$DeployDir = (Join-Path $env:USERPROFILE 'opencrabs2api'))
$ErrorActionPreference = 'Stop'
$ProjectRoot = Split-Path -Parent $PSScriptRoot
$DeployDir = [IO.Path]::GetFullPath($DeployDir)
if ($DeployDir.Contains('%')) { throw 'Deployment paths containing % are unsupported by the Windows command wrappers.' }
if ($DeployDir -eq [IO.Path]::GetFullPath($ProjectRoot)) { throw 'Deployment must be separate from the source directory.' }
$SourceExe = Join-Path $ProjectRoot 'opencrabs2api.exe'
$TargetExe = Join-Path $DeployDir 'bin\opencrabs2api.exe'
$TargetConfig = Join-Path $DeployDir 'config.json'
$CommandDir = Join-Path $env:USERPROFILE '.local\bin'
if (-not (Test-Path -LiteralPath $SourceExe -PathType Leaf)) {
    throw 'Build first: go build -trimpath -o opencrabs2api.exe ./cmd/opencrabs2api'
}
if (@(Get-CimInstance Win32_Process -Filter "Name='opencrabs2api.exe'" |
    Where-Object { $_.ExecutablePath -eq $TargetExe }).Count -gt 0) {
    throw 'Run opencrabs2api-stop before updating the deployment.'
}
foreach ($Dir in @((Join-Path $DeployDir 'bin'), (Join-Path $DeployDir 'scripts'), $CommandDir)) {
    $null = New-Item -ItemType Directory -Path $Dir -Force
}
Copy-Item -LiteralPath $SourceExe -Destination $TargetExe -Force
Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'windows\manage.ps1') -Destination (Join-Path $DeployDir 'scripts\manage.ps1') -Force
if (-not (Test-Path -LiteralPath $TargetConfig)) {
    $Config = Get-Content -LiteralPath (Join-Path $ProjectRoot 'config.json') -Raw | ConvertFrom-Json
    $Config.data_dir = 'state'
    [IO.File]::WriteAllText($TargetConfig, ($Config | ConvertTo-Json -Depth 20) + "`n", (New-Object Text.UTF8Encoding($false)))
}
foreach ($Action in @('start', 'stop', 'restart', 'status')) {
    $Wrapper = "param([switch]`$Foreground)`r`n& (Join-Path `$PSScriptRoot 'manage.ps1') -Action $Action -Foreground:`$Foreground`r`nexit `$LASTEXITCODE`r`n"
    [IO.File]::WriteAllText((Join-Path $DeployDir "scripts\opencrabs2api-$Action.ps1"), $Wrapper, (New-Object Text.UTF8Encoding($false)))
    $Command = '@echo off' + "`r`n" + 'powershell.exe -NoProfile -ExecutionPolicy Bypass -File "' + (Join-Path $DeployDir 'scripts\manage.ps1') + '" -Action ' + $Action + ' %*' + "`r`n"
    [IO.File]::WriteAllText((Join-Path $CommandDir "opencrabs2api-$Action.cmd"), $Command, [Text.Encoding]::Default)
}
$UserPath = [Environment]::GetEnvironmentVariable('Path', 'User')
$UserParts = @($UserPath -split ';' | Where-Object { $_ })
if (-not ($UserParts | Where-Object { $_.TrimEnd('\') -ieq $CommandDir.TrimEnd('\') })) {
    [Environment]::SetEnvironmentVariable('Path', (($UserParts + $CommandDir) -join ';'), 'User')
    Write-Output 'Added ~/.local/bin to your user PATH; open a new terminal to use the commands.'
}
Write-Output "Deployed to $DeployDir. Run opencrabs2api-start."
