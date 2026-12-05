//go:build darwin

package panel

import (
	"os"
	"strings"
	"sync"
	"time"

	"pixie/internal/svc"
)

// launchdController — обёртка панели над общим пакетом svc. Раньше launchctl
// жил прямо здесь, но тот же набор действий нужен Telegram-боту, и две
// реализации неизбежно разошлись бы: бот перезапускал бы proxy не так, как
// панель. Теперь семантика print/kickstart/bootstrap/bootout одна на двоих.
type launchdController struct{}

func newServiceController(Options) ServiceController { return launchdController{} }

func unitOf(s Service) svc.Unit {
	return svc.Unit{
		Label:   s.Label,
		Name:    s.Name,
		Desc:    s.Desc,
		Plist:   s.Plist,
		TCP:     s.TCP,
		UDP:     s.UDP,
		Logs:    s.Logs,
		CanStop: s.CanStop,
	}
}

func (launchdController) Status(s Service) (ServiceState, error) {
	st := svc.Status(unitOf(s))
	return ServiceState{
		Loaded:   st.Loaded,
		State:    st.State,
		PID:      st.PID,
		LastExit: st.LastExit,
		Uptime:   st.Uptime,
		Err:      st.Err,
	}, nil
}

func (launchdController) Start(s Service) (string, error)   { return svc.Start(unitOf(s)) }
func (launchdController) Stop(s Service) (string, error)    { return svc.Stop(unitOf(s)) }
func (launchdController) Restart(s Service) (string, error) { return svc.Restart(unitOf(s)) }

// На rootless-JB утилит нет в /bin: uptime живёт в /var/jb/usr/bin. Ищем по
// списку кандидатов один раз на процесс.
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
			"uptime": {"/var/jb/usr/bin/uptime", "/usr/bin/uptime", "/bin/uptime"},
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
	for _, dir := range toolDirs {
		p := dir + "/" + name
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return name
}

// uptime — время работы устройства для статус-бара панели.
func uptime() string {
	out, err := run(3*time.Second, tool("uptime"))
	if err != nil {
		return ""
	}
	// "20:55  up 1:23, 3 users, load averages: ..." — оставляем только up ...
	s := strings.TrimSpace(out)
	if i := strings.Index(s, "up "); i >= 0 {
		s = s[i+3:]
		if j := strings.Index(s, ","); j > 0 {
			s = s[:j]
		}
	}
	return strings.TrimSpace(s)
}
