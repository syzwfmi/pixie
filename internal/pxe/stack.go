// Package pxe — PXE-стек: proxyDHCP, boot server, TFTP, NBD-экспорты rootfs и
// NFS-зеркало /persist.
//
// Пакет самодостаточен: он не знает ни про панель, ни про туннели, ни про то,
// какой бинарник его запускает. Наружу торчат только Config, New, Export и
// методы Stack.Serve*, поэтому `cmd/pixie-proxy` может не собирать его вовсе.
//
// HTTP-раздача boot.ipxe/kernel/initrd живёт не здесь, а в internal/web:
// это обычный статический сервер на том же порту, что и панель.
package pxe

import (
	"log"
	"net"
)

// Config — всё, что нужно PXE-стеку для работы.
type Config struct {
	IP       string // адрес телефона: siaddr и option 66
	TFTPRoot string
	NFSRoot  string
	NFSPort  int

	DHCPPort int
	BootPort int
	TFTPPort int

	IPXEURL  string // http://<ip>/boot.ipxe
	BootBIOS string // undionly.kpxe
	BootEFI  string // ipxe.efi

	// Полный DHCP для PXE-клиентов. Если DHCPPoolStart не nil, адрес выдаём
	// сами (см. ServeProxyDHCP); иначе остаёмся чистым proxyDHCP.
	DHCPPoolStart net.IP
	DHCPPoolEnd   net.IP
	DHCPMask      string // dotted quad маски, "" = /24
	DHCPGateway   string // option 3, "" = не отдавать
	DHCPDNS       string // option 6, "" = как шлюз
	DHCPLease     int    // секунды, 0 = 3600

	Allow []*net.IPNet // CIDR для NBD/NFS; пусто = всем

	// Logf отдаёт логгер по имени сервиса ("dhcp", "nbd-root", "nfs", …) —
	// тот же префикс и файл, что у остальных сервисов процесса.
	Logf func(name string) *log.Logger
}

// Stack — набор PXE-сервисов. Каждый метод блокирующий и рассчитан на
// собственную горутину с рестартом (её держит вызывающий код).
type Stack struct{ cfg Config }

func New(cfg Config) *Stack { return &Stack{cfg: cfg} }

func (s *Stack) logger(name string) *log.Logger {
	if s.cfg.Logf == nil {
		return log.New(nullWriter{}, "["+name+"] ", log.LstdFlags)
	}
	return s.cfg.Logf(name)
}

// Client — живые клиентские соединения по сервису. Панель показывает по ним,
// кого оборвёт перезапуск процесса.
type Client struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

// Clients отдаёт счётчики NBD/NFS.
func Clients() []Client {
	var out []Client
	for _, n := range []string{"nbd-root", "nbd-live", "nfs"} {
		out = append(out, Client{Name: n, Count: gauge(n).Load()})
	}
	return out
}

type nullWriter struct{}

func (nullWriter) Write(p []byte) (int, error) { return len(p), nil }
