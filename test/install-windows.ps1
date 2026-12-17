$ErrorActionPreference = 'Stop'
$Root = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
$Temp = Join-Path ([System.IO.Path]::GetTempPath()) ('agentbus-install-test-' + [guid]::NewGuid().ToString('N'))
$HomeDir = Join-Path $Temp 'home'
$BinDir = Join-Path $Temp 'bin'
$Exe = Join-Path $BinDir 'agentbus.exe'
$Names = @('HOME', 'USERPROFILE', 'AGENTBUS_HOME', 'AGENTBUS_WEB', 'DSH_HOME', 'CODEX_HOME', 'KIMI_CODE_HOME', 'CLAUDE_CONFIG_DIR', 'PATH')
$Old = @{}
foreach ($Name in $Names) { $Old[$Name] = [Environment]::GetEnvironmentVariable($Name, 'Process') }

try {
    New-Item -ItemType Directory -Force -Path (Join-Path $HomeDir '.claude'), (Join-Path $HomeDir '.kimi-code'), $BinDir | Out-Null
    $env:HOME = $HomeDir
    $env:USERPROFILE = $HomeDir
    $env:AGENTBUS_HOME = Join-Path $Temp 'bus'
    $env:AGENTBUS_WEB = '0'
    $env:DSH_HOME = Join-Path $Temp 'dsh'
    $env:CODEX_HOME = Join-Path $HomeDir '.codex'
    $env:KIMI_CODE_HOME = ''
    $env:CLAUDE_CONFIG_DIR = ''
    $UserPathBefore = [Environment]::GetEnvironmentVariable('Path', 'User')

    $dryJson = & (Join-Path $Root 'scripts\install.ps1') -BinDir $BinDir -Agents 'claude,kimi' -DryRun -Json -NoPath
    if ($LASTEXITCODE -ne 0) { throw 'Windows installer -DryRun -Json failed' }
    $dryReport = ($dryJson -join "`n") | ConvertFrom-Json
    if (-not $dryReport.dryRun) { throw '-DryRun report did not set dryRun=true' }
    if (Test-Path $Exe) { throw "-DryRun unexpectedly wrote $Exe" }
    if (Test-Path (Join-Path $HomeDir '.claude\settings.json')) { throw '-DryRun unexpectedly wrote Claude settings' }

    & (Join-Path $Root 'scripts\install.ps1') -BinDir $BinDir -Agents 'claude,kimi' -Yes -NoPath
    if ($LASTEXITCODE -ne 0) { throw 'Windows installer failed' }
    if (-not (Test-Path $Exe)) { throw "missing installed binary: $Exe" }
    if ([Environment]::GetEnvironmentVariable('Path', 'User') -ne $UserPathBefore) { throw '-NoPath changed the user PATH' }

    $Claude = Get-Content (Join-Path $HomeDir '.claude\settings.json') -Raw | ConvertFrom-Json
    if (-not $Claude.hooks.SessionStart) { throw 'Claude SessionStart hook was not installed' }
    $Kimi = Get-Content (Join-Path $HomeDir '.kimi-code\config.toml') -Raw
    if ([regex]::Matches($Kimi, [regex]::Escape('# >>> agentbus')).Count -ne 1) { throw 'Kimi managed hook block was not installed exactly once' }

    $env:PATH = "$BinDir;$($Old['PATH'])"
    & $Exe doctor
    if ($LASTEXITCODE -ne 0) { throw 'doctor failed after Windows installation' }
    & (Join-Path $Root 'scripts\install.ps1') -BinDir $BinDir -Agents 'claude,kimi' -Yes -NoPath
    if ($LASTEXITCODE -ne 0) { throw 'Windows upgrade with a running daemon failed' }
    & $Exe setup --yes --uninstall --agents claude,kimi
    if ($LASTEXITCODE -ne 0) { throw 'uninstall failed' }
    $ClaudeText = Get-Content (Join-Path $HomeDir '.claude\settings.json') -Raw
    if ($ClaudeText.Contains('agentbus hook')) { throw 'Claude hooks remained after uninstall' }
    if (Test-Path (Join-Path $HomeDir '.kimi-code\AGENTS.md')) { throw 'Kimi AGENTS.md remained after uninstall' }
    Write-Host 'install-windows: ok'
} finally {
    if (Test-Path $Exe) { & $Exe stop *> $null }
    foreach ($Name in $Names) { [Environment]::SetEnvironmentVariable($Name, $Old[$Name], 'Process') }
    Remove-Item -Recurse -Force $Temp -ErrorAction SilentlyContinue
}
