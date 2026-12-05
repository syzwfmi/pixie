# build.ps1 — сборка Android-модуля KernelSU для pixie.
#
# Что делает:
#   1. собирает три статических linux/arm64 бинаря (Go, CGO off, -mod=vendor);
#   2. достаёт из кэша (или качает) готовый tg-ws-proxy-rs нужной версии;
#   3. раскладывает staging-каталог ровно так, как его ждёт ksud;
#   4. пишет zip вручную через System.IO.Compression — с unix-правами в
#      ExternalAttributes, иначе после установки скрипты и бинари окажутся 0644
#      и KernelSU не сможет их выполнить;
#   5. проверяет, что module.prop лежит в корне архива, а bin/* — ELF arm64.
#
# Примеры:
#   .\android\build.ps1
#   .\android\build.ps1 -Go C:\Go\bin\go.exe -Out D:\com.pixie.zip
#   .\android\build.ps1 -TgWsVersion v2.7.0 -SkipTgWs     # без перекачки
#
# iOS-часть (build.ps1 в корне, deploy/, plists) этот скрипт не трогает.

[CmdletBinding()]
param(
    [string]$Go,
    [string]$TgWsVersion = 'v2.7.0',
    [switch]$SkipTgWs,
    [string]$Out,
    [switch]$KeepStage
)

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$ProgressPreference = 'SilentlyContinue'

$here = Split-Path -Parent $MyInvocation.MyCommand.Path
$repo = Split-Path -Parent $here
$stage = Join-Path $here 'build\stage'
$cache = Join-Path $here 'build\.cache'

function Write-Step([string]$text) { Write-Host "== $text" -ForegroundColor Cyan }
function Write-Ok([string]$text) { Write-Host "   $text" -ForegroundColor Green }

# --- 1. go ------------------------------------------------------------------
if (-not $Go) {
    $cmd = Get-Command go.exe -ErrorAction SilentlyContinue
    if (-not $cmd) { $cmd = Get-Command go -ErrorAction SilentlyContinue }
    if ($cmd) {
        $Go = $cmd.Source
    } else {
        # На этой машине go лежит не в PATH, а в распакованном архиве.
        $cands = @(
            (Join-Path $env:TEMP 'opencode\goroot\go\bin\go.exe'),
            'C:\Program Files\Go\bin\go.exe',
            (Join-Path $env:LOCALAPPDATA 'Programs\Go\bin\go.exe'),
            (Join-Path $env:USERPROFILE 'scoop\apps\go\current\bin\go.exe')
        )
        foreach ($p in $cands) {
            if (Test-Path -LiteralPath $p) { $Go = $p; break }
        }
    }
}
if (-not $Go -or -not (Test-Path -LiteralPath $Go)) {
    throw 'не нашёл go: передайте -Go C:\path\to\go.exe'
}
Write-Step "go: $Go ($(& $Go version))"

# --- 2. метаданные модуля ---------------------------------------------------
$propPath = Join-Path $here 'module.prop'
if (-not (Test-Path -LiteralPath $propPath)) { throw "нет $propPath" }
$prop = @{}
foreach ($line in Get-Content -LiteralPath $propPath) {
    if ($line -match '^\s*([A-Za-z0-9_.]+)\s*=\s*(.*?)\s*$') { $prop[$Matches[1]] = $Matches[2] }
}
foreach ($key in 'id', 'version', 'versionCode') {
    if (-not $prop.ContainsKey($key)) { throw "module.prop: нет $key" }
}
if (-not $Out) {
    $Out = Join-Path $repo ("dist\{0}-{1}.zip" -f $prop['id'], $prop['version'])
}
Write-Step "модуль $($prop['id']) $($prop['version']) ($($prop['versionCode'])) → $Out"

# --- 3. staging -------------------------------------------------------------
if (Test-Path -LiteralPath $stage) { Remove-Item -LiteralPath $stage -Recurse -Force }
New-Item -ItemType Directory -Force -Path (Join-Path $stage 'bin'), (Join-Path $stage 'etc') | Out-Null

$files = @('module.prop', 'customize.sh', 'post-fs-data.sh', 'service.sh', 'uninstall.sh')
foreach ($f in $files) {
    $src = Join-Path $here $f
    if (-not (Test-Path -LiteralPath $src)) { throw "нет файла модуля: $f" }
    Copy-Item -LiteralPath $src -Destination $stage
}
Copy-Item -LiteralPath (Join-Path $here 'etc\proxy.json.template'), (Join-Path $here 'etc\supervisor.json.template') -Destination (Join-Path $stage 'etc')
if (Test-Path -LiteralPath (Join-Path $here 'webroot')) {
    Copy-Item -LiteralPath (Join-Path $here 'webroot') -Destination $stage -Recurse
}

# --- 4. Go-бинари -----------------------------------------------------------
Write-Step 'сборка go-бинарей (linux/arm64, CGO off)'
$env:GOOS = 'linux'
$env:GOARCH = 'arm64'
$env:CGO_ENABLED = '0'
$env:GOFLAGS = '-mod=vendor'
# go ищет go.mod от текущего каталога, а не от аргумента, поэтому сборка идёт
# из корня репозитория (иначе «go.mod file not found»).
Push-Location $repo
try {
    foreach ($cmd in 'pixie-supervisor', 'pixie-panel', 'pixie-proxy') {
        $outBin = Join-Path $stage "bin\$cmd"
        & $Go build -trimpath -ldflags '-s -w' -o $outBin "./cmd/$cmd"
        if ($LASTEXITCODE -ne 0) { throw "go build ${cmd}: код $LASTEXITCODE" }
        Write-Ok ("{0}  {1:N1} MB" -f $cmd, ((Get-Item -LiteralPath $outBin).Length / 1MB))
    }
} finally {
    Pop-Location
}

# --- 5. tg-ws-proxy ---------------------------------------------------------
# Готовая статическая musl-сборка (valnesfjord/tg-ws-proxy-rs): портировать
# SOCKS5→WSS на Go — отдельная задача, а релиз работает на Android как есть.
$tgDst = Join-Path $stage 'bin\tg-ws-proxy'
if ($SkipTgWs -and (Test-Path -LiteralPath (Join-Path $cache 'tg-ws-proxy'))) {
    Copy-Item -LiteralPath (Join-Path $cache 'tg-ws-proxy') -Destination $tgDst
    Write-Ok 'tg-ws-proxy из кэша (-SkipTgWs)'
} else {
    $cached = Join-Path $cache "tg-ws-proxy-$TgWsVersion"
    if (Test-Path -LiteralPath $cached) {
        Copy-Item -LiteralPath $cached -Destination $tgDst
        Write-Ok "tg-ws-proxy $TgWsVersion из кэша"
    } elseif ($SkipTgWs) {
        # -SkipTgWs значит «сети нет»: качать при нём — значит падать с таймаутом
        # вместо понятной причины.
        throw "нет кэша tg-ws $TgWsVersion ($cached); уберите -SkipTgWs, чтобы скачать"
    } else {
        New-Item -ItemType Directory -Force -Path $cache | Out-Null
        $asset = 'tg-ws-proxy-aarch64-unknown-linux-musl.tar.gz'
        $url = "https://github.com/valnesfjord/tg-ws-proxy-rs/releases/download/$TgWsVersion/$asset"
        $tgz = Join-Path $cache $asset
        Write-Step "скачивание tg-ws-proxy $TgWsVersion"
        Invoke-WebRequest -Uri $url -OutFile $tgz -TimeoutSec 180 -Headers @{ 'User-Agent' = 'pixie-build' }
        $unpack = Join-Path $cache 'unpack'
        if (Test-Path -LiteralPath $unpack) { Remove-Item -LiteralPath $unpack -Recurse -Force }
        New-Item -ItemType Directory -Force -Path $unpack | Out-Null
        & tar -xzf $tgz -C $unpack
        if ($LASTEXITCODE -ne 0) { throw "tar: код $LASTEXITCODE" }
        $bin = Join-Path $unpack 'tg-ws-proxy'
        if (-not (Test-Path -LiteralPath $bin)) { throw "в архиве нет tg-ws-proxy" }
        Copy-Item -LiteralPath $bin -Destination $cached
        Copy-Item -LiteralPath $bin -Destination $tgDst
        Write-Ok ("tg-ws-proxy {0:N1} MB" -f ((Get-Item -LiteralPath $tgDst).Length / 1MB))
    }
}

# --- 6. проверки перед упаковкой -------------------------------------------
Write-Step 'проверка бинарей'
foreach ($bin in Get-ChildItem -LiteralPath (Join-Path $stage 'bin') -File) {
    $head = [byte[]]::new(20)
    $fs = [System.IO.File]::OpenRead($bin.FullName)
    try { $n = $fs.Read($head, 0, 20) } finally { $fs.Close() }
    if ($n -lt 20 -or $head[0] -ne 0x7F -or $head[1] -ne 0x45 -or $head[2] -ne 0x4C -or $head[3] -ne 0x46) {
        throw "$($bin.Name): не ELF"
    }
    # e_machine: 0xB7 = AArch64 (байты 18-19, little-endian).
    if ($head[18] -ne 0xB7 -or $head[19] -ne 0x00) {
        throw "$($bin.Name): не arm64 (e_machine=$($head[18])$($head[19]))"
    }
    Write-Ok "$($bin.Name): ELF arm64"
}

# --- 7. zip -----------------------------------------------------------------
$outDir = Split-Path -Parent $Out
if ($outDir -and -not (Test-Path -LiteralPath $outDir)) {
    New-Item -ItemType Directory -Force -Path $outDir | Out-Null
}
if (Test-Path -LiteralPath $Out) { Remove-Item -LiteralPath $Out -Force }

Write-Step "упаковка $Out"
Add-Type -AssemblyName System.IO.Compression
Add-Type -AssemblyName System.IO.Compression.FileSystem

$modeExe = [Convert]::ToInt32('100755', 8)
$modeFile = [Convert]::ToInt32('100644', 8)

$zipStream = [System.IO.File]::Open($Out, [System.IO.FileMode]::CreateNew)
try {
    $zip = New-Object System.IO.Compression.ZipArchive($zipStream, [System.IO.Compression.ZipArchiveMode]::Create, $true)
    try {
        foreach ($f in Get-ChildItem -LiteralPath $stage -Recurse -File | Sort-Object FullName) {
            $rel = $f.FullName.Substring($stage.Length + 1).Replace('\', '/')
            $unix = $modeFile
            if ($rel -like 'bin/*' -or $rel -like '*.sh') { $unix = $modeExe }
            $entry = $zip.CreateEntry($rel, [System.IO.Compression.CompressionLevel]::Optimal)
            $entry.ExternalAttributes = $unix -shl 16
            $entry.LastWriteTime = [DateTimeOffset]$f.LastWriteTime
            $dst = $entry.Open()
            $src = [System.IO.File]::OpenRead($f.FullName)
            try { $src.CopyTo($dst) } finally { $src.Close(); $dst.Close() }
        }
    } finally { $zip.Dispose() }
} finally { $zipStream.Dispose() }

# --- 8. проверка архива -----------------------------------------------------
Write-Step 'проверка архива'
$zipRead = [System.IO.Compression.ZipFile]::OpenRead($Out)
try {
    $names = $zipRead.Entries | ForEach-Object { $_.FullName }
    if ($names -notcontains 'module.prop') {
        throw "module.prop не в корне архива: $($names -join ', ')"
    }
    foreach ($need in 'customize.sh', 'post-fs-data.sh', 'service.sh', 'uninstall.sh', 'bin/pixie-supervisor', 'bin/pixie-panel', 'bin/pixie-proxy', 'bin/tg-ws-proxy') {
        if ($names -notcontains $need) { throw "в архиве нет $need" }
    }
    foreach ($e in $zipRead.Entries) {
        if ($e.FullName -like 'bin/*' -or $e.FullName -like '*.sh') {
            $perm = ($e.ExternalAttributes -shr 16) -band 0x1FF
            if (($perm -band 0x49) -ne 0x49) {
                throw "$($e.FullName): права $([Convert]::ToString($perm, 8)) — не исполняемый"
            }
        }
    }
    Write-Ok ("файлов: {0}" -f $zipRead.Entries.Count)
} finally { $zipRead.Dispose() }

# SHA256 без Get-FileHash: он приходит из модуля Microsoft.PowerShell.Utility,
# а тот не автозагружается, если PSModulePath указывает на модули PowerShell 7
# (частый случай, когда скрипт запускают из чужой сессии). Сборка из-за этого
# падала уже после упаковки — на последнем шаге.
function Get-Sha256([string] $Path) {
    $sha = [System.Security.Cryptography.SHA256]::Create()
    try {
        $fs = [System.IO.File]::OpenRead($Path)
        try {
            return ([BitConverter]::ToString($sha.ComputeHash($fs)) -replace '-', '').ToLower()
        } finally { $fs.Dispose() }
    } finally { $sha.Dispose() }
}

$hash = Get-Sha256 $Out
$size = (Get-Item -LiteralPath $Out).Length
Write-Host ''
Write-Host 'СБОРКА УСПЕШНА' -ForegroundColor Green
Write-Host ("  zip:    {0}" -f $Out)
Write-Host ("  размер: {0:N1} MB" -f ($size / 1MB))
Write-Host ("  sha256: {0}" -f $hash)
Write-Host ''
Write-Host 'Установка:'
Write-Host ("  adb push `"{0}`" /sdcard/Download/" -f (Split-Path -Leaf $Out))
Write-Host ("  adb shell su -c 'ksud module install /sdcard/Download/{0}'" -f (Split-Path -Leaf $Out))
Write-Host "  adb reboot"

if (-not $KeepStage) {
    Remove-Item -LiteralPath $stage -Recurse -Force -ErrorAction SilentlyContinue
}
