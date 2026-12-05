#!/system/bin/sh
# uninstall.sh — вызывается KernelSU при удалении модуля.
#
# Интерактива тут нет (менеджер не спрашивает), поэтому решение принято заранее:
#   * процессы останавливаем, run/ и logs/ — мусор без модуля, удаляем;
#   * etc/ оставляем: там ssh-ключи, пароль панели, секрет tg-ws и proxy.json.
#     Восстановить их автоматически нельзя, а повторная установка модуля должна
#     увидеть рабочий конфиг, а не пустой шаблон.
#
# Удалить всё вместе с конфигами: rm -rf /data/adb/pixie вручную под root.

DATA=/data/adb/pixie

# 1. Супервизор: TERM — он сам гасит детей (TERM группе, через 8 с KILL), это
#    единственный способ не оставить полуживых ssh/wireguard-сессий.
if [ -f "$DATA/run/supervisor.pid" ]; then
  sup=$(cat "$DATA/run/supervisor.pid" 2>/dev/null)
  if [ -n "$sup" ] && kill -0 "$sup" 2>/dev/null; then
    kill -TERM "$sup" 2>/dev/null
    i=0
    while kill -0 "$sup" 2>/dev/null && [ "$i" -lt 80 ]; do
      sleep 0.25 2>/dev/null || sleep 1
      i=$((i + 1))
    done
    kill -KILL "$sup" 2>/dev/null
  fi
fi

# 2. Дети, если супервизор не успел их добить (у каждого своя группа процессов,
#    но к этому моменту модуль уже демонтируется — ищем по имени).
for p in $(pidof pixie-panel pixie-proxy tg-ws-proxy 2>/dev/null); do
  kill -KILL "$p" 2>/dev/null
done

# 3. Сокеты, pid-файлы, снимки состояния и логи.
rm -rf "$DATA/run" "$DATA/logs"

# 4. supervisor.json ссылается на бинарники удаляемого модуля — следующая
#    установка должна создать его из шаблона с актуальными путями.
rm -f "$DATA/etc/supervisor.json"

# 5. Пояснение, чтобы через полгода не было загадок «куда делся прокси».
if [ -d "$DATA/etc" ]; then
  cat >"$DATA/LEFTOVER.txt" <<EOF
Модуль com.pixie удалён, каталог $DATA оставлен намеренно.

Здесь остались файлы с секретами:
  etc/proxy.json        туннели ssh/warp, allow-list, HTTP-прокси
  etc/panel-auth.json   логин и bcrypt-хеш пароля панели
  etc/tgws/secret.hex   секрет tg-ws (от него зависит ссылка tg://)

Удалить всё вместе с ними:
  su -c 'rm -rf $DATA'

Переустановка модуля подхватит существующие конфиги и пароль панели.
EOF
  chown 0:0 "$DATA/LEFTOVER.txt" 2>/dev/null
  chmod 600 "$DATA/LEFTOVER.txt" 2>/dev/null
fi
