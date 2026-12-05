package pxe

// state.go — снимок PXE-стека для панели.
//
// Панель — отдельный процесс (cmd/pixie-panel), поэтому счётчики живых NBD/NFS
// клиентов она прочитать из памяти не может. Процесс PXE раз в пару секунд
// кладёт их в run/pxe.json, а панель читает файл и по его возрасту понимает,
// что процесс уже остановлен: показывать «клиентов 2» от мёртвого процесса
// было бы враньём.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// Snapshot — состояние PXE-стека на момент At.
type Snapshot struct {
	At      string   `json:"at"`
	PID     int      `json:"pid"`
	Clients []Client `json:"clients"`
}

// WriteSnapshot публикует снимок (атомарно: tmp + rename).
func WriteSnapshot(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(Snapshot{
		At:      time.Now().Format(time.RFC3339Nano),
		PID:     os.Getpid(),
		Clients: Clients(),
	})
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadSnapshot возвращает снимок и его возраст.
func ReadSnapshot(path string) (Snapshot, time.Duration, error) {
	var snap Snapshot
	b, err := os.ReadFile(path)
	if err != nil {
		return snap, 0, err
	}
	if err := json.Unmarshal(b, &snap); err != nil {
		return snap, 0, err
	}
	age := time.Duration(0)
	if t, err := time.Parse(time.RFC3339Nano, snap.At); err == nil {
		age = time.Since(t)
	}
	return snap, age, nil
}
