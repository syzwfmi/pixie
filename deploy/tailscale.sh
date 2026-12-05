#!/bin/sh
# tailscale.sh — управление userspace-tailscaled на телефоне.
#
#   sh /var/mobile/pixie/tailscale.sh status
#   sh /var/mobile/pixie/tailscale.sh login tskey-auth-…     # первый вход в tailnet
#   sh /var/mobile/pixie/tailscale.sh funnel                # vault, dav и ссылка портала
#   sh /var/mobile/pixie/tailscale.sh unfunnel              # снять публикацию
#
# Ключ можно не писать в командной строке (иначе он останется в истории sh):
# положите его в /var/mobile/pixie/etc/tailscale-authkey (chmod 600) и вызовите
# `login` без аргумента. tswrap к ключу отношения не имеет: он только поднимает
# jetsam-лимит и делает exec tailscaled.
#
# Funnel публикует ТОЛЬКО веб-vault (:8090) на /vault и WebDAV (:8091) на /dav,
# а также петлевой листенер текущей ссылки портала на его секретном пути
# (link_listen/link_path из etc/portal.json) — если он включён.
# Панель наружу не выставляется: она запускает юниты и даёт root-шелл, и раньше
# жила на том же origin (`/`), что и vault, — то есть XSS в заметке (S-5)
# дотягивался до панели. Теперь панель доступна только из tailnet/LAN и через
# SSH-туннель; её пароль всё равно обязателен, и скрипт отказывается публиковать
# что-либо, если панель открыта без пароля (порт 8081 слушает LAN).
#
# Смена link_path в etc/portal.json требует повторного запуска `funnel`: скрипт
# начинает с reset и пересобирает все пути, старый секретный путь умирает.
set -e

SOCK=/var/mobile/pixie/tailscale/tailscaled.sock
TS=/var/jb/usr/bin/tailscale
PANEL=http://127.0.0.1:8081
# Должен совпадать с -panel-path у pixie-panel (по умолчанию — этот путь).
PANEL_PATH=/panel/youthoughtitwasgone
VAULT=http://127.0.0.1:8090
DIR=/var/mobile/pixie/tailscale
# Куда можно положить ключ, чтобы не тащить его через историю шелла:
#   echo 'tskey-auth-…' > /var/mobile/pixie/etc/tailscale-authkey
#   chmod 600 /var/mobile/pixie/etc/tailscale-authkey
KEYFILE=/var/mobile/pixie/etc/tailscale-authkey

ts() { "$TS" --socket="$SOCK" "$@"; }

# Абсолютный путь к себе: скрипт запускают и из /var/mobile/pixie, и из копии.
SELF=$(cd "$(dirname "$0")" 2>/dev/null && pwd)/$(basename "$0")

# tailscaled пускает только root (или operator из `tailscale set --operator`):
# без этого login/funnel отвечают «Access denied: checkprefs access denied».
need_root() {
    [ "$(id -u)" = "0" ] && return 0
    echo "нужен root: tailscaled принимает только root/operator." >&2
    echo "  запустите: sudo sh $SELF $*" >&2
    echo "  (или один раз: sudo sh $SELF operator, чтобы разрешить текущего юзера)" >&2
    exit 1
}

dnsname() {
    ts status --json 2>/dev/null | sed -n 's/.*"DNSName": *"\([^"]*\)".*/\1/p' | head -1 | sed 's/\.$//'
}

# json_field — строковое значение поля из etc/portal.json. jq на телефоне нет,
# а файл пишет панель (json.MarshalIndent): одно поле на строку.
PORTAL_JSON=/var/mobile/pixie/etc/portal.json
json_field() {
    [ -f "$PORTAL_JSON" ] || return 0
    sed -n 's/.*"'"$1"'":[[:space:]]*"\([^"]*\)".*/\1/p' "$PORTAL_JSON" | head -1
}

# clean_key убирает CR/пробелы/переводы строк: ключ копируют из браузера и из
# Windows-терминала, а \r в конце даёт «invalid key», хотя ключ верный.
clean_key() { printf '%s' "$1" | tr -d '\r\n\t '; }

need_daemon() {
    if [ ! -S "$SOCK" ]; then
        echo "нет $SOCK — юнит com.pixie.tailscaled не запущен?" >&2
        echo "  launchctl print system/com.pixie.tailscaled" >&2
        echo "  tail -n 20 /var/mobile/pixie/logs/tailscaled.err" >&2
        exit 1
    fi
}

case "${1:-status}" in
status)
    need_daemon
    ts status || true
    echo "-- serve/funnel:"
    ts serve status || true
    ;;

login)
    need_daemon
    need_root login
    key="$2"
    # Три источника, по убыванию: аргумент, переменная окружения, файл.
    if [ -z "$key" ] && [ -n "${TS_AUTHKEY:-}" ]; then
        key="$TS_AUTHKEY"
        echo "ключ: из TS_AUTHKEY"
    fi
    if [ -z "$key" ] && [ -f "$KEYFILE" ]; then
        key=$(cat "$KEYFILE" 2>/dev/null)
        echo "ключ: из $KEYFILE"
    fi
    case "$key" in
        file:*) key=$(cat "${key#file:}" 2>/dev/null) ;;
    esac
    key=$(clean_key "$key")
    if [ -z "$key" ]; then
        echo "usage: $0 login [auth-key]" >&2
        echo "" >&2
        echo "ключ берётся отсюда (по порядку):" >&2
        echo "  1) аргумент:  sh $0 login tskey-auth-…" >&2
        echo "  2) переменная: TS_AUTHKEY=tskey-auth-… sh $0 login" >&2
        echo "  3) файл:      $KEYFILE" >&2
        echo "" >&2
        echo "ключ создаётся тут: https://login.tailscale.com/admin/settings/keys" >&2
        echo "  Reusable — по желанию, Ephemeral — НЕ включать, Pre-approved — удобно." >&2
        exit 2
    fi
    case "$key" in
        tskey-*) ;;
        *)
            echo "ВНИМАНИЕ: ключ не начинается с tskey- (${#key} символов)." >&2
            echo "  Если это node key (начинается с 'nodekey:') — он не подойдёт." >&2
            ;;
    esac
    echo "логин: ${key%????????}… (${#key} символов, хвост скрыт)"
    # userspace-networking: своего netfilter нет, DNS iOS не трогаем —
    # MagicDNS остаётся внутри netstack.
    # Флага --netfilter-mode здесь быть не может: он есть только в Linux-сборке
    # tailscale, а на darwin `up` падает на разборе аргументов и печатает usage.
    if ! ts up --auth-key="$key" --hostname=pixie --accept-dns=false; then
        echo "" >&2
        echo "up не удался. Частые причины:" >&2
        echo "  - ключ истёк/удалён/уже использован (Reusable не включён)" >&2
        echo "  - время на телефоне сильно врёт (TLS к controlplane)" >&2
        echo "  - login.tailscale.com:443 не открывается с этого Wi-Fi" >&2
        echo "  проверить связь: curl -sI https://login.tailscale.com | head -1" >&2
        exit 1
    fi
    # Auth-key нужен только на время регистрации: дальше узел живёт своим node
    # key в tailscaled.state. Файл удаляем, чтобы его утечка не позволяла заново
    # зарегистрировать ноду (S-10); при повторном login ключ передаётся заново.
    if [ -f "$KEYFILE" ]; then
        rm -f "$KEYFILE"
        echo "auth-key удалён: $KEYFILE (node key остался в tailscaled.state)"
    fi
    ts status
    echo "-- адреса узла:"
    ts ip -4 2>/dev/null || true
    ts ip -6 2>/dev/null || true
    ;;

funnel)
    need_daemon
    need_root funnel
    # Панель наружу не публикуем (см. шапку), но проверяем, что она закрыта
    # паролем: порт 8081 виден в LAN, и открытая панель — это root-шелл соседям.
    # 401 = пароль включён или панель закрыта (fail closed), 200 = открыта.
    # Спрашиваем секретный путь: на /panel/api/auth теперь заглушка (200).
    code=$(curl -s -m 3 -o /dev/null -w '%{http_code}' "$PANEL$PANEL_PATH/api/auth" || echo 000)
    if [ "$code" = "200" ]; then
        echo "ОТКАЗ: панель на $PANEL без пароля." >&2
        echo "  включите: панель → Безопасность, или" >&2
        echo "  echo 'admin:пароль' | /var/jb/usr/bin/pixie-panel -panel-auth-setup" >&2
        exit 1
    fi
    if [ "$code" != "401" ]; then
        echo "ОТКАЗ: панель на $PANEL не отвечает (HTTP $code)." >&2
        echo "  порт 8081 поднят? launchctl print system/com.pixie.panel | grep -A2 state" >&2
        exit 1
    fi

    # reset убирает старые пути, включая прежний «/ → панель» и xray /ws //h2.
    ts funnel reset || exit 1
    published=0
    # vault не обязателен: если он не запущен, публикуем хотя бы DAV и
    # предупреждаем — иначе один упавший юнит прячет всё остальное.
    vcode=$(curl -s -m 3 -o /dev/null -w '%{http_code}' "$VAULT/healthz" || echo 000)
    if [ "$vcode" = "200" ]; then
        ts funnel --bg --https=443 --set-path=/vault "$VAULT" && echo "vault: /vault -> $VAULT"
        published=1
    else
        echo "vault не отвечает (HTTP $vcode) — /vault не публикую" >&2
        echo "  запустить: launchctl kickstart -k system/com.pixie.vault" >&2
    fi
    # WebDAV для Obsidian: отдельный слушатель того же процесса на петле.
    # Отвечает 401 без пароля — значит, включён и защищён.
    dcode=$(curl -s -m 3 -o /dev/null -w '%{http_code}' -X PROPFIND -H 'Depth: 0' \
        http://127.0.0.1:8091/ || echo 000)
    if [ "$dcode" = "401" ] || [ "$dcode" = "207" ]; then
        ts funnel --bg --https=443 --set-path=/dav http://127.0.0.1:8091 && echo "dav: /dav -> 127.0.0.1:8091"
        published=1
    else
        echo "WebDAV не отвечает (HTTP $dcode) — /dav не публикую" >&2
        echo "  включить: \"dav\": {\"enabled\": true} в /var/mobile/pixie/etc/vault.json" >&2
    fi
    # Заглушка на всё остальное: у панели отдельный петлевой листенер только
    # с глазом. Сама панель наружу не публикуется — её секретный путь снаружи
    # тоже попадёт в этот листенер и получит заглушку.
    gcode=$(curl -s -m 3 -o /dev/null -w '%{http_code}' http://127.0.0.1:8082/ || echo 000)
    if [ "$gcode" = "200" ]; then
        ts funnel --bg --https=443 --set-path=/ http://127.0.0.1:8082 && echo "заглушка: / -> 127.0.0.1:8082"
        published=1
    else
        echo "заглушка не отвечает (HTTP $gcode) — / не публикую" >&2
        echo "  панель должна слушать 127.0.0.1:8082 (-decoy-listen)" >&2
    fi
    # Листенер текущей ссылки портала: отдельный петлевой HTTP-сервер, наружу
    # уходит только его секретный путь. Пустые поля — функция выключена.
    LINK_LISTEN=$(json_field link_listen)
    LINK_PATH=$(json_field link_path)
    LINK_PATH_PUB=""
    if [ -n "$LINK_LISTEN" ] && [ -n "$LINK_PATH" ]; then
        lcode=$(curl -s -m 3 -o /dev/null -w '%{http_code}' "http://$LINK_LISTEN/" || echo 000)
        if [ "$lcode" = "200" ] || [ "$lcode" = "503" ]; then
            ts funnel --bg --https=443 --set-path="$LINK_PATH" "http://$LINK_LISTEN" \
                && echo "ссылка: $LINK_PATH -> $LINK_LISTEN"
            LINK_PATH_PUB=$LINK_PATH
            published=1
        else
            echo "листенер ссылки не отвечает (HTTP $lcode) — $LINK_PATH не публикую" >&2
            echo "  включить: link_listen/link_path в /var/mobile/pixie/etc/portal.json" >&2
        fi
    fi
    if [ "$published" = "0" ]; then
        echo "ничего не опубликовано: и vault, и WebDAV не отвечают" >&2
        exit 1
    fi
    echo "== публикация:"
    ts serve status
    name=$(dnsname)
    [ -n "$name" ] && echo "URL: https://$name/vault/ (заметки), https://$name/dav/ (Obsidian)"
    [ -n "$name" ] && [ -n "$LINK_PATH_PUB" ] && echo "текущая ссылка туннеля: https://$name$LINK_PATH_PUB"
    echo "панель наружу не публикуется: https://$name$PANEL_PATH/ снаружи — заглушка;"
    echo "доступ: из tailnet/LAN http://<lan-ip>:8081$PANEL_PATH/."
    echo "(если выше ошибка про funnel — включите Funnel для узла:"
    echo " https://login.tailscale.com/admin/acls → nodeAttrs: funnel)"
    ;;

cert)
    need_daemon
    need_root cert
    name=$(dnsname)
    if [ -z "$name" ]; then
        echo "узел не залогинен: сначала sh $SELF login" >&2
        exit 1
    fi
    # ACME dns-01 у Tailscale идёт через controlplane, и первая попытка бывает
    # по порту 80, который режут мобильные провайдеры. Повтор уже по 443 —
    # сертификат выпускается, после чего Funnel начинает отвечать.
    cd "$DIR" || exit 1
    ts cert "$name" || exit 1
    ts serve status || true
    ;;

operator)
    need_daemon
    need_root operator
    ts set --operator="${2:-mobile}"
    echo "готово: $TS без sudo сможет управлять tailscaled"
    ;;

unfunnel)
    need_daemon
    need_root unfunnel
    ts funnel --https=443 off || true
    ts serve status || true
    ;;

*)
    echo "usage: $0 {status|login [auth-key]|cert|funnel|unfunnel|operator [user]}" >&2
    echo "  ключ: аргумент, \$TS_AUTHKEY или /var/mobile/pixie/etc/tailscale-authkey" >&2
    echo "  login/funnel/cert требуют root: sudo sh $SELF login" >&2
    exit 2
    ;;
esac
