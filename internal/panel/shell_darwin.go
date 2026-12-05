//go:build darwin

package panel

// Встроенный шелл панели: интерактивный zsh в окне, которое выезжает снизу
// по кнопке «~» в шапке.
//
// Почему через `script`, а не через pty из Go: панель собирается без cgo, а
// пакета с openpty в зависимостях нет (golang.org/x/sys его не даёт). Тащить
// зависимость ради одного окна — лишний риск для деплоя на телефон, поэтому
// pty создаёт системный /var/jb/usr/bin/script. Размер pty выставляет `stty`
// уже внутри него: у `script` нет опции размера, а с пайпом на stdin pty
// достаётся 0x0 и zsh рисует приглашение по 80 колонок с мусором.
//
// Вывод копится в кольцевом буфере с абсолютным смещением. Браузер забирает
// его длинным опросом (?since=), а не потоком: iOS 15 ненадёжно стримит
// ReadableStream, а поллинг с 20-секундным ожиданием даёт ту же отзывчивость.

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	shellScript = "/var/jb/usr/bin/script"
	shellZsh    = "/var/jb/bin/zsh"
	shellHome   = "/var/root"

	// Буфер на сессию: хватает на несколько экранов истории, но панель не
	// съедает память телефона, если в шелле случайно запустят `yes`.
	shellBufLimit = 256 << 10
	// Простой, после которого сессия закрывается: вкладку закрыли, браузер
	// уснул — zsh не должен жить вечно.
	shellIdle = 15 * time.Minute
	// Больше трёх pty телефону не нужно, а лишние — это лишние зомби.
	shellMax = 3
	// Длинный опрос: столько держим запрос, если новых байт нет.
	shellPollTimeout = 20 * time.Second
	// Один ввод: команда, а не заливка файла.
	shellInputLimit = 8 << 10
	// Сколько байт незавершённой строки помнить для проверки.
	shellTailLimit = 4 << 10
)

// shellEnv — окружение сессии. Панель живёт под launchd с почти пустым
// окружением, поэтому PATH и HOME задаются явно: без них zsh не находит
// stty и команды из /var/jb/bin.
var shellEnv = []string{
	"HOME=" + shellHome,
	"USER=root",
	"LOGNAME=root",
	"SHELL=" + shellZsh,
	"TERM=xterm-256color",
	"PATH=/var/jb/usr/bin:/var/jb/bin:/var/jb/usr/sbin:/var/jb/sbin:/usr/bin:/bin:/usr/sbin:/sbin",
	"LANG=en_US.UTF-8",
	"LC_ALL=en_US.UTF-8",
	"TMPDIR=/tmp",
}

// shellSink — один Writer на stdout и stderr: так os/exec делает общий pipe,
// и порядок строк в терминале совпадает с реальным. Структура (а не функция)
// нужна потому, что exec сравнивает эти два поля между собой.
type shellSink struct{ s *shellSession }

func (w shellSink) Write(p []byte) (int, error) {
	w.s.append(p)
	return len(p), nil
}

type shellSession struct {
	id    string
	cmd   *exec.Cmd
	stdin io.WriteCloser

	mu     sync.Mutex
	buf    []byte
	base   int64
	exited bool
	code   int
	last   time.Time
	// line — хвост ещё не отправленной строки: по нему проверка видит и
	// посимвольный ввод, а не только готовую строку целиком.
	line   string
	notify chan struct{}
}

func newShellSession(logf func(string)) (*shellSession, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	s := &shellSession{
		id:     hex.EncodeToString(raw[:]),
		last:   time.Now(),
		notify: make(chan struct{}),
	}

	// stty — внутри pty, до exec: zsh получает уже правильный размер.
	init := "stty cols 120 rows 30 2>/dev/null; exec " + shellZsh + " -i"
	s.cmd = exec.Command(shellScript, "-q", "/dev/null", shellZsh, "-c", init)
	s.cmd.Env = shellEnv
	s.cmd.Dir = shellHome
	// Своя группа процессов: close должен валить и script, и zsh, и всё,
	// что пользователь успел запустить.
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := s.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	s.stdin = stdin
	sink := shellSink{s}
	s.cmd.Stdout = sink
	s.cmd.Stderr = sink

	if err := s.cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, err
	}
	go func() {
		err := s.cmd.Wait()
		s.markExited(exitCode(err))
		if logf != nil {
			logf("shell: сессия " + s.id[:6] + " завершилась (rc " + strconv.Itoa(exitCode(err)) + ")")
		}
	}()
	return s, nil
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

func (s *shellSession) append(p []byte) {
	s.mu.Lock()
	s.buf = append(s.buf, p...)
	if over := len(s.buf) - shellBufLimit; over > 0 {
		s.buf = append(s.buf[:0], s.buf[over:]...)
		s.base += int64(over)
	}
	s.last = time.Now()
	close(s.notify)
	s.notify = make(chan struct{})
	s.mu.Unlock()
}

func (s *shellSession) markExited(code int) {
	s.mu.Lock()
	s.exited = true
	s.code = code
	close(s.notify)
	s.notify = make(chan struct{})
	s.mu.Unlock()
}

// read отдаёт всё, что появилось после since. reset значит, что запрошенное
// место уже вытеснено из буфера и клиенту нужно начинать с начала буфера.
func (s *shellSession) read(since int64) (data []byte, next int64, reset, alive bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	alive = !s.exited
	if since < s.base {
		reset = true
		since = s.base
	}
	end := s.base + int64(len(s.buf))
	if since > end {
		since = end
	}
	data = append([]byte(nil), s.buf[since-s.base:]...)
	return data, since + int64(len(data)), reset, alive
}

// snapshot — состояние без чтения буфера: жив ли процесс и с каким кодом вышел.
func (s *shellSession) snapshot() (alive bool, code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.exited, s.code
}

func (s *shellSession) waitChan() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.notify
}

func (s *shellSession) touch() {
	s.mu.Lock()
	s.last = time.Now()
	s.mu.Unlock()
}

// inputTail — начало проверяемой строки: всё, что уже набрано после последнего
// перевода строки.
func (s *shellSession) inputTail() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.line
}

// noteInput запоминает хвост после успешной записи в pty.
func (s *shellSession) noteInput(data string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	line := s.line + data
	if i := strings.LastIndexByte(line, '\n'); i >= 0 {
		line = line[i+1:]
	}
	if len(line) > shellTailLimit {
		line = line[len(line)-shellTailLimit:]
	}
	s.line = line
}

func (s *shellSession) write(p []byte) error {
	s.mu.Lock()
	exited := s.exited
	s.last = time.Now()
	s.mu.Unlock()
	if exited {
		return errors.New("сессия завершена")
	}
	_, err := s.stdin.Write(p)
	return err
}

// kill валит всю группу процессов. Сначала закрываем stdin (zsh выходит сам),
// затем SIGKILL группе — если в шелле висит что-то, что EOF не замечает.
func (s *shellSession) kill() {
	if s.stdin != nil {
		_ = s.stdin.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
		_ = syscall.Kill(s.cmd.Process.Pid, syscall.SIGKILL)
	}
	s.markExited(-1)
}

// shellAvailable — кнопка «~» показывается только там, где реально есть чем
// запускать сессию: и `script`, и zsh лежат в Procursus.
func shellAvailable() bool {
	for _, path := range []string{shellScript, shellZsh} {
		if _, err := os.Stat(path); err != nil {
			return false
		}
	}
	return true
}

type shellHub struct {
	mu       sync.Mutex
	sessions map[string]*shellSession
	once     sync.Once
	logf     func(string)
}

var shells = &shellHub{sessions: map[string]*shellSession{}}

func (h *shellHub) reap() {
	h.once.Do(func() {
		go func() {
			for range time.Tick(time.Minute) {
				h.gc()
			}
		}()
	})
}

// gc закрывает завершённые сессии и те, что простояли без единого запроса.
func (h *shellHub) gc() {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	for id, s := range h.sessions {
		if alive, _ := s.snapshot(); !alive {
			delete(h.sessions, id)
			continue
		}
		if now.Sub(s.last) > shellIdle {
			s.kill()
			delete(h.sessions, id)
			if h.logf != nil {
				h.logf("shell: сессия " + id[:6] + " закрыта по простою")
			}
		}
	}
}

func (h *shellHub) open(logf func(string)) (*shellSession, error) {
	h.logf = logf
	h.reap()
	h.gc()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.sessions) >= shellMax {
		return nil, errors.New("уже открыто " + strconv.Itoa(len(h.sessions)) +
			" сессий — закрой лишние кнопкой «закрыть»")
	}
	s, err := newShellSession(logf)
	if err != nil {
		return nil, err
	}
	h.sessions[s.id] = s
	return s, nil
}

func (h *shellHub) get(id string) *shellSession {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[id]
}

func (h *shellHub) remove(id string) {
	h.mu.Lock()
	delete(h.sessions, id)
	h.mu.Unlock()
}

// --- HTTP -------------------------------------------------------------------

// POST /panel/api/shell/open → {id}
func (p *Panel) handleShellOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		writeJSONStatus(w, 405, map[string]any{"error": "только POST"})
		return
	}
	s, err := shells.open(p.log)
	if err != nil {
		writeJSONStatus(w, 429, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"id": s.id, "alive": true})
}

// GET /panel/api/shell/read?id=&since= → {data(base64), next, alive, reset, code}
//
// Длинный опрос: если новых байт нет, запрос висит до 20 с. Фронт сразу
// отправляет следующий, поэтому вывод приходит без заметной задержки.
func (p *Panel) handleShellRead(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		w.Header().Set("Allow", "GET")
		writeJSONStatus(w, 405, map[string]any{"error": "только GET"})
		return
	}
	s := shells.get(r.URL.Query().Get("id"))
	if s == nil {
		writeJSONStatus(w, 404, map[string]any{"error": "сессия не найдена"})
		return
	}
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	deadline := time.Now().Add(shellPollTimeout)
	for {
		data, next, reset, alive := s.read(since)
		if len(data) > 0 || reset || !alive || !time.Now().Before(deadline) {
			s.touch()
			_, code := s.snapshot()
			writeJSON(w, map[string]any{
				"data":  base64.StdEncoding.EncodeToString(data),
				"next":  next,
				"alive": alive,
				"reset": reset,
				"code":  code,
			})
			return
		}
		ch := s.waitChan()
		select {
		case <-ch:
		case <-time.After(time.Until(deadline)):
		case <-r.Context().Done():
			// Вкладку закрыли или свернули — молча выходим, сессия живёт
			// до простоя.
			return
		}
	}
}

// POST /panel/api/shell/input {id, data}
func (p *Panel) handleShellInput(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		writeJSONStatus(w, 405, map[string]any{"error": "только POST"})
		return
	}
	var req struct {
		ID   string `json:"id"`
		Data string `json:"data"`
		// OTP — код из Google Authenticator, если команда попала под guard.
		OTP string `json:"otp"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, shellInputLimit+1024)).Decode(&req); err != nil {
		writeJSONStatus(w, 400, map[string]any{"error": "плохой запрос: " + err.Error()})
		return
	}
	if len(req.Data) > shellInputLimit {
		writeJSONStatus(w, 413, map[string]any{"error": "слишком длинный ввод"})
		return
	}
	s := shells.get(req.ID)
	if s == nil {
		writeJSONStatus(w, 404, map[string]any{"error": "сессия не найдена"})
		return
	}
	// Проверяем не только этот кусок, но и уже набранный хвост строки: иначе
	// проверку обходила бы посимвольная отправка по одному байту.
	cand := s.inputTail() + req.Data
	if len(cand) > 2*shellTailLimit {
		cand = cand[len(cand)-2*shellTailLimit:]
	}
	if reason := shellGuardReason(cand); reason != "" {
		if req.OTP == "" {
			writeJSONStatus(w, 403, map[string]any{
				"otp_required": true,
				"reason":       reason,
			})
			return
		}
		if err := verifyOTP(req.OTP, time.Now()); err != nil {
			writeJSONStatus(w, 403, map[string]any{
				"otp_required": true,
				"reason":       reason,
				"error":        err.Error(),
			})
			return
		}
		if p.log != nil {
			// Саму команду не пишем: в ней бывают токены и пароли.
			p.log("shell: опасная команда подтверждена OTP (" + reason + ")")
		}
	}
	if err := s.write([]byte(req.Data)); err != nil {
		writeJSONStatus(w, 409, map[string]any{"error": err.Error()})
		return
	}
	s.noteInput(req.Data)
	writeJSON(w, map[string]any{"ok": true})
}

// POST /panel/api/shell/close {id}
func (p *Panel) handleShellClose(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		writeJSONStatus(w, 405, map[string]any{"error": "только POST"})
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&req)
	if s := shells.get(req.ID); s != nil {
		s.kill()
		shells.remove(req.ID)
	}
	writeJSON(w, map[string]any{"ok": true})
}
