package pxe

import (
	"log"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// safeGo запускает fn в горутине и превращает панику в строку лога вместо
// падения всего демона.
func safeGo(l *log.Logger, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				l.Printf("panic: %v", r)
			}
		}()
		fn()
	}()
}

// allowListener отбрасывает соединения с адресов вне allow-листа.
type allowListener struct {
	net.Listener
	nets []*net.IPNet
	log  *log.Logger
}

func (l *allowListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if hostAllowed(c.RemoteAddr(), l.nets) {
			return c, nil
		}
		l.log.Printf("rejected %s (outside allow list)", c.RemoteAddr())
		_ = c.Close()
	}
}

// connGauge считает живые клиентские соединения: панель показывает по нему,
// кого именно оборвёт перезапуск (NBD — это rootfs клиента, NFS — /persist).
type connGauge struct{ n atomic.Int64 }

func (g *connGauge) Add(d int64) int64 { return g.n.Add(d) }

func (g *connGauge) Load() int64 { return g.n.Load() }

var gauges sync.Map // name -> *connGauge

func gauge(name string) *connGauge {
	if v, ok := gauges.Load(name); ok {
		return v.(*connGauge)
	}
	g := &connGauge{}
	actual, _ := gauges.LoadOrStore(name, g)
	return actual.(*connGauge)
}

// countingListener оборачивает listener, чтобы учитывать время жизни соединений.
type countingListener struct {
	net.Listener
	g *connGauge
}

func (l *countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return trackConn(c, l.g), nil
}

type countedConn struct {
	net.Conn
	g    *connGauge
	once sync.Once
}

func (c *countedConn) Close() error {
	c.once.Do(func() { c.g.Add(-1) })
	return c.Conn.Close()
}

func trackConn(c net.Conn, g *connGauge) net.Conn {
	// Клиент может исчезнуть без FIN (жёсткое выключение VM): без keepalive
	// мёртвое соединение висит в счётчике до таймаута ядра и мешает панели.
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetKeepAlive(true)
		_ = tc.SetKeepAlivePeriod(30 * time.Second)
	}
	g.Add(1)
	return &countedConn{Conn: c, g: g}
}

func hostAllowed(addr net.Addr, nets []*net.IPNet) bool {
	if len(nets) == 0 {
		return true
	}
	var ip net.IP
	switch v := addr.(type) {
	case *net.TCPAddr:
		ip = v.IP
	case *net.UDPAddr:
		ip = v.IP
	default:
		host, _, err := net.SplitHostPort(addr.String())
		if err != nil {
			return false
		}
		ip = net.ParseIP(host)
	}
	if ip == nil {
		return false
	}
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}
