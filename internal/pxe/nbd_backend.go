package pxe

import (
	"io"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// coalesceLimit is the write-back buffer size. NBD sees one 4 KiB request per
// round trip, so over Wi-Fi the difference between one pwrite per request and
// merging a run of sequential writes into a few large pwrites is ~170 ops/s
// versus tens of MB/s. The old python server did the same thing for the same
// reason.
const coalesceLimit = 4 << 20

type fileBackend struct {
	f  *os.File
	ro bool

	mu    sync.Mutex
	buf   []byte
	off   int64
	dirty bool
	done  chan struct{}
	once  sync.Once
}

func newFileBackend(f *os.File, ro bool) (*fileBackend, error) {
	if ro {
		// Keep multi-gigabyte read-only squashfs images out of the unified
		// buffer cache: serving ~2 GB of them otherwise causes memory pressure
		// and jetsam kills on iOS.
		if _, err := unix.FcntlInt(f.Fd(), unix.F_NOCACHE, 1); err != nil {
			return nil, err
		}
	}
	return &fileBackend{f: f, ro: ro, done: make(chan struct{})}, nil
}

// start bounds the dirty page count: iOS kills daemons when writeback piles up.
func (b *fileBackend) start() {
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-b.done:
				return
			case <-t.C:
				_ = b.Sync()
			}
		}
	}()
}

func (b *fileBackend) close() {
	b.once.Do(func() { close(b.done) })
	_ = b.Sync()
}

func (b *fileBackend) ReadAt(p []byte, off int64) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	// Buffered writes for this region must hit the file first.
	if err := b.flushLocked(); err != nil {
		return 0, err
	}

	n, err := b.f.ReadAt(p, off)
	if err != nil && err != io.EOF {
		return n, err
	}
	// go-nbd aborts the connection on any read error and expects exactly len(p)
	// bytes back, so reads past EOF are zero-filled instead of returning EOF.
	for i := n; i < len(p); i++ {
		p[i] = 0
	}
	return len(p), nil
}

func (b *fileBackend) WriteAt(p []byte, off int64) (int, error) {
	if b.ro {
		return 0, os.ErrPermission
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if len(b.buf) > 0 && off == b.off+int64(len(b.buf)) {
		b.buf = append(b.buf, p...)
	} else {
		if err := b.flushLocked(); err != nil {
			return 0, err
		}
		b.off = off
		b.buf = append(b.buf[:0], p...)
	}
	if len(b.buf) >= coalesceLimit {
		if err := b.flushLocked(); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// flushLocked writes the coalescing buffer out. Caller holds b.mu.
func (b *fileBackend) flushLocked() error {
	if len(b.buf) == 0 {
		return nil
	}
	pos := b.off
	rest := b.buf
	b.buf = b.buf[:0]
	b.off = 0

	for len(rest) > 0 {
		n, err := b.f.WriteAt(rest, pos)
		if n > 0 {
			pos += int64(n)
			rest = rest[n:]
		}
		if err != nil {
			return err
		}
	}
	b.dirty = true
	return nil
}

func (b *fileBackend) Size() (int64, error) {
	st, err := b.f.Stat()
	if err != nil {
		return -1, err
	}
	return st.Size(), nil
}

func (b *fileBackend) Sync() error {
	if b.ro {
		return nil
	}
	b.mu.Lock()
	if err := b.flushLocked(); err != nil {
		b.mu.Unlock()
		return err
	}
	dirty := b.dirty
	b.dirty = false
	b.mu.Unlock()

	if !dirty {
		return nil
	}
	return b.f.Sync()
}
