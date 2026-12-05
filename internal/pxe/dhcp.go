package pxe

import (
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"net"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	dhcpMagicCookie = "\x63\x82\x53\x63"
	// RFC 4578 sub-option 6 (PXE_DISCOVERY_CONTROL) = 0x08: skip boot server
	// discovery, fetch the bootfile straight from siaddr/option 66. The VMware
	// E1000 PXE ROM honours it; other ROMs still use UDP/4011, which we also serve.
	pxeVendorOption = "\x06\x01\x08"
)

type dhcpServer struct {
	ip      net.IP
	bios    string
	efi     string
	ipxeURL string
	log     *log.Logger

	// pool != nil — режим «полный DHCP для PXE-клиентов»: выдаём адрес из
	// своего пула, потому что роутер в этой сети отдаёт OFFER без bootfile
	// (option 67 у него не настраивается), а прошивка Realtek UEFI proxyDHCP
	// не понимает и пишет «DHCP timeout».
	pool  *dhcpPool
	mask  net.IPMask
	gw    net.IP
	dns   net.IP
	lease uint32 // seconds
}

// dhcpLease — выданный адрес. Пула всего десяток адресов, поэтому хватает
// двух карт: по MAC (повторная попытка получает тот же IP) и по IP (занятость).
type dhcpLease struct {
	ip      uint32
	mac     string
	expires time.Time
}

type dhcpPool struct {
	start, end uint32
	mu         sync.Mutex
	byMAC      map[string]*dhcpLease
	byIP       map[uint32]*dhcpLease
}

func newDHCPPool(start, end net.IP) *dhcpPool {
	return &dhcpPool{
		start: ipToU32(start),
		end:   ipToU32(end),
		byMAC: map[string]*dhcpLease{},
		byIP:  map[uint32]*dhcpLease{},
	}
}

func ipToU32(ip net.IP) uint32 {
	ip4 := ip.To4()
	if ip4 == nil {
		return 0
	}
	return binary.BigEndian.Uint32(ip4)
}

func u32ToIP(v uint32) net.IP {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return net.IP(b)
}

// take отдаёт адрес клиенту: прежний, если lease ещё жив, иначе первый
// свободный. Все адреса заняты — забираем самый «протухший» (лучше отдать
// адрес повторно, чем не ответить на загрузку).
func (p *dhcpPool) take(mac string, ttl time.Duration) net.IP {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if l := p.byMAC[mac]; l != nil && l.expires.After(now) {
		return u32ToIP(l.ip)
	}
	for v := p.start; v != p.end+1; v++ {
		if l := p.byIP[v]; l == nil || !l.expires.After(now) {
			p.assign(mac, v, now.Add(ttl))
			return u32ToIP(v)
		}
	}
	var oldest *dhcpLease
	for _, l := range p.byIP {
		if oldest == nil || l.expires.Before(oldest.expires) {
			oldest = l
		}
	}
	if oldest == nil {
		return nil
	}
	delete(p.byMAC, oldest.mac)
	p.assign(mac, oldest.ip, now.Add(ttl))
	return u32ToIP(oldest.ip)
}

// reserve закрепляет за клиентом адрес, который он попросил у другого сервера
// (роутера): ACK мы всё равно отправляем свой — с bootfile, — и этот адрес не
// должен уйти другому клиенту.
func (p *dhcpPool) reserve(mac string, ip net.IP, ttl time.Duration) {
	v := ipToU32(ip)
	p.mu.Lock()
	defer p.mu.Unlock()
	if v == 0 || v < p.start || v > p.end {
		return
	}
	p.assign(mac, v, time.Now().Add(ttl))
}

// get — текущий адрес клиента (для ACK, если в запросе нет option 50/ciaddr).
func (p *dhcpPool) get(mac string) net.IP {
	p.mu.Lock()
	defer p.mu.Unlock()
	if l := p.byMAC[mac]; l != nil && l.expires.After(time.Now()) {
		return u32ToIP(l.ip)
	}
	return nil
}

func (p *dhcpPool) assign(mac string, ip uint32, until time.Time) {
	if old := p.byMAC[mac]; old != nil {
		delete(p.byIP, old.ip)
	}
	if prev := p.byIP[ip]; prev != nil {
		delete(p.byMAC, prev.mac)
	}
	l := &dhcpLease{ip: ip, mac: mac, expires: until}
	p.byMAC[mac] = l
	p.byIP[ip] = l
}

// ParsePoolRange разбирает "192.168.1.240-192.168.1.250". Пустая строка —
// пула нет, остаёмся чистым proxyDHCP.
func ParsePoolRange(s string) (start, end net.IP, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil, nil
	}
	a, b, ok := strings.Cut(s, "-")
	if !ok {
		return nil, nil, fmt.Errorf("пул %q: нужен вид 192.168.1.240-192.168.1.250", s)
	}
	start, end = net.ParseIP(strings.TrimSpace(a)).To4(), net.ParseIP(strings.TrimSpace(b)).To4()
	if start == nil || end == nil {
		return nil, nil, fmt.Errorf("пул %q: не разобрать адреса", s)
	}
	if ipToU32(start) > ipToU32(end) {
		return nil, nil, fmt.Errorf("пул %q: начало больше конца", s)
	}
	return start, end, nil
}

func listenBroadcastUDP(port int) (*net.UDPConn, error) {
	lc := net.ListenConfig{Control: func(network, address string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			if serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); serr != nil {
				return
			}
			serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_BROADCAST, 1)
		}); err != nil {
			return err
		}
		return serr
	}}
	pc, err := lc.ListenPacket(context.Background(), "udp4", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		return nil, err
	}
	uc, ok := pc.(*net.UDPConn)
	if !ok {
		_ = pc.Close()
		return nil, fmt.Errorf("unexpected packet conn %T", pc)
	}
	return uc, nil
}

func parseDHCPOptions(b []byte) map[byte][]byte {
	opts := map[byte][]byte{}
	for i := 0; i < len(b); {
		code := b[i]
		if code == 255 {
			break
		}
		if code == 0 {
			i++
			continue
		}
		if i+1 >= len(b) {
			break
		}
		ln := int(b[i+1])
		if i+2+ln > len(b) {
			break
		}
		opts[code] = b[i+2 : i+2+ln]
		i += 2 + ln
	}
	return opts
}

func dumpOptions(opts map[byte][]byte) string {
	codes := make([]int, 0, len(opts))
	for c := range opts {
		codes = append(codes, int(c))
	}
	sort.Ints(codes)
	var sb strings.Builder
	for i, c := range codes {
		if i > 0 {
			sb.WriteByte(' ')
		}
		v := opts[byte(c)]
		if len(v) > 12 {
			v = v[:12]
		}
		fmt.Fprintf(&sb, "%d=%q", c, v)
	}
	return sb.String()
}

func (d *dhcpServer) buildReply(req []byte, msgType byte, bootfile string, opts map[byte][]byte, yiaddr net.IP, full bool) []byte {
	pkt := make([]byte, 236)
	copy(pkt, req[:236])
	pkt[0] = 2 // BOOTREPLY
	for i := 12; i < 24; i++ {
		pkt[i] = 0 // ciaddr, yiaddr, siaddr
	}
	if y4 := yiaddr.To4(); y4 != nil {
		copy(pkt[16:20], y4) // yiaddr: только в режиме полного DHCP
	}
	copy(pkt[20:24], d.ip.To4()) // siaddr
	for i := 44; i < 108; i++ {
		pkt[i] = 0 // sname
	}
	for i := 108; i < 236; i++ {
		pkt[i] = 0 // file
	}
	if !strings.HasPrefix(bootfile, "http") {
		fb := []byte(bootfile)
		if len(fb) > 127 {
			fb = fb[:127]
		}
		copy(pkt[108:], fb) // legacy ROMs read the filename from this field
	}

	out := append(pkt, []byte(dhcpMagicCookie)...)
	add := func(code byte, val []byte) {
		out = append(out, code, byte(len(val)))
		out = append(out, val...)
	}

	add(53, []byte{msgType})
	add(54, d.ip.To4())
	if full {
		// Обычный DHCP-сервер: option 60/43 здесь быть не должно, иначе
		// прошивка принимает наш оффер за proxy-оффер и снова игнорирует.
		if len(d.mask) == 4 {
			add(1, []byte(d.mask))
			if bc := broadcastOf(d.ip, d.mask); bc != nil {
				add(28, bc)
			}
		}
		if g := d.gw.To4(); g != nil {
			add(3, g)
		}
		if s := d.dns.To4(); s != nil {
			add(6, s)
		}
		lease := make([]byte, 4)
		binary.BigEndian.PutUint32(lease, d.lease)
		add(51, lease)
		renew := make([]byte, 4)
		binary.BigEndian.PutUint32(renew, d.lease/2)
		add(58, renew) // T1
		rebind := make([]byte, 4)
		binary.BigEndian.PutUint32(rebind, d.lease*7/8)
		add(59, rebind) // T2
	} else {
		add(60, []byte("PXEClient"))
		add(43, []byte(pxeVendorOption))
	}
	add(66, []byte(d.ip.String())) // RFC 2132: option 66 is a string
	add(67, []byte(bootfile))
	// PAD (0x00) сразу после bootfile. Прошивка Realtek UEFI читает option 67
	// не по длине, а до первого NUL: без пада в имя попадают байты следующей
	// опции и в TFTP уходит "ipxe.efia\x11" (0x61/0x11 — заголовок option 97).
	out = append(out, 0)
	if cid := opts[97]; len(cid) == 17 {
		add(97, cid)
	}
	out = append(out, 255)
	for len(out) < 300 {
		out = append(out, 0)
	}
	return out
}

// broadcastOf — адрес широковещания подсети (option 28). Для /24 это .255.
func broadcastOf(ip net.IP, mask net.IPMask) net.IP {
	ip4 := ip.To4()
	if ip4 == nil || len(mask) != 4 {
		return nil
	}
	bc := make(net.IP, 4)
	for i := 0; i < 4; i++ {
		bc[i] = ip4[i] | ^mask[i]
	}
	return bc
}

func (d *dhcpServer) bootFor(opts map[byte][]byte) string {
	if uc := opts[77]; len(uc) > 0 && strings.Contains(strings.ToLower(string(uc)), "ipxe") {
		return d.ipxeURL
	}
	if arch := opts[93]; len(arch) >= 2 {
		switch binary.BigEndian.Uint16(arch) {
		case 7, 9: // EFI x86-64, EFI BC
			return d.efi
		}
	}
	return d.bios
}

func (d *dhcpServer) send(c *net.UDPConn, pkt []byte, addr *net.UDPAddr) {
	if _, err := c.WriteToUDP(pkt, &net.UDPAddr{IP: net.IPv4bcast, Port: 68}); err != nil {
		d.log.Printf("broadcast send: %v", err)
	}
	if addr != nil && !addr.IP.IsUnspecified() {
		if _, err := c.WriteToUDP(pkt, &net.UDPAddr{IP: addr.IP, Port: 68}); err != nil {
			d.log.Printf("unicast send to %s: %v", addr.IP, err)
		}
	}
}

// ServeProxyDHCP — DHCP для PXE-клиентов на UDP/67. По умолчанию (пул не
// задан) это чистый proxyDHCP: адрес выдаёт основной сервер, мы только
// подсказываем bootfile. Если задан пул, мы выдаём адрес сами: роутер в этой
// сети отдаёт OFFER без option 67, а прошивка (Realtek UEFI) proxy-оффер
// игнорирует и пишет «DHCP timeout».
func (s *Stack) ServeProxyDHCP() error {
	d := &dhcpServer{
		ip:      net.ParseIP(s.cfg.IP).To4(),
		bios:    s.cfg.BootBIOS,
		efi:     s.cfg.BootEFI,
		ipxeURL: s.cfg.IPXEURL,
		log:     s.logger("dhcp"),
	}
	if s.cfg.DHCPPoolStart != nil {
		d.pool = newDHCPPool(s.cfg.DHCPPoolStart, s.cfg.DHCPPoolEnd)
		d.mask = net.CIDRMask(24, 32)
		if v := net.ParseIP(s.cfg.DHCPMask).To4(); v != nil {
			if ones, bits := net.IPMask(v).Size(); bits == 32 {
				d.mask = net.CIDRMask(ones, bits)
			}
		}
		d.gw = net.ParseIP(s.cfg.DHCPGateway).To4()
		d.dns = net.ParseIP(s.cfg.DHCPDNS).To4()
		if d.dns == nil {
			d.dns = d.gw
		}
		d.lease = uint32(s.cfg.DHCPLease)
		if d.lease == 0 {
			d.lease = 3600
		}
	}
	c, err := listenBroadcastUDP(s.cfg.DHCPPort)
	if err != nil {
		return err
	}
	defer c.Close()
	if d.pool != nil {
		d.log.Printf("DHCP для PXE-клиентов on 0.0.0.0:%d as %s, пул %s-%s, boot=%s, ipxe=%s",
			s.cfg.DHCPPort, d.ip, s.cfg.DHCPPoolStart, s.cfg.DHCPPoolEnd, d.efi, d.ipxeURL)
	} else {
		d.log.Printf("proxyDHCP on 0.0.0.0:%d as %s, ipxe=%s", s.cfg.DHCPPort, d.ip, d.ipxeURL)
	}

	buf := make([]byte, 4096)
	for {
		n, addr, err := c.ReadFromUDP(buf)
		if err != nil {
			return err
		}
		if n < 240 || buf[0] != 1 {
			continue
		}
		pkt := append([]byte(nil), buf[:n]...)
		opts := parseDHCPOptions(pkt[240:])
		mt, ok := opts[53]
		if !ok || len(mt) == 0 {
			continue
		}
		mac := net.HardwareAddr(pkt[28:34]).String()
		vendor := string(opts[60])
		userclass := string(opts[77])
		if !strings.HasPrefix(vendor, "PXEClient") && !strings.Contains(strings.ToLower(userclass), "ipxe") {
			continue
		}

		boot := d.bootFor(opts)
		var replyType byte
		var name string
		var yi net.IP
		ttl := time.Duration(d.lease) * time.Second
		switch mt[0] {
		case 1: // DHCPDISCOVER
			replyType, name = 2, "OFFER"
			if d.pool != nil {
				yi = d.pool.take(mac, ttl)
				if yi == nil {
					d.log.Printf("пул исчерпан, %s без адреса", mac)
					continue
				}
			}
		case 3: // DHCPREQUEST
			replyType, name = 5, "ACK"
			if d.pool != nil {
				// В SELECTING клиент присылает option 50; если он выбрал
				// роутер (option 54 — не мы), адрес берём из его же
				// запроса: ACK всё равно несёт bootfile, а адрес остаётся
				// тем, который ему выдали.
				yi = requestedIP(pkt, opts)
				if yi == nil {
					yi = d.pool.get(mac)
				}
				if yi == nil {
					d.log.Printf("REQUEST от %s без адреса — пропускаю", mac)
					continue
				}
				d.pool.reserve(mac, yi, ttl)
			}
		default:
			continue
		}
		reply := d.buildReply(pkt, replyType, boot, opts, yi, d.pool != nil)
		arch := -1
		if v := opts[93]; len(v) >= 2 {
			arch = int(binary.BigEndian.Uint16(v))
		}
		yis := "-"
		if yi != nil {
			yis = yi.String()
		}
		d.log.Printf("%s %s -> %s arch=%d mac=%s boot=%s opts=[%s]", name, addr.IP, yis, arch, mac, boot, dumpOptions(opts))
		d.send(c, reply, addr)
	}
}

// requestedIP — адрес из DHCPREQUEST: option 50 для SELECTING, иначе ciaddr
// (RENEWING/REBINDING).
func requestedIP(pkt []byte, opts map[byte][]byte) net.IP {
	if v := opts[50]; len(v) == 4 {
		return net.IP(append([]byte(nil), v...))
	}
	if b := net.IP(pkt[12:16]).To4(); b != nil && !b.IsUnspecified() {
		return b
	}
	return nil
}

// ServeBootServer answers the PXE boot server discovery on UDP/4011.
func (s *Stack) ServeBootServer() error {
	d := &dhcpServer{
		ip:      net.ParseIP(s.cfg.IP).To4(),
		bios:    s.cfg.BootBIOS,
		efi:     s.cfg.BootEFI,
		ipxeURL: s.cfg.IPXEURL,
		log:     s.logger("boot"),
	}
	c, err := listenBroadcastUDP(s.cfg.BootPort)
	if err != nil {
		return err
	}
	defer c.Close()
	d.log.Printf("PXE boot server on 0.0.0.0:%d", s.cfg.BootPort)

	buf := make([]byte, 4096)
	for {
		n, addr, err := c.ReadFromUDP(buf)
		if err != nil {
			return err
		}
		if n < 240 || buf[0] != 1 {
			continue
		}
		pkt := append([]byte(nil), buf[:n]...)
		opts := parseDHCPOptions(pkt[240:])
		boot := d.bootFor(opts)
		reply := d.buildReply(pkt, 5, boot, opts, nil, false)
		d.log.Printf("4011 ACK -> %s mac=%s boot=%s", addr.IP, net.HardwareAddr(pkt[28:34]), boot)
		d.send(c, reply, addr)
	}
}
