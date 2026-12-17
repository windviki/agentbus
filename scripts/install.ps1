[CmdletBinding()]
param(
    [string]$BinDir = $(if ($env:AGENTBUS_BIN_DIR) { $env:AGENTBUS_BIN_DIR } elseif ($env:LOCALAPPDATA) { Join-Path $env:LOCALAPPDATA 'Programs\agentbus\bin' } else { Join-Path $HOME '.local\bin' }),
    [string]$Agents,
    [switch]$Yes,
    [switch]$DryRun,
    [switch]$Uninstall,
    [switch]$NoSkill,
    [switch]$Json,
    [switch]$NoPath
)

$ErrorActionPreference = 'Stop'
$Root = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
if (-not (Test-Path (Join-Path $Root 'go.mod'))) {
    throw 'Run this installer from an agentbus source checkout.'
}
if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    throw 'Go 1.22+ is required to build from source. Install Go or use: npm install -g @aixyzstudio/agentbus-cli'
}

$Version = $env:VERSION
if (-not $Version) {
    $package = Get-Content (Join-Path $Root 'npm\cli\package.json') -Raw | ConvertFrom-Json
    $Version = $package.version
}
$Version = $Version.TrimStart('v')
$BinDir = [System.IO.Path]::GetFullPath($BinDir)
$Exe = Join-Path $BinDir 'agentbus.exe'
New-Item -ItemType Directory -Force -Path $BinDir | Out-Null

$Restart = $false
if (Test-Path $Exe) {
    & $Exe status *> $null
    if ($LASTEXITCODE -eq 0) {
        & $Exe stop *> $null
        $Restart = $true
    }
}

Write-Host "== building agentbus v$Version"
$previousCGO = $env:CGO_ENABLED
try {
    $env:CGO_ENABLED = '0'
    Push-Location $Root
    try {
        & go build -trimpath -ldflags "-X github.com/windviki/agentbus/internal/server.Version=$Version" -o $Exe .
        if ($LASTEXITCODE -ne 0) { throw 'go build failed' }
    } finally {
        Pop-Location
    }
} finally {
    $env:CGO_ENABLED = $previousCGO
}
$env:PATH = "$BinDir;$env:PATH"
Write-Host "   installed: $Exe $(& $Exe version)"

if ($Restart -and -not $DryRun -and -not $Uninstall) {
    Write-Host "   restarted: stopped running daemon (will auto-start v$Version on next use)"
}

$SetupArgs = @()
if ($Yes) { $SetupArgs += '--yes' }
if ($DryRun) { $SetupArgs += '--dry-run' }
if ($Uninstall) { $SetupArgs += '--uninstall' }
if ($NoSkill) { $SetupArgs += '--no-skill' }
if ($Json) { $SetupArgs += '--json' }
if ($Agents) { $SetupArgs += @('--agents', $Agents) }
& $Exe setup @SetupArgs
if ($LASTEXITCODE -ne 0) { throw 'agentbus setup failed' }

if (-not $NoPath -and -not $DryRun -and -not $Uninstall) {
    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    $entries = @($userPath -split ';' | Where-Object { $_ })
    $present = $entries | Where-Object { $_.TrimEnd('\') -ieq $BinDir.TrimEnd('\') }
    if (-not $present) {
        $newPath = (@($entries) + $BinDir) -join ';'
        [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
        Write-Host "   PATH: added $BinDir to the user environment"
    }
}
if ($env:PATH -notlike "*$BinDir*") {
    Write-Host "NOTE: add $BinDir to PATH so hooks can invoke agentbus."
} else {
    Write-Host 'Open a new terminal and restart your agents to pick up the installation.'
}
