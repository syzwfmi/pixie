// pixie-portal — обратный SSH-туннель наружу с ротацией публичной ссылки.
//
//	pixie-portal  ssh -R  публичный порт провайдера -> локальный сервис
//
// Зачем: в сетях, где сбоит Tailscale, нужен входной путь к телефону.
// Сервис держит исходящий (значит, проходящий любой NAT) ssh-сеанс к
// публичному туннельному провайдеру (pinggy) и публикует локальные порты
// (веб-vault, sshd) по выданной ссылке. Ссылка пишется в файл и в снимок
// run/portal.json; ротация ссылки — плановое переподключение каждые
// rotate_minutes.
//
// SSH строго неинтерактивный и только по ключу: никаких паролей, сессий и
// шелла — сеанс существует лишь как транспорт трафика (TCP-форварды).
// Дорога до провайдера выбирается полем via (warp | sshtun | direct |
// socks5://host:port) — тем же выбором выходов, что и в панели.
//
// Конфиг — /var/mobile/pixie/etc/portal.json (0600); панель правит файл,
// процесс перечитывает его по mtime.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"pixie/internal/host"
	"pixie/internal/netdns"
	"pixie/internal/portal"
)

func main() {
	var (
		cfgPath  = flag.String("config", "/var/mobile/pixie/etc/portal.json", "portal config (JSON)")
		logPath  = flag.String("log", "/var/mobile/pixie/logs/pixie-portal.log", "log file")
		runDir   = flag.String("run-dir", "/var/mobile/pixie/run", "directory for the portal.json snapshot")
		memLimit = flag.Int("memlimit", 192, "per-process jetsam memory limit in MB, 0 to leave it alone")
	)
	flag.Parse()

	h, err := host.Open(*logPath, *memLimit)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer h.Close()

	// Провайдер туннеля задан именем (a.pinggy.io) — нужен рабочий DNS.
	netdns.Install(func(format string, args ...any) { h.Logger("portal").Printf(format, args...) })

	lg := h.Logger("portal")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	runner, err := portal.NewRunner(*cfgPath, lg.Printf)
	if err != nil {
		lg.Printf("конфиг: %v", err)
	}
	lg.Printf("pixie-portal starting: config=%s", *cfgPath)

	if runner != nil {
		// Листенер ссылки живёт независимо от SSH-сеанса: он читает
		// Runner.State() из памяти и переживает ротацию.
		go runner.RunLink(ctx)
		go publishState(ctx, filepath.Join(*runDir, "portal.json"), runner, lg.Printf)
		if err := runner.Run(ctx); err != nil {
			lg.Printf("portal: %v", err)
		}
	} else {
		<-ctx.Done()
	}
	lg.Print("portal остановлен")
}

// publishState пишет снимок состояния для панели (ссылка, состояния форвардов).
func publishState(ctx context.Context, path string, r *portal.Runner, logf func(string, ...any)) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		st := r.State()
		if b, err := json.MarshalIndent(st, "", "  "); err == nil {
			b = append(b, '\n')
			if err := os.WriteFile(path, b, 0o644); err != nil {
				logf("снимок %s: %v", path, err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
