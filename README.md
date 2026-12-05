# pixie

Личный серверный стек на iPhone (rootless jailbreak, `/var/jb`): набор Go-сервисов под launchd, которые дают веб-заметки, панель управления и сетевые туннели. Всё работает на телефоне, внешний сервер не нужен.

**Что внутри**

- **vault** — Obsidian-совместимые заметки в браузере: дерево и вкладки, поиск, wiki-ссылки, подсветка и формулы, правка прямо в отрендеренном тексте, темы, корзина, гостевой доступ только на чтение.
- **panel** — веб-панель: состояние юнитов, логи, запуск и остановка, TOTP для опасных действий.
- **sshtun / warpp** — SOCKS5-туннели через SSH и WARP; **pxe** — DHCP/TFTP/HTTP для сетевой загрузки.
- **vault-sync-watch** — синхронизация заметок с Android-плечом.

Сборка: `go build ./...`. Деплой — скрипты в `deploy/` (см. `deploy/install.sh` и `build.ps1`), конфиги и секреты — в `~/.config/pixie`. Android-плечи — `android/README.md` и `android-sync/README.md`.

**Вендорные патчи**

`go mod tidy && go mod vendor` затирает правки в `vendor/`, без которых не собирается `internal/pxe/nfs.go` (`osfs.WithBoundOS()`). После каждого прогона запускайте `python patches/apply.py`; `python patches/apply.py --check` только проверяет, что патчи на месте.
