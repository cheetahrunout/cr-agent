# Builds the container image of CR Agent (ruling B86) on the owner's PC, from the reviewed checkout, and writes the unsigned
# image.json for the owner to sign (ruling B62: built here, not by CI; GitHub and the registry are transport only).
#
#   pwsh -File scripts\build-image.ps1 -Version 0.2.9 -Engine <folder with the two Linux .tar.gz of engine.lock>
#
# It
#   1. refuses a checkout with changes not committed (the image must be the reviewed code, and say which commit it is);
#   2. checks the two engine archives against engine.lock's linux part, before Docker sees them;
#   3. builds what the image packs (the agent, the runner, the unpacked engine, libgomp) and has Microsoft Defender scan
#      exactly those files (ruling B69): a flag stops the build, and nothing is ever excluded;
#   4. builds the image from the same build cache, for linux/amd64, with the bases pinned by digest in the Dockerfile;
#   5. tags it ghcr.io/cheetahrunout/cr-agent:<version> and :latest, here only (protocol 1.3 draft, section 4: both tags
#      are published on the digest the signed record names);
#   6. copies the image's two programs out of the built image and writes dist\image\image.json (unsigned) with the image's
#      digest and their SHA-256 (files), and says what the owner does next.
#
# It never pushes, never signs and never logs in to a registry. -Debug builds the debug image of the local proofs instead
# (a local hub, the test key, fakehub): it is tagged cr-agent:debug-local and gets no image.json, because it must never be
# published. -Tag replaces the two tags with one, for a local trial.
param(
    [string]$Version = "0.2.9",
    [string]$Engine = "",
    [string]$Tag = "",
    [string]$Out = "",
    [switch]$Debug,
    [switch]$SkipScan     # only with -Debug: the debug image is never published, so the scan is not what guards it
)
$ErrorActionPreference = "Stop"
$repo = Split-Path -Parent $PSScriptRoot
Set-Location $repo
if ($Version -notmatch '^\d{1,3}\.\d{1,3}\.\d{1,3}$') { throw "-Version must be x.y.z" }
if ($SkipScan -and -not $Debug) { throw "-SkipScan is for the debug image only: a release image is always scanned" }
$tags = if ($Tag) { @($Tag) } elseif ($Debug) { @("cr-agent:debug-local") } else { @("ghcr.io/cheetahrunout/cr-agent:$Version", "ghcr.io/cheetahrunout/cr-agent:latest") }
if (-not $Out) { $Out = Join-Path $repo "dist\image" }

# 1. The reviewed checkout.
$dirty = git status --porcelain
if ($LASTEXITCODE -ne 0) { throw "git status failed" }
if ($dirty) { throw "the checkout has changes that are not committed:`n$($dirty -join "`n")`nBuild only from a committed, reviewed checkout." }
$commit = (git rev-parse HEAD).Trim()
"checkout: $commit"

# 2. The engine archives, against engine.lock.
$lock = Get-Content (Join-Path $repo "engine.lock") -Raw | ConvertFrom-Json
if (-not $lock.linux -or $lock.linux.platform -ne "linux-amd64") { throw "engine.lock has no linux-amd64 part" }
if (-not $Engine) { throw "-Engine must name the folder holding $($lock.linux.archives.name -join ' and ')" }
$Engine = (Resolve-Path $Engine).Path
foreach ($a in $lock.linux.archives) {
    $p = Join-Path $Engine $a.name
    if (-not (Test-Path $p)) { throw "$($a.name) is not in $Engine. Fetch it from $($lock.upstream)$($a.name)" }
    $sum = (Get-FileHash $p -Algorithm SHA256).Hash.ToLower()
    if ($sum -ne $a.sha256) { throw "$($a.name): SHA-256 is $sum, engine.lock says $($a.sha256). The asset changed or the pin is wrong." }
    "engine archive ok: $($a.name)"
}
# Docker sees a folder holding the two archives and nothing else.
$ctx = Join-Path ([IO.Path]::GetTempPath()) ("cr-engine-" + [guid]::NewGuid().ToString("N").Substring(0, 8))
New-Item -ItemType Directory $ctx | Out-Null
try {
    foreach ($a in $lock.linux.archives) { Copy-Item (Join-Path $Engine $a.name) $ctx }

    $buildTags = if ($Debug) { "debug" } else { "" }
    $common = @("--platform", "linux/amd64", "--build-context", "engine=$ctx", "--build-arg", "VERSION=$Version",
        "--build-arg", "TAGS=$buildTags", "--build-arg", "ENGINE_TAG=$($lock.llama_tag)", "--provenance=false", "--sbom=false")

    # 3. What the image packs, then the Defender scan of exactly that.
    $pack = Join-Path $Out "pack"
    if (Test-Path $pack) { Remove-Item -Recurse -Force $pack }
    New-Item -ItemType Directory -Force $Out | Out-Null
    docker build @common --target pack --output "type=local,dest=$pack" .
    if ($LASTEXITCODE -ne 0) { throw "the build of what the image packs failed" }
    $files = @(Get-ChildItem $pack -Recurse -File)
    "packed: $($files.Count) files, $([math]::Round(($files | Measure-Object Length -Sum).Sum / 1MB)) MB"
    if (-not $SkipScan) {
        # It throws on a flag, a changed or removed file, or a scan that could not run.
        & (Join-Path $PSScriptRoot "scan-defender.ps1") -Path $pack, $ctx
    }

    # 4. and 5. The image, from the same build cache: the files in it are the files just scanned. Tagged here only.
    $iid = Join-Path $Out "image.id"
    $tagArgs = @($tags | ForEach-Object { "-t", $_ })
    docker build @common --iidfile $iid --label "org.opencontainers.image.revision=$commit" `
        --label "org.opencontainers.image.version=$Version" --label "org.opencontainers.image.source=https://github.com/cheetahrunout/cr-agent" @tagArgs .
    if ($LASTEXITCODE -ne 0) { throw "the image build failed" }
} finally {
    Remove-Item -Recurse -Force $ctx -ErrorAction SilentlyContinue
}
$digest = (Get-Content $iid -Raw).Trim()
if ($digest -notmatch '^sha256:[0-9a-f]{64}$') { throw "docker did not give the image's digest ($digest)" }
"image: $($tags -join ', ')  $digest"

# 6. The unsigned record, with the two programs as they are in the built image.
if ($Debug) {
    "debug image built: it is never published, and gets no image.json."
    exit 0
}
$progs = Join-Path $Out "programs"
if (Test-Path $progs) { Remove-Item -Recurse -Force $progs }
New-Item -ItemType Directory $progs | Out-Null
$cid = (docker create --platform linux/amd64 $digest).Trim()
if ($LASTEXITCODE -ne 0 -or -not $cid) { throw "a container of the built image could not be made to copy its programs" }
try {
    foreach ($p in @("cragent", "crengine")) {
        docker cp "${cid}:/usr/local/bin/$p" (Join-Path $progs $p)
        if ($LASTEXITCODE -ne 0) { throw "/usr/local/bin/$p could not be copied out of the image" }
    }
} finally {
    docker rm $cid | Out-Null
}
go run ./cmd/signtool image-record -version $Version -digest $digest -out $Out -cragent (Join-Path $progs "cragent") -crengine (Join-Path $progs "crengine")
if ($LASTEXITCODE -ne 0) { throw "image.json could not be written" }
@"

Built from $commit, scanned, tagged $($tags -join ' and '), not pushed, not signed. Next, by the owner:
  1. docker push ghcr.io/cheetahrunout/cr-agent:$Version ; docker push ghcr.io/cheetahrunout/cr-agent:latest
  2. docker buildx imagetools inspect ghcr.io/cheetahrunout/cr-agent:$Version   -> its Digest must be $digest, and :latest the same
     (the containerd image store gives the digest the registry keeps; with the classic store the pushed digest differs:
      then write image.json again with: go run ./cmd/signtool image-record -version $Version -digest <pushed digest> -out $Out
      -cragent $progs\cragent -crengine $progs\crengine)
  3. sign it with the kept signing tool: signtool sign-image -dir $Out -prev <the last published image.json>   (or -first)
  4. signtool verify-image -dir $Out -digest $digest -cragent $progs\cragent -crengine $progs\crengine
  5. upload image.json and image.json.minisig to the GitHub release v$Version, and image.json on the hub's admin page.
"@
