package pxe

import (
	"fmt"
	"net"
	"os"
	"time"
)

type Export struct {
	Name string // имя экспорта: попадает в лог и в счётчик клиентов
	Port int
	Path string
	RO   bool // только чтение: rootfs-слои; data — единственный rw
}

func (s *Stack) ServeNBD(exp Export) error {
	flags := os.O_RDONLY
	if !exp.RO {
		flags = os.O_RDWR
	}
	f, err := os.OpenFile(exp.Path, flags, 0)
	if err != nil {
		return err
	}
	defer f.Close()

	be, err := newFileBackend(f, exp.RO)
	if err != nil {
		return err
	}
	be.start()
	defer be.close()

	st, err := f.Stat()
	if err != nil {
		return err
	}

	l, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", exp.Port))
	if err != nil {
		return err
	}
	defer l.Close()

	l2 := s.logger("nbd-" + exp.Name)
	l = &allowListener{Listener: l, nets: s.cfg.Allow, log: l2}
	l = &countingListener{Listener: l, g: gauge("nbd-" + exp.Name)}

	target := &nbdTarget{name: exp.Name, size: st.Size(), ro: exp.RO, be: be}
	l2.Printf("NBD %q on 0.0.0.0:%d -> %s (%d bytes, ro=%v)", exp.Name, exp.Port, exp.Path, st.Size(), exp.RO)

	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		safeGo(l2, func() {
			defer c.Close()
			if tc, ok := c.(*net.TCPConn); ok {
				_ = tc.SetNoDelay(true)
				_ = tc.SetKeepAlive(true)
				_ = tc.SetKeepAlivePeriod(30 * time.Second)
			}
			began := time.Now()
			err := serveNBDConn(c, []*nbdTarget{target})
			l2.Printf("%s closed after %s: %v", c.RemoteAddr(), time.Since(began).Round(time.Second), err)
		})
	}
}
