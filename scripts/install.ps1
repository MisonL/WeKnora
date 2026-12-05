param(
    [switch]$Upgrade,
    [string]$Version = $env:WEKNORA_VERSION,
    [string]$InstallDir = (Join-Path $env:LOCALAPPDATA "WeKnora\bin"),
    [string]$SkillsDir = (Join-Path $HOME ".agents\skills")
)

$ErrorActionPreference = "Stop"
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

$Repo = "MisonL/WeKnora-Plus"
$Binary = "weknora.exe"

if ($env:PROCESSOR_ARCHITECTURE -match "ARM64") {
    $Arch = "arm64"
} elseif ([Environment]::Is64BitOperatingSystem) {
    $Arch = "amd64"
} else {
    throw "install: 32-bit Windows is not supported"
}

$ApiUrl = if ($Version) {
    "https://api.github.com/repos/$Repo/releases/tags/$Version"
} else {
    "https://api.github.com/repos/$Repo/releases/latest"
}
$Headers = @{ "User-Agent" = "WeKnora-Plus-Installer" }
if ($env:GITHUB_TOKEN) { $Headers["Authorization"] = "Bearer $($env:GITHUB_TOKEN)" }
$Release = Invoke-RestMethod -Uri $ApiUrl -Headers $Headers -UseBasicParsing
$Tag = $Release.tag_name
if ($Tag -notmatch '^weknora-plus-v[0-9]+\.[0-9]+\.[0-9]+-r[0-9]+(-rc\.[0-9]+)?$') {
    throw "install: unexpected release tag: $Tag"
}

$Name = "weknora-cli_${Tag}_windows_${Arch}"
$ZipAsset = $Release.assets | Where-Object { $_.name -eq "$Name.zip" } | Select-Object -First 1
$ShaAsset = $Release.assets | Where-Object { $_.name -eq "$Name.sha256" } | Select-Object -First 1
if (-not $ZipAsset -or -not $ShaAsset) {
    throw "install: release $Tag has no $Name.zip / $Name.sha256 assets"
}

$Temp = Join-Path $env:TEMP ("weknora-install-" + [guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $Temp -Force | Out-Null
try {
    $ZipPath = Join-Path $Temp "$Name.zip"
    $ShaPath = Join-Path $Temp "$Name.sha256"
    Invoke-WebRequest -Uri $ZipAsset.browser_download_url -OutFile $ZipPath -UseBasicParsing
    Invoke-WebRequest -Uri $ShaAsset.browser_download_url -OutFile $ShaPath -UseBasicParsing

    $Expected = (Get-Content -Raw $ShaPath).Split("`n") |
        Where-Object { $_ -match "^\s*[0-9a-fA-F]{64}\s+\*?(?:\S*/)?$([regex]::Escape("$Name.zip"))\s*$" } |
        ForEach-Object { ($_ -split "\s+")[0] } |
        Select-Object -First 1
    if (-not $Expected) { throw "install: checksum file has no entry for $Name.zip" }
    $Actual = (Get-FileHash -Algorithm SHA256 -Path $ZipPath).Hash.ToLowerInvariant()
    if ($Actual -ne $Expected.ToLowerInvariant()) {
        throw "install: checksum mismatch for $Name.zip"
    }

    $Unpack = Join-Path $Temp "unpack"
    Expand-Archive -Path $ZipPath -DestinationPath $Unpack -Force
    $BinaryFile = Get-ChildItem -Path $Unpack -Recurse -Filter $Binary -File | Select-Object -First 1
    if (-not $BinaryFile) { throw "install: archive has no $Binary" }

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    $Target = Join-Path $InstallDir $Binary
    Copy-Item -Path $BinaryFile.FullName -Destination $Target -Force

    $UserPath = [Environment]::GetEnvironmentVariable("Path", "User")
    $Parts = @($UserPath -split ";" | Where-Object { $_ })
    if ($Parts -notcontains $InstallDir) {
        [Environment]::SetEnvironmentVariable("Path", (($Parts + $InstallDir) -join ";"), "User")
    }
    $env:Path = "$InstallDir;$env:Path"

    if ($Upgrade) { Write-Host "install: upgrading to $Tag" }
    & $Target skills install --force --dir $SkillsDir
    if ($LASTEXITCODE -ne 0) { throw "install: skill installation failed" }
    Write-Host "install: $Target ($Tag)"
    Write-Host "install: skills -> $SkillsDir"
    & $Target version --format text
} finally {
    Remove-Item -Path $Temp -Recurse -Force -ErrorAction SilentlyContinue
}
