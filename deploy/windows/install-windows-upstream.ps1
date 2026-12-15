<#
.SYNOPSIS
    Register ShellGate as a Windows terminal upstream.
.DESCRIPTION
    Agent mode uses an authenticated outbound tunnel. Standalone PTY mode is
    available only for a gateway on the same trusted Windows host.
.EXAMPLE
    .\install-windows-upstream.ps1 -Name win -Gateways 'https://shell.example.com' `
        -TokenFile (Join-Path $env:LOCALAPPDATA 'shell-gate\agent-win.token') -Shell pwsh
#>
[CmdletBinding()]
param(
    [ValidateSet('agent', 'pty')]
    [string]$Mode = 'agent',
    [string]$BinaryPath = (Join-Path $env:LOCALAPPDATA 'shell-gate\bin\shell-gate.exe'),
    [string]$Shell = 'auto',
    [string]$WorkDir = $env:USERPROFILE,
    [ValidatePattern('^[a-zA-Z0-9_-]{1,16}$')]
    [string]$Name = 'win',
    [string]$Gateways = '',
    [string]$TokenFile = '',
    [string]$Listen = '127.0.0.1:7681',
    [string]$TaskName = '',
    [switch]$StartAtBoot
)

$ErrorActionPreference = 'Stop'
$BinaryPath = (Get-Item -LiteralPath $BinaryPath).FullName
$WorkDir = (Get-Item -LiteralPath $WorkDir).FullName
$user = [System.Security.Principal.WindowsIdentity]::GetCurrent()

if (-not $TaskName) {
    $TaskName = if ($Mode -eq 'agent') { "ShellGate-Agent-$Name" } else { 'ShellGate-PTY' }
}

if ($Mode -eq 'agent') {
    if (-not $Gateways) { throw '-Gateways is required in agent mode.' }
    $TokenFile = (Get-Item -LiteralPath $TokenFile).FullName
    if (([System.IO.File]::ReadAllText($TokenFile).Trim()) -notmatch '^[^\s\p{Cc}]{32,}$') {
        throw 'The bearer token must contain at least 32 characters without whitespace.'
    }
    $argList = @('agent', '--name', $Name, '--gateways', $Gateways, '--token-file', $TokenFile,
                 '--ttyd', 'builtin', '--shell', $Shell, '--pty-cwd', $WorkDir)
} else {
    if ($Listen -notmatch '^(?:localhost|127(?:\.\d{1,3}){3}|\[::1\]):\d+$') {
        throw 'Standalone PTY mode requires a loopback listen address.'
    }
    $argList = @('pty', '--listen', $Listen, '--shell', $Shell, '--cwd', $WorkDir)
}

$quotedArgs = ($argList | ForEach-Object {
    if ($_ -eq '' -or $_ -match '[\s"]') {
        '"' + ($_ -replace '(\\*)"', '$1$1\"' -replace '(\\+)$', '$1$1') + '"'
    } else { $_ }
}) -join ' '

$action = New-ScheduledTaskAction -Execute $BinaryPath -Argument $quotedArgs -WorkingDirectory $WorkDir
if ($StartAtBoot) {
    $trigger = New-ScheduledTaskTrigger -AtStartup
    $principal = New-ScheduledTaskPrincipal -UserId $user.Name -LogonType S4U -RunLevel Limited
} else {
    $trigger = New-ScheduledTaskTrigger -AtLogOn -User $user.Name
    $principal = New-ScheduledTaskPrincipal -UserId $user.Name -LogonType Interactive -RunLevel Limited
}
$settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
    -StartWhenAvailable -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) `
    -ExecutionTimeLimit ([TimeSpan]::Zero)

Register-ScheduledTask -TaskName $TaskName -Action $action -Trigger $trigger -Settings $settings -Principal $principal -Force | Out-Null
Start-ScheduledTask -TaskName $TaskName
Write-Host "Registered and started scheduled task '$TaskName'."
