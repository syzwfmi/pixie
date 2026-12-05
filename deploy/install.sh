#!/bin/sh
# Установка pixie на iPhone. Запускается на телефоне от root:
#
#   sh /tmp/rc-install.sh
#
# Схема — независимые юниты launchd:
#
#   com.pixie.panel      :8081   панель; RunAtLoad=true, стартует при загрузке
#   com.pixie.pxe        :80 …   загрузка по сети; RunAtLoad=false
#   com.pixie.sshtun     1081/1083  SSH-туннель, etc/sshtun.json
#   com.pixie.warpp      1082/1084  WARP отдельно, etc/warpp.json
#   com.pixie.tgwsproxy  :1080   tg-ws; RunAtLoad=false
#
# Ожидает в /tmp свежие бинарники pixie-panel.new, pixie-pxe.new,
# pixie-sshtun.new, pixie-warpp.new, pixie-proxy.new (Android/откат) и plist'ы
# com.pixie.{panel,pxe,sshtun,warpp,tgwsproxy}.plist.
#
# Перезапуск рвёт NBD-rootfs и NFS-хендлы работающей VM, поэтому ставить
# только при выключенном клиенте.
set -e

OLD=/var/mobile/pxe
NEW=/var/mobile/pixie
JB=/var/jb/usr/bin
LD=/var/jb/Library/LaunchDaemons

echo "== 1. останавливаем старые юниты"
# com.pixie.pixie — старый «всё в одном»; он держал :80 и :8081, без bootout
# новые процессы не поднимутся.
# com.pixie.proxy и com.pixie.warp — прежняя раскладка (один pixie-proxy на
# оба выхода + отдельный pixie-warp). Их больше нет: SSH и WARP разведены в
# com.pixie.sshtun и com.pixie.warpp со своими файлами. Один раз при миграции
# bootout неизбежен и рвёт :1081/:1082 — поэтому запоминаем, что было запущено,
# и в конце поднимаем новые юниты сами.
SSH_WAS=0
WARP_WAS=0
if launchctl print system/com.pixie.proxy >/dev/null 2>&1; then SSH_WAS=1; fi
if launchctl print system/com.pixie.warp  >/dev/null 2>&1; then WARP_WAS=1; fi
# tg-ws живёт с RunAtLoad=false и запускается из панели: после деплоя без
# этого флага он оставался выключенным, и Telegram «умирал» до ручного
# нажатия «запустить». Запоминаем состояние и поднимаем обратно в конце.
TGWS_WAS=0
if launchctl print system/com.pixie.tgwsproxy >/dev/null 2>&1; then TGWS_WAS=1; fi

for unit in com.pxe.pxed com.pixie.pixie com.pixie.panel com.pixie.pxe \
            com.pixie.proxy com.pixie.warp \
            com.pxe.tgwsproxy com.pixie.tgwsproxy; do
    launchctl bootout "system/$unit" 2>/dev/null || true
done

echo "== 2. данные: $OLD -> $NEW"
if [ -d "$OLD" ] && [ ! -L "$OLD" ] && [ ! -d "$NEW" ]; then
    # Один и тот же том (/var/mobile) — переименование мгновенное, копировать
    # образы NBD и зеркало /persist не нужно.
    mv "$OLD" "$NEW"
    ln -s "$NEW" "$OLD"
    echo "   переименовано, $OLD -> $NEW (симлинк оставлен)"
elif [ -d "$OLD" ] && [ ! -L "$OLD" ]; then
    cp -Rp "$OLD"/. "$NEW"/
    rm -rf "$OLD"
    ln -s "$NEW" "$OLD"
    echo "   слито в существующий $NEW"
elif [ -L "$OLD" ]; then
    echo "   $OLD уже симлинк"
else
    echo "   $OLD нет, работаем с чистым $NEW"
fi
mkdir -p "$NEW/logs" "$NEW/etc" "$NEW/bin" "$NEW/run" "$NEW/disabled-daemons"

# Права (S-3): всё, что запускается или читается демонами под root, принадлежит
# root. Иначе mobile — а от него бегут ssh, rclone serve sftp на Android — может
# подменить бинарник (bin/), plist (plists/), конфиг (etc/) или подсунуть
# симлинк в run/ и получить root при следующем старте юнита.
#
#   $NEW                 root:wheel  0755 — иначе mobile переименует bin/
#   bin, plists          root:wheel  0755 — исполняемое и то, что грузит launchd
#   etc                  root:wheel  0750 — конфиги с секретами (файлы 0600)
#   run                  root:wheel  0755 — снимки состояния пишут только демоны
#   backup, tailscale, removed-plists, disabled-daemons  root:wheel
#   logs                 root:mobile 0750 — mobile читает логи, но не пишет каталог
#
# Триггер синка — исключение, и владелец тут именно mobile: touch меняет
# mtime через utimensat, а его ядро разрешает только владельцу файла (права
# группы 0664 дают запись в файл, но не смену времени). Файл mobile:mobile
# 0664, каталог run/ при этом root:wheel 0755 — mobile не может ни удалить
# файл, ни подменить его симлинком, только писать и «трогать».
chown root:wheel "$NEW" "$NEW/bin" "$NEW/etc" "$NEW/run" \
      "$NEW/disabled-daemons" 2>/dev/null || true
for d in backup tailscale removed-plists; do
    [ -d "$NEW/$d" ] && chown -R root:wheel "$NEW/$d" 2>/dev/null || true
done
chown root:mobile "$NEW/logs" 2>/dev/null || true
chmod 755 "$NEW" "$NEW/bin" "$NEW/run" "$NEW/disabled-daemons" 2>/dev/null || true
chmod 750 "$NEW/etc" "$NEW/logs" 2>/dev/null || true
chmod 700 "$NEW/tailscale" 2>/dev/null || true
# etc: каталоги 0750, файлы 0600 (rclone.conf с ssh-командой тоже — иначе
# root-rclone исполнит бинарник, подсунутый mobile).
find "$NEW/etc" -type d -exec chmod 750 {} + 2>/dev/null || true
find "$NEW/etc" -type f -exec chmod 600 {} + 2>/dev/null || true
[ -f "$NEW/run/sync.now" ] || : > "$NEW/run/sync.now"
chown mobile:mobile "$NEW/run/sync.now" 2>/dev/null || true
chmod 664 "$NEW/run/sync.now" 2>/dev/null || true

# Миграция: раньше был один etc/proxy.json на оба выхода (и переходный
# etc/warp.json с полной копией). Теперь у каждого процесса свой файл, в
# котором нет чужой секции:
#     etc/sshtun.json  {"enabled":…, "listen":…, "ssh":{…}}
#     etc/warpp.json   {"enabled":…, "listen":…, "warp":{masque:…, mode:…}}
# Старый proxy.json не удаляем: он остаётся резервной копией, но iOS-процессы
# его больше не читают (на Android он по-прежнему основной).
if [ -f "$NEW/etc/proxy.json" ] || [ -f "$NEW/etc/warp.json" ]; then
    python3 - "$NEW/etc" <<'EOF'
import json, os, sys
etc = sys.argv[1]
def load(p):
    try:
        return json.load(open(p))
    except Exception:
        return {}
main = load(os.path.join(etc, 'proxy.json'))
legacy = load(os.path.join(etc, 'warp.json'))
ssh = dict((main.get('ssh') or {}))
ssh.pop('warp', None)
warp = dict((main.get('warp') or {}))
if not warp.get('warp'):
    warp = dict((legacy.get('warp') or {}))
warp.pop('ssh', None)
for name, sec in (('sshtun.json', ssh), ('warpp.json', warp)):
    dst = os.path.join(etc, name)
    if os.path.exists(dst) or not sec:
        continue
    json.dump(sec, open(dst, 'w'), indent=2)
    print('   создан %s' % name)
EOF
    for f in "$NEW/etc/sshtun.json" "$NEW/etc/warpp.json"; do
        [ -f "$f" ] || continue
        chmod 600 "$f"
        chown root:wheel "$f" 2>/dev/null || true
    done
fi

# Конфиг веб-vault приносят готовым (/tmp/vault.json): в нём bcrypt-хеш пароля,
# и придумывать пароль за пользователя установщик не должен.
if [ -f /tmp/vault.json ]; then
    cp /tmp/vault.json "$NEW/etc/vault.json"
    chmod 600 "$NEW/etc/vault.json"
    chown root:wheel "$NEW/etc/vault.json" 2>/dev/null || true
    mkdir -p "$NEW/vault"
    chown mobile:mobile "$NEW/vault" 2>/dev/null || true
    echo "   etc/vault.json установлен"
elif [ ! -f "$NEW/etc/vault.json" ]; then
    echo "   etc/vault.json нет: юнит vault не поднимется (см. pixie-vault -setup)" >&2
fi

echo "== 3. entitlements"
cat > /tmp/pixie-ent.plist <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>platform-application</key><true/>
<key>com.apple.private.security.no-container</key><true/>
<key>com.apple.private.security.container-required</key><false/>
</dict></plist>
EOF

# Старые plist'ы не должны подняться после перезагрузки и подраться за порты.
for f in com.pxe.pxed.plist com.pxe.tgwsproxy.plist com.pixie.pixie.plist; do
    if [ -f "$LD/$f" ]; then
        mv -f "$LD/$f" "$NEW/disabled-daemons/$f"
        echo "   отключён $f"
    fi
done

echo "== 4. бинарники"
# install_bin <файл в /tmp> <имя в /var/jb/usr/bin>
# Установка — только новым инодом: писать в существующий файл поверх нельзя,
# ядро отдаёт процессу SIGKILL на старте ("Killed: 9"), потому что подпись в
# vnode перестаёт совпадать с содержимым. Рабочий процесс при этом продолжает
# жить на старом иноде (пока его не перезапустят из панели). Копируем рядом и
# переименовываем: окна «бинаря нет вовсе» нет, поэтому KeepAlive не пытается
# поднять юнит в пустоту.
install_bin() {
    src=$1
    name=$2
    [ -f "$src" ] || { echo "нет $src" >&2; exit 1; }
    chmod 755 "$src"
    ldid -S/tmp/pixie-ent.plist "$src"
    rm -f "$NEW/bin/$name"
    cp "$src" "$NEW/bin/$name"
    chmod 755 "$NEW/bin/$name"
    cp "$src" "$JB/.$name.$$"
    chmod 755 "$JB/.$name.$$"
    mv -f "$JB/.$name.$$" "$JB/$name"
    ls -l "$JB/$name" | awk '{print "   " $NF, $5 " байт"}'
}

install_bin /tmp/pixie-panel.new pixie-panel
install_bin /tmp/pixie-pxe.new pixie-pxe
# Веб-vault: необязательный бинарник — конфиг с паролем создаётся отдельно
# (`pixie-vault -setup`), поэтому его отсутствие не должно валить установку.
if [ -f /tmp/pixie-vault.new ]; then
    install_bin /tmp/pixie-vault.new pixie-vault
else
    echo "   /tmp/pixie-vault.new нет — юнит vault останется на прежнем бинарнике" >&2
fi
for pair in "pixie-sshtun.new:pixie-sshtun" "pixie-warpp.new:pixie-warpp"; do
    src=/tmp/${pair%%:*}
    name=${pair##*:}
    if [ -f "$src" ]; then
        install_bin "$src" "$name"
    else
        echo "   $src нет — юнит $name останется на прежнем бинарнике" >&2
    fi
done
# pixie-proxy на iOS больше не запускается, но остаётся для Android и как
# ручной откат (оба выхода в одном процессе, общий etc/proxy.json).
if [ -f /tmp/pixie-proxy.new ]; then
    install_bin /tmp/pixie-proxy.new pixie-proxy
fi
# Консольная регистрация WARP (не юнит): с телефона — только через туннель,
# pixie-register -name pixie2 -socks 127.0.0.1:1081 -out /tmp/acc.json
if [ -f /tmp/pixie-register.new ]; then
    install_bin /tmp/pixie-register.new pixie-register
fi
echo "== подпись panel:"
ldid -e "$JB/pixie-panel" | head -5

echo "== 5. plist'ы"
mkdir -p "$NEW/plists"
chown root:wheel "$NEW/plists" 2>/dev/null || true
chmod 755 "$NEW/plists" 2>/dev/null || true
# В LaunchDaemons кладём ТОЛЬКО панель. launchd при загрузке телефона грузит все
# plist'ы из этого каталога, а KeepAlive=true стартует job сразу — RunAtLoad=false
# этого не отменяет (проверено перезагрузкой: поднимались все четыре). Поэтому
# pxe/sshtun/warpp/tgws лежат рядом с данными; панель бутстрапит их по кнопке, а
# `launchctl bootstrap` принимает путь вне LaunchDaemons.
src=/tmp/com.pixie.panel.plist
[ -f "$src" ] || { echo "нет $src" >&2; exit 1; }
cp "$src" "$LD/com.pixie.panel.plist"
chmod 644 "$LD/com.pixie.panel.plist"
ls -l "$LD/com.pixie.panel.plist" | awk '{print "   LD: " $NF}'
for name in pxe sshtun warpp tgwsproxy; do
    src=/tmp/com.pixie.$name.plist
    [ -f "$src" ] || { echo "нет $src" >&2; exit 1; }
    cp "$src" "$NEW/plists/com.pixie.$name.plist"
    chmod 644 "$NEW/plists/com.pixie.$name.plist"
    # старая копия в LaunchDaemons подняла бы процесс при следующей загрузке
    rm -f "$LD/com.pixie.$name.plist"
    ls -l "$NEW/plists/com.pixie.$name.plist" | awk '{print "   " $NF}'
done
# vault публикуется наружу (Funnel /vault), поэтому его plist лежит и в
# LaunchDaemons с RunAtLoad=true: после перезагрузки адрес должен отвечать без
# ручного запуска. Копия в plists нужна панели для bootstrap после Stop.
if [ -f /tmp/com.pixie.vault.plist ]; then
    cp /tmp/com.pixie.vault.plist "$LD/com.pixie.vault.plist"
    chmod 644 "$LD/com.pixie.vault.plist"
    cp /tmp/com.pixie.vault.plist "$NEW/plists/com.pixie.vault.plist"
    chmod 644 "$NEW/plists/com.pixie.vault.plist"
    ls -l "$LD/com.pixie.vault.plist" | awk '{print "   LD: " $NF}'
else
    echo "   /tmp/com.pixie.vault.plist нет — юнит vault не тронут" >&2
fi
# Прежние юниты и их plist'ы больше не существуют: иначе панель показала бы
# призраков, а launchd мог бы поднять старый бинарник.
for name in proxy warp; do
    rm -f "$NEW/plists/com.pixie.$name.plist" "$LD/com.pixie.$name.plist"
done
echo "   в LaunchDaemons:"; ls "$LD" | grep pixie | sed 's/^/      /'

# 5a. tailscaled (userspace) — отдельный юнит: pixie без него работает,
# Funnel — нет. Ставится только если бинарники принесли в /tmp.
if [ -f /tmp/tailscaled.new ]; then
    echo "== 5a. tailscale (userspace netstack)"
    mkdir -p "$NEW/tailscale"
    # Состояние tailscaled (node key, настройки) — root:wheel 0700: демон бежит
    # под root, а mobile с правом записи мог бы подменить ключ узла.
    chown root:wheel "$NEW/tailscale" 2>/dev/null || true
    chmod 700 "$NEW/tailscale" 2>/dev/null || true
    for pair in "tailscaled.new:/var/jb/usr/bin/tailscaled" \
                "tswrap.new:/var/jb/usr/bin/tswrap" \
                "tailscale.new:/var/jb/usr/bin/tailscale"; do
        src=/tmp/${pair%%:*}
        dst=${pair##*:}
        [ -f "$src" ] || continue
        chmod 755 "$src"
        ldid -S/tmp/pixie-ent.plist "$src"
        rm -f "$dst"
        cp "$src" "$dst"
        chmod 755 "$dst"
        ls -l "$dst" | awk '{print "   " $NF, $5 " байт"}'
    done
    if [ -f /tmp/com.pixie.tailscaled.plist ]; then
        cp /tmp/com.pixie.tailscaled.plist "$LD/com.pixie.tailscaled.plist"
        chmod 644 "$LD/com.pixie.tailscaled.plist"
    fi
fi

# Скрипт управления tailscale (status/login/cert/funnel) — независимо от того,
# принесли ли в этот раз сами бинарники.
if [ -f /tmp/tailscale.sh ]; then
    cp /tmp/tailscale.sh "$NEW/tailscale.sh"
    chmod 755 "$NEW/tailscale.sh"
    # Скрипт запускают от root — mobile не должен его править (иначе root
    # выполнит подсунутый код при следующем `tailscale.sh funnel`).
    chown root:wheel "$NEW/tailscale.sh" 2>/dev/null || true
    ls -l "$NEW/tailscale.sh"
fi

echo "== 6. загрузка юнитов: только панель"
# pxe/sshtun/warpp/tgws не бутстрапим и держим вне LaunchDaemons (шаг 5),
# поэтому автозапуск у них невозможен в принципе: при загрузке launchd видит
# один plist — панель. Кнопка «запустить» делает enable + bootstrap из
# $NEW/plists, дальше KeepAlive держит процесс живым.
launchctl bootstrap system "$LD/com.pixie.panel.plist" 2>/dev/null || \
    launchctl kickstart "system/com.pixie.panel" 2>/dev/null || true
if [ -f "$LD/com.pixie.tailscaled.plist" ]; then
    launchctl bootstrap system "$LD/com.pixie.tailscaled.plist" 2>/dev/null || true
fi
sleep 3

for unit in com.pixie.panel com.pixie.pxe com.pixie.sshtun com.pixie.warpp \
            com.pixie.tgwsproxy com.pixie.tailscaled; do
    echo "== $unit"
    launchctl print "system/$unit" 2>&1 | grep -E "state|pid|last exit" | head -5 || echo "   (не загружен — стартует из панели)"
done
# Миграция: прежние юниты держали :1081/:1082, bootout их остановил. Поднимаем
# новые сами, чтобы туннели вернулись без ручных кнопок.
if [ "$SSH_WAS" = "1" ]; then
    launchctl bootstrap system "$NEW/plists/com.pixie.sshtun.plist" 2>/dev/null || \
        launchctl kickstart "system/com.pixie.sshtun" 2>/dev/null || true
    echo "   ssh-туннель был запущен — поднят заново как com.pixie.sshtun."
fi
if [ "$WARP_WAS" = "1" ]; then
    launchctl bootstrap system "$NEW/plists/com.pixie.warpp.plist" 2>/dev/null || \
        launchctl kickstart "system/com.pixie.warpp" 2>/dev/null || true
    echo "   WARP был запущен — поднят заново как com.pixie.warpp."
fi
if [ "${TGWS_WAS:-0}" = "1" ]; then
    launchctl bootstrap system "$NEW/plists/com.pixie.tgwsproxy.plist" 2>/dev/null || \
        launchctl kickstart "system/com.pixie.tgwsproxy" 2>/dev/null || true
    echo "   tg-ws был запущен — поднят заново (RunAtLoad=false)."
fi
echo "== plists для кнопки:"
ls -l "$NEW/plists" 2>/dev/null | sed 's/^/   /' || true

echo "== 7. самопроверка"
curl -s -o /dev/null -w "panel_decoy=%{http_code} (200 = заглушка на /panel/)\n" http://127.0.0.1:8081/panel/ || true
curl -s -o /dev/null -w "panel=%{http_code}\n" http://127.0.0.1:8081/panel/youthoughtitwasgone/login || true
curl -s -o /dev/null -w "panel_api=%{http_code}\n" http://127.0.0.1:8081/panel/youthoughtitwasgone/api/status || true
# :80 и туннели поднимаются из панели, поэтому здесь их ещё нет — это норма.
curl -s -o /dev/null -w "healthz=%{http_code} (000 = pxe ещё не запущен из панели)\n" http://127.0.0.1/healthz || true

echo "== снимки состояния:"
ls -l "$NEW/run" 2>/dev/null || true
echo "== лог панели"
tail -n 12 "$NEW/logs/pixie-panel.log" 2>/dev/null || true

echo ""
echo "готово. дальше:"
echo "  панель:  http://192.168.1.73:8081/panel/youthoughtitwasgone/  (pxe/sshtun/warpp/tg-ws — кнопкой «запустить»)"
echo "  логи:    $NEW/logs/pixie-{panel,pxe,sshtun,warpp}.log"
echo "  внешний вход и H3 выпилены; будут переделаны отдельно."
