//go:build !windows

// pixie-supervisor — единственный процесс-долгожитель Android-модуля.
//
//	KernelSU → service.sh → pixie-supervisor (root)
//	                          ├─ pixie-panel  :8081
//	                          ├─ pixie-proxy  :1081-1084
//	                          └─ tg-ws-proxy  :1080
//
// Почему он нужен: в Magisk/KernelSU нельзя добавить свои init-сервисы (.rc
// читаются init'ом раньше, чем становится виден оверлей модуля), а панель не
// должна владеть процессами — иначе её рестарт рвёт туннели. Поэтому дети живут
// под супервизором, а панель общается с ним по unix-сокету теми же именами
// действий, что и раньше с launchctl.
//
// Супервизор ничего не знает про прокси и панель: список детей — это
// etc/supervisor.json (или встроенный дефолт), а состояние каждого ребёнка —
// это его pid, код выхода и экспоненциальный backoff 1s → 60s.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"pixie/internal/dataroot"
	"pixie/internal/logx"
)

// Состояния ребёнка. Строки отдаются панели как есть: UI показывает их в
// карточке сервиса, поэтому они короткие и без пробелов.
const (
	stateStopped  = "stopped"
	stateStarting = "starting"
	stateRunning  = "running"
	stateBackoff  = "backoff"
	stateMissing  = "missing"
)

// stableRun — сколько ребёнок должен прожить, чтобы считать падение разовым и
// сбросить backoff. Иначе «падает сразу» навсегда остаётся на 60 секундах.
const stableRun = 30 * time.Second

// terminateGrace — сколько ждём после SIGTERM перед SIGKILL.
//
// 8 секунд, а не 5: панель на выходе сама ждёт свои горутины до 5 с
// (host.Runner.Wait), и при меньшем grace её пришлось бы добивать SIGKILL'ом
// на самом интересном месте — при закрытии лога.
const terminateGrace = 8 * time.Second

// childSpec — один ребёнок. Описание живёт в etc/supervisor.json, поэтому
// добавление нового демона не требует правки кода.
type childSpec struct {
	Name      string   `json:"name"`
	Bin       string   `json:"bin"`
	Args      []string `json:"args,omitempty"`
	Dir       string   `json:"dir,omitempty"`
	Env       []string `json:"env,omitempty"`
	Log       string   `json:"log,omitempty"`
	Autostart bool     `json:"autostart,omitempty"`
	Disabled  bool     `json:"disabled,omitempty"`
}

type config struct {
	Children []childSpec `json:"children"`
}

func main() {
	root := flag.String("root", dataroot.DefaultDir, "каталог данных pixie (etc, run, logs)")
	socket := flag.String("socket", "", "unix-сокет API (по умолчанию <root>/run/supervisor.sock)")
	cfgPath := flag.String("config", "", "список детей (по умолчанию <root>/etc/supervisor.json, файла нет — встроенный дефолт)")
	logPath := flag.String("log", "", "лог супервизора (по умолчанию <root>/logs/supervisor.log)")
	autostart := flag.String("autostart", "", "кого поднять сразу: имена через запятую (пусто — только те, у кого autostart в конфиге)")
	flag.Parse()

	r := dataroot.New(*root)
	if *socket == "" {
		*socket = r.Supervisord()
	}
	if *cfgPath == "" {
		*cfgPath = r.Etc("supervisor.json")
	}
	if *logPath == "" {
		*logPath = r.Log("supervisor.log")
	}
	if err := r.MkdirAll(); err != nil {
		fmt.Fprintf(os.Stderr, "supervisor: каталоги данных: %v\n", err)
		os.Exit(1)
	}

	out, err := logx.Open(*logPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "supervisor: лог %s: %v\n", *logPath, err)
		os.Exit(1)
	}
	defer out.Close()
	log.SetOutput(out)
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	logf := func(format string, args ...any) { log.Printf(format, args...) }

	// Один супервизор на устройство: второй экземпляр молча выходит, иначе
	// дети начнут драться за порты.
	if !claimPIDFile(r.Run("supervisor.pid")) {
		logf("уже запущен (pid из %s), выхожу", r.Run("supervisor.pid"))
		return
	}

	specs := loadSpecs(*cfgPath, r, logf)
	sup := newSupervisor(r, specs, logf)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	sup.run(ctx)

	srv, err := sup.listen(*socket)
	if err != nil {
		logf("сокет %s: %v", *socket, err)
		os.Exit(1)
	}
	logf("pixie-supervisor стартовал: root=%s socket=%s детей=%d", r.Dir, *socket, len(specs))

	for _, name := range sup.autostart(*autostart) {
		if _, err := sup.children[name].start(); err != nil {
			logf("автозапуск %s: %v", name, err)
			continue
		}
		logf("автозапуск %s", name)
	}

	<-ctx.Done()
	logf("получен сигнал, останавливаю детей")
	srv.Close()
	sup.shutdown()
	_ = os.Remove(*socket)
	_ = os.Remove(r.Run("supervisor.pid"))
	logf("остановлен")
}

// claimPIDFile — защита от второго экземпляра. Живой pid → false; мёртвый
// (после ребута) → файл перезаписывается.
func claimPIDFile(path string) bool {
	if b, err := os.ReadFile(path); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 0 && pid != os.Getpid() {
			if syscall.Kill(pid, 0) == nil {
				return false
			}
		}
	}
	_ = os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	return true
}

// loadSpecs читает etc/supervisor.json. Файла нет — встроенный дефолт: так
// модуль работает сразу после установки, а правка json добавляет свои демоны.
func loadSpecs(path string, r dataroot.Root, logf func(string, ...any)) []childSpec {
	b, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			logf("конфиг %s: %v — беру дефолт", path, err)
		}
		return defaultSpecs(r)
	}
	var c config
	if err := json.Unmarshal(b, &c); err != nil {
		logf("конфиг %s не разобран: %v — беру дефолт", path, err)
		return defaultSpecs(r)
	}
	if len(c.Children) == 0 {
		logf("конфиг %s пуст — беру дефолт", path)
		return defaultSpecs(r)
	}
	// Относительные пути в json считаем от каталога конфига, а %SECRET%
	// подставляем из <root>/etc/tgws/secret.hex, чтобы ссылка tg:// не
	// менялась при каждом старте.
	for i := range c.Children {
		ch := &c.Children[i]
		if ch.Bin != "" && !filepath.IsAbs(ch.Bin) {
			ch.Bin = filepath.Join(filepath.Dir(path), ch.Bin)
		}
		if ch.Log != "" && !filepath.IsAbs(ch.Log) {
			ch.Log = filepath.Join(filepath.Dir(path), ch.Log)
		}
	}
	return c.Children
}

// defaultSpecs — то же, что шаблон etc/supervisor.json.template в модуле.
// Бинарники ищутся рядом с супервизором (<module>/bin), данные — в -root.
func defaultSpecs(r dataroot.Root) []childSpec {
	binDir := "."
	if exe, err := os.Executable(); err == nil {
		binDir = filepath.Dir(exe)
	}
	return []childSpec{
		{
			Name:      "panel",
			Bin:       filepath.Join(binDir, "pixie-panel"),
			Args:      []string{"-root", r.Dir},
			Log:       r.Log("pixie-panel.log"),
			Autostart: true,
		},
		{
			Name: "proxy",
			Bin:  filepath.Join(binDir, "pixie-proxy"),
			Args: []string{"-root", r.Dir},
			Log:  r.Log("pixie-proxy.log"),
		},
		{
			Name: "tg-ws",
			Bin:  filepath.Join(binDir, "tg-ws-proxy"),
			// tg-ws-proxy-rs (valnesfjord) из релиза: статический musl-бинарь
			// под arm64, SOCKS5 только для адресов Telegram, без авторизации —
			// поэтому socks-host 0.0.0.0 безопасен в LAN, но не в интернете.
			Args: []string{
				"--host", "127.0.0.1", "--port", "1443",
				"--socks-enabled", "--socks-host", "0.0.0.0", "--socks-port", "1080",
				"--secret", "%SECRET%",
				"--link-ip", "%IP%",
				"--log-file", r.Log("tg-ws.log"),
				// Иначе он подхватил бы HTTPS_PROXY из окружения и ушёл в
				// чужой прокси вместо прямого WSS к Telegram.
				"--no-outbound-proxy",
			},
			Log: r.Log("tg-ws.out"),
		},
	}
}

// supervisor — набор детей и их общий API.
type supervisor struct {
	root     dataroot.Root
	children map[string]*child
	order    []string
	logf     func(string, ...any)
}

func newSupervisor(r dataroot.Root, specs []childSpec, logf func(string, ...any)) *supervisor {
	s := &supervisor{root: r, children: map[string]*child{}, logf: logf}
	for _, spec := range specs {
		if spec.Name == "" || spec.Disabled {
			continue
		}
		if _, dup := s.children[spec.Name]; dup {
			logf("дубль имени %q в конфиге — пропускаю", spec.Name)
			continue
		}
		s.children[spec.Name] = newChild(spec, r, logf)
		s.order = append(s.order, spec.Name)
	}
	return s
}

func (s *supervisor) autostart(extra string) []string {
	want := map[string]bool{}
	for _, name := range strings.Split(extra, ",") {
		if name = strings.TrimSpace(name); name != "" {
			want[name] = true
		}
	}
	var out []string
	for _, name := range s.order {
		c := s.children[name]
		if c.spec.Autostart || want[name] {
			out = append(out, name)
		}
	}
	return out
}

// run поднимает по горутине на ребёнка: каждая сама решает, когда спать, а
// когда держать процесс.
func (s *supervisor) run(ctx context.Context) {
	for _, name := range s.order {
		go s.children[name].loop(ctx)
	}
}

func (s *supervisor) shutdown() {
	var wg sync.WaitGroup
	for _, name := range s.order {
		c := s.children[name]
		wg.Add(1)
		go func(c *child) {
			defer wg.Done()
			c.stop()
		}(c)
	}
	wg.Wait()
}

func (s *supervisor) listen(path string) (*http.Server, error) {
	_ = os.Remove(path) // сокет от прошлой загрузки
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		s.logf("chmod %s: %v", path, err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/status", s.handleStatus)
	mux.HandleFunc("/action", s.handleAction)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logf("сокет закрылся: %v", err)
		}
	}()
	return srv, nil
}

type childStatus struct {
	Name      string `json:"name"`
	State     string `json:"state"`
	Known     bool   `json:"known"`
	PID       int    `json:"pid"`
	UptimeSec int64  `json:"uptime_sec"`
	Restarts  int    `json:"restarts"`
	Backoff   int64  `json:"backoff_sec"`
	LastExit  int    `json:"last_exit"`
	Log       string `json:"log,omitempty"`
	Error     string `json:"error,omitempty"`
}

type statusReply struct {
	PID       int           `json:"pid"`
	Root      string        `json:"root"`
	UptimeSec int64         `json:"uptime_sec"`
	Services  []childStatus `json:"services"`
}

func (s *supervisor) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	reply := statusReply{PID: os.Getpid(), Root: s.root.Dir, Services: []childStatus{}}
	for _, name := range s.order {
		reply.Services = append(reply.Services, s.children[name].status())
	}
	if sec, ok := systemUptime(); ok {
		reply.UptimeSec = sec
	}
	writeJSON(w, http.StatusOK, reply)
}

func (s *supervisor) handleAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Name    string `json:"name"`
		Service string `json:"service"`
		Action  string `json:"action"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "bad json: " + err.Error()})
		return
	}
	name := req.Name
	if name == "" {
		name = req.Service
	}
	c, ok := s.children[name]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "неизвестный юнит " + name})
		return
	}
	var (
		out string
		err error
	)
	switch req.Action {
	case "start":
		out, err = c.start()
	case "stop":
		out, err = c.stop()
	case "restart":
		out, err = c.restart()
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "неизвестное действие " + req.Action})
		return
	}
	reply := map[string]any{"ok": err == nil, "service": name, "action": req.Action, "output": out}
	if err != nil {
		reply["error"] = err.Error()
		s.logf("%s %s: %v", req.Action, name, err)
	} else {
		s.logf("%s %s: ok", req.Action, name)
	}
	writeJSON(w, http.StatusOK, reply)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// --- ребёнок ---

type child struct {
	spec   childSpec
	root   dataroot.Root
	logf   func(string, ...any)
	wake   chan struct{}
	secret string

	mu       sync.Mutex
	wanted   bool
	cmd      *exec.Cmd
	state    string
	known    bool
	pid      int
	started  time.Time
	restarts int
	lastExit int
	backoff  time.Duration
	err      string
}

func newChild(spec childSpec, r dataroot.Root, logf func(string, ...any)) *child {
	c := &child{spec: spec, root: r, logf: logf, wake: make(chan struct{}, 1), state: stateStopped}
	if _, err := os.Stat(spec.Bin); err == nil {
		c.known = true
	}
	return c
}

func (c *child) notify() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *child) status() childStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := childStatus{
		Name:     c.spec.Name,
		State:    c.state,
		Known:    c.known,
		PID:      c.pid,
		Restarts: c.restarts,
		LastExit: c.lastExit,
		Log:      c.logPath(),
		Error:    c.err,
	}
	if c.state == stateBackoff {
		st.Backoff = int64(c.backoff / time.Second)
	}
	if c.pid > 0 && !c.started.IsZero() {
		st.UptimeSec = int64(time.Since(c.started).Seconds())
		if st.UptimeSec < 0 {
			st.UptimeSec = 0
		}
	}
	return st
}

func (c *child) logPath() string {
	if c.spec.Log != "" {
		return c.spec.Log
	}
	return c.root.Log(c.spec.Name + ".log")
}

// args подставляет %SECRET% из <root>/etc/tgws/secret.hex и %IP% из адреса
// телефона. Секрет создаётся при первом обращении: без стабильного секрета
// ссылка tg:// меняется после каждого рестарта, и Телеграм теряет прокси.
//
// Если подставить нечего (нет адреса, не создался секрет), выкидываем и сам
// флаг: оставить «--secret» без значения значит скормить tg-ws следующий флаг.
func (c *child) args() []string {
	out := make([]string, 0, len(c.spec.Args))
	for _, a := range c.spec.Args {
		var value string
		switch {
		case strings.Contains(a, "%SECRET%"):
			secret, err := c.ensureSecret()
			if err != nil {
				c.logf("%s: секрет tg-ws: %v", c.spec.Name, err)
				out = dropFlag(out)
				continue
			}
			value = strings.ReplaceAll(a, "%SECRET%", secret)
		case strings.Contains(a, "%IP%"):
			ip := dataroot.DetectIPv4()
			if ip == "" {
				c.logf("%s: не определил адрес телефона — %s пропущен", c.spec.Name, a)
				out = dropFlag(out)
				continue
			}
			value = strings.ReplaceAll(a, "%IP%", ip)
		default:
			value = a
		}
		out = append(out, value)
	}
	return out
}

// dropFlag убирает флаг, к которому относилось пропущенное значение.
func dropFlag(args []string) []string {
	if n := len(args); n > 0 && strings.HasPrefix(args[n-1], "-") {
		return args[:n-1]
	}
	return args
}

func (c *child) ensureSecret() (string, error) {
	if c.secret != "" {
		return c.secret, nil
	}
	path := c.root.Etc(filepath.Join("tgws", "secret.hex"))
	if b, err := os.ReadFile(path); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			c.secret = s
			return s, nil
		}
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	s := hex.EncodeToString(raw[:])
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(s+"\n"), 0o600); err != nil {
		return "", err
	}
	c.secret = s
	c.logf("%s: создан секрет %s", c.spec.Name, path)
	return s, nil
}

// start просит loop поднять ребёнка и ждёт появления pid (или ошибки), чтобы
// панель сразу показала реальное состояние, а не «запускается».
func (c *child) start() (string, error) {
	c.mu.Lock()
	if c.pid > 0 && c.wanted {
		c.mu.Unlock()
		return "", errors.New("уже запущен")
	}
	c.wanted = true
	c.backoff = 0
	c.err = ""
	c.mu.Unlock()
	c.notify()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		pid, state, errStr := c.pid, c.state, c.err
		c.mu.Unlock()
		if pid > 0 {
			return fmt.Sprintf("pid %d", pid), nil
		}
		if state == stateMissing {
			return "", errors.New(errStr)
		}
		time.Sleep(50 * time.Millisecond)
	}
	c.mu.Lock()
	state, errStr := c.state, c.err
	c.mu.Unlock()
	if state == stateMissing {
		return "", errors.New(errStr)
	}
	return "запускается", nil
}

// stop гасит ребёнка вместе с группой процессов: дети запускаются с Setpgid,
// поэтому TERM по -pid доходит и до внуков (ssh-туннель, wireguard).
func (c *child) stop() (string, error) {
	c.mu.Lock()
	c.wanted = false
	pid := c.pid
	c.mu.Unlock()
	c.notify()
	if pid > 0 {
		// Сначала TERM: панель допишет лог, прокси закроет листенеры и не
		// оставит полуживых ssh/wireguard-сессий. KILL — только если не успел
		// за terminateGrace (у Android-процессов бывает долгий teardown).
		c.killGroup(pid, syscall.SIGTERM)
		if !c.waitGone(terminateGrace) {
			c.logf("%s: не завершился за %s, SIGKILL", c.spec.Name, terminateGrace)
			c.killGroup(pid, syscall.SIGKILL)
			c.waitGone(terminateGrace)
		}
	}
	c.mu.Lock()
	c.state = stateStopped
	c.err = ""
	c.mu.Unlock()
	return "остановлен", nil
}

func (c *child) restart() (string, error) {
	if _, err := c.stop(); err != nil {
		return "", err
	}
	return c.start()
}

// waitGone ждёт, пока loop опустит c.pid после Wait. Именно pid, а не kill(0):
// зомби ещё отвечает на сигнал 0, но процессом уже не является.
func (c *child) waitGone(d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		pid := c.pid
		c.mu.Unlock()
		if pid == 0 {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

func (c *child) killGroup(pid int, sig syscall.Signal) {
	if err := syscall.Kill(-pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		c.logf("%s: сигнал %v группе %d: %v", c.spec.Name, sig, pid, err)
	}
}

// loop — жизненный цикл одного ребёнка: спит, пока не попросят запустить,
// поднимает процесс, ждёт его, при падении перезапускает с backoff.
func (c *child) loop(ctx context.Context) {
	for {
		c.mu.Lock()
		want := c.wanted
		c.mu.Unlock()
		if !want {
			c.mu.Lock()
			c.state = stateStopped
			c.mu.Unlock()
			select {
			case <-c.wake:
				continue
			case <-ctx.Done():
				return
			}
		}

		ran, err := c.runOnce()
		if err != nil {
			// Конфигурационная ошибка (нет бинарника, не открылся лог):
			// ретраить бессмысленно, иначе получим вечный backoff в никуда.
			c.mu.Lock()
			c.state = stateMissing
			c.known = false
			c.wanted = false
			c.err = err.Error()
			c.mu.Unlock()
			c.logf("%s: %v", c.spec.Name, err)
			continue
		}

		c.mu.Lock()
		want = c.wanted
		exit := c.lastExit
		c.mu.Unlock()
		if !want {
			c.mu.Lock()
			c.state = stateStopped
			c.mu.Unlock()
			continue
		}

		c.mu.Lock()
		if ran > stableRun {
			c.backoff = 0
		}
		if c.backoff == 0 {
			c.backoff = time.Second
		} else if c.backoff *= 2; c.backoff > 60*time.Second {
			c.backoff = 60 * time.Second
		}
		bo := c.backoff
		c.restarts++
		c.state = stateBackoff
		c.err = fmt.Sprintf("завершился с кодом %d через %s, перезапуск через %s",
			exit, ran.Round(time.Second), bo)
		c.mu.Unlock()
		c.logf("%s: %s", c.spec.Name, c.err)

		select {
		case <-time.After(bo):
		case <-c.wake: // пришло явное действие — не ждём остаток backoff
		case <-ctx.Done():
			return
		}
	}
}

// runOnce поднимает процесс и блокируется до его выхода. Возвращает, сколько
// процесс прожил, и ошибку только на «не удалось даже запустить».
func (c *child) runOnce() (time.Duration, error) {
	if _, err := os.Stat(c.spec.Bin); err != nil {
		return 0, fmt.Errorf("нет бинарника %s: %w", c.spec.Bin, err)
	}
	lg, err := logx.Open(c.logPath())
	if err != nil {
		return 0, fmt.Errorf("лог %s: %w", c.logPath(), err)
	}
	defer lg.Close()

	cmd := exec.Command(c.spec.Bin, c.args()...)
	cmd.Dir = c.spec.Dir
	if len(c.spec.Env) > 0 {
		cmd.Env = append(os.Environ(), c.spec.Env...)
	}
	cmd.Stdout = lg
	cmd.Stderr = lg
	// Своя группа процессов: TERM по -pid гасит и внуков (children тоже).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("старт %s: %w", c.spec.Bin, err)
	}

	c.mu.Lock()
	c.cmd = cmd
	c.pid = cmd.Process.Pid
	c.known = true
	c.state = stateRunning
	c.started = time.Now()
	c.err = ""
	c.mu.Unlock()
	oomScoreAdj(c.pid, -1000, c.logf, c.spec.Name)
	c.logf("%s: запущен pid %d", c.spec.Name, c.pid)

	err = cmd.Wait()
	c.mu.Lock()
	ran := time.Since(c.started)
	c.cmd = nil
	c.pid = 0
	c.lastExit = exitCode(err)
	c.mu.Unlock()
	c.logf("%s: вышел (%v) через %s", c.spec.Name, err, ran.Round(time.Second))
	return ran, nil
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// oomScoreAdj — чтобы агрессивный вендорный киллер (MIUI/HyperOS, EMUI) не
// выбрал ребёнка первым. -1000 требует root: модуль и так в root-домене.
func oomScoreAdj(pid, adj int, logf func(string, ...any), name string) {
	path := "/proc/" + strconv.Itoa(pid) + "/oom_score_adj"
	if err := os.WriteFile(path, []byte(strconv.Itoa(adj)), 0o644); err != nil {
		logf("%s: oom_score_adj=%d: %v", name, adj, err)
	}
}

// systemUptime — время работы устройства для /status (Android не обязан иметь
// утилиту uptime, а /proc/uptime есть всегда).
func systemUptime() (int64, bool) {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0, false
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return 0, false
	}
	f, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0, false
	}
	return int64(f), true
}
