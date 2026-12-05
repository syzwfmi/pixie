package logx

import (
	"os"
	"path/filepath"
	"sync"
)

// maxLogSize bounds a single log file. The old nginx setup managed to grow a
// 7.5 GB error log in a day; nothing here is allowed to do that.
const maxLogSize = 8 << 20

type Writer struct {
	mu   sync.Mutex
	path string
	f    *os.File
	size int64
}

func Open(path string) (*Writer, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	var size int64
	if st, err := f.Stat(); err == nil {
		size = st.Size()
	}
	return &Writer{path: path, f: f, size: size}, nil
}

func (r *Writer) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.size+int64(len(p)) > maxLogSize {
		_ = r.f.Close()
		_ = os.Rename(r.path, r.path+".1")
		f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return 0, err
		}
		r.f = f
		r.size = 0
	}

	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

func (r *Writer) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.f.Close()
}
