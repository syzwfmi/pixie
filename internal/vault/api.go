package vault

// api.go — JSON-API для файлового менеджера и редактора.
//
// Формовые маршруты (/save, /new, /delete) остались ради обратной
// совместимости и старых тестов; интерфейс работает только через эти
// эндпоинты: они отдают структурированные ошибки, а не HTML-страницы, поэтому
// UI может откатить оптимистичное изменение и показать понятный текст.
//
// Все операции проходят те же проверки роли, что и раньше: гость и read-only
// получают 403, неверный путь — 400, занятое имя — 409.

import (
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

// apiError — единый формат ошибки: kind помогает интерфейсу отличить
// конфликт от простой опечатки, не разбирая текст.
func apiError(w http.ResponseWriter, code int, kind, msg string) {
	respondJSON(w, code, map[string]any{"ok": false, "error": msg, "kind": kind})
}

// apiGate проверяет вход и право писать. Возвращает false, если запрос уже
// получил ответ.
func (s *Server) apiGate(w http.ResponseWriter, r *http.Request) bool {
	if !s.loggedIn(r) {
		apiError(w, http.StatusUnauthorized, "auth", "нужен вход")
		return false
	}
	if !s.canWrite(r) {
		apiError(w, http.StatusForbidden, "readonly", "только чтение")
		return false
	}
	return true
}

// handleAPISession сообщает, кто пришёл. Фронт вызывает его один раз при
// загрузке: гость не должен каждым действием получать 403, а после логина на
// другой вкладке надо увидеть новый статус. Никаких имён файлов здесь нет.
func (s *Server) handleAPISession(w http.ResponseWriter, r *http.Request) {
	role := s.role(r)
	respondJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"logged":       role != RoleNone,
		"role":         RoleName(role),
		"capabilities": s.caps(r),
	})
}

// apiReadGate — для чтения: гость тоже допускается.
func (s *Server) apiReadGate(w http.ResponseWriter, r *http.Request) bool {
	if !s.loggedIn(r) {
		apiError(w, http.StatusUnauthorized, "auth", "нужен вход")
		return false
	}
	return true
}

// apiStatus переводит ошибки слоя в HTTP-коды.
func apiStatus(err error) (int, string) {
	switch {
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound, "notfound"
	case errors.Is(err, ErrExists):
		return http.StatusConflict, "exists"
	case errors.Is(err, ErrConflict):
		return http.StatusConflict, "conflict"
	case errors.Is(err, ErrNotEmpty):
		return http.StatusConflict, "notempty"
	case errors.Is(err, ErrBadPath), errors.Is(err, ErrNoTask):
		return http.StatusBadRequest, "badpath"
	}
	msg := err.Error()
	if strings.HasPrefix(msg, "в имени") || strings.HasPrefix(msg, "имя ") ||
		strings.HasPrefix(msg, "пустое имя") || strings.HasPrefix(msg, "управляющие") ||
		strings.HasPrefix(msg, "расширение") || strings.HasPrefix(msg, "нельзя") ||
		strings.HasPrefix(msg, "папки не") {
		return http.StatusBadRequest, "badpath"
	}
	return http.StatusInternalServerError, "internal"
}

func (s *Server) apiFail(w http.ResponseWriter, err error) {
	code, kind := apiStatus(err)
	apiError(w, code, kind, err.Error())
}

// decode читает JSON-тело с ограничением размера: заметка — это текст, но
// 8 МБ хватает с запасом, а больше принимать незачем.
func (s *Server) decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		apiError(w, http.StatusBadRequest, "json", "не разобрать JSON: "+err.Error())
		return false
	}
	return true
}

// ---------- дерево ----------

type apiNode struct {
	Name   string     `json:"name"`
	Path   string     `json:"path"`
	Dir    bool       `json:"dir,omitempty"`
	URL    string     `json:"url,omitempty"`
	Files  int        `json:"files,omitempty"`
	Active bool       `json:"active,omitempty"`
	Open   bool       `json:"open,omitempty"`
	Kids   []*apiNode `json:"kids,omitempty"`
}

func toAPINodes(in []*treeNode) []*apiNode {
	out := make([]*apiNode, 0, len(in))
	for _, n := range in {
		out = append(out, &apiNode{
			Name: n.Name, Path: n.Path, Dir: n.Dir, URL: n.URL,
			Files: n.Files, Active: n.Active, Open: n.Open, Kids: toAPINodes(n.Kids),
		})
	}
	return out
}

// handleAPITree отдаёт дерево без перезагрузки страницы (обновить, после
// операций). Активная заметка передаётся параметром, чтобы сервер раскрыл
// её предков.
func (s *Server) handleAPITree(w http.ResponseWriter, r *http.Request) {
	if !s.apiReadGate(w, r) {
		return
	}
	base := s.baseURL(r)
	active := strings.TrimSpace(r.URL.Query().Get("active"))
	nodes, err := buildTree(s.v.Root, base, active)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	if active != "" {
		markTree(nodes, active)
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "tree": toAPINodes(nodes), "capabilities": s.caps(r)})
}

// ---------- заметка и сохранение ----------

func (s *Server) handleAPINote(w http.ResponseWriter, r *http.Request) {
	if !s.apiReadGate(w, r) {
		return
	}
	clean, err := s.v.Clean(r.URL.Query().Get("path"))
	if err != nil {
		s.apiFail(w, err)
		return
	}
	src, err := s.v.Read(clean)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	st, err := s.v.Stat(clean)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	base := s.baseURL(r)
	back, _ := s.v.Backlinks(clean)
	links := make([]map[string]string, 0, len(back))
	for _, n := range back {
		links = append(links, map[string]string{
			"title": n.Title, "path": n.Path, "url": s.noteURL(base, n.Path),
		})
	}
	out, _ := s.v.Outgoing(clean)
	outLinks := make([]map[string]any, 0, len(out))
	for _, l := range out {
		item := map[string]any{"title": l.Title, "missing": l.Missing, "embed": l.Embed}
		if l.Path != "" {
			item["path"] = l.Path
			item["url"] = s.noteURL(base, l.Path)
		}
		outLinks = append(outLinks, item)
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"path":         clean,
		"capabilities": s.caps(r),
		"content":      src,
		"mod":       strconv.FormatInt(st.ModTime().UnixNano(), 10),
		"can_write": s.canWrite(r),
		"backlinks": links,
		"outgoing":  outLinks,
		"url":       s.noteURL(base, clean),
	})
}

func (s *Server) handleAPISave(w http.ResponseWriter, r *http.Request) {
	if !s.apiGate(w, r) {
		return
	}
	var req struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		BaseMod string `json:"base_mod"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	clean, err := s.v.Clean(req.Path)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	var base time.Time
	if n, err := strconv.ParseInt(strings.TrimSpace(req.BaseMod), 10, 64); err == nil && n > 0 {
		base = time.Unix(0, n)
	}
	if err := s.v.WriteIfUnchanged(clean, req.Content, base); err != nil {
		if errors.Is(err, ErrConflict) {
			// Отдаём актуальную версию, чтобы интерфейс мог показать её рядом,
			// а не просто «ошибка сохранения».
			cur, _ := s.v.Read(clean)
			var mod int64
			if st, e := s.v.Stat(clean); e == nil {
				mod = st.ModTime().UnixNano()
			}
			respondJSON(w, http.StatusConflict, map[string]any{
				"ok": false, "kind": "conflict",
				"error": "файл изменён извне — сохранять поверх нельзя", "content": cur,
			"mod": strconv.FormatInt(mod, 10),
			})
			return
		}
		s.apiFail(w, err)
		return
	}
	s.touchTrigger()
	var mod int64
	if st, err := s.v.Stat(clean); err == nil {
		mod = st.ModTime().UnixNano()
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "mod": strconv.FormatInt(mod, 10)})
}

// ---------- создание ----------

func (s *Server) handleAPINew(w http.ResponseWriter, r *http.Request) {
	if !s.apiGate(w, r) {
		return
	}
	var req struct {
		Dir   string `json:"dir"`
		Kind  string `json:"kind"` // note | folder
		Name  string `json:"name"`
		InDir string `json:"in_dir"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	dir := req.Dir
	if dir == "" {
		dir = req.InDir
	}
	var created string
	var err error
	switch req.Kind {
	case "folder":
		base := strings.TrimSpace(req.Name)
		if base == "" {
			base = "Untitled folder"
		}
		if base != "Untitled folder" {
			if err = ValidName(base); err != nil {
				s.apiFail(w, err)
				return
			}
			created = joinDir(dir, base)
			full, e := s.v.Abs(created)
			if e != nil {
				s.apiFail(w, e)
				return
			}
			if err = s.v.mkdirAll(full); err != nil {
				s.apiFail(w, err)
				return
			}
		} else {
			created, err = s.v.MkdirUnique(dir, base)
		}
	default:
		base := strings.TrimSpace(req.Name)
		if base == "" {
			base = "Untitled"
		}
		if base != "Untitled" {
			created, err = s.v.Create(joinDir(dir, base+".md"))
		} else {
			created, err = s.v.CreateUnique(dir, base)
		}
	}
	if err != nil {
		s.apiFail(w, err)
		return
	}
	s.touchTrigger()
	respondJSON(w, http.StatusOK, map[string]any{
		"ok": true, "path": created, "kind": req.Kind,
		"url": s.noteURL(s.baseURL(r), created),
	})
}

// ---------- переименование / перемещение / дублирование / удаление ----------

func (s *Server) handleAPIRename(w http.ResponseWriter, r *http.Request) {
	if !s.apiGate(w, r) {
		return
	}
	var req struct {
		Path     string `json:"path"`
		Name     string `json:"name"`
		FixLinks bool   `json:"fix_links"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	clean, err := s.v.Clean(req.Path)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	dst, err := s.v.Rename(clean, req.Name)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	links := 0
	if req.FixLinks && dst != clean {
		if st, e := s.v.Stat(dst); e == nil && !st.IsDir() && strings.EqualFold(".md", pathExt(dst)) {
			links, _ = s.v.RewriteWikiLinks(clean, dst)
		}
	}
	s.touchTrigger()
	respondJSON(w, http.StatusOK, map[string]any{
		"ok": true, "path": dst, "links": links, "url": s.noteURL(s.baseURL(r), dst),
	})
}

func pathExt(p string) string {
	if i := strings.LastIndexByte(p, '.'); i >= 0 {
		return p[i:]
	}
	return ""
}

func (s *Server) handleAPIDuplicate(w http.ResponseWriter, r *http.Request) {
	if !s.apiGate(w, r) {
		return
	}
	var req struct{ Path string `json:"path"` }
	if !s.decode(w, r, &req) {
		return
	}
	dst, err := s.v.Duplicate(req.Path)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	s.touchTrigger()
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "path": dst, "url": s.noteURL(s.baseURL(r), dst)})
}

func (s *Server) handleAPIDelete(w http.ResponseWriter, r *http.Request) {
	if !s.apiGate(w, r) {
		return
	}
	var req struct {
		Path    string `json:"path"`
		Confirm bool   `json:"confirm"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	dst, err := s.v.DeleteTree(req.Path, req.Confirm)
	if err != nil {
		if errors.Is(err, ErrNotEmpty) {
			apiError(w, http.StatusConflict, "notempty", err.Error())
			return
		}
		s.apiFail(w, err)
		return
	}
	s.touchTrigger()
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "trashed": dst})
}

// handleAPIMove расширяет прежний /api/move на папки.
func (s *Server) handleAPIMove(w http.ResponseWriter, r *http.Request) {
	if !s.apiGate(w, r) {
		return
	}
	var req struct {
		Path string `json:"path"`
		Dir  string `json:"dir"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	dst, err := s.v.MovePath(req.Path, req.Dir)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	s.touchTrigger()
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "path": dst, "url": s.noteURL(s.baseURL(r), dst)})
}

// ---------- ссылки на блок и на заголовок ----------

func (s *Server) handleAPIBlockLink(w http.ResponseWriter, r *http.Request) {
	if !s.apiGate(w, r) {
		return
	}
	var req struct {
		Path  string `json:"path"`
		Start int    `json:"start"`
		End   int    `json:"end"`
	}
	if !s.decode(w, r, &req) {
		return
	}
	clean, err := s.v.Clean(req.Path)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	id, mod, err := s.v.EnsureBlockID(clean, req.Start, req.End)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	s.touchTrigger()
	// Отдаём обновлённый исходник: клиент обязан положить его в textarea,
	// иначе следующее сохранение затрёт добавленный ^id.
	content, _ := s.v.Read(clean)
	respondJSON(w, http.StatusOK, map[string]any{
		"ok": true, "id": id, "mod": strconv.FormatInt(mod.UnixNano(), 10),
		"anchor": "#^" + id, "content": content,
		"url":    s.noteURL(s.baseURL(r), clean) + "#^" + id,
	})
}

// handleAPIQuick — список заметок и вложений для быстрого перехода (Ctrl+O):
// отдаём всё, фильтрацию и ранжирование делает клиент. Вложения нужны
// автодополнению [[...]] — по имени файла и по пути его папки.
func (s *Server) handleAPIQuick(w http.ResponseWriter, r *http.Request) {
	if !s.apiReadGate(w, r) {
		return
	}
	notes, err := s.v.List()
	if err != nil {
		s.apiFail(w, err)
		return
	}
	out := make([]map[string]string, 0, len(notes))
	seen := make(map[string]bool, len(notes))
	for _, n := range notes {
		out = append(out, map[string]string{"title": n.Title, "path": n.Path, "kind": "note"})
		seen[n.Path] = true
	}
	files := make([]map[string]string, 0, 64)
	if all, err := s.v.walkFiles(); err == nil {
		for _, p := range all {
			if strings.EqualFold(path.Ext(p), ".md") || seen[p] {
				continue
			}
			files = append(files, map[string]string{
				"name": path.Base(p), "path": p, "dir": path.Dir(p), "kind": "file",
			})
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "notes": out, "files": files})
}

// handleAPISearch — полнотекстовый поиск для Ctrl+Shift+F.
func (s *Server) handleAPISearch(w http.ResponseWriter, r *http.Request) {
	if !s.apiReadGate(w, r) {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	hits, err := s.v.Search(q, 200)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	base := s.baseURL(r)
	out := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		url := s.noteURL(base, h.Path)
		if h.File {
			url = base + "/files/" + escapePath(h.Path)
		}
		out = append(out, map[string]any{
			"title": h.Title, "path": h.Path, "line": h.Line, "text": h.Text,
			"file": h.File, "url": url,
		})
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "hits": out})
}