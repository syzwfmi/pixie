package main

// vault-sync-watch — демон-драйвер синхронизации vault. Живёт в launchd
// (system-домен, KeepAlive), бинарь обязан лежать в /var/jb: launchd на
// rootless-джейлбрейке не исполняет ни скрипты, ни бинари из /var/mobile
// (EX_CONFIG / operation not permitted — проверено), а из /var/jb — всё ок.
//
// Источники запуска синка:
//   - vault-сервер трогает /var/mobile/pixie/run/sync.now после каждого
//     сохранения (демон замечает свежее mtime за пару секунд);
//   - ПК/Android по ssh делают touch того же файла после своих сохранений;
//   - страховочный полный прогон раз в 5 минут сам по себе.
//
// Лок: mkdir run/sync.lock — одновременные прогоны бессмысленны и вредны
// для bisync; зависший лок (старше 20 минут) сносится.
// Владелец: демон от root, rclone создаёт файлы от root — в конце прогона
// всё сбрасывается на mobile:mobile (uid 501), как требует топология.

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	rclone    = "/var/jb/usr/bin/rclone"
	trigger   = "/var/mobile/pixie/run/sync.now"
	marker    = "/var/mobile/pixie/run/sync.mark"
	lockDir   = "/var/mobile/pixie/run/sync.lock"
	logPath   = "/var/mobile/pixie/logs/sync.log"
	filters   = "/var/mobile/pixie/etc/sync-filters.txt"
	src       = "/var/mobile/Documents/Obsidian Vault"
	pcPath    = "pc:Documents/Obsidian Vault"
	// droid: — это rclone serve sftp из KSU-модуля com.pixie.sync: он отдаёт
	// папку заметок КАК КОРЕНЬ, поэтому путь внутри пустой. Пока на Android
	// жил Termux-sshd, здесь стоял полный путь /storage/emulated/0/... — с
	// serve sftp он не существует, и пара выглядела недоступной.
	droid     = "droid:"
	staleMin  = 20
	fullEvery = 5 * time.Minute
)

func main() {
	log.SetPrefix("[sync-watch] ")
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	os.MkdirAll("/var/mobile/pixie/run", 0o755)
	if _, err := os.Stat(marker); err != nil {
		os.WriteFile(marker, []byte("0"), 0o644)
	}
	// Рестарт демона не должен превращаться во внеплановый синк: если
	// триггер старше старта — считаем его обработанным.
	fullRun := time.Now()
	if ti, err := os.Stat(trigger); err == nil && ti.ModTime().After(fullRun) {
		stampMarker(ti.ModTime())
	}

	// Лок прошлого процесса. launchd убивает демон SIGKILL'ом (bootout,
	// OOM-jetsam, обновление бинаря), а каталог-lock остаётся — и синк молча
	// простаивает до 20 минут по таймауту. Свежий старт означает, что второго
	// экземпляра этого юнита нет, поэтому мёртвый лок снимаем сразу.
	if _, err := os.Stat(lockDir); err == nil {
		if stale, pid := lockOwnerDead(); stale {
			log.Printf("старт: снимаю лок прошлого процесса (%s)", pid)
			os.RemoveAll(lockDir)
		}
	}

	for {
		now := time.Now()
		run := false
		if ti, err1 := os.Stat(trigger); err1 == nil {
			if mi, err2 := os.Stat(marker); err2 != nil || ti.ModTime().After(mi.ModTime()) {
				stampMarker(ti.ModTime())
				run = true
			}
		}
		if !run && now.Sub(fullRun) >= fullEvery {
			run = true
		}
		if run {
			syncAll()
			fullRun = time.Now()
		}
		time.Sleep(2 * time.Second)
	}
}

// stampMarker фиксирует факт обработки триггера временем самого триггера.
func stampMarker(t time.Time) {
	os.Chtimes(marker, t, t)
}

func syncAll() {
	if !acquireLock() {
		return
	}
	defer releaseLock()
	log.Printf("синк: старт")
	for _, pair := range [][2]string{{pcPath, "pc"}, {droid, "droid"}} {
		if !up(pair[0]) {
			log.Printf("%s недоступен — пропуск", pair[1])
			continue
		}
		bisync(pair[0], pair[1])
	}
	fixOwner()
	log.Printf("синк: завершён")
}

// rcloneEnv — конфиг явно: у launchd-процесса от root дефолтный
// ~/.config/rclone был бы в /var/root, а мы держим его в pixie/etc.
func rcloneEnv() []string {
	return append(os.Environ(), "RCLONE_CONFIG=/var/mobile/pixie/etc/rclone.conf")
}

func up(remote string) bool {
	c := exec.Command(rclone, "lsd", remote,
		"--contimeout", "5s", "--retries", "1", "--stats", "0", "--log-level", "ERROR")
	c.Env = rcloneEnv()
	c.Stdout, c.Stderr = nil, nil
	return c.Run() == nil
}

func bisync(remote, label string) {
	common := []string{
		"--conflict-resolve", "newer",
		"--filters-file", filters,
		"--create-empty-src-dirs",
		"--max-delete", "100",
		"--stats", "0",
		"--log-level", "INFO",
	}
	logf("%s: bisync старт", label)
	out, code := runBisync(remote, common)
	if code != 0 {
		logf("%s: bisync exit %d — самовосстановление --resync (newer)", label, code)
		out, code = runBisync(remote, append(common,
			"--resync", "--resync-mode", "newer", "--resilient"))
	}
	if code == 0 {
		logf("%s: bisync ок", label)
	} else {
		logf("%s: bisync ПРОВАЛ (%d)", label, code)
	}
	if len(out) > 4000 {
		out = out[len(out)-4000:]
	}
	appendLog(out)
}

func runBisync(remote string, args []string) (string, int) {
	all := append([]string{"bisync", src, remote}, args...)
	c := exec.Command(rclone, all...)
	c.Env = rcloneEnv()
	b, err := c.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		log.Printf("rclone: %v", err)
		code = -1
	}
	return string(b), code
}

// acquireLock — атомарный mkdir-лок; внутрь пишется pid владельца, чтобы
// отличить «синк идёт» от «процесс убили и каталог остался». Таймаут 20 минут
// остаётся страховкой на случай, когда pid переиспользован живым процессом.
func acquireLock() bool {
	for attempt := 0; attempt < 3; attempt++ {
		if err := os.Mkdir(lockDir, 0o755); err == nil {
			os.WriteFile(filepath.Join(lockDir, "pid"), []byte(strconv.Itoa(os.Getpid())), 0o644)
			return true
		}
		if stale, owner := lockOwnerDead(); stale {
			log.Printf("лок: снимаю мёртвый (%s)", owner)
			os.RemoveAll(lockDir)
			continue
		}
		if fi, err := os.Stat(lockDir); err == nil && time.Since(fi.ModTime()) > staleMin*time.Minute {
			os.RemoveAll(lockDir)
			continue
		}
		log.Printf("лок занят — синк уже идёт, пропуск")
		return false
	}
	return false
}

// lockOwnerDead сообщает, свободен ли лок: либо pid-файла нет, либо записанный
// в нём процесс уже не существует. Возвращает человекочитаемое описание.
func lockOwnerDead() (bool, string) {
	b, err := os.ReadFile(filepath.Join(lockDir, "pid"))
	if err != nil {
		return true, "нет pid"
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return true, "битый pid"
	}
	if pid == os.Getpid() {
		return false, fmt.Sprintf("pid %d (наш)", pid)
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return true, fmt.Sprintf("pid %d", pid)
	}
	// Сигнал 0 не доставляет ничего, только проверяет существование процесса.
	if err := p.Signal(syscall.Signal(0)); err != nil {
		return true, fmt.Sprintf("pid %d мёртв", pid)
	}
	return false, fmt.Sprintf("pid %d", pid)
}

func releaseLock() {
	// RemoveAll, а не Remove: внутри лока лежит pid, и Remove на непустом
	// каталоге молча падал бы, оставляя синк заблокированным до таймаута.
	if err := os.RemoveAll(lockDir); err != nil {
		log.Printf("лок: не снялся (%v)", err)
	}
}

func fixOwner() {
	filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid != 501 {
			os.Chown(p, 501, 501)
		}
		return nil
	})
}

func appendLog(s string) {
	if strings.TrimSpace(s) == "" {
		return
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	f.WriteString(s)
	if !strings.HasSuffix(s, "\n") {
		f.WriteString("\n")
	}
}

func logf(format string, a ...any) {
	appendLog(fmt.Sprintf(time.Now().Format("2006-01-02 15:04:05")+" "+format+"\n", a...))
}
