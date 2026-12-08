# Fetches Strata's two release archives named in strata.lock (rulings B85 and B89): from Strata's own GitHub release of the
# pinned version, or from a folder that already holds them (-From), each checked against its size and SHA-256 in the lock
# before anything else reads it, then scanned with Microsoft Defender (ruling B69). A name, a size or a hash that does not
# match stops the build. Strata replaces its release files after publication, so a release of CR Agent carries these exact
# bytes as its own asset (signtool pack-strata) and agents never fetch from Strata.
#
#   pwsh -File scripts\fetch-strata.ps1 -Out <folder>                 fetch from Strata's release
#   pwsh -File scripts\fetch-strata.ps1 -Out <folder> -From <folder>  take the archives from a folder, checked the same way
#
# The folder then holds the two archives, ready for build-installer.ps1 -StrataDl.
param(
    [Parameter(Mandatory = $true)][string]$Out,
    [string]$From = "",
    [string]$Scanner = ""
)
$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"
$repo = Split-Path -Parent $PSScriptRoot
$lock = Get-Content (Join-Path $repo "strata.lock") -Raw | ConvertFrom-Json
if ($lock.upstream -ne "https://github.com/Niko1221/Strata/releases/download/v$($lock.strata)/") { throw "strata.lock: upstream is not Strata's own release v$($lock.strata)" }
if (@($lock.archives).Count -ne 2) { throw "strata.lock: want the Control and the engine archive" }
New-Item -ItemType Directory -Force $Out | Out-Null

foreach ($a in $lock.archives) {
    if ($a.name -notmatch '^[A-Za-z0-9][A-Za-z0-9._+-]*\.(zip|tar\.gz)$') { throw "strata.lock: bad archive name $($a.name)" }
    $dest = Join-Path $Out $a.name
    $have = (Test-Path $dest) -and ((Get-Item $dest).Length -eq [int64]$a.size) -and ((Get-FileHash $dest -Algorithm SHA256).Hash.ToLower() -eq $a.sha256)
    if (-not $have) {
        if ($From) {
            "taking $($a.name) from $From"
            Copy-Item (Join-Path $From $a.name) $dest -Force
        } else {
            "fetching $($lock.upstream)$($a.name)"
            Invoke-WebRequest -Uri ($lock.upstream + $a.name) -OutFile $dest -UseBasicParsing
        }
    }
    $size = (Get-Item $dest).Length
    $sum = (Get-FileHash $dest -Algorithm SHA256).Hash.ToLower()
    if ($size -ne [int64]$a.size -or $sum -ne $a.sha256) {
        Remove-Item $dest
        throw "$($a.name): $size bytes, SHA-256 $sum; strata.lock says $($a.size) and $($a.sha256). The asset changed or the pin is wrong."
    }
    "ok  $($a.name)  $size  $sum"
}

# Defender before anything packs them: a flag stops the build, and nothing is ever excluded (ruling B69).
$scan = @{ Path = @(foreach ($a in $lock.archives) { Join-Path $Out $a.name }) }
if ($Scanner) { $scan.Scanner = $Scanner }
& (Join-Path $PSScriptRoot "scan-defender.ps1") @scan
"Strata $($lock.strata) (Control $($lock.control), strata-q4-lite $($lock.engine)): both archives match strata.lock and Defender flagged nothing, in $Out"
