# customize.sh — установка/обновление модуля (KernelSU / ksu-next).
#
# Задача скрипта: создать каталоги данных, выставить права и контекст бинарям и
# положить шаблоны конфигов ТОЛЬКО если файла ещё нет. Обновление модуля не
# должно затирать proxy.json (там ssh-ключи и пароли) и пароль панели.

DATA=/data/adb/pixie

ui_print "- pixie: данные в $DATA"
mkdir -p "$DATA/etc" "$DATA/logs" "$DATA/run"
chmod 700 "$DATA" "$DATA/etc" "$DATA/logs" "$DATA/run"

ui_print "- бинари: $MODPATH/bin"
chmod 755 "$MODPATH"/bin/*
# KernelSU монтирует модуль в своём контексте; chcon — страховка от EACCES при
# exec из root-домена (см. sepolicy.rule в README, если dmesg покажет avc).
chcon u:object_r:magisk_file:s0 "$MODPATH"/bin/* 2>/dev/null || true

# Шаблоны конфигов.
for f in proxy.json supervisor.json; do
  if [ -f "$DATA/etc/$f" ]; then
    ui_print "- $DATA/etc/$f уже есть — не трогаю"
    continue
  fi
  if [ -f "$MODPATH/etc/$f.template" ]; then
    cp "$MODPATH/etc/$f.template" "$DATA/etc/$f"
    chmod 600 "$DATA/etc/$f"
    ui_print "- создан $DATA/etc/$f"
  fi
done

# Секрет tg-ws: без стабильного секрета ссылка tg:// меняется после каждой
# перезагрузки и Телеграм теряет прокси.
if [ ! -f "$DATA/etc/tgws/secret.hex" ]; then
  mkdir -p "$DATA/etc/tgws"
  chmod 700 "$DATA/etc/tgws"
  od -An -tx1 -N16 /dev/urandom | tr -d ' \n' > "$DATA/etc/tgws/secret.hex"
  chmod 600 "$DATA/etc/tgws/secret.hex"
  ui_print "- создан секрет tg-ws ($DATA/etc/tgws/secret.hex)"
fi

# Пароль панели: без него панель открыта всем, кто видит :8081.
if [ ! -f "$DATA/etc/panel-auth.json" ]; then
  pass=$(od -An -tx1 -N8 /dev/urandom | tr -d ' \n')
  if printf 'pixie:%s\n' "$pass" | "$MODPATH/bin/pixie-panel" -root "$DATA" -panel-auth-setup >/dev/null 2>&1; then
    ui_print "**********************************************************"
    ui_print "  панель: http://<ip телефона>:8081/panel/"
    ui_print "  логин:  pixie"
    ui_print "  пароль: $pass"
    ui_print "  (сменить: панель → шестерёнка → Безопасность)"
    ui_print "**********************************************************"
  else
    ui_print "! пароль панели не задан — задайте вручную под root:"
    ui_print "  $MODPATH/bin/pixie-panel -root $DATA -panel-auth-setup"
  fi
else
  ui_print "- пароль панели уже задан — не трогаю"
fi

ui_print "- после перезагрузки поднимется только панель;"
ui_print "  proxy и tg-ws запускаются кнопкой в панели"
