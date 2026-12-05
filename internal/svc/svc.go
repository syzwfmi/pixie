// Package svc — каталог юнитов pixie и управление ими через launchd.
//
// Один и тот же список служб нужен панели (вкладка Status) и Telegram-боту:
// иначе они начнут показывать разные наборы и по-разному перезапускать
// процессы. Здесь лежит единственная реализация launchctl
// (print/kickstart/bootstrap/bootout), которой панель пользуется через
// ServiceController, а бот — напрямую.
package svc

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Unit — юнит launchd: что показывать и чем управлять.
type Unit struct {
	Label   string
	Name    string
	Desc    string
	Plist   string
	TCP     []int
	UDP     []int
	Logs    []string
	CanStop bool
}

// State — состояние юнита. Err — не «упал», а «не смогли спросить».
type State struct {
	Loaded   bool
	State    string
	PID      int
	LastExit int
	Uptime   string
	Err      string
}

// Catalog — раскладка iOS. plistDir — LaunchDaemons (там живёт только панель),
// dataPlistDir — plist'ы для запуска по кнопке: их нельзя держать в
// LaunchDaemons, иначе launchd поднимет процессы при загрузке телефона.
func Catalog(plistDir, dataPlistDir string) []Unit {
	return []Unit{
		{
			Label: "com.pixie.panel",
			Name:  "panel",
			Desc:  "этот процесс: панель, вход, управление компонентами",
			Plist: plistDir + "/com.pixie.panel.plist",
			Logs:  []string{"/var/mobile/pixie/logs/pixie-panel.log"},
			// Останавливать себя из своей же панели — значит закрыть панель.
			CanStop: false,
		},
		{
			Label:   "com.pixie.pxe",
			Name:    "pxe",
			Desc:    "proxyDHCP · TFTP · HTTP :80 · NBD · NFSv3 · /persist",
			Plist:   dataPlistDir + "/com.pixie.pxe.plist",
			TCP:     []int{80, 2049, 10809, 10810, 10811},
			UDP:     []int{67, 69, 4011},
			Logs:    []string{"/var/mobile/pixie/logs/pixie-pxe.log"},
			CanStop: true,
		},
		{
			Label:   "com.pixie.sshtun",
			Name:    "sshtun",
			Desc:    "SOCKS5 ssh + HTTP(S) на SSH-туннеле",
			Plist:   dataPlistDir + "/com.pixie.sshtun.plist",
			TCP:     []int{1081, 1083},
			Logs:    []string{"/var/mobile/pixie/logs/pixie-sshtun.log"},
			CanStop: true,
		},
		{
			Label:   "com.pixie.warpp",
			Name:    "warpp",
			Desc:    "SOCKS5 WARP (MASQUE/WireGuard) + HTTP(S)",
			Plist:   dataPlistDir + "/com.pixie.warpp.plist",
			TCP:     []int{1082, 1084},
			Logs:    []string{"/var/mobile/pixie/logs/pixie-warpp.log"},
			CanStop: true,
		},
		{
			Label:   "com.pixie.portal",
			Name:    "portal",
			Desc:    "обратный SSH-туннель наружу (pinggy), ротация ссылки",
			Plist:   dataPlistDir + "/com.pixie.portal.plist",
			Logs:    []string{"/var/mobile/pixie/logs/pixie-portal.log"},
			CanStop: true,
		},
		{
			Label: "com.pixie.vault",
			Name:  "vault",
			Desc:  "веб-vault: заметки, просмотр и правка · Funnel /vault",
			Plist: dataPlistDir + "/com.pixie.vault.plist",
			TCP:   []int{8090},
			Logs:  []string{"/var/mobile/pixie/logs/pixie-vault.log"},
			// Публикуется наружу через Funnel; остановка закрывает только
			// веб-интерфейс, сами файлы остаются на месте.
			CanStop: true,
		},
		{
			Label:   "com.pixie.tgwsproxy",
			Name:    "tg-ws",
			Desc:    "SOCKS5 → Telegram WebSocket, :1080",
			Plist:   dataPlistDir + "/com.pixie.tgwsproxy.plist",
			TCP:     []int{1080},
			Logs:    []string{"/var/mobile/pixie/logs/tgwsproxy.out"},
			CanStop: true,
		},
	}
}

// Find ищет юнит по имени (warpp) или label (com.pixie.warpp).
func Find(units []Unit, ref string) (Unit, bool) {
	for _, u := range units {
		if u.Name == ref || u.Label == ref {
			return u, true
		}
	}
	return Unit{}, false
}

// Status спрашивает состояние через launchctl print.
func Status(u Unit) State {
	attrs, err := printUnit(u.Label)
	if err != nil {
		return State{Err: "не загружен в launchd"}
	}
	st := State{
		Loaded:   true,
		State:    attrs["state"],
		LastExit: atoiOrZero(attrs["last exit code"]),
	}
	st.PID = atoiOrZero(attrs["pid"])
	if st.PID > 0 {
		st.Uptime = procUptime(st.PID)
	}
	return st
}

// Start поднимает юнит: enable (снять старый disabled) → kickstart, если launchd
// уже знает label, иначе bootstrap plist'а. pxe/proxy/tgws лежат вне
// LaunchDaemons и сами не стартуют ни при загрузке, ни после bootstrap.
func Start(u Unit) (string, error) {
	lc := tool("launchctl")
	_, _ = run(10*time.Second, lc, "enable", "system/"+u.Label)
	if _, err := printUnit(u.Label); err == nil {
		if out, err := run(10*time.Second, lc, "kickstart", "system/"+u.Label); err == nil {
			return out, nil
		}
	}
	out, err := run(10*time.Second, lc, "bootstrap", "system", u.Plist)
	if err != nil {
		// старый launchctl на iOS иногда не знает bootstrap
		if out2, err2 := run(10*time.Second, lc, "load", "-w", u.Plist); err2 == nil {
			return out2, nil
		}
	}
	return out, err
}

// Stop выгружает юнит из launchd.
func Stop(u Unit) (string, error) {
	lc := tool("launchctl")
	out, err := run(10*time.Second, lc, "bootout", "system/"+u.Label)
	if err != nil {
		if out2, err2 := run(10*time.Second, lc, "unload", "-w", u.Plist); err2 == nil {
			return out2, nil
		}
	}
	return out, err
}

// Restart перезапускает юнит. Юнит мог ещё ни разу не бутстрапиться: панель
// держит plist'ы в /var/mobile/pixie/plists, и launchd узнаёт о них только по
// кнопке. kickstart по неизвестному label падает — это не «рестарт», а первый
// запуск.
func Restart(u Unit) (string, error) {
	if _, err := printUnit(u.Label); err != nil {
		return Start(u)
	}
	if u.Name == "proxy" {
		// ssh-юнит на Android перезапускаем через bootout+bootstrap: аргументы
		// launchd запоминает при загрузке, и kickstart их не обновит.
		if out, err := run(10*time.Second, tool("launchctl"), "bootout", "system/"+u.Label); err != nil {
			return out, err
		}
		return Start(u)
	}
	return run(15*time.Second, tool("launchctl"), "kickstart", "-k", "system/"+u.Label)
}

var unitAttr = regexp.MustCompile(`^([a-z ]+) = (.*)$`)

// На rootless-JB утилит нет в /bin: launchctl и uptime живут в /var/jb/usr/bin,
// ps остаётся системным. Ищем по списку кандидатов один раз на процесс.
var (
	toolOnce sync.Once
	toolPath = map[string]string{}
)

// toolDirs — где вообще лежат утилиты: rootless-JB + системные. Порядок важен:
// в /var/jb лежит свежая версия, в /usr/bin может быть старая или ничего.
var toolDirs = []string{"/var/jb/usr/bin", "/var/jb/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}

func tool(name string) string {
	toolOnce.Do(func() {
		cands := map[string][]string{
			"launchctl": {"/var/jb/usr/bin/launchctl", "/var/jb/bin/launchctl", "/bin/launchctl", "/usr/bin/launchctl"},
			"ps":        {"/bin/ps", "/usr/bin/ps", "/var/jb/usr/bin/ps"},
		}
		for name, list := range cands {
			for _, path := range list {
				if st, err := os.Stat(path); err == nil && !st.IsDir() {
					toolPath[name] = path
					break
				}
			}
		}
	})
	if p, ok := toolPath[name]; ok {
		return p
	}
	// Имя могли не внести в список выше. launchd даёт PATH=/usr/bin:/bin:...,
	// где путей rootless-JB нет, и exec.Command с голым именем падает
	// «executable file not found in $PATH».
	for _, dir := range toolDirs {
		p := dir + "/" + name
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return name
}

func printUnit(label string) (map[string]string, error) {
	out, err := run(5*time.Second, tool("launchctl"), "print", "system/"+label)
	attrs := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if m := unitAttr.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			attrs[m[1]] = m[2]
		}
	}
	return attrs, err
}

// run — запуск внешней утилиты с таймаутом и объединённым выводом.
func run(timeout time.Duration, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	var out strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &out
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		return "", err
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return out.String(), err
	case <-time.After(timeout):
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-done
		return out.String(), fmt.Errorf("%s: timeout %s", name, timeout)
	}
}

func procUptime(pid int) string {
	out, err := run(3*time.Second, tool("ps"), "-p", strconv.Itoa(pid), "-o", "etime=")
	if err != nil {
		return ""
	}
	fields := strings.Fields(out)
	if len(fields) == 0 {
		return ""
	}
	return fields[len(fields)-1]
}

func atoiOrZero(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return n
}
