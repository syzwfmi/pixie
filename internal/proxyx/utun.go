//go:build darwin

package proxyx

// utun.go — режим "utun": пакеты туннеля уходят в ядерный IP-стек iOS, а не в
// gvisor. Внутренний TCP обрабатывает ядро, наш процесс остаётся байтовым
// релеем — это в разы дешевле userspace-стека (его потолок был ~5 МБ/с на ядро).
//
// Маршруты добавляются ТОЛЬКО в ifscope (RTF_IFSCOPE): они видны лишь сокетам,
// которые сами привязались к интерфейсу через IP_BOUND_IF/IPV6_BOUND_IF.
// Глобальная таблица маршрутизации телефона не меняется, остальные приложения
// (и наш SSH-туннель на :1081) интерфейса не видят.
//
// Всё здесь — Darwin-only, поэтому файл собирается только под iOS/macOS.

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
	"golang.zx2c4.com/wireguard/tun"
)

const (
	// rt_msghdr (Darwin, 64 бита): rtm_msglen..rtm_inits — 36 байт,
	// затем struct rt_metrics — 56 байт, затем sockaddr'ы.
	rtmVersion   = 5
	rtHdrLen     = 36
	rtMetricsLen = 56

	rtfUp      = 0x1
	rtfStatic  = 0x8
	rtfIfscope = 0x1000000

	rtaDst     = 0x1
	rtaGateway = 0x2
	rtaNetmask = 0x4
)

// utunTunnel — поднятый сетевой интерфейс поверх MASQUE-туннеля.
type utunTunnel struct {
	dev   *utunDev
	name  string
	index int
	mtu   int

	mu     sync.Mutex
	routes []netip.Prefix
}

// openUtun создаёт utun, назначает ему адрес из аккаунта и ставит ifscope-
// маршруты на обе половины IPv4.
func openUtun(mtu int, addr4 netip.Addr) (*utunTunnel, error) {
	if !addr4.Is4() {
		return nil, fmt.Errorf("utun: нужен IPv4-адрес туннеля, получен %q", addr4)
	}
	raw, err := tun.CreateTUN("utun", mtu)
	if err != nil {
		return nil, fmt.Errorf("utun: %w", err)
	}
	name, err := raw.Name()
	if err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("utun: имя интерфейса: %w", err)
	}
	ni, err := net.InterfaceByName(name)
	if err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("utun %s: %w", name, err)
	}
	u := &utunTunnel{dev: newUtunDev(raw, mtu), name: name, index: ni.Index, mtu: mtu}

	if err := setIPv4(name, addr4, 32); err != nil {
		_ = raw.Close()
		return nil, err
	}
	if err := ifaceUp(name); err != nil {
		_ = raw.Close()
		return nil, err
	}
	for _, p := range []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/1"),
		netip.MustParsePrefix("128.0.0.0/1"),
	} {
		if err := u.addRoute(p); err != nil {
			u.Close()
			return nil, err
		}
	}
	return u, nil
}

func (u *utunTunnel) Device() tun.Device { return u.dev }
func (u *utunTunnel) Name() string       { return u.name }
func (u *utunTunnel) Index() int         { return u.index }

func (u *utunTunnel) Close() {
	u.mu.Lock()
	routes := u.routes
	u.routes = nil
	u.mu.Unlock()
	for _, p := range routes {
		_ = u.routeMsg(unix.RTM_DELETE, p)
	}
	if u.dev != nil {
		_ = u.dev.Close()
	}
}

// control привязывает сокет к нашему интерфейсу до connect(2). Именно из-за
// этого ядро берёт ifscope-маршрут, а не глобальный.
func (u *utunTunnel) control(_ string, address string, c syscall.RawConn) error {
	ipv4 := !strings.HasPrefix(address, "[")
	var serr error
	err := c.Control(func(fd uintptr) {
		if ipv4 {
			serr = unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_BOUND_IF, u.index)
			return
		}
		serr = unix.SetsockoptInt(int(fd), unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF, u.index)
	})
	if err != nil {
		return err
	}
	if serr != nil {
		return fmt.Errorf("bind to %s: %w", u.name, serr)
	}
	return nil
}

func (u *utunTunnel) dialTCP(ctx context.Context, ap netip.AddrPort) (net.Conn, error) {
	d := &net.Dialer{Control: u.control}
	return d.DialContext(ctx, "tcp", ap.String())
}

// newUtunDialer — сокеты создаёт ядро и привязывает их к нашему utun.
func newUtunDialer(name string, u *utunTunnel, dns []netip.Addr) *tunDialer {
	if len(dns) == 0 {
		dns = []netip.Addr{netip.MustParseAddr("1.1.1.1")}
	}
	return &tunDialer{
		name: name, dns: dns, cache: make(map[string]dnsEntry), v4only: true,
		dialTCP: u.dialTCP,
		dialUDP: u.dialUDP,
	}
}

func (u *utunTunnel) dialUDP(ap netip.AddrPort) (net.Conn, error) {
	d := &net.Dialer{Control: u.control}
	return d.Dial("udp", ap.String())
}

// --- устройство ---

// utunDev приводит устройство wireguard (4-байтовый AF-заголовок, смещение
// offset-4) к соглашению netstack: пакет лежит в bufs[0][offset:].
// Копия на пакет — это ~1.4 КБ memcpy, на фоне системного вызова и TCP-стека
// ядра незначимо.
type utunDev struct {
	tun.Device
	scratch []byte
	pool    sync.Pool
}

func newUtunDev(d tun.Device, mtu int) *utunDev {
	u := &utunDev{Device: d, scratch: make([]byte, 4+mtu+64)}
	u.pool.New = func() any {
		b := make([]byte, 4+mtu+64)
		return &b
	}
	return u
}

func (u *utunDev) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	n, err := u.Device.Read([][]byte{u.scratch}, sizes, 4)
	if err != nil {
		if n <= 0 {
			// Не даём deviceReader крутиться в горячем цикле, если
			// устройство отдаёт постоянную ошибку.
			time.Sleep(10 * time.Millisecond)
		}
		return n, err
	}
	if n <= 0 || sizes[0] <= 0 {
		return n, err
	}
	payload := u.scratch[4 : 4+sizes[0]]
	dst := bufs[0][offset:]
	if len(dst) < len(payload) {
		// Пакет больше MTU: отбрасываем, а не отдаём обрезанным.
		sizes[0] = 0
		return 1, nil
	}
	copy(dst, payload)
	sizes[0] = len(payload)
	return 1, nil
}

func (u *utunDev) Write(bufs [][]byte, offset int) (int, error) {
	for i, buf := range bufs {
		pkt := buf[offset:]
		if len(pkt) == 0 {
			continue
		}
		bp := u.pool.Get().(*[]byte)
		var b []byte
		if cap(*bp) >= 4+len(pkt) {
			b = (*bp)[:4+len(pkt)]
		} else {
			b = make([]byte, 4+len(pkt))
		}
		copy(b[4:], pkt)
		_, err := u.Device.Write([][]byte{b}, 4)
		u.pool.Put(bp)
		if err != nil {
			return i, err
		}
	}
	return len(bufs), nil
}

// --- маршруты ---

func (u *utunTunnel) addRoute(p netip.Prefix) error {
	if err := u.routeMsg(unix.RTM_ADD, p); err != nil {
		return err
	}
	u.mu.Lock()
	u.routes = append(u.routes, p)
	u.mu.Unlock()
	return nil
}

// routeMsg собирает rt_msghdr + sockaddrs вручную: route(8)/ifconfig на iOS
// нет, а x/net/route тянуть в vendor ради двух вызовов не хочется.
func (u *utunTunnel) routeMsg(typ int, p netip.Prefix) error {
	fd, err := unix.Socket(unix.AF_ROUTE, unix.SOCK_RAW, 0)
	if err != nil {
		return fmt.Errorf("route socket: %w", err)
	}
	defer unix.Close(fd)

	dst, gw, mask, err := routeAddrs(p, u.name, u.index)
	if err != nil {
		return err
	}

	msg := make([]byte, rtHdrLen+rtMetricsLen, 160)
	msg[2] = rtmVersion
	msg[3] = byte(typ)
	binary.LittleEndian.PutUint16(msg[4:], uint16(u.index))
	// RTF_GATEWAY не ставим: у интерфейсного маршрута gateway — sockaddr_dl,
	// а не адрес следующего узла (так же делает route -interface).
	binary.LittleEndian.PutUint32(msg[8:], uint32(rtfUp|rtfStatic|rtfIfscope))
	binary.LittleEndian.PutUint32(msg[12:], uint32(rtaDst|rtaGateway|rtaNetmask))
	binary.LittleEndian.PutUint32(msg[16:], uint32(os.Getpid()))
	binary.LittleEndian.PutUint32(msg[20:], 1)

	for _, sa := range [][]byte{dst, gw, mask} {
		msg = append(msg, sa...)
		for len(msg)%4 != 0 {
			msg = append(msg, 0)
		}
	}
	binary.LittleEndian.PutUint16(msg[0:], uint16(len(msg)))

	if _, err := unix.Write(fd, msg); err != nil {
		return fmt.Errorf("route %s %s: %w", p, u.name, err)
	}
	// write() успешен и тогда, когда ядро отвергло маршрут: ошибка приходит
	// отдельным сообщением. Без этой проверки «маршрут добавлен» врало бы.
	if err := routeReplyErr(fd, typ); err != nil {
		return fmt.Errorf("route %s %s: %w", p, u.name, err)
	}
	return nil
}

// routeReplyErr ждёт эхо нашего сообщения и смотрит rtm_errno. Таймаут
// ошибкой не считаем: на некоторых сборках ядра эха может не быть.
func routeReplyErr(fd int, typ int) error {
	pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(pfd, 300)
	if err != nil || n <= 0 {
		return nil
	}
	buf := make([]byte, 512)
	n, err = unix.Read(fd, buf)
	if err != nil || n < 28 {
		return nil
	}
	if int(buf[3]) != typ {
		return nil
	}
	if e := binary.LittleEndian.Uint32(buf[24:28]); e != 0 {
		return syscall.Errno(e)
	}
	return nil
}

func routeAddrs(p netip.Prefix, name string, index int) (dst, gw, mask []byte, err error) {
	addr := p.Addr().Unmap()
	if !addr.Is4() {
		return nil, nil, nil, fmt.Errorf("route: только IPv4, получен %s", p)
	}
	a := addr.As4()
	dst = sockaddrIn4(a)
	mask = sockaddrMask(net.CIDRMask(p.Bits(), 32))
	gw = sockaddrDL(name, index)
	return dst, gw, mask, nil
}

func sockaddrIn4(a [4]byte) []byte {
	b := make([]byte, 16)
	b[0] = 16
	b[1] = unix.AF_INET
	copy(b[4:8], a[:])
	return b
}

// sockaddrDL — sockaddr_dl с именем интерфейса, как его отдаёт getifaddrs
// (route(8) берёт gateway для -interface именно оттуда).
func sockaddrDL(name string, index int) []byte {
	if len(name) > 255 {
		name = name[:255]
	}
	l := 8 + len(name)
	b := make([]byte, (l+3)&^3)
	b[0] = byte(l)
	b[1] = unix.AF_LINK
	binary.LittleEndian.PutUint16(b[2:4], uint16(index))
	b[5] = byte(len(name))
	copy(b[8:], name)
	return b
}

// sockaddrMask повторяет mask_addr() из route(8): sockaddr несёт байты маски
// только до последнего значимого, хвостовые нули отбрасываются (для /1 это
// 5 байт: sa_len, family, port, 0x80).
func sockaddrMask(m net.IPMask) []byte {
	last := 0
	for i, b := range m {
		if b != 0 {
			last = i + 1
		}
	}
	b := make([]byte, (4+last+3)&^3)
	b[0] = byte(4 + last)
	b[1] = unix.AF_INET
	copy(b[4:], m[:last])
	return b
}

// --- адрес и флаги интерфейса ---

// inAliasReq — struct in_aliasreq (Darwin): ifra_name + addr + dst + mask.
type inAliasReq struct {
	name [unix.IFNAMSIZ]byte
	addr [16]byte
	dst  [16]byte
	mask [16]byte
}

func setIPv4(ifname string, addr netip.Addr, bits int) error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	if err != nil {
		return fmt.Errorf("setIPv4: %w", err)
	}
	defer unix.Close(fd)

	var req inAliasReq
	copy(req.name[:], ifname)
	a4 := addr.Unmap().As4()
	fill := func(dst []byte, ip [4]byte) {
		dst[0] = 16
		dst[1] = unix.AF_INET
		copy(dst[4:8], ip[:])
	}
	fill(req.addr[:], a4)
	fill(req.dst[:], a4)
	var m4 [4]byte
	copy(m4[:], net.CIDRMask(bits, 32))
	fill(req.mask[:], m4)

	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(unix.SIOCAIFADDR), uintptr(unsafe.Pointer(&req))); errno != 0 {
		return fmt.Errorf("SIOCAIFADDR %s %s/%d: %w", ifname, addr, bits, errno)
	}
	return nil
}

// ifreq — struct ifreq (Darwin): имя 16 байт и union 16 байт.
type ifreq struct {
	name  [unix.IFNAMSIZ]byte
	union [16]byte
}

func ifaceUp(ifname string) error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	if err != nil {
		return fmt.Errorf("ifaceUp: %w", err)
	}
	defer unix.Close(fd)

	var ifr ifreq
	copy(ifr.name[:], ifname)
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(unix.SIOCGIFFLAGS), uintptr(unsafe.Pointer(&ifr))); errno != 0 {
		return fmt.Errorf("SIOCGIFFLAGS %s: %w", ifname, errno)
	}
	flags := *(*int16)(unsafe.Pointer(&ifr.union[0]))
	flags |= unix.IFF_UP
	*(*int16)(unsafe.Pointer(&ifr.union[0])) = flags
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), uintptr(unix.SIOCSIFFLAGS), uintptr(unsafe.Pointer(&ifr))); errno != 0 {
		return fmt.Errorf("SIOCSIFFLAGS %s: %w", ifname, errno)
	}
	return nil
}
