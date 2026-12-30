# Build locally and forward Go program options, e.g. .\run.ps1 -probe
param(
    [Parameter(ValueFromRemainingArguments = $true)]
    [string[]]$ProgramArgs
)

$ErrorActionPreference = 'Stop'
Push-Location -LiteralPath $PSScriptRoot
try {
    $goCommand = Get-Command go.exe -ErrorAction SilentlyContinue
    if ($goCommand) {
        $goExecutable = $goCommand.Source
    } else {
        $goExecutable = Join-Path $PSScriptRoot '.tools\go\bin\go.exe'
        if (-not (Test-Path -LiteralPath $goExecutable)) {
            throw 'Go 1.26 or newer is required. Install Go and add go.exe to PATH.'
        }
    }
    $env:GOCACHE = Join-Path $PSScriptRoot '.tools\gocache'
    $env:GOPATH = Join-Path $PSScriptRoot '.tools\gopath'
    $env:GOTMPDIR = Join-Path $PSScriptRoot '.tools\tmp'
    $env:GOTOOLCHAIN = 'local'
    New-Item -ItemType Directory -Path $env:GOCACHE, $env:GOPATH, $env:GOTMPDIR -Force | Out-Null
    # A running service locks tvb-transfer.exe; building over it would fail half-way.
    # Match services by the binary they run, whatever -name they were installed with.
    $tvbProgramPath = Join-Path $PSScriptRoot 'tvb-transfer.exe'
    $tvbServices = @(Get-CimInstance -ClassName Win32_Service -ErrorAction SilentlyContinue | Where-Object {
        $_.State -ne 'Stopped' -and $_.PathName -and
        $_.PathName.IndexOf($tvbProgramPath, [StringComparison]::OrdinalIgnoreCase) -ge 0
    })
    if ($tvbServices.Count -gt 0) {
        $tvbServiceName = $tvbServices[0].Name
        throw "The Windows service $tvbServiceName is running $tvbProgramPath and locks it. Stop it first: .\tvb-transfer.exe service stop -name $tvbServiceName"
    }
    & $goExecutable build -trimpath -o tvb-transfer.exe .
    if ($LASTEXITCODE -ne 0) {
        throw "Go build failed with exit code $LASTEXITCODE"
    }
    & (Join-Path $PSScriptRoot 'tvb-transfer.exe') @ProgramArgs
    $programExitCode = $LASTEXITCODE
} finally {
    Pop-Location
}
exit $programExitCode
