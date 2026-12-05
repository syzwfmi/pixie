// pixie-panel — отдельный процесс админки. Один из четырёх компонентов pixie;
// остальные (pxe, proxy, tg-ws) живут своими юнитами launchd и поднимаются из
// этой панели.
//
//	panel  TCP/8081   /panel + /healthz, сюда смотрит Tailscale Funnel
//
// Панель ничего не делает с портами PXE и прокси: состояние она получает из
//
//	run/proxy.json  — снимок туннелей (пишет процесс pixie-proxy);
//	run/pxe.json    — счётчики NBD/NFS (пишет процесс pixie-pxe);
//	etc/proxy.json  — конфиг прокси: панель пишет, pixie-proxy перечитывает;
//	launchctl print/kickstart и dial по портам — как и раньше.
//
// Поэтому перезапуск прокси или PXE не трогает панель, а перезапуск панели не
// рвёт NBD-rootfs работающего гостя.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"pixie/internal/ca"
	"pixie/internal/dataroot"
	"pixie/internal/host"
	"pixie/internal/netdns"
	"pixie/internal/panel"
	"pixie/internal/svc"
	"pixie/internal/web"
)

func main() {
	var (
		ip        = flag.String("ip", "192.168.1.73", "advertised IPv4 address (shown in the panel)")
		panelTok  = flag.String("panel-token", "", "token required for /panel actions (empty: password/LAN only)")
		panelAuth = flag.String("panel-auth", "/var/mobile/pixie/etc/panel-auth.json",
			"panel password config (missing file: auth off)")
		panelListen = flag.String("panel-listen", "0.0.0.0:8081", "HTTP listener serving only /panel")
		// Адрес панели. Порт смотрит в интернет через Funnel, поэтому обычный
		// /panel/ открывал случайному гостю форму входа. Всё, что не совпадает
		// с этим путём, отдаёт заглушку. Пусто — встроенный секретный адрес.
		panelPath = flag.String("panel-path", "",
			"panel URL path (empty: /panel/youthoughtitwasgone); прочие пути отдают заглушку")
		decoyListen = flag.String("decoy-listen", "127.0.0.1:8082",
			"loopback listener serving only the decoy page (empty: off); Funnel publishes it as /")
		panelSetup = flag.Bool("panel-auth-setup", false,
			"read user:password from stdin, write -panel-auth and exit")
		// iOS: два независимых процесса — pixie-sshtun и pixie-warpp, у каждого
		// свой файл. На Android (-root) один pixie-proxy и один proxy.json,
		// поэтому -sshtun-config указывает на него, а -warp-config пуст.
		sshCfg = flag.String("sshtun-config", "/var/mobile/pixie/etc/sshtun.json",
			"SSH tunnel config (JSON)")
		warpCfg = flag.String("warp-config", "/var/mobile/pixie/etc/warpp.json",
			"WARP config (JSON; пусто — один файл с ssh)")
		portalCfg = flag.String("portal-config", "/var/mobile/pixie/etc/portal.json",
			"reverse SSH tunnel config (JSON)")
		runDir   = flag.String("run-dir", "/var/mobile/pixie/run", "component snapshots (sshtun.json, warpp.json, pxe.json)")
		httpRoot = flag.String("http-root", "/var/mobile/pixie/http", "boot artifacts directory")
		nfsRoot  = flag.String("nfs-root", "/var/mobile/pixie/nfs/persist", "NFS export root (/persist mirror)")
		pxeOn    = flag.Bool("pxe", true, "show the PXE component (pxe.json, artifacts, persist)")
		logPath  = flag.String("log", "/var/mobile/pixie/logs/pixie-panel.log", "log file")
		memLimit = flag.Int("memlimit", 96, "per-process jetsam memory limit in MB, 0 to leave it alone")
		plistDir = flag.String("plist-dir", "/var/jb/Library/LaunchDaemons", "launchd plist directory (только панель)")
		// pxe/proxy/tgws живут не в LaunchDaemons: launchd при загрузке грузит все
		// plist'ы оттуда, а KeepAlive=true сразу стартует их. Держим их рядом с
		// данными и бутстрапим по кнопке — bootstrap принимает путь вне
		// LaunchDaemons (проверено на iOS 15.8.4).
		dataPlistDir = flag.String("plist-data-dir", "/var/mobile/pixie/plists",
			"plists для ручного запуска (pxe/proxy/tgws)")
		// Android: один флаг вместо семи. Всё остальное выводится из него, и
		// юнитами управляет не launchd, а pixie-supervisor по unix-сокету.
		rootDir = flag.String("root", "", "каталог данных вне iOS (/data/adb/pixie): включает Android-раскладку путей")
		supSock = flag.String("supervisor-socket", "", "unix-сокет супервизора (по умолчанию <root>/run/supervisor.sock)")
		// На Android панель открывают из WebUI менеджера KernelSU (петля
		// 127.0.0.1) и из браузера на самом телефоне. Пароль там — только
		// помеха, а от чужих в LAN он по-прежнему нужен.
		localTrust = flag.Bool("panel-local-trust", false,
			"считать запросы с 127.0.0.1/::1 авторизованными (Android: включается -root)")
	)
	flag.Parse()

	// -root переводит панель в раскладку Android: пути выводятся из одного
	// каталога, PXE выключается (на Android его нет), адрес определяется сам
	// (при переключении Wi-Fi он меняется). Явно заданные флаги не трогаем.
	r := dataroot.Root{}
	if *rootDir != "" {
		r = dataroot.New(*rootDir)
		set := map[string]bool{}
		flag.Visit(func(f *flag.Flag) { set[f.Name] = true })
		override := func(name string, dst *string, val string) {
			if !set[name] {
				*dst = val
			}
		}
		override("panel-auth", panelAuth, r.Etc("panel-auth.json"))
		override("sshtun-config", sshCfg, r.Etc("proxy.json"))
		if !set["warp-config"] {
			// Android: ssh и warp в одном процессе, отдельный файл не нужен.
			*warpCfg = ""
		}
		override("run-dir", runDir, r.File("run"))
		override("http-root", httpRoot, r.File("http"))
		override("nfs-root", nfsRoot, r.File("nfs"))
		override("log", logPath, r.Log("pixie-panel.log"))
		override("supervisor-socket", supSock, r.Supervisord())
		if !set["ip"] {
			*ip = dataroot.DetectIPv4()
		}
		if !set["pxe"] {
			*pxeOn = false
		}
		if !set["panel-local-trust"] {
			*localTrust = true
		}
		// Android: панель открывают из WebUI KernelSU, и он ходит на /panel/.
		// Секретный адрес там не нужен — порт не публикуется в интернет.
		if !set["panel-path"] {
			*panelPath = "/panel/"
		}
		// Android: наружу ничего не публикуется, отдельный листенер заглушки
		// не нужен.
		if !set["decoy-listen"] {
			*decoyListen = ""
		}
		// jetsam — только darwin; на Android лимит не к чему поднимать.
		if !set["memlimit"] {
			*memLimit = 0
		}
		if err := r.MkdirAll(); err != nil {
			fmt.Fprintf(os.Stderr, "pixie-panel: каталоги %s: %v\n", r.Dir, err)
			os.Exit(1)
		}
	}

	// Офлайн-режим: задать/сменить пароль панели и выйти — панель может быть
	// закрыта, и разлочить её нужно без запуска демона.
	if *panelSetup {
		if err := panel.SetupPassword(*panelAuth, os.Stdin, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "panel-auth-setup: %v\n", err)
			os.Exit(2)
		}
		return
	}

	h, err := host.Open(*logPath, *memLimit)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer h.Close()

	// Android: /etc/resolv.conf нет, и Go-резолвер стучится в пустой ::1 — без
	// этой подмены панель не резолвит имена вообще (регистрация WARP падала с
	// «connection refused» на [::1]:53). На iOS файл на месте — Install молчит.
	netdns.Install(func(format string, args ...any) { h.Logger("panel").Printf(format, args...) })
	if n := ca.Loaded(); n > 0 {
		h.Logger("panel").Printf("ca: корней TLS из каталогов Android: %d", n)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	log.Printf("pixie-panel starting: listen=%s ip=%s", *panelListen, *ip)

	pnl := panel.New(panel.Options{
		IP:            *ip,
		HTTPRoot:      *httpRoot,
		NFSRoot:       *nfsRoot,
		PanelToken:    *panelTok,
		PanelAuthPath: *panelAuth,
		PanelPath:     *panelPath,
		PanelListen:   *panelListen,
		SSHTunPath:    *sshCfg,
		WarpPath:      *warpCfg,
		PortalPath:    *portalCfg,
		RunDir:        *runDir,
		PXE:           *pxeOn,
		LocalTrust:    *localTrust,
		Services:      serviceList(*rootDir, r, *panelListen, *plistDir, *dataPlistDir),
		ServiceSocket: *supSock,
		Logf:          h.Logger,
	})
	log.Printf("panel: адрес %s (остальные пути отдают заглушку)", pnl.BasePath())
	switch {
	case pnl.AuthLocked():
		log.Printf("panel: %s нет или он битый — панель закрыта, "+
			"вход только после pixie-panel -panel-auth-setup", *panelAuth)
	case !pnl.AuthEnabled():
		log.Printf("panel: пароль не задан — панель открыта всем, кто видит порт; " +
			"задайте его (pixie-panel -panel-auth-setup или панель → Безопасность), " +
			"особенно если публикуете через Funnel")
	}

	sup := host.NewRunner(ctx, h.Logger)
	sup.Start("panel", func() error { return web.ServePanelOnlyCtx(ctx, *panelListen, pnl, h.Logger) })
	if *decoyListen != "" {
		sup.Start("decoy", func() error {
			return web.ServePanelOnlyCtx(ctx, *decoyListen, pnl.DecoyHandler(), h.Logger)
		})
	}

	<-ctx.Done()
	log.Printf("signal received, shutting down")
	sup.Wait(5 * time.Second)
}

// serviceList — какие юниты показывает панель. С -root (Android) это panel,
// proxy и tg-ws: PXE не портируем. Без -root список iOS остаётся прежним.
func serviceList(root string, r dataroot.Root, listen, plistDir, dataPlistDir string) []panel.Service {
	if root == "" {
		return services(listen, plistDir, dataPlistDir)
	}
	return []panel.Service{
		{
			Label: "com.pixie.panel",
			Name:  "panel",
			Desc:  "этот процесс: панель, вход, управление компонентами",
			TCP:   portsOf(listen),
			Logs:  []string{r.Log("pixie-panel.log")},
			// Останавливать себя из своей же панели — значит закрыть панель.
			CanStop: false,
		},
		{
			Label:   "com.pixie.proxy",
			Name:    "proxy",
			Desc:    "SOCKS5 ssh/warp + опциональный HTTP(S)",
			TCP:     []int{1081, 1082, 1083, 1084},
			Logs:    []string{r.Log("pixie-proxy.log")},
			CanStop: true,
		},
		{
			Label:   "com.pixie.tgws",
			Name:    "tg-ws",
			Desc:    "SOCKS5 → Telegram WebSocket, :1080",
			TCP:     []int{1080},
			Logs:    []string{r.Log("tg-ws.log"), r.Log("tg-ws.out")},
			CanStop: true,
		},
	}
}

// services — все компоненты pixie. Панель показывает их как отдельные
// юниты: у каждого свой процесс, свой лог и свой набор портов, поэтому
// перезапуск одного не задевает остальные.
//
// plistDir — LaunchDaemons (там лежит только панель), dataPlistDir — plist'ы
// для запуска по кнопке: их не должно быть в LaunchDaemons, иначе launchd
// поднимет процессы при загрузке телефона.
func services(listen, plistDir, dataPlistDir string) []panel.Service {
	units := svc.Catalog(plistDir, dataPlistDir)
	out := make([]panel.Service, 0, len(units))
	for _, u := range units {
		out = append(out, panel.Service{
			Label:   u.Label,
			Name:    u.Name,
			Desc:    u.Desc,
			Plist:   u.Plist,
			TCP:     u.TCP,
			UDP:     u.UDP,
			Logs:    u.Logs,
			CanStop: u.CanStop,
		})
	}
	// Панель слушает порт из -panel-listen, а не фиксированный :8081.
	for i := range out {
		if out[i].Name == "panel" {
			out[i].TCP = portsOf(listen)
		}
	}
	return out
}

// portsOf вытаскивает порт из "0.0.0.0:8081".
func portsOf(listen string) []int {
	if _, port, err := net.SplitHostPort(listen); err == nil {
		var n int
		if _, err := fmt.Sscanf(port, "%d", &n); err == nil {
			return []int{n}
		}
	}
	return nil
}
