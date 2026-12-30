# Build standalone Windows/Linux binaries and archives under dist.
param()

$ErrorActionPreference = 'Stop'
$tvbBuildEnvironment = @{}
foreach ($tvbVariable in @('GOOS', 'GOARCH', 'CGO_ENABLED', 'GOCACHE', 'GOPATH', 'GOTMPDIR', 'GOTOOLCHAIN')) {
    $tvbBuildEnvironment[$tvbVariable] = [Environment]::GetEnvironmentVariable($tvbVariable, 'Process')
}

Push-Location -LiteralPath $PSScriptRoot
try {
    $tvbGoCommand = Get-Command go.exe -ErrorAction SilentlyContinue
    if ($tvbGoCommand) {
        $tvbGoExecutable = $tvbGoCommand.Source
    } else {
        $tvbGoExecutable = Join-Path $PSScriptRoot '.tools\go\bin\go.exe'
        if (-not (Test-Path -LiteralPath $tvbGoExecutable -PathType Leaf)) {
            throw 'Go 1.26 or newer is required. Install Go and add go.exe to PATH.'
        }
    }

    # Run the packaging tool on this host even when a previous shell command
    # left cross-compilation environment variables set.
    [Environment]::SetEnvironmentVariable('GOOS', $null, 'Process')
    [Environment]::SetEnvironmentVariable('GOARCH', $null, 'Process')
    $env:CGO_ENABLED = '0'
    $env:GOCACHE = Join-Path $PSScriptRoot '.tools\gocache'
    $env:GOPATH = Join-Path $PSScriptRoot '.tools\gopath'
    $env:GOTMPDIR = Join-Path $PSScriptRoot '.tools\tmp'
    $env:GOTOOLCHAIN = 'local'
    New-Item -ItemType Directory -Path $env:GOCACHE, $env:GOPATH, $env:GOTMPDIR -Force | Out-Null

    & $tvbGoExecutable run ./tools/release -go $tvbGoExecutable -root $PSScriptRoot
    if ($LASTEXITCODE -ne 0) {
        throw "Release build failed with exit code $LASTEXITCODE"
    }
} finally {
    foreach ($tvbVariable in $tvbBuildEnvironment.Keys) {
        [Environment]::SetEnvironmentVariable($tvbVariable, $tvbBuildEnvironment[$tvbVariable], 'Process')
    }
    Pop-Location
}
