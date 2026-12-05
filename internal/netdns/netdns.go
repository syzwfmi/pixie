// Package netdns — резолвер для окружений, где нет /etc/resolv.conf.
//
// Обычный Linux и iOS читают /etc/resolv.conf, и там трогать нечего. На Android
// файла нет вообще: Bionic спрашивает DNS у netd через binder, а статический
// Go-бинарь читает /etc/resolv.conf сам и, не найдя его, берёт сервер по
// умолчанию — 127.0.0.1 и ::1. На телефоне там никто не слушает, поэтому любое
// имя падает с «read udp [::1]:53: connection refused». Именно из-за этого
// панель не могла зарегистрировать аккаунт WARP: api.cloudflareclient.com не
// резолвился, хотя сеть и обычные приложения работали.
//
// Решение: если системного конфига нет, подменить net.DefaultResolver на такой,
// который говорит с настоящим DNS. Серверы берутся из PIXIE_DNS (например,
// PIXIE_DNS=192.168.1.1 — роутер с локальными именами), иначе из публичных.
// Перед подменой серверы проверяются настоящим запросом, так что мёртвый DNS
// не будет молча выбран. Если /etc/resolv.conf есть — не делаем ничего.
package netdns

import (
	"context"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// EnvDNS — список DNS-серверов через запятую: "192.168.1.1,1.1.1.1".
	// Допускается явный порт: "192.168.1.1:5353". Нужен, когда публичный DNS
	// в сети недоступен, а локальный резолвер знает имена.
	EnvDNS = "PIXIE_DNS"

	systemResolv = "/etc/resolv.conf"
	probeName    = "cloudflare.com"
	dnsPort      = "53"

	probeTimeout = 4 * time.Second
	dialTimeout  = 5 * time.Second
)

// publicDNS — что пробуем, если PIXIE_DNS не задан. Разные операторы, чтобы
// один заблокированный сервер не оставил панель без имён.
var publicDNS = []string{"1.1.1.1", "8.8.8.8", "9.9.9.9"}

var (
	mu     sync.Mutex
	active string
)

// Install подменяет net.DefaultResolver, если системного резолвера нет.
// Возвращает true, если подмена произошла. logf может быть nil.
func Install(logf func(string, ...any)) bool {
	mu.Lock()
	defer mu.Unlock()

	if active != "" {
		return false
	}
	// Системный конфиг есть — Go справится сам, вмешиваться незачем
	// (iOS, обычный Linux, macOS c /etc/resolv.conf).
	if len(readResolv(systemResolv)) > 0 {
		return false
	}

	list := candidates(os.Getenv(EnvDNS), publicDNS)
	if len(list) == 0 {
		return false
	}
	for _, server := range list {
		if !probe(server, logf) {
			continue
		}
		chosen := server
		net.DefaultResolver = &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				d := net.Dialer{Timeout: dialTimeout}
				return d.DialContext(ctx, network, chosen)
			},
		}
		active = chosen
		logf2(logf, "netdns: /etc/resolv.conf нет, имена резолвит %s", chosen)
		return true
	}
	logf2(logf, "netdns: ни один DNS не ответил (%s), имена работать не будут — "+
		"задайте %s", strings.Join(list, ", "), EnvDNS)
	return false
}

// Active — выбранный сервер ("" если подмена не делалась). Для тестов и логов.
func Active() string {
	mu.Lock()
	defer mu.Unlock()
	return active
}

// readResolv — nameserver'ы из файла в формате resolv.conf.
func readResolv(path string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "nameserver" {
			out = append(out, f[1])
		}
	}
	return out
}

// candidates — список серверов host:port без повторов: сначала из переменной,
// потом публичные.
func candidates(env string, fallback []string) []string {
	var all []string
	for _, part := range strings.Split(env, ",") {
		if p := strings.TrimSpace(part); p != "" {
			all = append(all, hostPort(p))
		}
	}
	for _, p := range fallback {
		all = append(all, hostPort(p))
	}
	seen := make(map[string]bool, len(all))
	out := all[:0]
	for _, s := range all {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// hostPort добавляет :53, если порт не задан. Скобки для IPv6 расставляет
// JoinHostPort, поэтому "2606:4700::1111" превращается в "[2606:4700::1111]:53".
func hostPort(s string) string {
	if _, _, err := net.SplitHostPort(s); err == nil {
		return s
	}
	return net.JoinHostPort(strings.Trim(s, "[]"), dnsPort)
}

// probe проверяет, что сервер действительно отвечает на запросы.
// UDP-«соединение» устанавливается и с мёртвым сервером, поэтому нужен
// настоящий запрос: иначе выберем первый из списка и останемся без имён.
func probe(server string, logf func(string, ...any)) bool {
	r := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: dialTimeout}
			return d.DialContext(ctx, network, server)
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	if _, err := r.LookupHost(ctx, probeName); err != nil {
		logf2(logf, "netdns: %s не ответил: %v", server, err)
		return false
	}
	return true
}

func logf2(logf func(string, ...any), format string, args ...any) {
	if logf != nil {
		logf(format, args...)
	}
}
