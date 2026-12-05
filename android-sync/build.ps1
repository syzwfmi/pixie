# build.ps1 — сборка модуля KernelSU для Android-плеча синка vault.
#
# Что делает:
#   1. берёт rclone linux/arm64 нужной версии (из кэша или с downloads.rclone.org);
#   2. раскладывает staging ровно так, как его ждёт ksud;
#   3. пишет zip вручную через System.IO.Compression — с unix-правами в
#      ExternalAttributes, иначе после установки скрипты окажутся 0644 и
#      KernelSU их не выполнит;
#   4. проверяет, что module.prop в корне архива, bin/rclone — ELF arm64, а
#      скрипты исполняемые.
#
# Примеры:
#   .\android-sync\build.ps1
#   .\android-sync\build.ps1 -RcloneVersion v1.76.0 -SkipRclone
#   .\android-sync\build.ps1 -Out D:\com.pixie.sync.zip

#Requires -Version 5.1
[CmdletBinding()]
param(
    [string]$RcloneVersion = 'v1.76.0',
    [switch]$SkipRclone,
    [string]$Out,
    [switch]$KeepStage
)

$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$ProgressPreference = 'SilentlyContinue'
try { [Console]::OutputEncoding = [Text.Encoding]::UTF8 } catch {}

$here = Split-Path -Parent $MyInvocation.MyCommand.Path
$repo = Split-Path -Parent $here
$stage = Join-Path $here 'build\stage'
$cache = Join-Path $here 'build\.cache'

function Write-Step([string]$text) { Write-Host "== $text" -ForegroundColor Cyan }
function Write-Ok([string]$text) { Write-Host "   $text" -ForegroundColor Green }

# --- 1. метаданные модуля ---------------------------------------------------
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

# --- 2. staging -------------------------------------------------------------
if (Test-Path -LiteralPath $stage) { Remove-Item -LiteralPath $stage -Recurse -Force }
New-Item -ItemType Directory -Force -Path (Join-Path $stage 'bin'), (Join-Path $stage 'etc'), (Join-Path $stage 'scripts') | Out-Null

foreach ($f in 'module.prop', 'customize.sh', 'service.sh', 'uninstall.sh') {
    $src = Join-Path $here $f
    if (-not (Test-Path -LiteralPath $src)) { throw "нет файла модуля: $f" }
    Copy-Item -LiteralPath $src -Destination $stage
}
foreach ($f in 'watch.sh') {
    $src = Join-Path $here "scripts\$f"
    if (-not (Test-Path -LiteralPath $src)) { throw "нет scripts\$f" }
    Copy-Item -LiteralPath $src -Destination (Join-Path $stage 'scripts')
}
# etc копируется целиком (-Recurse): там zoneinfo/Europe/Moscow, без которой
# Go-лог rclone уезжает в UTC.
Copy-Item -LiteralPath (Join-Path $here 'etc') -Destination $stage -Recurse -Force

# --- 3. rclone --------------------------------------------------------------
# Тот же бинарь делает две работы: serve sftp для телефона и touch триггера.
$rcDst = Join-Path $stage 'bin\rclone'
$rcCached = Join-Path $cache "rclone-$RcloneVersion-linux-arm64"
if ($SkipRclone -and (Test-Path -LiteralPath $rcCached)) {
    Copy-Item -LiteralPath $rcCached -Destination $rcDst
    Write-Ok "rclone $RcloneVersion из кэша (-SkipRclone)"
} elseif (Test-Path -LiteralPath $rcCached) {
    Copy-Item -LiteralPath $rcCached -Destination $rcDst
    Write-Ok "rclone $RcloneVersion из кэша"
} elseif ($SkipRclone) {
    throw "нет кэша rclone $RcloneVersion ($rcCached); уберите -SkipRclone, чтобы скачать"
} else {
    New-Item -ItemType Directory -Force -Path $cache | Out-Null
    $asset = "rclone-$RcloneVersion-linux-arm64.zip"
    $url = "https://downloads.rclone.org/$RcloneVersion/$asset"
    $zipPath = Join-Path $cache $asset
    Write-Step "скачивание rclone $RcloneVersion (linux/arm64)"
    Invoke-WebRequest -Uri $url -OutFile $zipPath -TimeoutSec 600 -Headers @{ 'User-Agent' = 'pixie-build' }
    $unpack = Join-Path $cache 'unpack'
    if (Test-Path -LiteralPath $unpack) { Remove-Item -LiteralPath $unpack -Recurse -Force }
    New-Item -ItemType Directory -Force -Path $unpack | Out-Null
    Expand-Archive -LiteralPath $zipPath -DestinationPath $unpack -Force
    $bin = Get-ChildItem -LiteralPath $unpack -Recurse -Filter 'rclone' -File |
        Where-Object { $_.Directory.Name -like '*linux-arm64*' } | Select-Object -First 1
    if (-not $bin) { throw "в архиве $asset нет rclone" }
    Copy-Item -LiteralPath $bin.FullName -Destination $rcCached
    Copy-Item -LiteralPath $bin.FullName -Destination $rcDst
    Remove-Item -LiteralPath $zipPath -Force -ErrorAction SilentlyContinue
    Write-Ok ("rclone {0:N1} MB" -f ((Get-Item -LiteralPath $rcDst).Length / 1MB))
}

# --- 4. проверка бинаря -----------------------------------------------------
Write-Step 'проверка bin/rclone'
$head = [byte[]]::new(20)
$fs = [System.IO.File]::OpenRead($rcDst)
try { $n = $fs.Read($head, 0, 20) } finally { $fs.Close() }
if ($n -lt 20 -or $head[0] -ne 0x7F -or $head[1] -ne 0x45 -or $head[2] -ne 0x4C -or $head[3] -ne 0x46) {
    throw 'bin/rclone: не ELF'
}
if ($head[18] -ne 0xB7 -or $head[19] -ne 0x00) {
    throw "bin/rclone: не arm64 (e_machine=$($head[18])$($head[19]))"
}
Write-Ok 'bin/rclone: ELF arm64'

# --- 5. zip -----------------------------------------------------------------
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

# --- 6. проверка архива -----------------------------------------------------
Write-Step 'проверка архива'
$zipRead = [System.IO.Compression.ZipFile]::OpenRead($Out)
try {
    $names = $zipRead.Entries | ForEach-Object { $_.FullName }
    if ($names -notcontains 'module.prop') {
        throw "module.prop не в корне архива: $($names -join ', ')"
    }
    foreach ($need in 'customize.sh', 'service.sh', 'uninstall.sh',
                      'scripts/watch.sh', 'bin/rclone', 'etc/authorized_keys',
                      'etc/rclone.conf.template', 'etc/sync.conf.template',
                      'etc/zoneinfo/Europe/Moscow') {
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

# SHA256 без Get-FileHash: модуль Microsoft.PowerShell.Utility не автозагружается,
# если PSModulePath указывает на модули PowerShell 7 (см. android/build.ps1).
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
Write-Host 'Установка (adb не нужен, ssh на устройство есть):'
Write-Host ("  scp -P 8022 `"{0}`" android:/sdcard/Download/" -f (Split-Path -Leaf $Out))
Write-Host ("  ssh android `"su -c 'ksud module install /sdcard/Download/{0}'`"" -f (Split-Path -Leaf $Out))
Write-Host "  ssh android `"su -c 'sh /data/adb/modules/com.pixie.sync/service.sh'`"   # без ребута"

if (-not $KeepStage) {
    Remove-Item -LiteralPath $stage -Recurse -Force -ErrorAction SilentlyContinue
}