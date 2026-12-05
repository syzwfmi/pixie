package tgbot

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"pixie/internal/svc"
)

// Menu — инлайн-меню бота: список служб pixie и карточка каждой.
//
// Это сознательно «панель без деталей»: состояние, start/stop/restart и хвост
// лога. Порты, клиенты NBD/NFS и настройки остаются в веб-панели. Набор юнитов
// задаёт вызывающий, поэтому меню не знает, из какой сборки запущено.
type Menu struct {
	Units []svc.Unit
	// PortalURL отдаёт актуальную публичную ссылку портала ("" — нет).
	PortalURL func() string
	// PanelURL — адрес панели для кнопки-ссылки ("" — кнопки нет).
	PanelURL string
	// NoStop — службы, которые нельзя останавливать из бота: имя → причина.
	// Через warpp бот сам говорит с Telegram, поэтому «остановить» его из чата
	// означало бы замолчать навсегда.
	NoStop map[string]string
	Logf   func(string, ...any)
}

// callback_data: Telegram разрешает 64 байта, метки служб укладываются с запасом.
const (
	cbHome   = "h"
	cbCard   = "s|"
	cbAct    = "a|"
	cbLog    = "l|"
	cbPortal = "p"
)

var (
	verbProgress = map[string]string{"start": "запускаю", "stop": "останавливаю", "restart": "перезапускаю"}
	verbDone     = map[string]string{"start": "запущена", "stop": "остановлена", "restart": "перезапущена"}
)

func (m *Menu) logf(format string, args ...any) {
	if m.Logf != nil {
		m.Logf(format, args...)
	}
}

func (m *Menu) portal() string {
	if m.PortalURL == nil {
		return ""
	}
	return strings.TrimSpace(m.PortalURL())
}

// Home — главное меню: сколько служб запущено и кнопки по службам.
func (m *Menu) Home() (string, *Markup) {
	var up int
	var rows [][]Button
	var row []Button
	for _, u := range m.Units {
		st := svc.Status(u)
		mark := "○"
		if st.PID > 0 {
			mark = "●"
			up++
		}
		row = append(row, Button{Text: mark + " " + u.Name, Data: cbCard + u.Name})
		if len(row) == 2 {
			rows = append(rows, row)
			row = nil
		}
	}
	if len(row) > 0 {
		rows = append(rows, row)
	}
	nav := []Button{{Text: "↻ обновить", Data: cbHome}}
	if link := m.portal(); link != "" {
		// pinggy отдаёт tcp://host:port — это не кликабельный URL для Telegram,
		// такую ссылку бот присылает текстом по кнопке.
		if isWebURL(link) {
			nav = append(nav, Button{Text: "портал", URL: link})
		} else {
			nav = append(nav, Button{Text: "портал", Data: cbPortal})
		}
	}
	if m.PanelURL != "" {
		nav = append(nav, Button{Text: "панель", URL: m.PanelURL})
	}
	rows = append(rows, nav)
	head := fmt.Sprintf("pixie · службы\nзапущено %d из %d", up, len(m.Units))
	return head, &Markup{Inline: rows}
}

// Card — карточка службы. note — строка-итог после действия (может быть пустой).
func (m *Menu) Card(name, note string) (string, *Markup, bool) {
	u, ok := svc.Find(m.Units, name)
	if !ok {
		return "", nil, false
	}
	st := svc.Status(u)
	up := st.PID > 0

	var b strings.Builder
	if note != "" {
		b.WriteString(note)
		b.WriteString("\n\n")
	}
	b.WriteString(u.Name)
	if u.Desc != "" {
		b.WriteString(" — ")
		b.WriteString(u.Desc)
	}
	b.WriteString("\n")
	b.WriteString(stateLine(st))
	b.WriteString("\n")
	b.WriteString(u.Label)

	var rows [][]Button
	var act []Button
	if up {
		if u.CanStop && m.NoStop[u.Name] == "" {
			act = append(act, Button{Text: "■ остановить", Data: cbAct + "stop|" + u.Name})
		}
		act = append(act, Button{Text: "↻ перезапустить", Data: cbAct + "restart|" + u.Name})
	} else {
		act = append(act, Button{Text: "▶ запустить", Data: cbAct + "start|" + u.Name})
	}
	rows = append(rows, act)
	rows = append(rows, []Button{
		{Text: "🧾 лог", Data: cbLog + u.Name},
		{Text: "← службы", Data: cbHome},
	})
	return b.String(), &Markup{Inline: rows}, true
}

// Serve обрабатывает нажатие кнопки: сразу отвечает на callback, затем правит
// сообщение. Доступ уже проверен вызывающим (владелец чата).
func (m *Menu) Serve(ctx context.Context, b *Bot, cq *CallbackQuery) {
	chatID, msgID := int64(0), int64(0)
	if cq.Message != nil {
		chatID, msgID = cq.Message.Chat.ID, cq.Message.ID
	}
	answer := func(text string) {
		if err := b.Answer(ctx, cq.ID, text); err != nil {
			m.logf("меню: answer: %v", err)
		}
	}
	edit := func(text string, mk *Markup) {
		if chatID == 0 || msgID == 0 {
			if _, err := b.Send(ctx, chatID, text, mk); err != nil {
				m.logf("меню: send: %v", err)
			}
			return
		}
		if err := m.edit(ctx, b, chatID, msgID, text, mk); err != nil {
			m.logf("меню: edit %d: %v", msgID, err)
		}
	}

	kind, action, name := parseCallback(cq.Data)
	switch kind {
	case "act":
		u, ok := svc.Find(m.Units, name)
		if !ok {
			answer("неизвестная служба")
			return
		}
		if _, known := verbProgress[action]; !known {
			answer("неизвестное действие")
			return
		}
		if action == "stop" {
			if !u.CanStop {
				answer("эту службу нельзя остановить")
				return
			}
			if why := m.NoStop[u.Name]; why != "" {
				answer("нельзя: " + why)
				return
			}
		}
		answer(verbProgress[action] + " " + u.Name + "…")
		out, err := doAction(action, u)
		note := "✔ " + verbDone[action] + " " + u.Name
		if err != nil {
			note = "✖ " + verbProgress[action] + " " + u.Name + ": " + brief(out, err)
		}
		m.logf("меню: %s %s: err=%v %s", action, u.Name, err, strings.TrimSpace(out))
		text, mk, ok := m.Card(name, note)
		if ok {
			edit(text, mk)
		}
	case "log":
		u, ok := svc.Find(m.Units, name)
		if !ok {
			answer("неизвестная служба")
			return
		}
		answer("лог " + u.Name)
		log := tailLog(u)
		if log == "" {
			log = "пусто или недоступно: " + strings.Join(u.Logs, ", ")
		}
		if _, err := b.Send(ctx, chatID, u.Name+" · лог\n\n"+log, nil); err != nil {
			m.logf("меню: лог %s: %v", u.Name, err)
		}
	case "portal":
		answer("")
		link := m.portal()
		text := "портал: " + link
		if link == "" {
			text = "портал: ссылки нет (туннель не установлен?)"
		}
		if _, err := b.Send(ctx, chatID, text, nil); err != nil {
			m.logf("меню: портал: %v", err)
		}
	case "card":
		text, mk, ok := m.Card(name, "")
		if !ok {
			answer("неизвестная служба")
			return
		}
		answer("")
		edit(text, mk)
	case "home":
		answer("")
		text, mk := m.Home()
		edit(text, mk)
	default:
		answer("кнопка устарела, откройте /menu")
	}
}

// edit правит сообщение. Рестарт warpp рвёт SOCKS-канал самого бота, поэтому
// первые секунды edit может не проходить — повторяем. Если сообщение удалили
// или оно слишком старое, отправляем новое.
func (m *Menu) edit(ctx context.Context, b *Bot, chatID, msgID int64, text string, mk *Markup) error {
	var err error
	for i := 0; i < 4; i++ {
		err = b.Edit(ctx, chatID, msgID, text, mk)
		if err == nil || strings.Contains(err.Error(), "not modified") {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(i+1) * 600 * time.Millisecond):
		}
	}
	if _, e := b.Send(ctx, chatID, text, mk); e == nil {
		return nil
	}
	return err
}

func doAction(action string, u svc.Unit) (string, error) {
	switch action {
	case "start":
		return svc.Start(u)
	case "stop":
		return svc.Stop(u)
	case "restart":
		return svc.Restart(u)
	}
	return "", fmt.Errorf("неизвестное действие %q", action)
}

// parseCallback разбирает callback_data на вид и аргументы.
func parseCallback(data string) (kind, action, name string) {
	switch {
	case data == "" || data == cbHome:
		return "home", "", ""
	case strings.HasPrefix(data, cbCard):
		return "card", "", strings.TrimPrefix(data, cbCard)
	case strings.HasPrefix(data, cbAct):
		parts := strings.SplitN(strings.TrimPrefix(data, cbAct), "|", 2)
		if len(parts) != 2 {
			return "bad", "", ""
		}
		return "act", parts[0], parts[1]
	case strings.HasPrefix(data, cbLog):
		return "log", "", strings.TrimPrefix(data, cbLog)
	case data == cbPortal:
		return "portal", "", ""
	}
	return "bad", "", ""
}

// isWebURL — годится ли ссылка в URL-кнопку Telegram (tcp:// — нет).
func isWebURL(s string) bool {
	p := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://")
}

func stateLine(st svc.State) string {
	switch {
	case st.Err != "":
		return "○ не загружена в launchd"
	case st.PID > 0:
		line := "● запущена · pid " + strconv.Itoa(st.PID)
		if st.Uptime != "" {
			line += " · up " + st.Uptime
		}
		if st.LastExit != 0 {
			line += " · exit " + strconv.Itoa(st.LastExit)
		}
		return line
	default:
		line := "○ остановлена"
		if st.State != "" {
			line += " (" + st.State + ")"
		}
		return line
	}
}

// tailLog читает последние строки лога, не затягивая в память весь файл.
func tailLog(u svc.Unit) string {
	if len(u.Logs) == 0 {
		return ""
	}
	f, err := os.Open(u.Logs[0])
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	const window = 64 << 10
	off := st.Size() - window
	if off < 0 {
		off = 0
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(f, window))
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if off > 0 && len(lines) > 1 {
		lines = lines[1:] // первая строка обрезана окном
	}
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	out := strings.Join(lines, "\n")
	if len(out) > 3500 {
		out = "…" + out[len(out)-3500:]
	}
	return out
}

// brief — человеческая причина сбоя: последняя строка вывода launchctl, иначе
// текст ошибки.
func brief(out string, err error) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) > 0 {
		if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
			return clip(last)
		}
	}
	return clip(err.Error())
}

func clip(s string) string {
	if len(s) > 200 {
		return s[:200] + "…"
	}
	return s
}
