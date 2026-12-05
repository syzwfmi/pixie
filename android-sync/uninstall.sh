#!/system/bin/sh
# uninstall.sh — вызывается KernelSU при удалении модуля.
#
# Интерактива нет, поэтому решение принято заранее: процессы гасим, рабочие
# каталоги удаляем, а конфиги и ключи оставляем — повторная установка должна
# увидеть рабочий ключ, а не пустой шаблон.

DATA=/data/adb/pixie-sync

# 1. Триггер-демон. Сначала TERM: он успеет добить дочерний serve sftp.
if [ -f "$DATA/run/watch.pid" ]; then
    pid=$(cat "$DATA/run/watch.pid" 2>/dev/null)
    if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
        kill -TERM "$pid" 2>/dev/null
        i=0
        while kill -0 "$pid" 2>/dev/null && [ "$i" -lt 20 ]; do
            sleep 0.25 2>/dev/null || sleep 1
            i=$((i + 1))
        done
    fi
fi

# 2. Процессы, пережившие TERM (pid-файл мог не успеть записаться).
#    Убиваем только свой rclone: чужие экземпляры на устройстве не наше дело.
if [ -f "$DATA/run/serve.pid" ]; then
    spid=$(cat "$DATA/run/serve.pid" 2>/dev/null)
    [ -n "$spid" ] && kill -KILL "$spid" 2>/dev/null
fi
pkill -f '/data/adb/modules/com.pixie.sync/bin/rclone' 2>/dev/null
pkill -f '/data/adb/modules/com.pixie.sync/scripts/watch.sh' 2>/dev/null

# 3. Рабочие каталоги: без модуля они мусор.
rm -rf "$DATA/run" "$DATA/log" "$DATA/cache" "$DATA/.state"

# 4. Пояснение, чтобы через полгода не было загадок.
if [ -d "$DATA" ]; then
    cat >"$DATA/LEFTOVER.txt" <<EOF
Модуль com.pixie.sync удалён. Каталог $DATA оставлен намеренно.

Здесь остались файлы, которые нельзя восстановить автоматически:
  sync_key          приватный ключ Android→iPhone (триггер синка)
  authorized_keys   публичный ключ телефона (доступ к serve sftp)
  rclone.conf, sync.conf

Удалить всё вместе с ключами:
  su -c 'rm -rf $DATA'

Телефон после удаления модуля не сможет читать droid: — верните Termux-sshd
remote или переустановите модуль.
EOF
    chown 0:0 "$DATA/LEFTOVER.txt" 2>/dev/null
    chmod 600 "$DATA/LEFTOVER.txt" 2>/dev/null
fi