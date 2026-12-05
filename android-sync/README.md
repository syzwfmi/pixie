# pixie vault sync — модуль KernelSU для Android-плеча

Плечо синхронизации Obsidian vault на Android: отдаёт папку заметок телефону по
SFTP и говорит телефону «пора синкать». Самодостаточно — **Termux, OpenSSH и
sshd в системе не нужны**, всё делает один `rclone` из модуля.

```
KernelSU ── service.sh ──► scripts/watch.sh (root sh)
                              ├─ rclone serve sftp :8023   ← телефон читает как droid:
                              └─ rclone touch → iPhone:/var/mobile/pixie/run/sync.now
```

## Зачем модуль

Прежняя схема жила на трёх файлах вне модулей (`/data/adb/pixie-sync/watch.sh`,
`/data/adb/service.d/pixie-sync.sh`, ssh-клиент из Termux). Она падала ровно
так, как записано в handoff: **Termux-sshd не переживает выгрузку Termux и
ребут**, и droid-пара каждый прогон получала «droid недоступен — пропуск».
Плюс сам сторож был вне установщика: после чистой прошивки его пришлось бы
собирать руками по handoff.

Теперь:

| было | стало |
| --- | --- |
| Termux `sshd` на `:8022`, пользователь `u0_aXXX` | `rclone serve sftp` из модуля на `:8023`, пользователь `vault`, ключ телефона |
| триггер — `ssh` из Termux | триггер — `rclone touch` по SFTP, тем же бинарём |
| сторож — `find -newer` (не видит удалений) | отпечаток листинга (путь+размер+mtime) — видит и удаления, и переименования |
| три файла руками + `service.d` | один модуль, `ksud module install`, `uninstall.sh` |

## Что внутри

| файл | зачем |
| --- | --- |
| `module.prop` | id `com.pixie.sync`, версия |
| `customize.sh` | каталоги данных, права, шаблоны, миграция со старой раскладки |
| `service.sh` | late_start: права на ключи, снятие pid-файлов, `setsid sh scripts/watch.sh` |
| `scripts/watch.sh` | сторож: держит serve sftp и дёргает триггер |
| `uninstall.sh` | гасит процессы, удаляет `run/`, `log/`, `cache/`, оставляет ключи |
| `etc/authorized_keys` | публичный ключ телефона (не секрет) |
| `etc/rclone.conf.template` | remote `phone:` для триггера |
| `etc/sync.conf.template` | путь к vault, порт, кого пускать |
| `etc/zoneinfo/…` | TZif-файлы: у Go на Android нет своей tzdata, без них логи в UTC |
| `build.ps1` | качает rclone linux/arm64, пакует zip с unix-правами |

Данные — в `/data/adb/pixie-sync` (переживают обновление модуля):

```
sync_key            приватный ключ Android→iPhone (триггер)    0600
authorized_keys     публичный ключ телефона (доступ к serve)   0600
rclone.conf         remote phone: для триггера                 0600
sync.conf           VAULT / SERVE_PORT / SERVE_USER / TRIGGER  0600
.state              отпечаток листинга, который уже отправили
log/watch.log       что делал сторож
log/serve.log       кто подключался к SFTP
cache/serve-sftp/   host-ключи serve sftp (стабильны между ребутами)
```

## Принципы безопасности загрузки

Модуль **никак не участвует в ранних стадиях**: нет `post-fs-data.sh`, нет
монтирований в `/system`, нет zygisk, нет `sepolicy.rule`, `chcon` не делается.
Единственная точка входа — `service.sh` (late_start). Вся авария 02.12.2026
(бутлуп) оказалась давней гонкой сенсорного HAL этой ROM — модуль был удалён
и признан невиновным, но принцип «ничего до late_start» остаётся законом.

## Установка

```powershell
.\android-sync\build.ps1
scp -P 8022 dist\com.pixie.sync-1.0.0.zip android:/sdcard/Download/
ssh android "su -c 'ksud module install /sdcard/Download/com.pixie.sync-1.0.0.zip'"
ssh android "su -c 'sh /data/adb/modules/com.pixie.sync/service.sh'"   # без ребута
```

Ключи не в архиве: `sync_key` остаётся с прошлой раскладки. На чистом
устройстве его надо положить руками — .pub этого ключа уже есть в
`~mobile/.ssh/authorized_keys` на iPhone (там же, где остальные ключи меша).

## Сторона телефона

В `/var/mobile/pixie/etc/rclone.conf` пара `droid:` смотрит на этот сервер:

```ini
[droid]
type = sftp
host = 192.168.1.10
port = 8023
user = vault
key_file = /var/mobile/.ssh/sync_ed25519
shell_type = unix
md5sum_command = md5sum
sha1sum_command = sha1sum
```

`sync_ed25519.pub` телефона лежит в `$DATA/authorized_keys` (его кладёт
`customize.sh`). Хост-ключ serve sftp генерируется один раз в
`$DATA/cache/serve-sftp/` и живёт между ребутами, так что pinned `known_hosts`
на телефоне не протухнет. Путь внутри remote — **корень** (`droid:`, без
`/storage/...`): serve sftp отдаёт vault как корень, `cmd/vault-sync-watch`
учитывает это.

## Проверка

```sh
su -c 'pidof rclone; netstat -tln | grep 8023'
su -c 'tail -n 20 /data/adb/pixie-sync/log/watch.log'
su -c 'tail -n 20 /data/adb/pixie-sync/log/serve.log'
```

С телефона:

```sh
rclone --config /tmp/droid.conf lsd droid:          # список папок vault
rclone --config /tmp/droid.conf copyto /tmp/x.md droid:.probe.md
```

Цепочка целиком: правим заметку в Obsidian на Android → в `watch.log` через
~7 с `триггер: отправлен` → в `sync.log` на телефоне `droid: bisync ок` →
файл на iPhone и на PC.

## Частые случаи

- **`droid недоступен` на телефоне** — на Android `netstat -tln | grep 8023`.
  Нет порта → `su -c 'sh /data/adb/modules/com.pixie.sync/service.sh'`, затем
  `log/watch.log` и `log/serve.log`.
- **`триггер: ошибка`** — телефон не в сети или не пускает ключ. Проверка с
  Android: `rclone --config /data/adb/pixie-sync/rclone.conf lsd phone:`.
- **`serve: порт 8023 занят чужим процессом`** — кто-то занял порт; сторож не
  плодит второй листенер. `netstat -tlnp | grep 8023`, освободить.
- **Логи в UTC** — сторож выставляет `TZ=<путь к TZif из etc/zoneinfo>` только
  дочерним rclone (сам toybox-`date` путь понимать не умеет).
- **Логи выросли** — сторож ротирует `watch.log` на 256 КБ при старте и после
  каждой отправки.

## Удаление

`ksud module remove com.pixie.sync` — процессы гасятся, `run/`, `log/`,
`cache/` удаляются, ключи остаются (`/data/adb/pixie-sync/LEFTOVER.txt`).
Телефон после этого не сможет читать `droid:` — верните Termux-sshd remote.