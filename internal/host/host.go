// Package host — общая обвязка демонов pixie: файл лога с ротацией, поднятие
// jetsam-лимита и перезапускающий супервизор для блокирующих сервисов.
//
// Пакет не знает ни про PXE, ни про прокси: его используют и `cmd/pixie`, и
// `cmd/pixie-proxy`, чтобы у обоих бинарников был одинаковый лог и одинаковое
// поведение при панике внутри сервиса.
package host

import (
	"fmt"
	"log"
	"os"

	"pixie/internal/jetsam"
	"pixie/internal/logx"
)

// Host владеет файлом лога. Close вызывать при выходе.
type Host struct {
	out *logx.Writer
}

// Open открывает лог, перенаправляет в него стандартный логгер и поднимает
// per-process jetsam limit.
//
// launchd выдаёт любому стороннему демону 6 МБ и игнорирует JetsamProperties в
// plist, поэтому лимит поднимается изнутри процесса до первого тяжёлого
// сервиса. memLimit <= 0 — не трогать.
func Open(logPath string, memLimit int) (*Host, error) {
	h := &Host{}

	if logPath != "" {
		out, err := logx.Open(logPath)
		if err != nil {
			return nil, fmt.Errorf("cannot open log %s: %w", logPath, err)
		}
		h.out = out
		// Всё, что логируется через стандартный logger (в том числе
		// вендорные библиотеки), попадает в тот же файл.
		log.SetOutput(out)
		log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	} else {
		log.SetOutput(os.Stderr)
		log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	}

	if err := jetsam.Raise(memLimit); err != nil {
		log.Printf("jetsam: cannot raise memory limit to %d MB: %v", memLimit, err)
	} else if memLimit > 0 {
		active, inactive, err := jetsam.Current()
		if err != nil {
			log.Printf("jetsam: per-process memory limit set to %d MB (read-back failed: %v)", memLimit, err)
		} else {
			log.Printf("jetsam: per-process memory limit %d MB active / %d MB inactive", active, inactive)
		}
	}

	return h, nil
}

// Logger — логгер сервиса: один и тот же префикс и файл у всех.
func (h *Host) Logger(name string) *log.Logger {
	if h.out == nil {
		return log.New(os.Stderr, "["+name+"] ", log.LstdFlags|log.Lmicroseconds)
	}
	return log.New(h.out, "["+name+"] ", log.LstdFlags|log.Lmicroseconds)
}

func (h *Host) Close() error {
	if h.out == nil {
		return nil
	}
	return h.out.Close()
}
