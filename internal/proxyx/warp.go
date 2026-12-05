package proxyx

// warp.go — WARP (Cloudflare WireGuard) прямо внутри процесса: wireguard-go
// в паре с gVisor netstack. Ни utun-устройства, ни системного VPN, ни правок
// маршрутов телефона: туннель живёт в памяти, и только SOCKS-листенер знает,
// что его dial'ы идут через него.
//
// Конфиг — обычный wg-quick INI, как его печатает `wgcf generate`:
//
//	[Interface]
//	PrivateKey = ...
//	Address = 172.16.0.2/32, 2606:4700:110:.../128
//	DNS = 1.1.1.1
//	[Peer]
//	PublicKey = ...
//	AllowedIPs = 0.0.0.0/0, ::/0
//	Endpoint = engage.cloudflareclient.com:2408
//
// Это второй, «низкоуровневый» транспорт WARP. Основной — MASQUE (masque.go):
// провайдеры режут UDP на все порты, кроме 53, и душaт WG-handshake, а MASQUE
// поверх TCP/443 с подменой SNI проходит. WireGuard оставлен на случай сети
// без DPI: там он легче и не требует TLS с подменой имени.

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

type warpConfig struct {
	Mode   string       `json:"mode,omitempty"`   // "masque" (по умолчанию) | "wireguard"
	Config string       `json:"config,omitempty"` // wg-quick INI для wireguard
	MTU    int          `json:"mtu,omitempty"`
	Masque masqueConfig `json:"masque,omitempty"`
}

// mode возвращает транспорт WARP; пустое значение — MASQUE.
func (c warpConfig) mode() string {
	switch strings.ToLower(strings.TrimSpace(c.Mode)) {
	case "", "masque", "h2", "h3":
		return "masque"
	case "wireguard", "wg":
		return "wireguard"
	}
	return "masque"
}

type wgIni struct {
	privateKey string
	addresses  []netip.Addr
	dns        []netip.Addr
	mtu        int
	peerKey    string
	endpoint   string
	allowed    []string
	keepalive  int
}

func parseWGIni(s string) (*wgIni, error) {
	ini := &wgIni{mtu: 1280, keepalive: 25}
	section := ""
	for _, raw := range strings.Split(s, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.Trim(line, "[]"))
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		switch section {
		case "interface":
			switch k {
			case "privatekey":
				ini.privateKey = v
			case "address":
				for _, a := range strings.Split(v, ",") {
					if addr, err := parseAddr(strings.TrimSpace(a)); err == nil {
						ini.addresses = append(ini.addresses, addr)
					}
				}
			case "dns":
				for _, a := range strings.Split(v, ",") {
					if addr, err := parseAddr(strings.TrimSpace(a)); err == nil {
						ini.dns = append(ini.dns, addr)
					}
				}
			case "mtu":
				if n, err := strconv.Atoi(v); err == nil && n >= 576 && n <= 9000 {
					ini.mtu = n
				}
			}
		case "peer":
			switch k {
			case "publickey":
				ini.peerKey = v
			case "endpoint":
				ini.endpoint = v
			case "allowedips":
				for _, a := range strings.Split(v, ",") {
					if a = strings.TrimSpace(a); a != "" {
						ini.allowed = append(ini.allowed, a)
					}
				}
			case "persistentkeepalive":
				if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 65535 {
					ini.keepalive = n
				}
			}
		}
	}
	if ini.privateKey == "" {
		return nil, errors.New("нет PrivateKey в [Interface]")
	}
	if ini.peerKey == "" {
		return nil, errors.New("нет PublicKey в [Peer]")
	}
	if ini.endpoint == "" {
		return nil, errors.New("нет Endpoint в [Peer]")
	}
	if len(ini.allowed) == 0 {
		ini.allowed = []string{"0.0.0.0/0", "::/0"}
	}
	if len(ini.dns) == 0 {
		ini.dns = []netip.Addr{netip.MustParseAddr("1.1.1.1")}
	}
	return ini, nil
}

func parseAddr(s string) (netip.Addr, error) {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Addr(), nil
	}
	return netip.ParseAddr(s)
}

// keyToHex переводит base64-ключ WireGuard в hex, как его ждёт UAPI.
func keyToHex(k string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(k))
	if err != nil {
		return "", fmt.Errorf("ключ не base64: %w", err)
	}
	if len(b) != 32 {
		return "", fmt.Errorf("ключ длиной %d байт, нужно 32", len(b))
	}
	return hex.EncodeToString(b), nil
}

type warpTunnel struct {
	dev *device.Device
	*tunDialer
	ini  *wgIni
	logf func(string, ...any)
}

func newWarpTunnel(cfg warpConfig, logf func(string, ...any)) (*warpTunnel, error) {
	ini, err := parseWGIni(cfg.Config)
	if err != nil {
		return nil, err
	}
	if cfg.MTU > 0 {
		ini.mtu = cfg.MTU
	}
	privHex, err := keyToHex(ini.privateKey)
	if err != nil {
		return nil, fmt.Errorf("PrivateKey: %w", err)
	}
	pubHex, err := keyToHex(ini.peerKey)
	if err != nil {
		return nil, fmt.Errorf("PublicKey: %w", err)
	}
	if len(ini.addresses) == 0 {
		return nil, errors.New("нет Address в [Interface] (нужен адрес, который выдал WARP)")
	}

	tunDev, tnet, err := netstack.CreateNetTUN(ini.addresses, ini.dns, ini.mtu)
	if err != nil {
		return nil, fmt.Errorf("netstack: %w", err)
	}

	// wireguard-go принимает в UAPI только IP:port — имя резолвим сами (через
	// обычный резолвер телефона; это эндпоинт туннеля, а не трафик).
	ep, err := resolveEndpoint(ini.endpoint)
	if err != nil {
		return nil, fmt.Errorf("Endpoint %q: %w", ini.endpoint, err)
	}

	var uapi strings.Builder
	uapi.WriteString("replace_peers=true\n")
	fmt.Fprintf(&uapi, "private_key=%s\n", privHex)
	fmt.Fprintf(&uapi, "public_key=%s\n", pubHex)
	fmt.Fprintf(&uapi, "endpoint=%s\n", ep)
	for _, a := range ini.allowed {
		fmt.Fprintf(&uapi, "allowed_ip=%s\n", a)
	}
	if ini.keepalive > 0 {
		fmt.Fprintf(&uapi, "persistent_keepalive_interval=%d\n", ini.keepalive)
	}

	dev := device.NewDevice(tunDev, conn.NewDefaultBind(),
		device.NewLogger(device.LogLevelError, "warp: "))
	if err := dev.IpcSet(uapi.String()); err != nil {
		dev.Close()
		return nil, fmt.Errorf("uapi: %w", err)
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		return nil, fmt.Errorf("wireguard up: %w", err)
	}

	w := &warpTunnel{dev: dev, ini: ini, logf: logf,
		tunDialer: newTunDialer("warp", tnet, ini.dns)}
	logf("warp: up, endpoint=%s (%s) addrs=%v dns=%v mtu=%d",
		ini.endpoint, ep, ini.addresses, ini.dns, ini.mtu)
	return w, nil
}

// resolveEndpoint превращает host:port из wg-quick INI в IP:port, который
// понимает UAPI wireguard-go. Предпочитаем IPv4: у WARP он работает стабильнее,
// а IPv6 в мобильной сети бывает «есть, но не ходит».
func resolveEndpoint(s string) (string, error) {
	host, portStr, err := net.SplitHostPort(s)
	if err != nil {
		return "", err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("плохой порт %q", portStr)
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return netip.AddrPortFrom(ip, uint16(port)).String(), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return "", err
	}
	if len(addrs) == 0 {
		return "", errors.New("имя не резолвится")
	}
	chosen := addrs[0]
	for _, a := range addrs {
		if a.Is4() {
			chosen = a
			break
		}
	}
	return netip.AddrPortFrom(chosen.Unmap(), uint16(port)).String(), nil
}

func (w *warpTunnel) Close() {
	if w == nil || w.dev == nil {
		return
	}
	w.dev.Close()
	select {
	case <-w.dev.Wait():
	case <-time.After(3 * time.Second):
	}
}

// Stats отдаёт состояние туннеля из UAPI: последний handshake и байты.
func (w *warpTunnel) Stats() tunnelStat {
	st := tunnelStat{State: "off"}
	if w == nil || w.dev == nil {
		return st
	}
	st.State = "connecting"
	s, err := w.dev.IpcGet()
	if err != nil {
		st.State = "error"
		st.Error = err.Error()
		return st
	}
	var sec, nsec int64
	for _, line := range strings.Split(s, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch k {
		case "last_handshake_time_sec":
			sec, _ = strconv.ParseInt(v, 10, 64)
		case "last_handshake_time_nsec":
			nsec, _ = strconv.ParseInt(v, 10, 64)
		case "rx_bytes":
			st.Rx, _ = strconv.ParseInt(v, 10, 64)
		case "tx_bytes":
			st.Tx, _ = strconv.ParseInt(v, 10, 64)
		case "endpoint":
			st.Endpoint = v
		}
	}
	if sec > 0 {
		st.Since = time.Unix(sec, nsec)
		st.State = "tunnel"
	}
	return st
}
