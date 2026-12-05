# pixie для Android — модуль KernelSU

Порт iOS-связки pixie: **веб-панель + SOCKS5/HTTP-прокси + tg-ws**, без PXE.
Ставится как модуль KernelSU / ksu-next, данные лежат отдельно от кода и
переживают обновление модуля.

```
KernelSU ── service.sh ──► pixie-supervisor (root)
                              ├─ pixie-panel   :8081  (autostart)
                              ├─ pixie-proxy   :1081-1084
                              └─ tg-ws-proxy   :1080, 127.0.0.1:1443
```

## Что внутри

| файл | зачем |
| --- | --- |
| `module.prop` | id `com.pixie`, версия |
| `customize.sh` | установка: каталоги данных, права, шаблоны конфигов, секрет tg-ws, пароль панели |
| `post-fs-data.sh` | ранняя загрузка: права, снятие остатков прошлой сессии (`run/*`), ничего не запускает |
| `service.sh` | late_start: `setsid pixie-supervisor -autostart panel` |
| `uninstall.sh` | остановка процессов, удаление `run/` и `logs/`, `etc/` сохраняется |
| `etc/proxy.json.template` | конфиг туннелей; всё выключено, слушатели 1081-1084 |
| `etc/supervisor.json.template` | список детей супервизора (абсолютные пути модуля) |
| `webroot/index.html` | страница в менеджере KernelSU: открывает панель в iframe |
| `build.ps1` | сборка бинарей и упаковка zip |

## Установка

```powershell
.\android\build.ps1                  # dist\com.pixie-1.0.0.zip
adb push dist\com.pixie-1.0.0.zip /sdcard/Download/
adb shell su -c 'ksud module install /sdcard/Download/com.pixie-1.0.0.zip'
adb reboot
```

Без adb: скопировать zip на телефон и установить из менеджера KernelSU.
При установке на экран выводится логин/пароль панели (генерируется один раз).

После ребута поднимается **только панель**. `proxy` и `tg-ws` включаются
кнопкой в панели — чтобы после перезагрузки телефон не начинал сам куда-то
ходить.

## Доступ

| откуда | как |
| --- | --- |
| WebUI менеджера KernelSU | панель открывается внутри страницы модуля, без пароля |
| браузер на телефоне | `http://127.0.0.1:8081/panel/` — без пароля |
| другое устройство в LAN | `http://<ip>:8081/panel/` — логин/пароль (сессия 12 ч) |

Пароль требуется только для запросов **не с петли**: `127.0.0.1`/`::1`
считаются владельцем устройства (`-panel-local-trust`, включается вместе с
`-root`). Это компромисс: приложения на самом телефоне тоже могут достучаться
до панели по петле. Если это важно — запускать панель без `-root`
(тогда флаг по умолчанию выключен) или не держать сомнительные приложения.

Порты:

| порт | что |
| --- | --- |
| 8081 | панель |
| 1081 / 1082 | SOCKS5 ssh / WARP |
| 1083 / 1084 | HTTP(S) ssh / WARP |
| 1080 | SOCKS5 tg-ws (только адреса Telegram) |
| 127.0.0.1:1443 | MTProto-прокси tg-ws (ссылка `tg://proxy?...`) |

`allow` по умолчанию — только частные сети (`192.168.0.0/16`, `10/8`,
`172.16/12`): прокси торчит в LAN и не должен пускать интернет.

## Как это работает

- **Супервизор** (`cmd/pixie-supervisor`) — единственный долгожитель. Дети из
  `etc/supervisor.json`, у каждого своя группа процессов (`Setpgid`),
  `oom_score_adj=-1000`, лог в свой файл, backoff 1 с → 60 с (сбрасывается
  после 30 с стабильной работы). API по unix-сокету:
  `GET /status`, `POST /action {name,action}`.
- **Панель** не владеет процессами: `ServiceController` на Android — клиент
  супервизора, на iOS — прежний `launchctl`. Поэтому рестарт панели не рвёт
  туннели, и наоборот.
- **tg-ws** — готовая статическая musl-сборка
  [valnesfjord/tg-ws-proxy-rs](https://github.com/valnesfjord/tg-ws-proxy-rs)
  (v2.7.0). SOCKS5 отдаёт только адреса Telegram, без авторизации; MTProto
  слушает только петлю. Секрет — `etc/tgws/secret.hex`, поэтому ссылка `tg://`
  не меняется между перезапусками. Запускается с `--no-outbound-proxy`, иначе
  подхватил бы `HTTPS_PROXY` из окружения.

## Логи и отладка

```
/data/adb/pixie/logs/supervisor.log   старт/падения детей
/data/adb/pixie/logs/supervisor.out   stdout супервизора (паника до лога)
/data/adb/pixie/logs/pixie-panel.log
/data/adb/pixie/logs/pixie-proxy.log
/data/adb/pixie/logs/tg-ws.log
/data/adb/pixie/run/proxy.json        снимок состояния туннелей
```

```sh
su -c 'pidof pixie-supervisor pixie-panel pixie-proxy tg-ws-proxy'
su -c 'tail -n 50 /data/adb/pixie/logs/supervisor.log'
su -c 'dmesg | grep -i avc'          # отказы SELinux
su -c 'netstat -tln | grep -E ":(8081|1080|1081) "'
```

Частые случаи:

- **панель не открывается, процессы живы** — проверьте порт изнутри:
  `curl -s http://127.0.0.1:8081/healthz`. Если отвечает `ok`, дело в доступе
  снаружи (Wi-Fi-изоляция, firewall).
- **супервизор не стартует** — `supervisor.out`; чаще всего занят сокет
  (снимается `post-fs-data.sh` при загрузке) или нет прав на `bin/*`.
- **`avc: denied` на exec** — на проверенном устройстве (OnePlus 9, crDroid,
  KSU 3.3.0, Enforcing) не понадобилось: дети запускаются из `u:r:ksu:s0`.
  Если появится — `sepolicy.rule` с `allow ksu magisk_file file { read execute }`
  (права на файл выдаёт `customize.sh`).
- **tg-ws не поднимается** — `tg-ws.log`; проверить порт 1080 и что секрет
  читается (`ls -l /data/adb/pixie/etc/tgws/secret.hex`).
- **«создать аккаунт WARP» отдаёт 502** — смотреть `pixie-panel.log`. Обе
  типовые причины закрыты в коде: у Go на Android нет `/etc/resolv.conf` (имена
  резолвит `internal/netdns`) и нет системного бандла корней TLS, который он
  ищет в `/etc/ssl/certs` (пул собирает `internal/ca` из
  `/system/etc/security/cacerts`). Если сеть не пускает публичный DNS, задать
  свой: `PIXIE_DNS=192.168.1.1` — «адрес или адрес:порт, через запятую».

## Обновление и удаление

`update.json` нет — обновление вручную тем же `ksud module install`:
- `etc/proxy.json`, `etc/supervisor.json`, `etc/panel-auth.json`,
  `etc/tgws/secret.hex` **не перезаписываются** (customize.sh копирует шаблон
  только если файла нет);
- `bin/*` и скрипты заменяются на новые.

Удаление (`ksud module remove com.pixie` или менеджер) останавливает процессы и
удаляет `run/` и `logs/`, но **оставляет `etc/`** — там ssh-ключи и пароль
панели, их не восстановить. В `/data/adb/pixie/LEFTOVER.txt` записано, как
удалить всё:

```sh
su -c 'rm -rf /data/adb/pixie'
```

## Сборка

```powershell
.\android\build.ps1                          # go из PATH, иначе -Go <путь>
.\android\build.ps1 -Go C:\Go\bin\go.exe
.\android\build.ps1 -TgWsVersion v2.7.0      # другая версия tg-ws
.\android\build.ps1 -SkipTgWs                # взять tg-ws из кэша
```

Скрипт собирает `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 -mod=vendor` три бинаря,
достаёт (или качает в `android/build/.cache`) tg-ws, проверяет, что всё это ELF
arm64, и пишет zip в `dist/` с unix-правами в `ExternalAttributes` (иначе после
установки скрипты окажутся `0644` и не запустятся).

iOS-часть не затронута: `deploy/`, корневой `build.ps1`, `tswrap` и plist'ы не
участвуют в Android-сборке, а `GOOS=darwin GOARCH=arm64 go build ./...` и
`go vet` остаются зелёными (проверяется после каждой правки).

## Чего здесь нет

- **PXE** (`pixie-pxe`, DHCP/TFTP/NBD/NFS) — на Android не нужен, бинаря нет,
  карточка PXE из панели скрыта.
- **Заворота трафика самого телефона** — модуль отдаёт прокси наружу. Чтобы
  завернуть трафик приложений, нужен клиент (v2rayNG/SocksDroid) или iptables:
  это отдельная задача и отдельный риск.
- **`update.json`** — по договорённости обновление вручную.
- **inbound (VLESS+REALITY) и DDNS** — удалены из iOS-дерева 19.11.2026
  вместе с inbound/ACME и будут переделаны, поэтому `etc/inbound.json`,
  `etc/ddns.json` и `/panel/api/inbound` больше не существуют.

## Решения по HANDOFF §8

| вопрос | решение |
| --- | --- |
| устройство | OnePlus 9, Android 16 (crDroid), arm64-v8a, KSU 3.3.0, Enforcing |
| границы | только наружу: панель + SOCKS/HTTP для других устройств |
| tg-ws | готовая arm64/musl сборка `tg-ws-proxy-rs` v2.7.0, не порт на Go |
| автозапуск | только панель; `proxy` и `tg-ws` — кнопкой в панели |
| обновления | без `update.json`, вручную |
| id модуля | `com.pixie` |
