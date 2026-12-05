#!/system/bin/sh
# service.sh — late_start service: /data расшифрован, сеть поднимается.
#
# Единственный долгожитель модуля — pixie-supervisor. Он поднимает панель
# (:8081) сразу, а proxy (1081-1084) и tg-ws (1080/1443) остаются выключенными,
# пока их не запустят кнопкой в панели: после ребута прокси не должен никуда
# ломиться сам.
#
# Почему не init-сервис: .rc читаются init'ом раньше, чем становится виден
# оверлей модуля, поэтому свои service в Android не добавить.

MODDIR=${0%/*}
DATA=/data/adb/pixie
BIN="$MODDIR/bin/pixie-supervisor"
OUT="$DATA/logs/supervisor.out"

# Модуль могли выключить в менеджере, а скрипт всё равно позвали.
[ -x "$BIN" ] || exit 0

mkdir -p "$DATA/logs" "$DATA/run" 2>/dev/null
chmod 700 "$DATA/logs" "$DATA/run" 2>/dev/null

log() { echo "$(date '+%Y-%m-%d %T') $*" >>"$OUT" 2>/dev/null; }

# Второй экземпляр дрался бы за сокет и порты. Супервизор сам проверяет
# pid-файл, но здесь это дешевле и не пишет лишнюю строку в лог.
if [ -f "$DATA/run/supervisor.pid" ]; then
  pid=$(cat "$DATA/run/supervisor.pid" 2>/dev/null)
  if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
    log "supervisor уже работает (pid $pid), второй не нужен"
    exit 0
  fi
fi

# Старый лог не должен расти бесконечно: .out — это только stdout/stderr
# самого супервизора (паника, сообщения до открытия лога), он почти пустой.
if [ -f "$OUT" ]; then
  size=$(wc -c <"$OUT" 2>/dev/null || echo 0)
  [ "$size" -gt 262144 ] 2>/dev/null && tail -c 131072 "$OUT" >"$OUT.tmp" 2>/dev/null && mv "$OUT.tmp" "$OUT"
fi

log "старт pixie-supervisor (root=$DATA)"
# setsid — своя сессия: при перезапуске сервисов init не должен утащить
# супервизор за собой. stdout/stderr в файл, чтобы паника до открытия
# supervisor.log не потерялась.
setsid "$BIN" -root "$DATA" -autostart panel >>"$OUT" 2>&1 &
