//go:build !darwin

package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// supervisorController — управление юнитами через pixie-supervisor по
// unix-сокету. Панель при этом не владеет процессами: рестарт панели не рвёт
// туннели, а дети супервизора переживают перезапуск самой панели.
type supervisorController struct {
	path   string
	client *http.Client
}

func newServiceController(o Options) ServiceController {
	path := o.ServiceSocket
	if path == "" {
		path = defaultSocket
	}
	dialer := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}
	return supervisorController{
		path: path,
		client: &http.Client{
			Timeout:   5 * time.Second,
			Transport: &http.Transport{DialContext: dialer},
		},
	}
}

// defaultSocket — путь, который создаёт pixie-supervisor при -root по умолчанию.
const defaultSocket = "/data/adb/pixie/run/supervisor.sock"

type supervisorService struct {
	Name      string `json:"name"`
	State     string `json:"state"`
	Known     bool   `json:"known"`
	PID       int    `json:"pid"`
	UptimeSec int64  `json:"uptime_sec"`
	Restarts  int    `json:"restarts"`
	LastExit  int    `json:"last_exit"`
	Error     string `json:"error,omitempty"`
}

type supervisorStatus struct {
	Pid      int                 `json:"pid"`
	Services []supervisorService `json:"services"`
	Error    string              `json:"error,omitempty"`
}

func (c supervisorController) Status(svc Service) (ServiceState, error) {
	var reply supervisorStatus
	if err := c.do(http.MethodGet, "/status", nil, &reply); err != nil {
		return ServiceState{Err: "супервизор не отвечает: " + shortErr(err)}, err
	}
	for _, s := range reply.Services {
		if s.Name != svc.Name {
			continue
		}
		st := ServiceState{
			Loaded:   s.Known,
			State:    s.State,
			PID:      s.PID,
			LastExit: s.LastExit,
			Err:      s.Error,
		}
		if s.PID > 0 {
			st.Uptime = formatUptime(time.Duration(s.UptimeSec) * time.Second)
		}
		return st, nil
	}
	return ServiceState{Err: "супервизор не знает юнит " + svc.Name}, nil
}

func (c supervisorController) Start(svc Service) (string, error) {
	return c.action(svc, "start")
}

func (c supervisorController) Stop(svc Service) (string, error) {
	return c.action(svc, "stop")
}

func (c supervisorController) Restart(svc Service) (string, error) {
	return c.action(svc, "restart")
}

func (c supervisorController) action(svc Service, action string) (string, error) {
	body := map[string]string{"name": svc.Name, "action": action}
	var reply struct {
		OK     bool   `json:"ok"`
		Output string `json:"output"`
		Error  string `json:"error"`
	}
	if err := c.do(http.MethodPost, "/action", body, &reply); err != nil {
		return "", err
	}
	if !reply.OK {
		if reply.Error == "" {
			reply.Error = "супервизор отказал"
		}
		return reply.Output, errors.New(reply.Error)
	}
	return reply.Output, nil
}

// do — один запрос к супервизору. Ошибки упаковываются с подсказкой: чаще
// всего сокета нет, потому что супервизор не запущен.
func (c supervisorController) do(method, path string, body any, out any) error {
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://supervisor"+path, payload)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", c.path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("ответ супервизора не разобран: %w", err)
	}
	return nil
}

// --- то, что на Android недоступно, но нужно для компиляции общего кода ---

// tool на Android не ищет бинари в путях iOS: всё, что модулю нужно, лежит в
// /data/adb/modules/<id>/bin и вызывается супервизором по абсолютному пути.
func tool(name string) string { return name }

// launchctlPrint на Android нет: юнитов launchd не существует. Ошибка говорит
// ровно это, чтобы карточка в панели не врала про «загружен».
func launchctlPrint(string) (map[string]string, error) {
	return map[string]string{}, errors.New("launchd недоступен на этой платформе")
}

// uptime — время работы устройства из /proc/uptime (утилиты uptime в Android
// может не быть вовсе).
func uptime() string {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return ""
	}
	sec, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return ""
	}
	d := time.Duration(sec) * time.Second
	days := int(d / (24 * time.Hour))
	d -= time.Duration(days) * 24 * time.Hour
	out := ""
	if days > 0 {
		out = strconv.Itoa(days) + "d "
	}
	return out + d.Round(time.Minute).String()
}

// procUptime на Android не нужен: супервизор отдаёт uptime_sec сам, а ps в
// toybox считает etime иначе. Оставлен для совместимости вызовов.
func procUptime(int) string { return "" }
