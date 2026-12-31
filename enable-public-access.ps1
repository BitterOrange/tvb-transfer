#Requires -RunAsAdministrator
param(
    [string[]]$RemoteAddress = @('Any'),
    [int]$LocalPort = 0,
    [string]$ConfigPath = 'config.json'
)

$ErrorActionPreference = 'Stop'
$tvbProgramPath = Join-Path $PSScriptRoot 'tvb-transfer.exe'
if (-not (Test-Path -LiteralPath $tvbProgramPath -PathType Leaf)) {
    throw 'Build tvb-transfer.exe before configuring the firewall.'
}

# An explicit -LocalPort overrides config.json; zero selects the configured
# listen_port, with 18080 as the same fallback used by the Go program.
$tvbListenPort = $LocalPort
if ($tvbListenPort -eq 0) {
    $tvbListenPort = 18080
    $tvbConfigPath = $ConfigPath
    if (-not [System.IO.Path]::IsPathRooted($tvbConfigPath)) { $tvbConfigPath = Join-Path $PSScriptRoot $tvbConfigPath }
    if (Test-Path -LiteralPath $tvbConfigPath) {
        $tvbConfiguration = [System.IO.File]::ReadAllText($tvbConfigPath) | ConvertFrom-Json
        if ($null -eq $tvbConfiguration -or $tvbConfiguration -isnot [System.Management.Automation.PSCustomObject]) {
            throw 'config.json must contain a JSON object.'
        }
        if ($null -ne $tvbConfiguration.PSObject.Properties['listen_port']) {
            $tvbConfiguredPort = $tvbConfiguration.listen_port
            if ($tvbConfiguredPort -isnot [int] -and $tvbConfiguredPort -isnot [long]) {
                throw 'config.json listen_port must be an integer between 1 and 65535.'
            }
            if ($tvbConfiguredPort -lt 1 -or $tvbConfiguredPort -gt 65535) {
                throw 'config.json listen_port must be between 1 and 65535.'
            }
            $tvbListenPort = [int]$tvbConfiguredPort
        }
    }
}
if ($tvbListenPort -lt 1 -or $tvbListenPort -gt 65535) {
    throw '-LocalPort must be between 1 and 65535, or zero to read config.json.'
}

# The public forwarded port belongs to the router/cloud mapping. This rule
# opens only the configured local listener port on this Windows computer.
# Keep the rule restricted to this executable and local port. Do not change
# the firewall's global policies or the local proxy port 7897.
$tvbFirewallParameters = @{
    Name          = 'TVBTransfer-Public'
    DisplayName   = "TVB transfer TCP $tvbListenPort"
    Direction     = 'Inbound'
    Action        = 'Allow'
    Enabled       = 'True'
    Protocol      = 'TCP'
    LocalPort     = $tvbListenPort
    Program       = $tvbProgramPath
    RemoteAddress = $RemoteAddress
    Profile       = 'Any'
}

if (Get-NetFirewallRule -Name $tvbFirewallParameters.Name -ErrorAction SilentlyContinue) {
    # -Name and -DisplayName together do not identify an existing rule.
    $tvbFirewallParameters.NewDisplayName = $tvbFirewallParameters.DisplayName
    $tvbFirewallParameters.Remove('DisplayName')
    Set-NetFirewallRule @tvbFirewallParameters
} else {
    New-NetFirewallRule @tvbFirewallParameters | Out-Null
}

Write-Output "Firewall configured: inbound TCP $tvbListenPort for tvb-transfer.exe."
if ($LocalPort -gt 0) {
    Write-Output "Set listen_port to $tvbListenPort (and listen_host to 0.0.0.0) in config.json, then run: .\tvb-transfer.exe service restart"
} else {
    Write-Output 'The adjacent config.json is used; set listen_host to 0.0.0.0 for remote access.'
}
Write-Output 'Install and start the Windows service with: .\tvb-transfer.exe service install (if it is already installed, use: .\tvb-transfer.exe service restart).'
Write-Output "Forward the public TCP port to this computer LAN IPv4 address, TCP $tvbListenPort."
