#!/system/bin/sh
# service.sh — late_start: /data расшифрован, сеть поднимается.
#
# Единственный долгожитель модуля — scripts/watch.sh (один sh-процесс):
# он сам держит SFTP-сервер и триггер, поэтому отдельного «супервизора» нет.
# Дочерний rclone serve спит ровно столько, сколько нужно телефону.

MODDIR=${0%/*}
DATA=/data/adb/pixie-sync

[ -x "$MODDIR/bin/rclone" ] || exit 0
[ -f "$MODDIR/scripts/watch.sh" ] || exit 0

mkdir -p "$DATA/log" "$DATA/run" "$DATA/cache" 2>/dev/null
chmod 700 "$DATA" "$DATA/log" "$DATA/run" "$DATA/cache" 2>/dev/null

# Пид-файлы прошлой загрузки врут (pid переиспользуется), ключи и конфиги —
# только владельцу. (Бывший post-fs-data.sh удалён: ранняя стадия загрузки
# оказалась лишней поверхностью, всё это делается здесь.)
rm -f "$DATA/run/serve.pid" "$DATA/run/watch.pid" 2>/dev/null
for f in "$DATA/sync_key" "$DATA/rclone.conf" "$DATA/authorized_keys"; do
    [ -f "$f" ] && chmod 600 "$f" 2>/dev/null
done

# Второй экземпляр дёргал бы триггер дважды и дрался бы за :8023.
if [ -f "$DATA/run/watch.pid" ]; then
    pid=$(cat "$DATA/run/watch.pid" 2>/dev/null)
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
        echo "$(date '+%F %T') service: watch уже работает (pid $pid)" >>"$DATA/log/watch.log" 2>/dev/null
        exit 0
    fi
fi

echo "$(date '+%F %T') service: старт watch.sh" >>"$DATA/log/watch.log" 2>/dev/null

# setsid — своя сессия: при перезапуске сервисов init не должен утащить демон
# за собой. stdout/stderr в файл, чтобы паника до открытия лога не потерялась.
export PIXIE_MODDIR="$MODDIR"
export PIXIE_DATA="$DATA"
setsid /system/bin/sh "$MODDIR/scripts/watch.sh" </dev/null >>"$DATA/log/watch.out" 2>&1 &