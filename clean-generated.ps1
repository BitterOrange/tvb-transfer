# Deletes only task-generated research and downloaded build tools.
# Preview with: .\clean-generated.ps1 -WhatIf
[CmdletBinding(SupportsShouldProcess = $true)]
param()

$ErrorActionPreference = 'Stop'
$tvbWorkspaceRoot = [System.IO.Path]::GetFullPath($PSScriptRoot).TrimEnd('\', '/')
foreach ($tvbGeneratedName in @('.research', '.tools')) {
    $tvbCleanupPath = [System.IO.Path]::GetFullPath((Join-Path $tvbWorkspaceRoot $tvbGeneratedName))
    if (-not $tvbCleanupPath.StartsWith($tvbWorkspaceRoot + [System.IO.Path]::DirectorySeparatorChar, [System.StringComparison]::OrdinalIgnoreCase)) {
        throw 'Cleanup path is outside the project directory.'
    }
    if (-not (Test-Path -LiteralPath $tvbCleanupPath)) {
        continue
    }
    $tvbCleanupItem = Get-Item -LiteralPath $tvbCleanupPath -Force
    if (-not $tvbCleanupItem.PSIsContainer -or ($tvbCleanupItem.Attributes -band [System.IO.FileAttributes]::ReparsePoint)) {
        throw "Expected a normal generated directory: $tvbCleanupPath"
    }
    $tvbResolvedCleanupPath = (Resolve-Path -LiteralPath $tvbCleanupPath).ProviderPath
    if (-not [string]::Equals($tvbResolvedCleanupPath.TrimEnd('\', '/'), $tvbCleanupPath, [System.StringComparison]::OrdinalIgnoreCase)) {
        throw "Unexpected resolved directory: $tvbResolvedCleanupPath"
    }
    if ($PSCmdlet.ShouldProcess($tvbResolvedCleanupPath, 'Remove generated research/toolchain files')) {
        Remove-Item -LiteralPath $tvbResolvedCleanupPath -Recurse -Force
    }
}
