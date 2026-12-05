// link.go — петлевой HTTP-листенер «текущая ссылка» (задача A).
//
// Зачем: ссылку туннеля сейчас можно получить только из Telegram-бота или
// панели. Листенер отдаёт её по секретному пути Funnel: закладка открывается
// с любого устройства, а не только с тем, где стоит Tailscale. Слушает он
// только петлю — наружу путь публикует deploy/tailscale.sh.
package portal

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

// linkRateWindow/linkRateMax — простой лимит частоты: 30 запросов в минуту с
// одного адреса. За Funnel все запросы приходят с петли, то есть лимит общий;
// этого достаточно, чтобы утёкший путь не превратился в бесплатный курсор.
const (
	linkRateWindow = time.Minute
	linkRateMax    = 30
	linkRateMaxKey = 4096
)

// linkLimiter — счётчики по адресу с потолком размера карты.
type linkLimiter struct {
	mu   sync.Mutex
	hits map[string]*linkHit
}

type linkHit struct {
	count int
	until time.Time
}

func (l *linkLimiter) allow(addr string) bool {
	if l == nil {
		return true
	}
	now := time.Now()
	if len(addr) > 64 {
		addr = addr[:64]
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hits == nil {
		l.hits = map[string]*linkHit{}
	}
	st := l.hits[addr]
	if st == nil || now.After(st.until) {
		// Карта не должна расти бесконечно, если путь утёк и его долбят с
		// разных адресов: чистим истёкшие, а при переполнении отказываем.
		if st == nil && len(l.hits) >= linkRateMaxKey {
			for k, v := range l.hits {
				if now.After(v.until) {
					delete(l.hits, k)
				}
			}
			if len(l.hits) >= linkRateMaxKey {
				return false
			}
		}
		st = &linkHit{until: now.Add(linkRateWindow)}
		l.hits[addr] = st
	}
	st.count++
	return st.count <= linkRateMax
}

// linkServer — один экземпляр листенера: адрес, секретный путь и http.Server.
type linkServer struct {
	ln      net.Listener
	srv     *http.Server
	listen  string
	path    string
	limiter *linkLimiter
}

// Close останавливает листенер и доигрывает текущие запросы.
func (s *linkServer) Close() {
	if s == nil || s.srv == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = s.srv.Shutdown(ctx)
}

// linkHandler отдаёт текущую ссылку. Funnel снимает mount-префикс, поэтому до
// листенера доходит «/» — секретный путь проверять здесь не нужно и нельзя
// (он живёт в конфигурации Tailscale).
func (r *Runner) linkHandler(limiter *linkLimiter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'")
		h.Set("X-Frame-Options", "DENY")

		host, _, err := net.SplitHostPort(req.RemoteAddr)
		if err != nil {
			host = req.RemoteAddr
		}
		if !limiter.allow(host) {
			h.Set("Retry-After", "60")
			http.Error(w, "слишком много запросов", http.StatusTooManyRequests)
			return
		}
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "GET only", http.StatusMethodNotAllowed)
			return
		}

		switch req.URL.Path {
		case "/":
			st := r.State()
			if !st.Connected || st.URL == "" {
				http.Error(w, "нет ссылки", http.StatusServiceUnavailable)
				return
			}
			h.Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(st.URL + "\n"))
		case "/state.json":
			st := r.State()
			body, err := json.Marshal(struct {
				URL       string `json:"url"`
				Connected bool   `json:"connected"`
				Updated   string `json:"updated"`
			}{st.URL, st.Connected, st.Updated})
			if err != nil {
				http.Error(w, "ошибка", http.StatusInternalServerError)
				return
			}
			h.Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write(append(body, '\n'))
		default:
			http.Error(w, "не найдено", http.StatusNotFound)
		}
	})
}

// newLinkServer поднимает листенер на cfg.LinkListen. Ошибка (занятый порт)
// не должна ронять туннель: вызывающий только пишет её в лог.
func newLinkServer(r *Runner, cfg Config) (*linkServer, error) {
	ln, err := net.Listen("tcp", cfg.LinkListen)
	if err != nil {
		return nil, fmt.Errorf("link_listen %s: %w", cfg.LinkListen, err)
	}
	s := &linkServer{
		ln:      ln,
		listen:  cfg.LinkListen,
		path:    cfg.LinkPath,
		limiter: &linkLimiter{},
	}
	s.srv = &http.Server{
		Handler:           r.linkHandler(s.limiter),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
	go func() {
		if err := s.srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			r.logf("portal: листенер ссылки: %v", err)
		}
	}()
	return s, nil
}

// RunLink держит листенер всё время жизни процесса и пересоздаёт его при
// смене link_listen/link_path (конфиг перечитывается по mtime). Сессию
// туннеля это не трогает: ссылка читается из памяти Runner.State().
func (r *Runner) RunLink(ctx context.Context) {
	var cur *linkServer
	lastErr := ""
	defer func() {
		if cur != nil {
			cur.Close()
		}
	}()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		r.reload()
		cfg := r.snapshot()
		wantListen, wantPath := cfg.LinkListen, cfg.LinkPath
		if cur != nil && (cur.listen != wantListen || cur.path != wantPath) {
			cur.Close()
			cur = nil
		}
		if cur == nil && wantListen != "" && wantPath != "" {
			if err := cfg.validateLink(); err != nil {
				// Ошибку печатаем один раз на изменение, а не каждые 2 с.
				if err.Error() != lastErr {
					r.logf("portal: %v", err)
					lastErr = err.Error()
				}
			} else if s, err := newLinkServer(r, cfg); err != nil {
				if err.Error() != lastErr {
					r.logf("portal: ссылка: %v", err)
					lastErr = err.Error()
				}
			} else {
				cur = s
				lastErr = ""
				// Путь и ссылку в лог не пишем: он секретный.
				r.logf("portal: листенер ссылки на %s", wantListen)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
