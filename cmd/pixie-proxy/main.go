// pixie-proxy — совмещённый процесс для Android и легаси-отката: оба выхода
// (SSH и WARP) в одном процессе, один файл etc/proxy.json.
//
// На iOS его нет: там два независимых юнита — pixie-sshtun (1081/1083) и
// pixie-warpp (1082/1084), у каждого свой файл и своя секция. Рестарт WARP
// там не рвёт SSH-туннель, через который идёт сессия пользователя.
//
//	proxy ssh  TCP/1081    SOCKS5 через SSH-туннель
//	proxy http TCP/1083    опциональный HTTP(S)-прокси на SSH-туннеле
//
// Конфиг — /var/mobile/pixie/etc/proxy.json, его пишет панель (другой процесс).
// Здесь он опрашивается по mtime: изменение применяется без рестарта, и
// перезапускается только изменившийся листенер. Состояние для панели
// публикуется в run/proxy.json.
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

	"pixie/internal/dataroot"
	"pixie/internal/host"
	"pixie/internal/netdns"
	"pixie/internal/proxyx"
)

func main() {
	var (
		ip       = flag.String("ip", "192.168.1.73", "advertised IPv4 address (for the log line)")
		allow    = flag.String("allow", "192.168.1.0/24", "comma separated CIDRs allowed to use the proxies")
		logPath  = flag.String("log", "/var/mobile/pixie/logs/pixie-proxy.log", "log file")
		memLimit = flag.Int("memlimit", 384, "per-process jetsam memory limit in MB, 0 to leave it alone")
		proxyCfg = flag.String("proxy-config", "/var/mobile/pixie/etc/proxy.json", "SOCKS tunnels config (JSON)")
		runDir   = flag.String("run-dir", "/var/mobile/pixie/run", "directory for the proxy.json snapshot")
		// iOS: отдельных юнитов два, и каждый процесс должен обслуживать только
		// свою секцию. Пустая роль — оба листенера (Android, один супервизор).
		role = flag.String("role", "", "обслуживать только один выход: ssh | warp (пусто — оба)")
		// Android: та же раскладка, что у панели и супервизора.
		rootDir = flag.String("root", "", "каталог данных вне iOS (/data/adb/pixie): включает Android-раскладку путей")
	)
	flag.Parse()

	if *rootDir != "" {
		r := dataroot.New(*rootDir)
		set := map[string]bool{}
		flag.Visit(func(f *flag.Flag) { set[f.Name] = true })
		if !set["proxy-config"] {
			*proxyCfg = r.Etc("proxy.json")
		}
		if !set["run-dir"] {
			*runDir = r.File("run")
		}
		if !set["log"] {
			*logPath = r.Log("pixie-proxy.log")
		}
		if !set["ip"] {
			*ip = dataroot.DetectIPv4()
		}
		// На Android адрес и сеть меняются (Wi-Fi, мобильная, VPN), а прежний
		// дефолт 192.168.1.0/24 отрезал бы половину домашних сетей. Пускаем
		// только частные диапазоны: прокси торчит в LAN и в интернет не должен.
		if !set["allow"] {
			*allow = "192.168.0.0/16,10.0.0.0/8,172.16.0.0/12"
		}
		// jetsam — только darwin; на Android лимит не к чему поднимать.
		if !set["memlimit"] {
			*memLimit = 0
		}
		if err := os.MkdirAll(*runDir, 0o700); err != nil {
			fmt.Fprintf(os.Stderr, "pixie-proxy: каталог снимков %s: %v\n", *runDir, err)
			os.Exit(1)
		}
	}

	h, err := host.Open(*logPath, *memLimit)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer h.Close()

	// Имена нужны и прокси: ssh-хост из конфига, MASQUE-endpoint, WireGuard
	// engage.cloudflareclient.com. На Android /etc/resolv.conf нет — см. netdns.
	netdns.Install(func(format string, args ...any) { h.Logger("proxy").Printf(format, args...) })

	allowNets, err := parseAllow(*allow)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	proxy := proxyx.NewManagerRole(*role, *proxyCfg, allowNets, h.Logger("proxy").Printf)
	proxy.Load()
	h.Logger("proxy").Printf("pixie-proxy starting: role=%q ip=%s config=%s", *role, *ip, *proxyCfg)

	// Конфиг правит панель — другой процесс, поэтому перечитываем файл сами.
	go proxy.Watch(ctx, 2*time.Second)
	go proxy.Monitor(ctx, 60*time.Second)
	lg := h.Logger("proxy")
	go publishState(ctx, filepath.Join(*runDir, "proxy.json"), proxy, lg.Printf)

	<-ctx.Done()
	lg.Print("signal received, shutting down")
	proxy.Stop()
}

// publishState публикует состояние туннелей для панели раз в две секунды.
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
