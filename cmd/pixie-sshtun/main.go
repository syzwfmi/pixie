// pixie-sshtun — процесс SSH-туннеля. Один выход, один файл конфига.
//
//	sshtun  TCP/1081  SOCKS5 через SSH-туннель
//	        TCP/1083  опциональный HTTP(S)-прокси на том же туннеле
//
// Конфиг — /var/mobile/pixie/etc/sshtun.json (0600), в нём только секция SSH:
// WARP настроен отдельно, в etc/warpp.json, и правка одного не касается
// другого. Панель пишет файл, процесс перечитывает его по mtime и перезапускает
// только изменившийся листенер. Состояние публикуется в run/sshtun.json.
//
// Дозвон до SSH-сервера задаёт поле ssh.via: "direct" (по умолчанию), "warp"
// (через собственный WARP на 127.0.0.1:1082 — спасает, когда провайдер режет
// адрес сервера по IP) или "host:port" любого SOCKS5. Сам туннель от этого не
// меняется: снаружи тот же SOCKS5 :1081 и HTTP :1083, просто пакеты до сервера
// едут другой дорогой.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"pixie/internal/host"
	"pixie/internal/netdns"
	"pixie/internal/proxyx"
)

func main() {
	var (
		ip       = flag.String("ip", "192.168.1.73", "advertised IPv4 address (for the log line)")
		allow    = flag.String("allow", "192.168.1.0/24", "comma separated CIDRs allowed to use the proxies")
		logPath  = flag.String("log", "/var/mobile/pixie/logs/pixie-sshtun.log", "log file")
		memLimit = flag.Int("memlimit", 384, "per-process jetsam memory limit in MB, 0 to leave it alone")
		cfgPath  = flag.String("config", "/var/mobile/pixie/etc/sshtun.json", "SSH tunnel config (JSON)")
		runDir   = flag.String("run-dir", "/var/mobile/pixie/run", "directory for the sshtun.json snapshot")
	)
	flag.Parse()

	h, err := host.Open(*logPath, *memLimit)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer h.Close()

	// Имена нужны прокси: ssh-хост из конфига. На Android /etc/resolv.conf нет,
	// но там этот бинарник не используется — см. netdns.
	netdns.Install(func(format string, args ...any) { h.Logger("sshtun").Printf(format, args...) })

	allowNets, err := parseAllow(*allow)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	proxy := proxyx.NewManagerSection(proxyx.SectionSSH, *cfgPath, allowNets, h.Logger("sshtun").Printf)
	proxy.Load()
	lg := h.Logger("sshtun")
	lg.Printf("pixie-sshtun starting: ip=%s config=%s", *ip, *cfgPath)

	// Конфиг правит панель — другой процесс, поэтому перечитываем файл сами.
	go proxy.Watch(ctx, 2*time.Second)
	// См. комментарий в pixie-warpp: проба выхода раз в минуту — лишние 1440
	// рукопожатий в сутки на демон, а у sshtun они ещё и идут через warpp.
	go proxy.Monitor(ctx, 5*time.Minute)
	go publishState(ctx, filepath.Join(*runDir, "sshtun.json"), proxy, lg.Printf)

	<-ctx.Done()
	lg.Print("signal received, shutting down")
	proxy.Stop()
}

// publishState публикует состояние туннеля для панели раз в две секунды.
func publishState(ctx context.Context, path string, proxy *proxyx.Manager, logf func(string, ...any)) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		if err := proxyx.WriteSnapshot(path, proxy.Status()); err != nil {
			logf("снимок %s: %v", path, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func parseAllow(s string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, c := range strings.Split(s, ",") {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			return nil, fmt.Errorf("bad -allow entry %q: %w", c, err)
		}
		out = append(out, n)
	}
	return out, nil
}
