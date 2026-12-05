// Package dataroot — раскладка каталогов данных pixie вне iOS.
//
// На iOS пути зашиты в plist'ы (/var/mobile/pixie/...), а на Android модуль
// KernelSU переживает обновление только в /data/adb/pixie, поэтому все
// компоненты получают один флаг -root и выводят остальные пути из него:
//
//	<root>/etc/proxy.json          конфиг прокси (правит панель)
//	<root>/etc/panel-auth.json     пароль панели
//	<root>/etc/supervisor.json     список детей супервизора
//	<root>/etc/tgws/secret.hex     секрет tg-ws (ссылка tg:// не должна меняться)
//	<root>/run/supervisor.sock     unix-сокет супервизора
//	<root>/run/{proxy,pxe}.json    снимки состояния компонентов
//	<root>/logs/*.log              логи
//
// Пакет не импортирует ничего из pixie, поэтому им пользуются и панель, и
// прокси, и супервизор.
package dataroot

import (
	"net"
	"os"
	"path/filepath"
)

// DefaultDir — каталог данных модуля по умолчанию на Android.
const DefaultDir = "/data/adb/pixie"

// Root — корень данных. Нулевое значение ведёт себя как DefaultDir.
type Root struct {
	Dir string
}

// New возвращает корень по пути; пустой путь — DefaultDir.
func New(dir string) Root {
	if dir == "" {
		dir = DefaultDir
	}
	return Root{Dir: dir}
}

// File собирает путь внутри корня.
func (r Root) File(elem ...string) string {
	base := r.Dir
	if base == "" {
		base = DefaultDir
	}
	return filepath.Join(append([]string{base}, elem...)...)
}

// Etc — файл в etc/ (конфиги; переживают обновление модуля).
func (r Root) Etc(name string) string { return r.File("etc", name) }

// Run — файл в run/ (сокеты, pid-файлы, снимки состояния).
func (r Root) Run(name string) string { return r.File("run", name) }

// Log — файл в logs/.
func (r Root) Log(name string) string { return r.File("logs", name) }

// Supervisord — путь unix-сокета супервизора.
func (r Root) Supervisord() string { return r.Run("supervisor.sock") }

// MkdirAll создаёт etc/run/logs и приводит права к «только владельцу».
func (r Root) MkdirAll() error {
	for _, dir := range []string{r.File("etc"), r.File("run"), r.File("logs")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// DetectIPv4 — адрес телефона для ссылок и баннера панели.
//
// На Android адрес меняется при каждом переключении сети, поэтому константа
// тут не годится. Предпочитаем частные адреса Wi-Fi: 192.168.x.x, затем
// 10.x, затем 172.16-31.x; 100.64/10 (CGNAT, Tailscale) и публичные — в
// последнюю очередь, чтобы в ссылке не оказался VPN-адрес.
func DetectIPv4() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	best, bestScore := "", -1
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		ip4 := ip.To4()
		if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsUnspecified() {
			continue
		}
		score := scoreIPv4(ip4)
		if score > bestScore {
			best, bestScore = ip4.String(), score
		}
	}
	return best
}

func scoreIPv4(ip net.IP) int {
	switch {
	case ip[0] == 192 && ip[1] == 168:
		return 4
	case ip[0] == 10:
		return 3
	case ip[0] == 172 && ip[1] >= 16 && ip[1] < 32:
		return 2
	case ip[0] == 100 && ip[1] >= 64 && ip[1] < 128:
		return 0
	default:
		return 1
	}
}
