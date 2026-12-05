// pixie-vault — веб-интерфейс к папке заметок Obsidian-совместимого вида.
//
//	vault  TCP/8090  дерево заметок, просмотр, правка, поиск, wiki-ссылки
//
// Конфиг — /var/mobile/pixie/etc/vault.json (0600, root): папка заметок, адрес
// прослушивания, bcrypt-хеш пароля и секрет подписи cookie. Наружу смотрится
// через Tailscale Funnel по подпути /vault, но сервер про это не знает: он
// отвечает и на «/», и на «/vault/», подставляя префикс в ссылки по запросу.
//
//	# первый запуск: пароль читается из stdin, конфиг пишется сам
//	echo 'пароль' | pixie-vault -setup
//	# просто хеш (например, чтобы сменить пароль в существующем конфиге)
//	echo 'пароль' | pixie-vault -hash
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"pixie/internal/host"
	"pixie/internal/vault"
)

const version = "1.0.0"

func main() {
	var (
		cfgPath  = flag.String("config", "/var/mobile/pixie/etc/vault.json", "конфиг (JSON)")
		logPath  = flag.String("log", "/var/mobile/pixie/logs/pixie-vault.log", "файл лога")
		memLimit = flag.Int("memlimit", 384, "лимит памяти jetsam в МБ, 0 — не трогать")
		addr     = flag.String("listen", "", "перекрыть адрес прослушивания")
		root     = flag.String("root", "", "перекрыть папку заметок")
		base     = flag.String("base", "", "перекрыть префикс URL")
		setup    = flag.Bool("setup", false, "создать конфиг; пароль читается из stdin")
		user     = flag.String("user", "vault", "пользователь для -setup")
		title    = flag.String("title", "vault", "заголовок для -setup")
		force    = flag.Bool("force", false, "перезаписать существующий конфиг в -setup")
		hashMode = flag.Bool("hash", false, "напечатать bcrypt-хеш пароля из stdin и выйти")
		// Ограниченный аккаунт: правит и удаляет в корзину, но не чистит её.
		editorUser = flag.String("editor-user", "", "ограниченный аккаунт: правит и удаляет в корзину (не чистит)")
		editorPass = flag.Bool("editor-password", false, "задать пароль ограниченному аккаунту (из stdin)")
		readOnly   = flag.Bool("read-only", false, "запретить правку (только просмотр)")
	)
	flag.Parse()

	if *hashMode {
		pass, err := readPassword()
		if err != nil {
			fail(err)
		}
		h, err := vault.HashPassword(pass)
		if err != nil {
			fail(err)
		}
		fmt.Println(h)
		return
	}
	if *setup {
		if err := runSetup(*cfgPath, *user, *root, *addr, *title, *base, *readOnly, *force); err != nil {
			fail(err)
		}
		return
	}
	if *editorUser != "" || *editorPass {
		if err := setEditorAccount(*cfgPath, *editorUser, *editorPass); err != nil {
			fail(err)
		}
		return
	}

	h, err := host.Open(*logPath, *memLimit)
	if err != nil {
		fail(err)
	}
	defer h.Close()
	lg := h.Logger("vault")

	cfg, err := loadConfig(*cfgPath)
	if err != nil {
		fail(err)
	}
	// Флаги перекрывают файл: удобно поднять вторую копию на другом порту и
	// другой папке, не трогая рабочий конфиг.
	if *addr != "" {
		cfg.Listen = *addr
	}
	if *root != "" {
		cfg.Root = *root
	}
	if *base != "" {
		cfg.Base = *base
	}
	if cfg.Listen == "" {
		cfg.Listen = "0.0.0.0:8090"
	}
	// Темы аккаунтов лежат рядом с конфигом; в сам vault.json путь не пишем,
	// чтобы не менять формат конфига и не трогать его при деплое.
	cfg.ThemeFile = filepath.Join(filepath.Dir(*cfgPath), "vault-themes.json")

	srv, err := vault.NewServer(cfg, version, lg.Printf)
	if err != nil {
		fail(err)
	}

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		fail(fmt.Errorf("слушаю %s: %w", cfg.Listen, err))
	}
	lg.Printf("pixie-vault %s starting: listen=%s root=%s read_only=%v", version, cfg.Listen, cfg.Root, cfg.ReadOnly)

	httpSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// WebDAV (Obsidian) — отдельный слушатель: см. internal/vault/dav.go.
	var davSrv *http.Server
	if davAddr := srv.DAVListen(); davAddr != "" {
		davLn, err := net.Listen("tcp", davAddr)
		if err != nil {
			fail(fmt.Errorf("слушаю WebDAV %s: %w", davAddr, err))
		}
		davSrv = &http.Server{
			Handler:           srv.DAVHandler(),
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       300 * time.Second,
		}
		lg.Printf("WebDAV включён: listen=%s (наружу — Funnel /dav)", davAddr)
		go func() {
			if err := davSrv.Serve(davLn); err != nil && err != http.ErrServerClosed {
				lg.Printf("WebDAV остановлен: %v", err)
			}
		}()
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if davSrv != nil {
			_ = davSrv.Shutdown(shctx)
		}
		_ = httpSrv.Shutdown(shctx)
	}()

	if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
		fail(err)
	}
	lg.Print("остановлен")
}

// setEditorAccount добавляет в существующий конфиг ограниченный аккаунт:
// правит и удаляет в корзину, но не чистит её. Пароль читается из stdin (как
// у -setup), в файл попадает только bcrypt-хеш. Остальные поля конфига не
// трогаются — демон можно перезапускать без потери пароля панели и секрета.
func setEditorAccount(cfgPath, user string, wantPass bool) error {
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return fmt.Errorf("конфиг: %w", err)
	}
	var cfg vault.Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("конфиг не JSON: %w", err)
	}
	if user == "" {
		user = cfg.EditorUser
	}
	if user == "" {
		return fmt.Errorf("нужен -editor-user")
	}
	if user == cfg.User {
		return fmt.Errorf("аккаунт редактора не должен совпадать с владельцем")
	}
	if wantPass {
		pass, err := readPassword()
		if err != nil {
			return err
		}
		h, err := vault.HashPassword(pass)
		if err != nil {
			return err
		}
		cfg.EditorHash = h
	}
	if cfg.EditorHash == "" {
		return fmt.Errorf("нет пароля для редактора: запустите с -editor-password")
	}
	cfg.EditorUser = user
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	// Атомарно: тот же каталог, затем rename. Права 0600 — там хеш пароля.
	tmp, err := os.CreateTemp(filepath.Dir(cfgPath), ".vault-*.json")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	tmp.Close()
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), cfgPath); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	fmt.Printf("ограниченный аккаунт %q записан в %s\n", user, cfgPath)
	fmt.Println("права: правит, создаёт, удаляет в корзину; НЕ очищает и НЕ восстанавливает корзину")
	return nil
}

// runSetup создаёт конфиг: пароль из stdin превращается в bcrypt-хеш, секрет
// подписи генерируется случайно. Пароль в файл не попадает.
func runSetup(cfgPath, user, root, addr, title, base string, readOnly, force bool) error {
	if !force {
		if _, err := os.Stat(cfgPath); err == nil {
			return fmt.Errorf("%s уже существует (перезаписать: -force)", cfgPath)
		}
	}
	if root == "" {
		root = "/var/mobile/pixie/vault"
	}
	if addr == "" {
		addr = "0.0.0.0:8090"
	}
	if title == "" {
		title = "vault"
	}
	pass, err := readPassword()
	if err != nil {
		return err
	}
	hash, err := vault.HashPassword(pass)
	if err != nil {
		return err
	}
	secret, err := vault.NewSecret()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	uid, gid := 501, 501 // mobile: файлы правятся и по SSH, демон от root может всё
	cfg := vault.Config{
		Listen: addr, Root: root, User: user, Hash: hash, Secret: secret,
		TTLHours: 720, Title: title, Base: base, ReadOnly: readOnly,
		UID: &uid, GID: &gid,
	}
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	// Пишем через временный файл: конфиг не должен остаться наполовину.
	tmp := cfgPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	_ = os.Chmod(tmp, 0o600)
	if err := os.Rename(tmp, cfgPath); err != nil {
		return err
	}
	fmt.Printf("конфиг: %s\nпользователь: %s\nпапка заметок: %s\nадрес: %s\n", cfgPath, user, root, addr)
	return nil
}

// readPassword читает одну строку. Пароль в командную строку не попадает —
// только через stdin, чтобы не остаться в истории шелла.
func readPassword() (string, error) {
	sc := bufio.NewScanner(os.Stdin)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return "", err
		}
		return "", fmt.Errorf("пустой stdin: пароль ожидается одной строкой")
	}
	pass := strings.TrimRight(sc.Text(), "\r\n")
	if pass == "" {
		return "", fmt.Errorf("пустой пароль")
	}
	return pass, nil
}

func loadConfig(path string) (vault.Config, error) {
	var cfg vault.Config
	b, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("конфиг %s: %w", path, err)
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("конфиг %s: %w", path, err)
	}
	return cfg, nil
}

func fail(err error) {
	log.SetFlags(log.LstdFlags)
	log.Printf("ошибка: %v", err)
	fmt.Fprintln(os.Stderr, "ошибка:", err)
	os.Exit(1)
}
