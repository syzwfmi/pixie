// pixie-warpp — процесс WARP. Один выход, один файл конфига.
//
//	warpp  1082  SOCKS5 через WARP (MASQUE/WireGuard)
//	       1084  опциональный HTTP(S)-прокси на том же туннеле
//
// Конфиг — /var/mobile/pixie/etc/warpp.json (0600), в нём только секция WARP:
// SSH настроен отдельно, в etc/sshtun.json. Отдельный процесс нужен, чтобы
// перезапуск WARP (или его падение) не рвал SSH-туннель, через который идёт
// сессия пользователя. Состояние публикуется в run/warpp.json.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	_ "net/http/pprof"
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
		logPath  = flag.String("log", "/var/mobile/pixie/logs/pixie-warpp.log", "log file")
		memLimit = flag.Int("memlimit", 384, "per-process jetsam memory limit in MB, 0 to leave it alone")
		cfgPath  = flag.String("config", "/var/mobile/pixie/etc/warpp.json", "WARP config (JSON)")
		runDir   = flag.String("run-dir", "/var/mobile/pixie/run", "directory for the warpp.json snapshot")
		// pprof — адрес отладочного HTTP-сервера (127.0.0.1:6060). Пусто —
		// выключен. Нужен, чтобы измерять, куда уходит CPU в пакетном пути.
		pprofAddr = flag.String("pprof", "", "serve net/http/pprof on this address (debug only)")
		// probe — режим диагностики: перебрать эндпоинты WARP, напечатать
		// таблицу и выйти, ничего не слушая. Так проверяют канал после смены
		// сети, не трогая работающий прокси.
		probe = flag.Bool("probe", false, "check WARP endpoints, print the table and exit")
	)
	flag.Parse()

	if *probe {
		if err := runProbe(*cfgPath); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	h, err := host.Open(*logPath, *memLimit)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer h.Close()

	// MASQUE-эндпоинт и WireGuard-хост заданы именами; единый резолвер
	// (см. netdns) — чтобы одинаково работать на iOS и Android.
	netdns.Install(func(format string, args ...any) { h.Logger("warpp").Printf(format, args...) })

	allowNets, err := parseAllow(*allow)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	proxy := proxyx.NewManagerSection(proxyx.SectionWARP, *cfgPath, allowNets, h.Logger("warpp").Printf)
	proxy.Load()
	lg := h.Logger("warpp")
	lg.Printf("pixie-warpp starting: ip=%s config=%s", *ip, *cfgPath)

	go proxy.Watch(ctx, 2*time.Second)
	// Проба выхода — полный SOCKS5 + TLS + HTTP запрос на каждый листенер. Раз в
	// минуту это 1440 рукопожатий в сутки на демон при нулевой пользе: адрес
	// выхода меняется не чаще, чем переподключается туннель. Пяти минут хватает,
	// чтобы панель видела состояние, и это в 5 раз меньше мусора в сети.
	go proxy.Monitor(ctx, 5*time.Minute)
	go publishState(ctx, filepath.Join(*runDir, "warpp.json"), proxy, lg.Printf)

	if *pprofAddr != "" {
		lg.Printf("pprof на http://%s/debug/pprof/", *pprofAddr)
		go func() {
			srv := &http.Server{Addr: *pprofAddr, ReadHeaderTimeout: 5 * time.Second}
			if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				lg.Printf("pprof: %v", err)
			}
		}()
	}

	<-ctx.Done()
	lg.Print("signal received, shutting down")
	proxy.Stop()
}

// runProbe — режим -probe: читает секцию WARP из того же файла, что и демон, и
// поднимает по одному настоящему CONNECT-IP на каждый кандидат. Таблица идёт в
// stdout (её разбирает человек или скрипт), подробности — в stderr.
func runProbe(cfgPath string) error {
	cfg, err := proxyx.ReadSection(cfgPath, proxyx.SectionWARP)
	if err != nil {
		return err
	}
	mc := cfg.WARP.Masque
	if strings.TrimSpace(mc.Account) == "" {
		return fmt.Errorf("%s: в секции warp нет аккаунта MASQUE", cfgPath)
	}
	if mc.Protocol == "" {
		mc.Protocol = "h2"
	}

	res, err := proxyx.ProbeWarp(mc, func(f string, a ...any) {
		fmt.Fprintf(os.Stderr, f+"\n", a...)
	})
	if err != nil {
		return err
	}
	ok := 0
	for _, r := range res {
		fmt.Println(r)
		if r.OK {
			ok++
		}
	}
	fmt.Printf("рабочих %d из %d\n", ok, len(res))
	if ok == 0 {
		return errors.New("ни один эндпоинт не поднялся")
	}
	return nil
}

// publishState публикует состояние WARP-листенеров для панели раз в две секунды.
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
