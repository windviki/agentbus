[CmdletBinding()]
param(
    [string]$BinDir = $(if ($env:AGENTBUS_BIN_DIR) { $env:AGENTBUS_BIN_DIR } elseif ($env:LOCALAPPDATA) { Join-Path $env:LOCALAPPDATA 'Programs\agentbus\bin' } else { Join-Path $HOME '.local\bin' }),
    [string]$Agents,
    [switch]$Yes,
    [switch]$DryRun,
    [switch]$Uninstall,
    [switch]$NoSkill,
    [switch]$NoAutostart,
    [switch]$Json,
    [switch]$NoPath
)

$ErrorActionPreference = 'Stop'

function Write-Log([string]$Message) {
    if ($Json) {
        [Console]::Error.WriteLine($Message)
    } else {
        Write-Host $Message
    }
}

function Test-DirInPath([string]$PathValue, [string]$Dir) {
    if (-not $PathValue) { return $false }
    $target = $Dir.TrimEnd('\', '/')
    foreach ($entry in ($PathValue -split ';')) {
        if ($entry -and $entry.TrimEnd('\', '/').Equals($target, [System.StringComparison]::OrdinalIgnoreCase)) {
            return $true
        }
    }
    return $false
}

function Add-UserPathEntry([string]$Dir) {
    $envKey = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
    if (-not $envKey) {
        throw 'Unable to open HKCU\Environment for writing.'
    }
    try {
        $kind = [Microsoft.Win32.RegistryValueKind]::ExpandString
        $rawPath = ''
        if ($envKey.GetValueNames() -contains 'Path') {
            $kind = $envKey.GetValueKind('Path')
            $rawPath = [string]$envKey.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
        }
        $entries = @($rawPath -split ';' | Where-Object { $_ })
        $newPath = (@($entries) + $Dir) -join ';'
        $envKey.SetValue('Path', $newPath, $kind)
    } finally {
        $envKey.Dispose()
    }
    try {
        if (-not ('Agentbus.NativeMethods' -as [type])) {
            Add-Type -Namespace Agentbus -Name NativeMethods -MemberDefinition @'
[System.Runtime.InteropServices.DllImport("user32.dll", SetLastError = true, CharSet = System.Runtime.InteropServices.CharSet.Unicode)]
public static extern System.IntPtr SendMessageTimeout(
    System.IntPtr hWnd,
    uint Msg,
    System.UIntPtr wParam,
    string lParam,
    uint fuFlags,
    uint uTimeout,
    out System.UIntPtr lpdwResult);
'@ | Out-Null
        }
        [UIntPtr]$result = [UIntPtr]::Zero
        [void][Agentbus.NativeMethods]::SendMessageTimeout([IntPtr]0xffff, 0x001A, [UIntPtr]::Zero, 'Environment', 0x0002, 5000, [ref]$result)
    } catch {
        # Best-effort broadcast; new shells still read the updated registry value.
    }
}

$Root = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
if (-not (Test-Path (Join-Path $Root 'go.mod'))) {
    throw 'Run this installer from an agentbus source checkout.'
}

$Version = $env:VERSION
if (-not $Version) {
    $package = Get-Content (Join-Path $Root 'npm\cli\package.json') -Raw | ConvertFrom-Json
    $Version = $package.version
}
$Version = $Version.TrimStart('v')
$BinDir = [System.IO.Path]::GetFullPath($BinDir)
$Exe = Join-Path $BinDir 'agentbus.exe'

$TempDir = $null
$RunExe = $Exe
$Restart = $false
$AddedToUserPath = $false
$WasInProcessPath = Test-DirInPath $env:PATH $BinDir
$UserPathBefore = [Environment]::GetEnvironmentVariable('Path', 'User')
$WasInUserPath = Test-DirInPath $UserPathBefore $BinDir

try {
    if ($DryRun -or $Uninstall) {
        if (-not (Test-Path $Exe)) {
            if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
                throw 'Go 1.22+ is required to build from source. Install Go or use: npm install -g @aixyzstudio/agentbus-cli'
            }
            $TempDir = Join-Path ([System.IO.Path]::GetTempPath()) ('agentbus-setup-' + [guid]::NewGuid().ToString('N'))
            New-Item -ItemType Directory -Force -Path $TempDir | Out-Null
            $RunExe = Join-Path $TempDir 'agentbus.exe'
            Write-Log "== building temporary agentbus v$Version"
            $previousCGO = $env:CGO_ENABLED
            try {
                $env:CGO_ENABLED = '0'
                Push-Location $Root
                try {
                    & go build -trimpath -ldflags "-X github.com/windviki/agentbus/internal/server.Version=$Version" -o $RunExe .
                    if ($LASTEXITCODE -ne 0) { throw 'go build failed' }
                } finally {
                    Pop-Location
                }
            } finally {
                $env:CGO_ENABLED = $previousCGO
            }
        }
    } else {
        if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
            throw 'Go 1.22+ is required to build from source. Install Go or use: npm install -g @aixyzstudio/agentbus-cli'
        }
        New-Item -ItemType Directory -Force -Path $BinDir | Out-Null
        if (Test-Path $Exe) {
            & $Exe status *> $null
            if ($LASTEXITCODE -eq 0) {
                & $Exe stop *> $null
                $Restart = $true
            }
        }
        Write-Log "== building agentbus v$Version"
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
        Write-Log "   installed: $Exe $(& $Exe version)"

        if (-not $Restart) {
            & $Exe status *> $null
            if ($LASTEXITCODE -eq 0) {
                & $Exe stop *> $null
                $Restart = $true
            }
        }

        if ($Restart) {
            Write-Log "   restarted: stopped running daemon (will auto-start v$Version on next use)"
        }

        if (-not $NoPath) {
            if (-not $WasInUserPath) {
                Add-UserPathEntry $BinDir
                $AddedToUserPath = $true
                Write-Log "   PATH: added $BinDir to the user environment"
            }
            if (-not $WasInProcessPath) {
                $env:PATH = "$BinDir;$env:PATH"
            }
        }
    }

    $SetupArgs = @()
    if ($Yes) { $SetupArgs += '--yes' }
    if ($DryRun) { $SetupArgs += '--dry-run' }
    if ($Uninstall) { $SetupArgs += '--uninstall' }
    if ($NoSkill) { $SetupArgs += '--no-skill' }
    if ($NoAutostart) { $SetupArgs += '--no-autostart' }
    if ($Json) { $SetupArgs += '--json' }
    if ($Agents) { $SetupArgs += @('--agents', $Agents) }
    & $RunExe setup @SetupArgs
    if ($LASTEXITCODE -ne 0) { throw 'agentbus setup failed' }

    if (-not $DryRun -and -not $Uninstall) {
        $inEffectivePath = $WasInProcessPath -or $WasInUserPath -or $AddedToUserPath
        if (-not $inEffectivePath) {
            Write-Log "NOTE: add $BinDir to PATH so hooks can invoke agentbus."
        } else {
            Write-Log 'Open a new terminal and restart your agents to pick up the installation.'
        }
    }
} finally {
    if ($TempDir) {
        Remove-Item -Recurse -Force $TempDir -ErrorAction SilentlyContinue
    }
}
