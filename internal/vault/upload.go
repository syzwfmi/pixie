package vault

// upload.go — приём вложений из браузера (вставка из буфера и drag&drop).
//
// Файл кладётся рядом с заметкой, к которой его вставили (как в Obsidian:
// вложения в папке заметки, а не в общей свалке). Имя чистится тем же
// ValidName, что и остальные операции, при совпадении добавляется « (2)».
// В ответе — готовая markdown-ссылка: картинки вставляются как ![[имя]],
// прочее — как обычная ссылка.

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// SaveUpload сохраняет вложение рядом с заметкой noteRel и возвращает
// относительный путь нового файла.
func (v *Vault) SaveUpload(noteRel, filename string, r io.Reader) (string, error) {
	base := filepath.Base(strings.ReplaceAll(filename, "\\", "/"))
	ext := path.Ext(base)
	name := strings.TrimSuffix(base, ext)
	if err := ValidName(name); err != nil {
		// Некорректное имя — подставляем безопасное, расширение сохраняем.
		name = "вложение"
	}
	if ext != "" {
		if err := ValidName(strings.TrimPrefix(ext, ".")); err != nil {
			ext = ""
		}
	}
	if len(ext) > 12 {
		ext = ""
	}
	dir := path.Dir(noteRel)
	if dir == "." {
		dir = ""
	}
	rel := joinDir(dir, name+ext)
	rel = v.freePath(rel)
	full, err := v.Abs(rel)
	if err != nil {
		return "", err
	}
	if err := v.mkdirAll(filepath.Dir(full)); err != nil {
		return "", err
	}
	f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(f, io.LimitReader(r, 64<<20)); err != nil {
		f.Close()
		os.Remove(full)
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(full)
		return "", err
	}
	v.chown(full)
	return rel, nil
}

var imageExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
	".svg": true, ".avif": true, ".bmp": true,
}

// handleAPIUpload принимает multipart-форму с полем file и путём заметки.
func (s *Server) handleAPIUpload(w http.ResponseWriter, r *http.Request) {
	if !s.apiGate(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<20)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		apiError(w, http.StatusBadRequest, "form", "не разобрать форму: "+err.Error())
		return
	}
	noteRel := r.FormValue("path")
	if clean, err := s.v.Clean(noteRel); err == nil {
		noteRel = clean
	} else {
		noteRel = ""
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		apiError(w, http.StatusBadRequest, "file", "нет файла: "+err.Error())
		return
	}
	defer file.Close()
	rel, err := s.v.SaveUpload(noteRel, hdr.Filename, file)
	if err != nil {
		if errors.Is(err, ErrBadPath) {
			apiError(w, http.StatusBadRequest, "badpath", err.Error())
			return
		}
		s.apiFail(w, err)
		return
	}
	s.touchTrigger()
	base := s.baseURL(r)
	name := path.Base(rel)
	md := "[" + name + "](" + rel + ")"
	if imageExts[strings.ToLower(path.Ext(rel))] {
		md = "![[" + name + "]]"
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"ok": true, "path": rel, "name": name, "md": md,
		"url": base + "/files/" + escapePath(rel),
	})
}