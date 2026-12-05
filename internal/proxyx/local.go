package proxyx

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"
)

// Локальные адреса телефона: если клиент просит CONNECT на один из них, идём
// напрямую, а не в туннель.
//
// Зачем: pixie-proxy часто ставят системным прокси, и тогда браузер отправляет
// через него вообще всё — включая запрос к самой панели (http://192.168.1.10:8081).
// В туннеле этот адрес недостижим (CONNECT выполняет удалённый SSH-сервер),
// поэтому панель «не открывается», хотя процесс жив. Локальные адреса обязаны
// ходить по петле и по своему интерфейсу.
var (
	localMu   sync.Mutex
	localAt   time.Time
	localIPs  = map[netip.Addr]struct{}{}
	localName string
)

const localCacheTTL = 30 * time.Second

// localAddrSet возвращает адреса всех интерфейсов (плюс петлю) и имя хоста из
// кэша: набор меняется только при переподключении Wi-Fi, а спрашивать ядро на
// каждое соединение незачем.
func localAddrSet() (map[netip.Addr]struct{}, string) {
	localMu.Lock()
	defer localMu.Unlock()
	if time.Since(localAt) < localCacheTTL && len(localIPs) > 0 {
		return localIPs, localName
	}

	ips := map[netip.Addr]struct{}{
		netip.MustParseAddr("127.0.0.1"): {},
		netip.MustParseAddr("::1"):       {},
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			var ipnet *net.IPNet
			switch v := a.(type) {
			case *net.IPNet:
				ipnet = v
			case *net.IPAddr:
				ipnet = &net.IPNet{IP: v.IP}
			default:
				continue
			}
			if ip, ok := netip.AddrFromSlice(ipnet.IP); ok {
				ips[ip.Unmap()] = struct{}{}
			}
		}
	}
	name, _ := os.Hostname()

	localIPs, localName, localAt = ips, strings.ToLower(name), time.Now()
	return localIPs, localName
}

// isLocalTarget отвечает, указывает ли host:port на сам телефон.
func isLocalTarget(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	host = strings.ToLower(strings.TrimSpace(host))

	ips, name := localAddrSet()
	if name != "" && (host == name || host == name+".local") {
		return true
	}
	if host == "localhost" {
		return true
	}
	// Отрезаем зону у link-local: fe80::1%en0.
	if i := strings.IndexByte(host, '%'); i > 0 {
		host = host[:i]
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		_, ok := ips[ip.Unmap()]
		return ok
	}
	return false
}

// bypassLocal оборачивает туннельный dialer: адреса этого же телефона
// (петля, свои интерфейсы, своё имя) обслуживаются обычным dial напрямую.
// Всё остальное, включая чужие адреса локальной сети, по-прежнему уходит в
// туннель — иначе сломается доступ к LAN за SSH-сервером.
func bypassLocal(dial dialFunc) dialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if isLocalTarget(addr) {
			d := &net.Dialer{Timeout: 10 * time.Second}
			return d.DialContext(ctx, network, addr)
		}
		return dial(ctx, network, addr)
	}
}

// ErrLocalTargetForbidden — клиент не с петли попросил адрес самого телефона.
var ErrLocalTargetForbidden = errors.New("локальный адрес телефона разрешён только с петли")

// guardLocalTarget закрывает «прокси в самого себя». Без него открытый
// SOCKS/HTTP-прокси (1081/1083) работает как бесплатный вход в панель
// (:8081) и vault (:8090): CONNECT 127.0.0.1:8081 выполняется уже на
// телефоне, в обход пароля и Funnel. Клиентам с петли (системный прокси
// самого телефона) локальные адреса по-прежнему нужны.
func guardLocalTarget(client net.Addr, target string) error {
	if !isLocalTarget(target) {
		return nil
	}
	if clientIsLoopback(client) {
		return nil
	}
	return ErrLocalTargetForbidden
}

// clientIsLoopback — пришёл ли клиент с 127.0.0.1/::1.
func clientIsLoopback(addr net.Addr) bool {
	if addr == nil {
		return false
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		host = addr.String()
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if i := strings.IndexByte(host, '%'); i > 0 {
		host = host[:i]
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return ip.IsLoopback()
}
