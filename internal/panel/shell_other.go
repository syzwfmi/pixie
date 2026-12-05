//go:build !darwin

package panel

// Терминал в панели есть только в iOS-сборке: на Android нет ни Procursus,
// ни zsh в /var/jb, а панель там живёт внутри KernelSU-модуля. Поэтому
// маршруты /panel/api/shell/* объявлены всегда, но отвечают 501 — фронт по
// этому коду просто не показывает кнопку «~».

import "net/http"

func shellUnavailable(w http.ResponseWriter) {
	writeJSONStatus(w, http.StatusNotImplemented, map[string]any{
		"error": "терминал есть только в iOS-сборке панели",
	})
}

func (p *Panel) handleShellOpen(w http.ResponseWriter, r *http.Request)  { shellUnavailable(w) }
func (p *Panel) handleShellRead(w http.ResponseWriter, r *http.Request)  { shellUnavailable(w) }
func (p *Panel) handleShellInput(w http.ResponseWriter, r *http.Request) { shellUnavailable(w) }
func (p *Panel) handleShellClose(w http.ResponseWriter, r *http.Request) { shellUnavailable(w) }

// shellAvailable — на Android встроенного терминала нет.
func shellAvailable() bool { return false }
