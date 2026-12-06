# restart-test.ps1 — один тестовый сервер vault на 127.0.0.1:18090.
#
#   & restart-test.ps1 [-NoBuild]
#
# 1) убивает все pixie-vault-test.exe и ждёт освобождения порта;
# 2) собирает cmd/pixie-vault в %TEMP%\opencode\pixie-vault-test.exe;
# 3) запускает с vault-test.json, пишет лог рядом;
# 4) проверяет /healthz и совпадение sha1 ассета на диске и в ответе сервера.
$ErrorActionPreference = 'Stop'
$repo = 'C:\Users\amn3sia\Documents\playground\pixie'
$tmp = Join-Path $env:TEMP 'opencode'
$exe = Join-Path $tmp 'pixie-vault-test.exe'
$cfg = Join-Path $tmp 'vault-test.json'
$log = Join-Path $tmp 'vault-test.log'
$url = 'http://127.0.0.1:18090'

if (-not $NoBuild) {
  Push-Location $repo
  try {
    go build -mod=vendor -o $exe ./cmd/pixie-vault
    if ($LASTEXITCODE -ne 0) { throw 'сборка упала' }
  } finally { Pop-Location }
}

Get-Process pixie-vault-test -ErrorAction SilentlyContinue | Stop-Process -Force
for ($i = 0; $i -lt 40; $i++) {
  $busy = Get-NetTCPConnection -LocalPort 18090 -State Listen -ErrorAction SilentlyContinue
  if (-not $busy) { break }
  Start-Sleep -Milliseconds 100
}
if (Get-NetTCPConnection -LocalPort 18090 -State Listen -ErrorAction SilentlyContinue) {
  throw 'порт 18090 занят чужим процессом'
}

Remove-Item $log -ErrorAction SilentlyContinue
$p = Start-Process -FilePath $exe -ArgumentList @('-config', $cfg, '-listen', '127.0.0.1:18090') `
  -RedirectStandardOutput $log -RedirectStandardError "$log.err" -PassThru -WindowStyle Hidden

$ok = $false
for ($i = 0; $i -lt 50; $i++) {
  Start-Sleep -Milliseconds 100
  try {
    $r = Invoke-WebRequest -Uri "$url/healthz" -UseBasicParsing -TimeoutSec 2
    if ($r.StatusCode -eq 200 -and $r.Content -match 'ok') { $ok = $true; break }
  } catch { }
}
if (-not $ok) {
  Write-Host 'СЕРВЕР НЕ ПОДНЯЛСЯ; лог:'
  Get-Content $log -ErrorAction SilentlyContinue | Select-Object -Last 20
  Get-Content "$log.err" -ErrorAction SilentlyContinue | Select-Object -Last 20
  throw 'healthz не ответил'
}

Write-Host ("сервер: pid {0}, {1}, healthz ok" -f $p.Id, $exe)

# Без логина /static закрыт 401 — пробуем войти, если есть учётка.
$session = New-Object Microsoft.PowerShell.Commands.WebRequestSession
try {
  $loginBody = @{ user = 'vault'; password = 'testpass'; next = '/' }
  Invoke-WebRequest -Uri "$url/login" -Method Post -WebSession $session -Body $loginBody `
    -Headers @{ 'Content-Type' = 'application/x-www-form-urlencoded' } -UseBasicParsing -ErrorAction Stop | Out-Null
} catch { Write-Host ("логин: " + $_.Exception.Message) }
function Get-Asset($rel) {
  return Invoke-WebRequest -Uri ("{0}/static/{1}?nocache={2}" -f $url, $rel, (Get-Random)) `
    -WebSession $session -UseBasicParsing -Headers @{ 'Accept-Encoding' = 'identity' } -TimeoutSec 10
}
function Check-Asset($rel) {
  $disk = Join-Path $repo ('internal/vault/assets/' + $rel)
  if (-not (Test-Path $disk)) { Write-Host ("нет файла: {0}" -f $rel); return }
  $a = (Get-FileHash $disk -Algorithm SHA1).Hash
  try {
    $raw = Get-Asset $rel
    $bytes = $raw.RawContentStream.ToArray()
    $sha = [System.Security.Cryptography.SHA1]::Create()
    $b = $sha.ComputeHash($bytes)
    $served = -join ($b | ForEach-Object { $_.ToString('x2') })
    $state = if ($served -eq $a) { 'совпадает' } else { 'РАЗНОЕ' }
    Write-Host ("{0}: диск {1} байт, сервер {2} байт, sha1 {3}" -f $rel, (Get-Item $disk).Length, $bytes.Length, $state)
  } catch {
    Write-Host ("{0}: сервер не отдал ({1})" -f $rel, $_.Exception.Message)
  }
}
Check-Asset 'vault.js'
Check-Asset 'cm-vault.js'
Check-Asset 'vaultkit.js'
