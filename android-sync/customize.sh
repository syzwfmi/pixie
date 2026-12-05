# customize.sh — установка/обновление модуля (KernelSU / ksu-next).
#
# Данные живут отдельно от кода ($DATA), чтобы обновление модуля не выкидывало
# рабочий конфиг. Секретов в архиве нет: authorized_keys — публичный ключ
# телефона, а приватный sync_key уже лежит на устройстве с прошлой раскладки.
#
# Скрипт также прибирает старую (ручную) схему: /data/adb/pixie-sync/watch.sh +
# /data/adb/service.d/pixie-sync.sh + ssh-клиент из Termux. Двух watch-демонов
# быть не должно — они оба дёргали бы триггер.

DATA=/data/adb/pixie-sync
MODPATH=${MODPATH:-${0%/*}}

ui_print "- pixie-sync: данные в $DATA"
mkdir -p "$DATA/log" "$DATA/run" "$DATA/cache"
chmod 700 "$DATA" "$DATA/log" "$DATA/run" "$DATA/cache"
chown 0:0 "$DATA" "$DATA/log" "$DATA/run" "$DATA/cache" 2>/dev/null

# Права на бинарь и скрипты. chcon намеренно НЕ делаем: контекст magisk_file
# в этой ROM (KSU Next + Hybrid Mount + crDroid) не участвует в политике, а
# лишние переименования меток в modules_update — лишний риск при загрузке.
# На проверенном устройстве exec из root-домена работает без chcon.
chmod 755 "$MODPATH"/bin/*
chmod 755 "$MODPATH"/scripts/*.sh

# Ключ телефона (клиент, который ходит в наш serve sftp). Открытая часть —
# не секрет, поэтому лежит в модуле; приватный ключ телефона не нужен нигде.
if [ ! -s "$DATA/authorized_keys" ]; then
    cp "$MODPATH/etc/authorized_keys" "$DATA/authorized_keys"
    ui_print "- создан $DATA/authorized_keys"
else
    ui_print "- $DATA/authorized_keys уже есть — не трогаю"
fi
chmod 600 "$DATA/authorized_keys"

# Конфиг rclone для триггера (тот же бинарь, что и serve sftp).
if [ ! -s "$DATA/rclone.conf" ]; then
    cp "$MODPATH/etc/rclone.conf.template" "$DATA/rclone.conf"
    ui_print "- создан $DATA/rclone.conf"
fi
chmod 600 "$DATA/rclone.conf"

# Настройки плеча: путь к vault, порт serve sftp, адрес триггера.
if [ ! -s "$DATA/sync.conf" ]; then
    cp "$MODPATH/etc/sync.conf.template" "$DATA/sync.conf"
    ui_print "- создан $DATA/sync.conf"
fi

# Приватный ключ Android→iPhone. Без него триггер не уедет: sshd телефона
# должен знать эту пару. Ключ не в архиве (это секрет) — он остался от прежней
# схемы; при чистой установке его надо положить руками (README).
if [ -s "$DATA/sync_key" ]; then
    chmod 600 "$DATA/sync_key"
    ui_print "- ключ триггера на месте ($DATA/sync_key)"
else
    ui_print "! НЕТ $DATA/sync_key — триггер с Android работать не будет."
    ui_print "  Положите ключ (его .pub должен быть в ~mobile/.ssh/authorized_keys"
    ui_print "  на iPhone) и перезапустите модуль."
fi

# --- миграция со старой ручной раскладки -----------------------------------
# 1. Старый демон: он каждые 3 с дёргал ssh из Termux.
if [ -f "$DATA/watch.sh" ]; then
    pkill -f "$DATA/watch.sh" 2>/dev/null
    sleep 1
    rm -f "$DATA/watch.sh"
    ui_print "- старый watch.sh остановлен и удалён"
fi
# 2. Старый автозапуск из service.d — иначе после ребута поднимется снова.
if [ -f /data/adb/service.d/pixie-sync.sh ]; then
    rm -f /data/adb/service.d/pixie-sync.sh
    ui_print "- убран /data/adb/service.d/pixie-sync.sh"
fi
# 3. Второй rclone (78 МБ) — теперь он в модуле, копия в данных не нужна.
if [ -f "$DATA/rclone" ]; then
    rm -f "$DATA/rclone"
    ui_print "- удалён дубликат rclone из $DATA"
fi
# 4. Старый лог лежал в корне данных; теперь логи в $DATA/log — иначе два
#    «watch.log» и непонятно, какой смотреть.
[ -f "$DATA/watch.log" ] && rm -f "$DATA/watch.log"
rm -f "$DATA/.sync-mark"

cat >"$DATA/LEFTOVER.txt" <<EOF
Модуль com.pixie.sync удалён/обновлён. Данные в $DATA оставлены намеренно.

Здесь лежит то, что нельзя восстановить автоматически:
  sync_key          приватный ключ Android→iPhone (триггер синка)
  authorized_keys   публичный ключ телефона (доступ к serve sftp)
  rclone.conf       как дёргать триггер
  sync.conf         путь к vault, порт 8023

Удалить всё вместе с ключами:
  su -c 'rm -rf $DATA'

Проверка после установки (без ребута):
  su -c 'sh $MODPATH/service.sh'
  su -c 'tail -n 20 $DATA/log/watch.log'
EOF
chown 0:0 "$DATA/LEFTOVER.txt" 2>/dev/null
chmod 600 "$DATA/LEFTOVER.txt"

ui_print "- после ребута: serve sftp на :8023 + триггер синка"
ui_print "- проверить сейчас: su -c 'sh $MODPATH/service.sh'"