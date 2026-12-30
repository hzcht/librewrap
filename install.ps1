#Requires -Version 5.1
[CmdletBinding()]
param(
    [string]$Version = "latest",
    [string]$InstallDir = "",
    [string]$Repo = "hzcht/librewrap",
    [switch]$NoPath
)

$ErrorActionPreference = "Stop"

if (-not $InstallDir) {
    $InstallDir = Join-Path $env:LOCALAPPDATA "Programs\librewrap"
}

$rawArch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
$arch = switch ($rawArch.ToUpperInvariant()) {
    "AMD64" { "x64" }
    "X86"   { "x32" }
    "ARM64" { "arm64" }
    default { throw "Unsupported Windows architecture: $rawArch" }
}

$headers = @{ "User-Agent" = "librewrap-installer" }
if ($Version -eq "latest") {
    $releaseUrl = "https://api.github.com/repos/$Repo/releases/latest"
} else {
    $releaseUrl = "https://api.github.com/repos/$Repo/releases/tags/$Version"
}
$release = Invoke-RestMethod -Uri $releaseUrl -Headers $headers
$tag = $release.tag_name
$version = $tag.TrimStart("v")
$assetName = "librewrap_${version}_windows_${arch}.zip"
$asset = $release.assets | Where-Object { $_.name -eq $assetName } | Select-Object -First 1
$checksumAsset = $release.assets | Where-Object { $_.name -eq "checksums.txt" } | Select-Object -First 1
if (-not $asset) {
    throw "Release $tag has no asset $assetName"
}
if (-not $checksumAsset) {
    throw "Release $tag has no checksums.txt"
}

$tempDir = Join-Path ([IO.Path]::GetTempPath()) ("librewrap-" + [guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $tempDir -Force | Out-Null
try {
    $zipPath = Join-Path $tempDir $assetName
    Invoke-WebRequest -Uri $asset.browser_download_url -OutFile $zipPath -Headers $headers
    $checksums = (Invoke-WebRequest -Uri $checksumAsset.browser_download_url -Headers $headers).Content
    if ($checksums -is [byte[]]) {
        $checksums = [Text.Encoding]::UTF8.GetString($checksums)
    }
    $expected = ($checksums -split "`n" |
        Where-Object { $_ -match [regex]::Escape($assetName) + "\s*$" } |
        ForEach-Object { ($_ -split "\s+")[0] } |
        Select-Object -First 1)
    if (-not $expected) {
        throw "No checksum entry for $assetName"
    }
    $actual = (Get-FileHash -Path $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($actual -ne $expected.Trim().ToLowerInvariant()) {
        throw "Checksum mismatch for $assetName"
    }

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    Expand-Archive -Path $zipPath -DestinationPath $InstallDir -Force
    $exePath = Join-Path $InstallDir "librewrap.exe"
    if (-not (Test-Path $exePath)) {
        throw "librewrap.exe was not found after extraction"
    }

    if (-not $NoPath) {
        $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
        $parts = @()
        if ($userPath) { $parts = $userPath -split ";" | Where-Object { $_ } }
        if ($parts -notcontains $InstallDir) {
            [Environment]::SetEnvironmentVariable("Path", (($parts + $InstallDir) -join ";"), "User")
            Write-Host "Added $InstallDir to the user PATH. Open a new terminal to use librewrap."
        }
    }
    Write-Host "Installed librewrap $tag to $exePath"
} finally {
    Remove-Item -Path $tempDir -Recurse -Force -ErrorAction SilentlyContinue
}
