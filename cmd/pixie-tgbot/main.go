// pixie-tgbot — Telegram-бот pixie в лице бота BotFather (НЕ пользовательская
// сессия: user-аккаунт Telethon не используется вообще).
//
//	зачем  уведомления из сервисов (новая ссылка портала, сбои синка)
//	       и команды боту: /menu /status /url /sync
//	       инлайн-меню служб: запуск, остановка, перезапуск, хвост лога
//	транспорт  HTTP Bot API через SOCKS5 :1082 (warp)
//	конфиг  etc/tgbot.json; пустые bot_token/chat_id наследуются из notify.json
//
// Watch-цикл следит за run/portal.url: ссылка сменилась (ротация pinggy) —
// бот сам шлёт новый адрес в chat_id. Из любой сети актуальный адрес всегда
// в Telegram, даже когда tailscale лежит.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"pixie/internal/host"
	"pixie/internal/svc"
	"pixie/internal/tgbot"
)

func main() {
	var (
		cfgPath    = flag.String("config", "/var/mobile/pixie/etc/tgbot.json", "bot config (JSON)")
		notifyPath = flag.String("notify-config", "/var/mobile/pixie/etc/notify.json", "notify config fallback")
		portalURL  = flag.String("portal-url", "/var/mobile/pixie/run/portal.url", "portal url file to watch")
		logPath    = flag.String("log", "/var/mobile/pixie/logs/pixie-tgbot.log", "log file")
		memLimit   = flag.Int("memlimit", 128, "jetsam memory limit MB, 0 = leave")
		plistDir   = flag.String("plist-dir", "/var/jb/Library/LaunchDaemons", "launchd plist directory (только панель)")
		plistData  = flag.String("plist-data-dir", "/var/mobile/pixie/plists", "plists для запуска по кнопке (pxe/proxy/tgws)")
		panelURL   = flag.String("panel-url", "http://192.168.1.73:8081/panel/youthoughtitwasgone/", "panel URL for the menu button")
		menuOnce   = flag.Bool("menu-once", false, "отправить меню в чат и выйти (проверка рендера)")
	)
	flag.Parse()

	h, err := host.Open(*logPath, *memLimit)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer h.Close()
	lg := h.Logger("tgbot")

	cfg, err := tgbot.Load(*cfgPath, *notifyPath)
	if err != nil {
		lg.Printf("конфиг: %v", err)
	}
	if !cfg.Enabled || cfg.BotToken == "" || cfg.ChatID == 0 {
		lg.Printf("tgbot: выключен или не настроен (enabled=%v token=%v chat=%d)",
			cfg.Enabled, cfg.BotToken != "", cfg.ChatID)
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	bot := tgbot.New(cfg, lg.Printf)
	if err := bot.Alive(ctx); err != nil {
		lg.Printf("tgbot: getMe: %v", err)
	}

	// То же меню, что и панель, но без деталей: юниты берутся из общего
	// каталога, действия — из общего пакета svc.
	menu := &tgbot.Menu{
		Units:     svc.Catalog(*plistDir, *plistData),
		PortalURL: func() string { return readFile(*portalURL) },
		PanelURL:  *panelURL,
		NoStop: map[string]string{
			"warpp": "через него бот говорит с Telegram",
		},
		Logf: lg.Printf,
	}

	// Разовая проверка рендера: отправить меню и выйти (не трогая plist).
	if *menuOnce {
		text, markup := menu.Home()
		id, err := bot.Send(ctx, cfg.ChatID, text, markup)
		lg.Printf("tgbot: menu-once: id=%d err=%v", id, err)
		return
	}

	_ = bot.SetCommands(ctx, [][2]string{
		{"/menu", "службы pixie: запуск, остановка, перезапуск"},
		{"/status", "краткий статус: vault, портал, синк"},
		{"/url", "публичная ссылка портала"},
		{"/sync", "запустить синк vault"},
	})

	// уведомление о смене ссылки портала
	go watchURL(ctx, *portalURL, bot, lg.Printf)

	// команды: только владельцу (chat_id) и тем, кто в allowed
	allowed := append(cfg.Allowed, cfg.ChatID)
	offset := int64(0)
	lg.Printf("tgbot: слушаю команды (chat=%d allowed=%d)", cfg.ChatID, len(allowed))
	for {
		ups, err := bot.Poll(ctx, offset)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			lg.Printf("tgbot: poll: %v", err)
			time.Sleep(3 * time.Second)
			continue
		}
		for _, u := range ups {
			offset = u.ID + 1

			// нажатие инлайн-кнопки
			if cq := u.CallbackQuery; cq != nil {
				from := int64(0)
				if cq.From != nil {
					from = cq.From.ID
				}
				if from != cfg.ChatID && !contains64(allowed, from) {
					continue
				}
				menu.Serve(ctx, bot, cq)
				continue
			}

			m := u.Message
			if m == nil || m.Text == "" {
				continue
			}
			id := int64(0)
			if m.From != nil {
				id = m.From.ID
			}
			if id != cfg.ChatID && !contains64(allowed, id) {
				continue
			}
			fields := strings.Fields(m.Text)
			if len(fields) == 0 {
				continue
			}
			cmd := fields[0]
			// в группах Telegram присылает /menu@botname
			if i := strings.IndexByte(cmd, '@'); i > 0 {
				cmd = cmd[:i]
			}
			switch cmd {
			case "/menu", "/start", "/services":
				text, markup := menu.Home()
				if _, err := bot.Send(ctx, m.Chat.ID, text, markup); err != nil {
					lg.Printf("tgbot: меню: %v", err)
				}
			case "/url":
				link := readFile(*portalURL)
				if link == "" {
					link = "портал: ссылки нет (туннель не установлен?)"
				} else {
					link = "портал: " + link
				}
				if _, err := bot.Send(ctx, m.Chat.ID, link, nil); err != nil {
					lg.Printf("tgbot: /url: %v", err)
				}
			case "/status":
				if _, err := bot.Send(ctx, m.Chat.ID,
					serviceStatus()+"\n\nслужбы: /menu", nil); err != nil {
					lg.Printf("tgbot: /status: %v", err)
				}
			case "/sync":
				touch("/var/mobile/pixie/run/sync.now")
				if err := bot.Notify(ctx, "синк: триггер поставлен"); err != nil {
					lg.Printf("tgbot: /sync: %v", err)
				}
			default:
				text, markup := menu.Home()
				hint := "команды: /menu — службы, /url — ссылка портала, " +
					"/status — статус, /sync — синк vault\n\n"
				if _, err := bot.Send(ctx, m.Chat.ID, hint+text, markup); err != nil {
					lg.Printf("tgbot: меню: %v", err)
				}
			}
		}
	}
}

func contains64(list []int64, v int64) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func readFile(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func touch(p string) {
	_ = os.WriteFile(p, []byte(fmt.Sprint(time.Now().UnixNano())), 0o644)
}

// serviceStatus — краткий статус: vault/portal и синк из healthz и снимков.
func serviceStatus() string {
	var out []string
	client := &http.Client{Timeout: 4 * time.Second}
	if r, err := client.Get("http://127.0.0.1:8090/vault/healthz"); err == nil {
		r.Body.Close()
		out = append(out, "vault: ok")
	} else {
		out = append(out, "vault: НЕ отвечает")
	}
	if link := readFile("/var/mobile/pixie/run/portal.url"); link != "" {
		out = append(out, "portal: "+link)
	} else {
		out = append(out, "portal: сессии нет")
	}
	if _, err := os.Stat("/var/mobile/pixie/run/sync.lock"); err == nil {
		out = append(out, "синк: идёт прямо сейчас")
	} else {
		out = append(out, "синк: простаивает")
	}
	return strings.Join(out, "\n")
}

// watchURL — заметил смену ссылки портала → сообщил.
func watchURL(ctx context.Context, path string, bot *tgbot.Bot, logf func(string, ...any)) {
	var last string
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		cur := readFile(path)
		if cur == "" || cur == last {
			continue
		}
		first := last == ""
		last = cur
		msg := "портал: новая ссылка " + cur
		if first {
			msg = "портал: ссылка " + cur
		}
		if err := bot.Notify(ctx, msg); err != nil {
			logf("tgbot: notify: %v", err)
		} else {
			logf("tgbot: отправлена ссылка %s", cur)
		}
	}
}
