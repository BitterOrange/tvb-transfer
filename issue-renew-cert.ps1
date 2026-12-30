#requires -Version 5.1
<#
.SYNOPSIS
Provision local AliDNS credentials, issue/renew a Let's Encrypt certificate with lego v5,
or register/remove the twice-daily renewal task.
.DESCRIPTION
When -Domain is omitted, the hostname is read from tls.server_name in -ConfigPath
(default: config.json in the base directory), so the deployed domain never needs to be
committed or typed into a scheduled task.
.EXAMPLE
.\issue-renew-cert.ps1 -Mode setup
.EXAMPLE
.\issue-renew-cert.ps1 -Mode issue -LegoPath .\lego.exe -AcceptTOS
.EXAMPLE
.\issue-renew-cert.ps1 -Mode renew
.EXAMPLE
.\issue-renew-cert.ps1 -Mode schedule -LegoPath .\lego.exe
.EXAMPLE
.\issue-renew-cert.ps1 -Mode unschedule
#>
[CmdletBinding()]
param(
    [ValidateSet('setup', 'issue', 'renew', 'schedule', 'unschedule')][string]$Mode = 'renew',
    [string]$Domain = '',
    [string]$ConfigPath = 'config.json',
    [string]$Email = '',
    [string]$DnsResolvers = '',
    [string]$LegoPath = 'lego.exe',
    [string]$RelayPath = '',
    [string]$BaseDirectory = $PSScriptRoot,
    [string]$CredentialDirectory = '',
    [string]$StateDirectory = '',
    [string]$CertificateDirectory = '',
    [ValidateRange(0, 365)][int]$RenewDays = 0,
    [ValidatePattern('^[A-Za-z0-9._-]{1,64}$')][string]$TaskName = 'tvb-transfer-renew',
    [ValidateSet('S4U', 'Interactive')][string]$TaskLogonType = 'S4U',
    [switch]$AcceptTOS,
    [switch]$Staging,
    [switch]$ReplaceCredentials
)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

function Resolve-LocalPath([string]$Value, [string]$Default) {
    if ([string]::IsNullOrWhiteSpace($Value)) { $Value = $Default }
    if (-not [IO.Path]::IsPathRooted($Value)) { $Value = Join-Path $BaseDirectory $Value }
    return [IO.Path]::GetFullPath($Value)
}

function Protect-Directory([string]$Path) {
    [IO.Directory]::CreateDirectory($Path) | Out-Null
    # These files contain DNS/account/private keys. Do not inherit access from the install folder.
    $acl = Get-Acl -LiteralPath $Path
    $acl.SetAccessRuleProtection($true, $false)
    foreach ($existingRule in @($acl.Access)) { $acl.RemoveAccessRuleSpecific($existingRule) }
    $currentSID = [Security.Principal.WindowsIdentity]::GetCurrent().User
    foreach ($sid in @($currentSID, [Security.Principal.SecurityIdentifier]'S-1-5-18', [Security.Principal.SecurityIdentifier]'S-1-5-32-544')) {
        $rule = New-Object Security.AccessControl.FileSystemAccessRule(
            $sid, 'FullControl', 'ContainerInherit,ObjectInherit', 'None', 'Allow')
        $acl.AddAccessRule($rule)
    }
    # Set-Acl also attempts to write unrelated security descriptor sections on some
    # Windows versions, requiring SeSecurityPrivilege. Write only the modified DACL.
    if ([IO.Directory].GetMethod('SetAccessControl', [type[]]@([string], [Security.AccessControl.DirectorySecurity]))) {
        [IO.Directory]::SetAccessControl($Path, $acl)
    } else {
        [IO.FileSystemAclExtensions]::SetAccessControl([IO.DirectoryInfo]::new($Path), $acl)
    }
}

function Write-Secret([string]$Path, [Security.SecureString]$Secret) {
    $pointer = [IntPtr]::Zero
    try {
        $pointer = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($Secret)
        $plain = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($pointer)
        if ([string]::IsNullOrWhiteSpace($plain)) { throw 'The credential must not be empty.' }
        [IO.File]::WriteAllText($Path, $plain, (New-Object Text.UTF8Encoding($false)))
    } finally {
        $plain = $null
        if ($pointer -ne [IntPtr]::Zero) { [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($pointer) }
    }
}

function Get-ConfigProperty($Object, [string]$Name) {
    if ($null -eq $Object -or $Object -isnot [Management.Automation.PSCustomObject]) { return $null }
    $property = $Object.PSObject.Properties[$Name]
    if ($null -eq $property) { return $null }
    return $property.Value
}

# Reads tls.server_name (and tls.cert_file for a path sanity check) from the
# relay configuration. The example placeholder is rejected so a copied
# config.example.json cannot silently request a certificate for the wrong name.
function Read-ConfigTls([string]$Path) {
    if (-not [IO.File]::Exists($Path)) {
        throw "Config file not found: $Path. Copy config.example.json to config.json and set tls.server_name, or pass -Domain."
    }
    try {
        $configuration = [IO.File]::ReadAllText($Path) | ConvertFrom-Json
    } catch {
        throw "Config file is not valid JSON: $Path"
    }
    $tls = Get-ConfigProperty $configuration 'tls'
    $name = Get-ConfigProperty $tls 'server_name'
    if ($name -isnot [string] -or [string]::IsNullOrWhiteSpace($name)) {
        throw "tls.server_name is missing in $Path. Set it to the public hostname, or pass -Domain."
    }
    $name = $name.Trim().ToLowerInvariant()
    if ($name -eq 'tvb.example.com') {
        throw "tls.server_name in $Path is still the placeholder tvb.example.com. Set the real public hostname first."
    }
    $certFile = Get-ConfigProperty $tls 'cert_file'
    if ($certFile -isnot [string]) { $certFile = '' }
    return [pscustomobject]@{ Domain = $name; CertFile = $certFile }
}

function Resolve-Executable([string]$Value, [string]$Description) {
    # A bare file name next to the scripts wins, so scheduled runs do not depend on PATH.
    if (-not [IO.Path]::IsPathRooted($Value) -and $Value -notmatch '[\\/]') {
        $local = Join-Path $BaseDirectory $Value
        if ([IO.File]::Exists($local)) { return [IO.Path]::GetFullPath($local) }
    }
    $command = Get-Command $Value -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    if (-not $command) { throw "$Description was not found: $Value" }
    return $command.Source
}

function ConvertTo-TaskArgument([string]$Value) {
    if ($Value.Contains('"')) { throw 'Scheduled task arguments must not contain double quotes.' }
    # A trailing backslash would escape the closing quote; double it.
    return '"' + ($Value -replace '(\\+)$', '$1$1') + '"'
}

function Publish-File([string]$Source, [string]$Destination) {
    if ([IO.File]::Exists($Destination)) {
        [IO.File]::Replace($Source, $Destination, $null)
    } else {
        [IO.File]::Move($Source, $Destination)
    }
}

$BaseDirectory = [IO.Path]::GetFullPath($BaseDirectory)
$CredentialDirectory = Resolve-LocalPath $CredentialDirectory '.secrets'
$stateDefault = '.acme'
$certDefault = '.certs'
$server = 'https://acme-v02.api.letsencrypt.org/directory'
if ($Staging) {
    $stateDefault = '.acme-staging'
    $certDefault = '.certs-staging'
    $server = 'https://acme-staging-v02.api.letsencrypt.org/directory'
    if ($CertificateDirectory -or $StateDirectory) {
        throw 'Staging uses .acme-staging and .certs-staging; omit -StateDirectory and -CertificateDirectory.'
    }
}
$StateDirectory = Resolve-LocalPath $StateDirectory $stateDefault
$CertificateDirectory = Resolve-LocalPath $CertificateDirectory $certDefault
$accessFile = Join-Path $CredentialDirectory 'alicloud-access-key'
$secretFile = Join-Path $CredentialDirectory 'alicloud-secret-key'

if ($Mode -eq 'setup') {
    Protect-Directory $CredentialDirectory
    if (([IO.File]::Exists($accessFile) -or [IO.File]::Exists($secretFile)) -and -not $ReplaceCredentials) {
        throw 'Credential files already exist. Use -ReplaceCredentials only when intentionally rotating them.'
    }
    $access = Read-Host 'Dedicated RAM AccessKey ID (hidden; stored only on this machine)' -AsSecureString
    $secret = Read-Host 'Dedicated RAM AccessKey secret (hidden)' -AsSecureString
    try {
        if ($access.Length -eq 0 -or $secret.Length -eq 0) { throw 'Both credentials are required.' }
        Write-Secret $accessFile $access
        Write-Secret $secretFile $secret
    } finally {
        $access.Dispose()
        $secret.Dispose()
    }
    Write-Host "Credentials saved in $CredentialDirectory (restricted Windows ACL)."
    return
}

if ($Mode -eq 'unschedule') {
    if (Get-ScheduledTask -TaskName $TaskName -TaskPath '\' -ErrorAction SilentlyContinue) {
        Unregister-ScheduledTask -TaskName $TaskName -TaskPath '\' -Confirm:$false
        Write-Host "Scheduled task '$TaskName' removed."
    } else {
        Write-Host "Scheduled task '$TaskName' is not registered; nothing to remove."
    }
    return
}

$ConfigPath = Resolve-LocalPath $ConfigPath 'config.json'
$domainFromConfig = [string]::IsNullOrWhiteSpace($Domain)
if ($domainFromConfig) {
    $tlsConfig = Read-ConfigTls $ConfigPath
    $Domain = $tlsConfig.Domain
    if (-not $Staging -and $tlsConfig.CertFile) {
        # Warn when the relay reads certificates from somewhere this script does not deploy to,
        # e.g. a config that still points at the legacy certs/ folder.
        $configuredCert = $tlsConfig.CertFile
        if (-not [IO.Path]::IsPathRooted($configuredCert)) {
            $configuredCert = Join-Path ([IO.Path]::GetDirectoryName($ConfigPath)) $configuredCert
        }
        $configuredCert = [IO.Path]::GetFullPath($configuredCert)
        $deployedCert = [IO.Path]::GetFullPath((Join-Path $CertificateDirectory 'fullchain.pem'))
        if (-not [string]::Equals($configuredCert, $deployedCert, [StringComparison]::OrdinalIgnoreCase)) {
            Write-Warning "config tls.cert_file ($configuredCert) differs from the deployment target ($deployedCert). Pass -CertificateDirectory or update the config."
        }
    }
}
$Domain = $Domain.Trim().ToLowerInvariant()
if ($Domain.Length -gt 253 -or $Domain -notmatch '^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z](?:[a-z0-9-]{0,61}[a-z0-9])?$') {
    throw 'Provide one public DNS hostname, without scheme, port, wildcard, or path.'
}
if ($Mode -eq 'issue' -and -not $AcceptTOS) {
    throw 'Read https://letsencrypt.org/repository/ and run again with -AcceptTOS if you agree.'
}
$lego = Resolve-Executable $LegoPath 'lego v5'
$version = (& $lego --version | Out-String).Trim()
if ($LASTEXITCODE -ne 0 -or $version -notmatch '\bversion\s+v?5\.') {
    throw 'This script requires lego v5. Download an official v5 release; v4 uses a different CLI/storage format.'
}
# lego's fallback DNS may be unreachable even when the Windows resolver works.
# Prefer an explicit setting, then lego's environment, then the verified local route.
$dnsResolversExplicit = $PSBoundParameters.ContainsKey('DnsResolvers') -or -not [string]::IsNullOrWhiteSpace($env:LEGO_DNS_RESOLVERS)
if ([string]::IsNullOrWhiteSpace($DnsResolvers)) { $DnsResolvers = $env:LEGO_DNS_RESOLVERS }
if ([string]::IsNullOrWhiteSpace($DnsResolvers)) { $DnsResolvers = '223.5.5.5:53' }
if (-not $RelayPath) { $RelayPath = Join-Path $BaseDirectory 'tvb-transfer.exe' }
$relay = Resolve-Executable $RelayPath 'The relay executable'

if ($Mode -eq 'schedule') {
    if (-not [IO.File]::Exists((Join-Path $StateDirectory "certificates\$Domain.crt"))) {
        Write-Warning 'No certificate exists in the selected ACME state directory yet. Scheduled renewals fail until -Mode issue -AcceptTOS succeeds.'
    }
    # Only paths and public options go into the task; credentials stay in the protected folder.
    $taskArgs = @('-NoProfile', '-NonInteractive', '-File', (ConvertTo-TaskArgument $PSCommandPath), '-Mode', 'renew',
        '-BaseDirectory', (ConvertTo-TaskArgument $BaseDirectory),
        '-LegoPath', (ConvertTo-TaskArgument $lego),
        '-RelayPath', (ConvertTo-TaskArgument $relay))
    if ($domainFromConfig) {
        $taskArgs += @('-ConfigPath', (ConvertTo-TaskArgument $ConfigPath))
    } else {
        $taskArgs += @('-Domain', $Domain)
    }
    if ($dnsResolversExplicit) { $taskArgs += @('-DnsResolvers', (ConvertTo-TaskArgument $DnsResolvers)) }
    foreach ($name in @('CredentialDirectory', 'StateDirectory', 'CertificateDirectory')) {
        if ($PSBoundParameters.ContainsKey($name)) {
            $taskArgs += @("-$name", (ConvertTo-TaskArgument (Get-Variable -Name $name -ValueOnly)))
        }
    }
    if ($RenewDays -gt 0) { $taskArgs += @('-RenewDays', [string]$RenewDays) }
    if ($Staging) { $taskArgs += '-Staging' }

    $shell = 'powershell.exe'
    if ($PSVersionTable.PSEdition -eq 'Core') { $shell = 'pwsh.exe' }
    $action = New-ScheduledTaskAction -Execute (Join-Path $PSHOME $shell) -Argument ($taskArgs -join ' ') -WorkingDirectory $BaseDirectory
    $randomDelay = New-TimeSpan -Minutes 30
    $triggers = @(
        (New-ScheduledTaskTrigger -Daily -At ([datetime]::Today.AddHours(3).AddMinutes(17)) -RandomDelay $randomDelay),
        (New-ScheduledTaskTrigger -Daily -At ([datetime]::Today.AddHours(15).AddMinutes(17)) -RandomDelay $randomDelay)
    )
    $settings = New-ScheduledTaskSettingsSet -StartWhenAvailable -MultipleInstances IgnoreNew `
        -ExecutionTimeLimit (New-TimeSpan -Hours 2) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent().Name
    $principal = New-ScheduledTaskPrincipal -UserId $identity -LogonType $TaskLogonType -RunLevel Limited
    try {
        Register-ScheduledTask -TaskName $TaskName -TaskPath '\' -Action $action -Trigger $triggers `
            -Settings $settings -Principal $principal -Force `
            -Description 'tvb-transfer: twice-daily lego v5 certificate renewal check (DNS-01).' | Out-Null
    } catch {
        throw ("Could not register scheduled task '$TaskName': $($_.Exception.Message)`n" +
            'S4U ("run whether user is logged on or not" without a stored password) may require an elevated PowerShell ' +
            'and the "Log on as a batch job" right for this account. Alternatively use -TaskLogonType Interactive, ' +
            'then switch the task to "run whether user is logged on or not" in Task Scheduler and enter the password only in that Windows dialog.')
    }
    Write-Host "Scheduled task '$TaskName' registered for $identity ($TaskLogonType): daily 03:17 and 15:17, up to 30 min random delay."
    Write-Host "Domain: $Domain. Test it now: Start-ScheduledTask -TaskName '$TaskName'; then (Get-ScheduledTaskInfo -TaskName '$TaskName').LastTaskResult should be 0."
    return
}

Protect-Directory $StateDirectory
Protect-Directory $CertificateDirectory
$sourceCert = Join-Path $StateDirectory "certificates\$Domain.crt"
$sourceKey = Join-Path $StateDirectory "certificates\$Domain.key"
if ($Mode -eq 'renew' -and (-not [IO.File]::Exists($sourceCert) -or -not [IO.File]::Exists($sourceKey))) {
    throw 'No existing certificate in the selected ACME state directory. Run -Mode issue -AcceptTOS first.'
}

$savedEnv = @{}
$lock = $null
$certTemp = $null
$keyTemp = $null
try {
    foreach ($name in @('ALICLOUD_ACCESS_KEY', 'ALICLOUD_SECRET_KEY', 'ALICLOUD_ACCESS_KEY_FILE', 'ALICLOUD_SECRET_KEY_FILE', 'ALICLOUD_PROPAGATION_TIMEOUT')) {
        $savedEnv[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
    }
    if ([IO.File]::Exists($accessFile) -or [IO.File]::Exists($secretFile)) {
        if (-not [IO.File]::Exists($accessFile) -or -not [IO.File]::Exists($secretFile)) {
            throw 'Both credential files are required. Run -Mode setup.'
        }
        Protect-Directory $CredentialDirectory
        $env:ALICLOUD_ACCESS_KEY = $null
        $env:ALICLOUD_SECRET_KEY = $null
        $env:ALICLOUD_ACCESS_KEY_FILE = $accessFile
        $env:ALICLOUD_SECRET_KEY_FILE = $secretFile
    }
    if ((-not $env:ALICLOUD_ACCESS_KEY -and -not $env:ALICLOUD_ACCESS_KEY_FILE) -or
        (-not $env:ALICLOUD_SECRET_KEY -and -not $env:ALICLOUD_SECRET_KEY_FILE)) {
        throw 'Missing AliDNS credentials. Run -Mode setup or set the ALICLOUD_* environment variables locally.'
    }
    if (-not $env:ALICLOUD_PROPAGATION_TIMEOUT) { $env:ALICLOUD_PROPAGATION_TIMEOUT = '300' }
    $lockPath = Join-Path $StateDirectory 'renew.lock'
    $lock = [IO.File]::Open($lockPath, [IO.FileMode]::OpenOrCreate, [IO.FileAccess]::ReadWrite, [IO.FileShare]::None)
    $legoArgs = @('run', '--path', $StateDirectory, '--server', $server,
        '--account-id', 'tvb-transfer', '--cert.name', $Domain, '--domains', $Domain,
        '--dns', 'alidns', '--dns.resolvers', $DnsResolvers, '--no-bundle=false', '--renew-force=false',
        ('--accept-tos=' + $AcceptTOS.IsPresent.ToString().ToLowerInvariant()))
    if ($Email) { $legoArgs += @('--email', $Email) }
    if ($RenewDays -gt 0) { $legoArgs += @('--renew-days', [string]$RenewDays) }
    Write-Host "lego v5: checking certificate for $Domain ($Mode)."
    Write-Host "DNS resolvers: $DnsResolvers"
    & $lego @legoArgs
    if ($LASTEXITCODE -ne 0) { throw "lego exited with code $LASTEXITCODE; deployed certificate was not changed." }
    if (-not [IO.File]::Exists($sourceCert) -or -not [IO.File]::Exists($sourceKey)) {
        throw 'lego did not produce both certificate and private key; deployed certificate was not changed.'
    }
    $targetCert = Join-Path $CertificateDirectory 'fullchain.pem'
    $targetKey = Join-Path $CertificateDirectory 'privkey.pem'
    if ([IO.File]::Exists($targetCert) -and [IO.File]::Exists($targetKey) -and
        (Get-FileHash -LiteralPath $sourceCert).Hash -eq (Get-FileHash -LiteralPath $targetCert).Hash -and
        (Get-FileHash -LiteralPath $sourceKey).Hash -eq (Get-FileHash -LiteralPath $targetKey).Hash) {
        Write-Host 'Certificate is unchanged; nothing to deploy.'
        return
    }
    $suffix = [Guid]::NewGuid().ToString('N')
    $certTemp = Join-Path $CertificateDirectory ".fullchain-$suffix.tmp"
    $keyTemp = Join-Path $CertificateDirectory ".privkey-$suffix.tmp"
    [IO.File]::WriteAllBytes($certTemp, [IO.File]::ReadAllBytes($sourceCert))
    [IO.File]::WriteAllBytes($keyTemp, [IO.File]::ReadAllBytes($sourceKey))
    & $relay tls-check -cert $certTemp -key $keyTemp -server-name $Domain
    if ($LASTEXITCODE -ne 0) { throw 'Certificate/key validation failed; deployed certificate was not changed.' }
    # Each rename is atomic. The relay keeps the previous pair until BOTH new files validate.
    Publish-File $keyTemp $targetKey
    Publish-File $certTemp $targetCert
    Write-Host "Certificate deployed to $CertificateDirectory. The running relay reloads it automatically."
    if ($Staging) { Write-Warning 'Staging certificates are not trusted by players. Production certs were not changed.' }
} finally {
    foreach ($temp in @($certTemp, $keyTemp)) {
        if ($temp -and [IO.File]::Exists($temp)) { [IO.File]::Delete($temp) }
    }
    if ($lock) { $lock.Dispose() }
    foreach ($name in $savedEnv.Keys) { [Environment]::SetEnvironmentVariable($name, $savedEnv[$name], 'Process') }
}
