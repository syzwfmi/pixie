// Package tgbot — Telegram-бот pixie: уведомления, команды и инлайн-меню
// через Bot API.
//
// Транспорт: HTTP Bot API (api.telegram.org) через локальный SOCKS5 (warp :1082)
// — Telegram напрямую с телефона недоступен, а warp-выход уже есть и поднят
// панелью.
//
// Две роли:
//   - уведомления: Notify() — отправка строки в chat_id (используется
//     portal'ом при ротации публичной ссылки и sync-модулем при сбоях);
//   - команды и меню: long-poll getUpdates — /url, /status, /sync, /menu,
//     инлайн-кнопки служб (start/stop/restart) в menu.go.
//
// Всё работает без fork/exec — чистые HTTP-вызовы из Go.
package tgbot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"golang.org/x/net/proxy"
)

// Config — etc/tgbot.json. Токен/chat_id можно унаследовать из notify.json.
type Config struct {
	Enabled  bool   `json:"enabled"`
	BotToken string `json:"bot_token"`       // из BotFather
	ChatID   int64  `json:"chat_id"`         // куда слать уведомления
	Proxy    string `json:"proxy,omitempty"` // socks5://127.0.0.1:1082
	// Allowed — id пользователей, которым отвечать на команды; пусто — никому.
	Allowed []int64 `json:"allowed,omitempty"`
}

// Load читает конфиг; пустые bot_token/chat_id подтягиваются из notify.json.
func Load(path, notifyPath string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("конфиг %s: %w", path, err)
	}
	if nb, err := os.ReadFile(notifyPath); err == nil {
		var n struct {
			BotToken string `json:"bot_token"`
			ChatID   int64  `json:"chat_id"`
			Proxy    string `json:"proxy"`
		}
		if json.Unmarshal(nb, &n) == nil {
			if c.BotToken == "" {
				c.BotToken = n.BotToken
			}
			if c.ChatID == 0 {
				c.ChatID = n.ChatID
			}
			if c.Proxy == "" && n.Proxy != "" {
				c.Proxy = n.Proxy
			}
		}
	}
	if c.Proxy == "" {
		c.Proxy = "socks5://127.0.0.1:1082"
	}
	return c, nil
}

// Bot — клиент Bot API.
type Bot struct {
	cfg  Config
	api  string
	http *http.Client
	logf func(string, ...any)
}

// New создаёт бота; прокси берётся из конфига.
func New(cfg Config, logf func(string, ...any)) *Bot {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	transport := &http.Transport{}
	if cfg.Proxy != "" {
		if d, err := proxyAddr(cfg.Proxy); err == nil {
			transport.DialContext = d
		}
	}
	return &Bot{
		cfg:  cfg,
		api:  "https://api.telegram.org/bot" + cfg.BotToken,
		http: &http.Client{Timeout: 70 * time.Second, Transport: transport},
		logf: logf,
	}
}

// ChatID — куда бот шлёт уведомления.
func (b *Bot) ChatID() int64 { return b.cfg.ChatID }

// Alive — быстрая проверка транспорта: getMe.
func (b *Bot) Alive(ctx context.Context) error {
	return b.call(ctx, "getMe", nil, nil)
}

// SetCommands публикует список команд в меню Telegram (кнопка «/»).
func (b *Bot) SetCommands(ctx context.Context, cmds [][2]string) error {
	type command struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	list := make([]command, 0, len(cmds))
	for _, c := range cmds {
		list = append(list, command{Command: c[0], Description: c[1]})
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return b.call(ctx, "setMyCommands", url.Values{"commands": {string(raw)}}, nil)
}

// Notify отправляет текст в chat_id (Markdown off — простой текст).
func (b *Bot) Notify(ctx context.Context, text string) error {
	if b.cfg.BotToken == "" || b.cfg.ChatID == 0 {
		return fmt.Errorf("tgbot: не задан токен/chat_id")
	}
	_, err := b.Send(ctx, b.cfg.ChatID, text, nil)
	return err
}

// Send отправляет сообщение и возвращает message_id.
func (b *Bot) Send(ctx context.Context, chatID int64, text string, m *Markup) (int64, error) {
	v := url.Values{
		"chat_id":                  {fmt.Sprint(chatID)},
		"text":                     {text},
		"disable_web_page_preview": {"true"},
	}
	if m != nil {
		v.Set("reply_markup", m.JSON())
	}
	var out Message
	if err := b.call(ctx, "sendMessage", v, &out); err != nil {
		return 0, err
	}
	return out.ID, nil
}

// Edit правит текст и клавиатуру уже отправленного сообщения.
func (b *Bot) Edit(ctx context.Context, chatID, messageID int64, text string, m *Markup) error {
	v := url.Values{
		"chat_id":                  {fmt.Sprint(chatID)},
		"message_id":               {fmt.Sprint(messageID)},
		"text":                     {text},
		"disable_web_page_preview": {"true"},
	}
	if m != nil {
		v.Set("reply_markup", m.JSON())
	}
	return b.call(ctx, "editMessageText", v, nil)
}

// Answer отвечает на нажатие кнопки; text — всплывающая подсказка.
func (b *Bot) Answer(ctx context.Context, callbackID, text string) error {
	v := url.Values{"callback_query_id": {callbackID}}
	if text != "" {
		v.Set("text", text)
	}
	return b.call(ctx, "answerCallbackQuery", v, nil)
}

// Button — кнопка инлайн-клавиатуры: либо callback_data, либо url.
type Button struct {
	Text string `json:"text"`
	Data string `json:"callback_data,omitempty"`
	URL  string `json:"url,omitempty"`
}

// Markup — инлайн-клавиатура под сообщением.
type Markup struct {
	Inline [][]Button
}

// JSON — сериализация для reply_markup.
func (m *Markup) JSON() string {
	if m == nil || len(m.Inline) == 0 {
		return ""
	}
	raw, err := json.Marshal(struct {
		InlineKeyboard [][]Button `json:"inline_keyboard"`
	}{m.Inline})
	if err != nil {
		return ""
	}
	return string(raw)
}

// User — автор сообщения/нажатия.
type User struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
}

// Chat — чат, в котором лежит сообщение.
type Chat struct {
	ID int64 `json:"id"`
}

// Message — сообщение бота или пользователя.
type Message struct {
	ID   int64  `json:"message_id"`
	Chat Chat   `json:"chat"`
	From *User  `json:"from"`
	Text string `json:"text"`
}

// CallbackQuery — нажатие инлайн-кнопки.
type CallbackQuery struct {
	ID      string   `json:"id"`
	From    *User    `json:"from"`
	Data    string   `json:"data"`
	Message *Message `json:"message"`
}

// Update — одно входящее обновление бота.
type Update struct {
	ID            int64          `json:"update_id"`
	Message       *Message       `json:"message"`
	CallbackQuery *CallbackQuery `json:"callback_query"`
}

// Poll — long-poll getUpdates: блокируется до появления сообщений/таймаута.
func (b *Bot) Poll(ctx context.Context, offset int64) ([]Update, error) {
	v := url.Values{"timeout": {"25"}, "offset": {fmt.Sprint(offset)}}
	var res []Update
	if err := b.call(ctx, "getUpdates", v, &res); err != nil {
		return nil, err
	}
	return res, nil
}

// call — HTTP-вызов Bot API с URL-формой; ctx управляет и сокетом.
func (b *Bot) call(ctx context.Context, method string, form url.Values, out any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.api+"/"+method, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := b.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	bb, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	var env struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(bb, &env); err != nil {
		return fmt.Errorf("tgbot %s: %d: %s", method, resp.StatusCode, trim(string(bb), 200))
	}
	if !env.OK {
		return fmt.Errorf("tgbot %s: %s", method, env.Description)
	}
	if out != nil && len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, out); err != nil {
			return fmt.Errorf("tgbot %s: разбор result: %w", method, err)
		}
	}
	return nil
}

func trim(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// proxyAddr — "socks5://host:port" → dialer через x/net/proxy.
func proxyAddr(p string) (func(ctx context.Context, network, addr string) (net.Conn, error), error) {
	p = strings.TrimPrefix(p, "socks5://")
	d, err := proxy.SOCKS5("tcp", p, nil, proxy.Direct)
	if err != nil {
		return nil, err
	}
	if cd, ok := d.(proxy.ContextDialer); ok {
		return cd.DialContext, nil
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		return d.Dial(network, addr)
	}, nil
}
