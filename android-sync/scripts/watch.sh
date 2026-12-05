#!/system/bin/sh
# watch.sh — Android-плечо синка vault: SFTP-сервер для телефона + триггер.
#
# Зачем свой сервер: Termux-sshd не переживает выгрузку Termux и ребут, поэтому
# droid-пара регулярно отваливалась («droid недоступен — пропуск»). Модуль сам
# поднимает `rclone serve sftp` (он умеет и SFTP, и md5sum/sha1sum/df), а
# телефон читает его как remote droid: — без Termux, без OpenSSH и без ключей
# в чужом домашнем каталоге.
#
# Второй долг — сказать телефону «пора синкать». ssh-клиента на Android больше
# нет, поэтому триггер делается тем же rclone: `touch` файла
# /var/mobile/pixie/run/sync.now по SFTP (ключ — $DATA/sync_key, демон
# vault-sync-watch на iPhone замечает свежий mtime за пару секунд).
#
# Правки ищутся отпечатком листинга (путь, размер, mtime), а не «новее маркера»:
# так ловятся и удаления с переименованиями, которые прежний watch.sh пропускал.
# Служебное Obsidian'а и мусор исключены — они всё равно не синкаются
# фильтрами rclone на телефоне, а триггер от них был бы пустым.

MODDIR=${PIXIE_MODDIR:-/data/adb/modules/com.pixie.sync}
DATA=${PIXIE_DATA:-/data/adb/pixie-sync}
CONF="$DATA/sync.conf"
RCLONE="$MODDIR/bin/rclone"

# rclone (Go) берёт время из TZ. На Android нет zoneinfo, поэтому имя зоны
# (Europe/Moscow) не резолвится и Go молча сваливается в UTC — serve.log уезжал
# на 3 часа от watch.log. Путь к файлу TZif Go принимает без всякой tzdata,
# поэтому зона едет с модулем: etc/zoneinfo/<зона из getprop>.
#
# Экспортировать TZ всему скрипту нельзя: toybox date имя-путь не понимает и
# сам уходит в UTC, тогда уже watch.log начинает врать. Поэтому TZ ставится
# только дочерним rclone.
TZNAME=$(getprop persist.sys.timezone 2>/dev/null)
if [ -n "$TZNAME" ] && [ -f "$MODDIR/etc/zoneinfo/$TZNAME" ]; then
    RCLONE_TZ="$MODDIR/etc/zoneinfo/$TZNAME"
else
    RCLONE_TZ="$TZNAME"
fi

TICK=3          # шаг цикла, с
DEBOUNCE=4      # сколько ждать тишины после правки, с
SERVE_EVERY=30  # как часто проверять, жив ли SFTP-сервер, с
LOG_MAX=262144  # порог ротации watch.log, байт

log() { echo "$(date '+%F %T') $*" >>"$DATA/log/watch.log"; }

# Ротация без внешних утилит: держим последнюю половину файла.
rotate_log() {
    [ -f "$DATA/log/watch.log" ] || return 0
    size=$(wc -c <"$DATA/log/watch.log" 2>/dev/null || echo 0)
    [ "$size" -gt "$LOG_MAX" ] 2>/dev/null || return 0
    tail -c $((LOG_MAX / 2)) "$DATA/log/watch.log" >"$DATA/log/watch.log.tmp" 2>/dev/null &&
        mv -f "$DATA/log/watch.log.tmp" "$DATA/log/watch.log"
}

# Отпечаток vault: имя, размер и mtime каждого файла. Сортировка обязательна —
# find не гарантирует порядок, а без неё отпечаток «дрожал» бы сам по себе.
digest() {
    find "$VAULT" -type f \
        ! -path '*/.obsidian/*' \
        ! -path '*/.trash/*' \
        ! -name '.DS_Store' \
        ! -name '*.tmp' \
        ! -name '~$*' \
        -printf '%p %s %T@\n' 2>/dev/null | sort | md5sum | awk '{print $1}'
}

serve_alive() {
    pid=$(cat "$DATA/run/serve.pid" 2>/dev/null)
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
        return 0
    fi
    # pid-файла нет или он устарел, а порт занят — не плодим второй сервер:
    # churn от двух листенеров хуже, чем разовая запись в лог.
    if netstat -tln 2>/dev/null | grep -q ":$SERVE_PORT "; then
        log "serve: порт $SERVE_PORT занят чужим процессом — не трогаю"
        return 0
    fi
    return 1
}

start_serve() {
    mkdir -p "$DATA/cache" "$DATA/log" "$DATA/run" 2>/dev/null
    log "serve: старт (порт $SERVE_PORT, пользователь $SERVE_USER)"
    TZ="$RCLONE_TZ" setsid "$RCLONE" serve sftp "$VAULT" \
        --addr ":$SERVE_PORT" \
        --user "$SERVE_USER" \
        --authorized-keys "$DATA/authorized_keys" \
        --cache-dir "$DATA/cache" \
        --log-file "$DATA/log/serve.log" \
        --log-level INFO \
        --stats 0 </dev/null >/dev/null 2>&1 &
    echo $! >"$DATA/run/serve.pid"
}

# notify — трогаем триггер на телефоне. Возврат 0 только при успехе: если
# телефон дома выключен, отметка останется «грязной» и повторим на следующем
# витке, а не потеряем правку до пятиминутной страховки.
notify() {
    out=$(TZ="$RCLONE_TZ" "$RCLONE" --config "$DATA/rclone.conf" touch "phone:$TRIGGER_PATH" 2>&1)
    rc=$?
    if [ "$rc" -eq 0 ]; then
        log "триггер: отправлен"
        return 0
    fi
    log "триггер: ошибка ($out)"
    return 1
}

mkdir -p "$DATA/log" "$DATA/run" "$DATA/cache" 2>/dev/null
. "$CONF" 2>/dev/null || {
    log "нет $CONF — выхожу"
    exit 1
}
echo $$ >"$DATA/run/watch.pid"
rotate_log
log "старт (vault: $VAULT)"

prev=""
last_good=$(cat "$DATA/.state" 2>/dev/null)
dirty=0
changed_at=0
serve_checked=0

while :; do
    now=$(date +%s)

    if [ $((now - serve_checked)) -ge "$SERVE_EVERY" ]; then
        serve_checked=$now
        serve_alive || start_serve
    fi

    d=$(digest)
    if [ "$d" != "$prev" ]; then
        if [ -z "$prev" ]; then
            # первый виток: сравнить не с чем, только запоминаем
            [ -n "$last_good" ] && [ "$d" != "$last_good" ] && dirty=1 && changed_at=$now
            [ -z "$last_good" ] && last_good="$d"
        else
            dirty=1
            changed_at=$now
        fi
        prev="$d"
    fi

    if [ "$dirty" = 1 ] && [ $((now - changed_at)) -ge "$DEBOUNCE" ]; then
        if notify; then
            dirty=0
            last_good="$d"
            echo "$d" >"$DATA/.state"
        else
            # телефон недоступен: не долбим сеть каждые 3 с
            sleep 20
            changed_at=$(date +%s)
        fi
        rotate_log
    fi

    sleep "$TICK"
done