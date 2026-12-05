package proxyx

// dialer.go — общий выход в интернет для WARP-туннелей (WireGuard и MASQUE):
// gVisor netstack плюс собственный DNS-клиент поверх туннеля.
//
// Общий он потому, что SOCKS-листенеру всё равно, чем именно поднят туннель:
// ему нужен только DialContext. DNS спрашиваем внутри туннеля: если резолвить
// имена обычным резолвером телефона, трафик утекает мимо WARP.

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/tun/netstack"
)

// tunnelStat — состояние туннеля для панели.
type tunnelStat struct {
	Since    time.Time // когда установлено соединение (или последний handshake)
	State    string    // off | connecting | tunnel | error
	Endpoint string
	Method   string // h3/ipv6 2606:4700:103::2:443 — каким профилем поднят
	Rx       int64
	Tx       int64
	Error    string
}

// warpEgress — то, чем пользуется SOCKS-листенер: любой из WARP-туннелей.
type warpEgress interface {
	DialContext(ctx context.Context, network, addr string) (net.Conn, error)
	Stats() tunnelStat
	Close()
}

type dnsEntry struct {
	addrs []netip.Addr
	exp   time.Time
}

// tunDialer — выход в интернет поверх туннеля. Как именно создаются сокеты,
// задают dialTCP/dialUDP: либо gVisor netstack (userspace), либо ядро,
// привязанное к utun. Логика выбора адресов, гонки и DNS общая.
type tunDialer struct {
	name    string
	dialTCP func(ctx context.Context, ap netip.AddrPort) (net.Conn, error)
	dialUDP func(ap netip.AddrPort) (net.Conn, error)
	dns     []netip.Addr
	// v4only — в utun-режиме интерфейсу назначен только IPv4-адрес, и
	// IPv6-адреса назначения гарантированно не поднимутся: не тратим на них
	// 4-секундный бюджет.
	v4only bool

	mu    sync.Mutex
	cache map[string]dnsEntry
}

func newTunDialer(name string, tnet *netstack.Net, dns []netip.Addr) *tunDialer {
	if len(dns) == 0 {
		dns = []netip.Addr{netip.MustParseAddr("1.1.1.1")}
	}
	return &tunDialer{
		name: name, dns: dns, cache: make(map[string]dnsEntry),
		dialTCP: func(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
			return tnet.DialContextTCPAddrPort(ctx, ap)
		},
		dialUDP: func(ap netip.AddrPort) (net.Conn, error) {
			return tnet.DialUDP(nil, net.UDPAddrFromAddrPort(ap))
		},
	}
}

func (d *tunDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if network != "tcp" && network != "tcp4" && network != "tcp6" {
		return nil, fmt.Errorf("%s: %s не поддерживается (только tcp)", d.name, network)
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("%s: плохой порт %q", d.name, portStr)
	}

	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip.Unmap()}
	} else {
		addrs, err = d.resolve(ctx, host)
		if err != nil {
			return nil, err
		}
	}

	// Сначала все IPv6-адреса, и только если ни один не поднялся — IPv4:
	// из-под WARP IPv4-адреса Google (YouTube, googlevideo) принимают TCP и
	// молча умирают на TLS, поэтому «быстрый» IPv4 в гонке только вредит.
	var v6, v4 []netip.Addr
	for _, a := range addrs {
		if a.Unmap().Is4() {
			v4 = append(v4, a)
		} else {
			v6 = append(v6, a)
		}
	}
	if d.v4only {
		// На utun назначен только IPv4: IPv6-адреса назначения всё равно
		// не поднимутся, поэтому не тратим на них v6Budget.
		v6 = nil
	}

	var lastErr error
	if len(v6) > 0 {
		c, err := d.race(ctx, v6, uint16(port), v6Budget)
		if err == nil {
			return c, nil
		}
		lastErr = err
	}
	if len(v4) > 0 {
		c, err := d.race(ctx, v4, uint16(port), 0)
		if err == nil {
			return c, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("%s: нет адресов для %s", d.name, host)
	}
	return nil, lastErr
}

// race параллельно пробует адреса одного семейства; первый успешный
// выигрывает, остальные соединения закрываются. budget=0 — без своего
// таймаута, только контекст вызывающего.
func (d *tunDialer) race(ctx context.Context, list []netip.Addr, port uint16, budget time.Duration) (net.Conn, error) {
	if len(list) == 0 {
		return nil, errors.New("нет адресов")
	}
	type dialRes struct {
		c   net.Conn
		err error
	}
	rctx, cancel := context.WithCancel(ctx)
	if budget > 0 {
		cancel()
		rctx, cancel = context.WithTimeout(ctx, budget)
	}
	defer cancel()

	ch := make(chan dialRes, len(list))
	for _, a := range list {
		go func(ap netip.AddrPort) {
			c, err := d.dialTCP(rctx, ap)
			ch <- dialRes{c: c, err: err}
		}(netip.AddrPortFrom(a.Unmap(), port))
	}

	var lastErr error
	for i := 0; i < len(list); i++ {
		r := <-ch
		if r.err == nil {
			cancel()
			rest := len(list) - i - 1
			go func() {
				for j := 0; j < rest; j++ {
					// err проверяем первым: при ошибке dial возвращает
					// typed-nil *gonet.TCPConn в интерфейсе, и Close() на
					// нём паникует.
					if rr := <-ch; rr.err == nil && rr.c != nil {
						_ = rr.c.Close()
					}
				}
			}()
			return r.c, nil
		}
		lastErr = r.err
	}
	if lastErr == nil {
		lastErr = errors.New("все адреса отклонены")
	}
	return nil, lastErr
}

// resolve — крошечный DNS-клиент поверх туннеля с кэшем по TTL.
//
// A и AAAA спрашиваются параллельно, с коротким таймаутом и одной повторной
// попыткой: первый UDP-пакет в свежем WARP-туннеле регулярно теряется, а
// последовательные 5-секундные ожидания превращались для браузера в «ничего
// не грузится». Если туннельный DNS не ответил совсем, имя резолвится
// системным резолвером — соединение к полученному IP всё равно пойдёт через
// туннель.
func (d *tunDialer) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	d.mu.Lock()
	if e, ok := d.cache[host]; ok && time.Now().Before(e.exp) {
		d.mu.Unlock()
		if len(e.addrs) == 0 {
			return nil, fmt.Errorf("%s: %s не резолвится (кэш)", d.name, host)
		}
		return e.addrs, nil
	}
	d.mu.Unlock()

	type res struct {
		idx   int
		addrs []netip.Addr
		ttl   time.Duration
		err   error
	}
	qtypes := []uint16{dnsTypeA, dnsTypeAAAA}
	ch := make(chan res, len(qtypes))
	for i, qt := range qtypes {
		go func(idx int, qtype uint16) {
			var lastErr error
			for try := 0; try < dnsTries; try++ {
				got, ttl, err := d.dnsQuery(ctx, host, qtype)
				if err == nil && len(got) > 0 {
					ch <- res{idx: idx, addrs: got, ttl: ttl}
					return
				}
				if err != nil {
					lastErr = err
				}
			}
			ch <- res{idx: idx, err: lastErr}
		}(i, qt)
	}

	got := make([]res, len(qtypes))
	for range qtypes {
		r := <-ch
		got[r.idx] = r
	}
	// IPv6 вперёд: из-под WARP IPv4-адреса Google (YouTube) не работают,
	// а IPv6 работают. Порядок важен — DialContext стартует первый адрес
	// сразу, остальные с задержкой.
	var v6, v4 []netip.Addr
	var ttl time.Duration
	var lastErr error
	for _, r := range got {
		if r.err != nil {
			lastErr = r.err
			continue
		}
		for _, a := range r.addrs {
			a = a.Unmap()
			if a.Is4() {
				v4 = append(v4, a)
			} else {
				v6 = append(v6, a)
			}
		}
		if r.ttl > 0 && (ttl == 0 || r.ttl < ttl) {
			ttl = r.ttl
		}
	}
	addrs := append(v6, v4...)
	if len(addrs) > 0 {
		if ttl < 30*time.Second {
			ttl = 30 * time.Second
		}
		d.mu.Lock()
		d.cache[host] = dnsEntry{addrs: addrs, exp: time.Now().Add(ttl)}
		d.mu.Unlock()
		return addrs, nil
	}

	lctx, cancel := context.WithTimeout(ctx, dnsQueryTimeout*2)
	defer cancel()
	if a, err := net.DefaultResolver.LookupNetIP(lctx, "ip", host); err == nil && len(a) > 0 {
		d.mu.Lock()
		d.cache[host] = dnsEntry{addrs: a, exp: time.Now().Add(30 * time.Second)}
		d.mu.Unlock()
		return a, nil
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("%s: %s не резолвится", d.name, host)
	}
	d.mu.Lock()
	d.cache[host] = dnsEntry{exp: time.Now().Add(dnsFailTTL)}
	d.mu.Unlock()
	return nil, lastErr
}

const (
	dnsTypeA    = 1
	dnsTypeAAAA = 28
	// dnsQueryTimeout — сколько ждём ответ на один запрос. Меньше секунды
	// мало для мобильной сети, 5 с — слишком много для браузера.
	dnsQueryTimeout = 1500 * time.Millisecond
	dnsTries        = 2
	dnsFailTTL      = 10 * time.Second
	// v6Budget — сколько ждём IPv6-адреса, прежде чем перейти на IPv4.
	v6Budget = 4 * time.Second
)

func (d *tunDialer) dnsQuery(ctx context.Context, host string, qtype uint16) ([]netip.Addr, time.Duration, error) {
	q := buildDNSQuery(host, qtype)
	deadline := time.Now().Add(dnsQueryTimeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	var lastErr error
	for _, srv := range d.dns {
		c, err := d.dialUDP(netip.AddrPortFrom(srv, 53))
		if err != nil {
			lastErr = err
			continue
		}
		_ = c.SetDeadline(deadline)
		if _, err := c.Write(q); err != nil {
			_ = c.Close()
			lastErr = err
			continue
		}
		buf := make([]byte, 1500)
		n, err := c.Read(buf)
		_ = c.Close()
		if err != nil {
			lastErr = err
			continue
		}
		addrs, ttl, err := parseDNSResponse(buf[:n], qtype)
		if err != nil {
			lastErr = err
			continue
		}
		return addrs, ttl, nil
	}
	if lastErr == nil {
		lastErr = errors.New("DNS не ответил")
	}
	return nil, 0, lastErr
}

func buildDNSQuery(host string, qtype uint16) []byte {
	b := make([]byte, 12, 12+len(host)+6)
	binary.BigEndian.PutUint16(b[0:2], uint16(rand.Intn(1<<16)))
	binary.BigEndian.PutUint16(b[2:4], 0x0100) // RD
	binary.BigEndian.PutUint16(b[4:6], 1)      // QDCOUNT
	for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		if label == "" {
			continue
		}
		b = append(b, byte(len(label)))
		b = append(b, label...)
	}
	b = append(b, 0)
	b = binary.BigEndian.AppendUint16(b, qtype)
	b = binary.BigEndian.AppendUint16(b, 1) // IN
	return b
}

func parseDNSResponse(msg []byte, qtype uint16) ([]netip.Addr, time.Duration, error) {
	if len(msg) < 12 {
		return nil, 0, errors.New("короткий DNS-ответ")
	}
	if rcode := msg[3] & 0x0f; rcode != 0 {
		return nil, 0, fmt.Errorf("DNS rcode=%d", rcode)
	}
	qd := int(binary.BigEndian.Uint16(msg[4:6]))
	an := int(binary.BigEndian.Uint16(msg[6:8]))
	off := 12
	var err error
	for i := 0; i < qd; i++ {
		if off, err = skipDNSName(msg, off); err != nil {
			return nil, 0, err
		}
		off += 4
	}
	var out []netip.Addr
	var minTTL uint32 = 3600
	for i := 0; i < an; i++ {
		if off, err = skipDNSName(msg, off); err != nil {
			return nil, 0, err
		}
		if off+10 > len(msg) {
			return nil, 0, errors.New("обрезанный DNS-ответ")
		}
		typ := binary.BigEndian.Uint16(msg[off : off+2])
		ttl := binary.BigEndian.Uint32(msg[off+4 : off+8])
		rdlen := int(binary.BigEndian.Uint16(msg[off+8 : off+10]))
		off += 10
		if off+rdlen > len(msg) {
			return nil, 0, errors.New("обрезанный rdata")
		}
		rd := msg[off : off+rdlen]
		off += rdlen
		if ttl < minTTL {
			minTTL = ttl
		}
		switch {
		case typ == dnsTypeA && qtype == dnsTypeA && rdlen == 4:
			var a [4]byte
			copy(a[:], rd)
			out = append(out, netip.AddrFrom4(a))
		case typ == dnsTypeAAAA && qtype == dnsTypeAAAA && rdlen == 16:
			var a [16]byte
			copy(a[:], rd)
			out = append(out, netip.AddrFrom16(a))
		}
	}
	return out, time.Duration(minTTL) * time.Second, nil
}

func skipDNSName(msg []byte, off int) (int, error) {
	for {
		if off >= len(msg) {
			return 0, errors.New("обрезанное DNS-имя")
		}
		l := int(msg[off])
		switch {
		case l == 0:
			return off + 1, nil
		case l&0xc0 == 0xc0: // compression pointer
			return off + 2, nil
		default:
			off += 1 + l
		}
	}
}
