# Builds pixie for the iPhone: darwin/arm64, patched to platform iOS, signed on
# the device by deploy/install.sh. Run from this directory.
#
#   .\build.ps1          build only
#   .\build.ps1 -Deploy  build, upload to <IP-телефона>, sign, install, restart
#
# Четыре бинарника — четыре процесса:
#   pixie-panel  панель :8081, единственный юнит с RunAtLoad=true
#   pixie-pxe    PXE-стек :80/67/69/4011/NBD/NFS
#   pixie-sshtun SSH-туннель 1081/1083, конфиг etc/sshtun.json
#   pixie-warpp  WARP 1082/1084, конфиг etc/warpp.json (отдельный процесс:
#                его рестарт не рвёт SSH-туннель пользователя)
# pixie-proxy остаётся только для Android (оба выхода в одном процессе).
# tg-ws отдельным бинарником не собирается: com.pixie.tgwsproxy запускает
# свой python-скрипт, здесь только его plist.

param([switch]$Deploy)

$ErrorActionPreference = "Stop"
# Бандл в %TEMP%\opencode\goroot иногда чистится системой (пропадает stdlib,
# сборка падает на «package unsafe is not in std»). Тогда берём системный Go:
# версия та же, что и в бандле.
$go = "$env:TEMP\opencode\goroot\go\bin\go.exe"
if (-not (Test-Path "$env:TEMP\opencode\goroot\go\src\unsafe\unsafe.go")) {
    $go = "C:\Program Files\Go\bin\go.exe"
}
if (-not (Test-Path $go)) { throw "Go not found" }
$py = "$env:TEMP\opencode\sshvenv\Scripts\python.exe"
if (-not (Test-Path $py)) {
    $py = (Get-Command python -ErrorAction SilentlyContinue).Source
}
if (-not $py) { throw "python not found" }
$rc = "$env:TEMP\opencode\rc.py"
$iosify = "$env:TEMP\opencode\iosify.py"

$env:GOOS = "darwin"
$env:GOARCH = "arm64"
$env:CGO_ENABLED = "0"

# имя цели -> имя файла
$bins = [ordered]@{
    "pixie-panel"   = "pixie-panel.darwin-arm64"
    "pixie-pxe"     = "pixie-pxe.darwin-arm64"
    "pixie-sshtun"  = "pixie-sshtun.darwin-arm64"
    "pixie-warpp"   = "pixie-warpp.darwin-arm64"
    "pixie-vault"   = "pixie-vault.darwin-arm64"
    "pixie-proxy"   = "pixie-proxy.darwin-arm64"
    # не юнит, а консольная утилита: регистрация WARP-аккаунта с телефона
    # (кнопка в панели делает то же через свой код).
    "pixie-register" = "pixie-register.darwin-arm64"
}

foreach ($cmd in $bins.Keys) {
    $out = $bins[$cmd]
    Remove-Item $out -ErrorAction SilentlyContinue
    & $go build -trimpath -ldflags "-s -w" -mod=vendor -o $out ".\cmd\$cmd"
    if ($LASTEXITCODE -ne 0) { throw "go build $cmd failed" }
    & $py $iosify $out
    if ($LASTEXITCODE -ne 0) { throw "iosify $cmd failed" }
    Write-Host "built $out ($((Get-Item $out).Length) bytes)"
}

# tswrap — обёртка для tailscaled: поднимает jetsam-лимит и делает exec.
$tw = "tswrap.darwin-arm64"
Remove-Item $tw -ErrorAction SilentlyContinue
& $go build -trimpath -ldflags "-s -w" -mod=vendor -o $tw .\cmd\tswrap
if ($LASTEXITCODE -ne 0) { throw "go build tswrap failed" }
& $py $iosify $tw
if ($LASTEXITCODE -ne 0) { throw "iosify tswrap failed" }
Write-Host "built $tw ($((Get-Item $tw).Length) bytes)"

if ($Deploy) {
    # Бинарники кладём в /tmp: install.sh сам разложит их по местам.
    # Замена на телефоне — только rm + cp (новый inode), иначе Killed: 9.
    foreach ($cmd in $bins.Keys) {
        & $py $rc put (Resolve-Path $bins[$cmd]) "/tmp/$cmd.new"
        if ($LASTEXITCODE -ne 0) { throw "upload $cmd failed" }
    }
    # plist'ы юнитов.
    foreach ($name in "panel", "pxe", "sshtun", "warpp", "tgwsproxy", "vault") {
        & $py $rc put (Resolve-Path ".\deploy\com.pixie.$name.plist") "/tmp/com.pixie.$name.plist"
        if ($LASTEXITCODE -ne 0) { throw "upload $name plist failed" }
    }

    # Tailscale (userspace netstack) — если собран: tsbuild\tailscaled.exe,
    # tswrap рядом. Без них install.sh просто не тронет tailscale-блок.
    $tsbin = "$env:TEMP\opencode\tsbuild"
    if (Test-Path "$tsbin\tailscaled.exe") {
        & $py $iosify "$tsbin\tailscaled.exe"
        if ($LASTEXITCODE -ne 0) { throw "iosify tailscaled failed" }
        & $py $iosify "$tsbin\tailscale.exe"
        if ($LASTEXITCODE -ne 0) { throw "iosify tailscale failed" }
        & $py $rc put (Join-Path $tsbin "tailscaled.exe") /tmp/tailscaled.new
        if ($LASTEXITCODE -ne 0) { throw "upload tailscaled failed" }
        & $py $rc put (Join-Path $tsbin "tailscale.exe") /tmp/tailscale.new
        if ($LASTEXITCODE -ne 0) { throw "upload tailscale cli failed" }
        & $py $rc put (Resolve-Path $tw) /tmp/tswrap.new
        if ($LASTEXITCODE -ne 0) { throw "upload tswrap failed" }
        & $py $rc put (Resolve-Path .\deploy\com.pixie.tailscaled.plist) /tmp/com.pixie.tailscaled.plist
        if ($LASTEXITCODE -ne 0) { throw "upload tailscaled plist failed" }
        & $py $rc put (Resolve-Path .\deploy\tailscale.sh) /tmp/tailscale.sh
        if ($LASTEXITCODE -ne 0) { throw "upload tailscale.sh failed" }
    } else {
        Write-Host "tailscaled not built ($tsbin) - tailscale unit skipped"
    }

    $env:RSUDO = "1"
    & $py $rc script (Resolve-Path .\deploy\install.sh)
    if ($LASTEXITCODE -ne 0) { throw "install failed" }
}
