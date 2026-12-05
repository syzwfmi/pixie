package pxe

import (
	"bytes"
	"encoding/binary"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	tftpRRQ   = 1
	tftpWRQ   = 2
	tftpDATA  = 3
	tftpACK   = 4
	tftpERROR = 5
	tftpOACK  = 6
)

type tftpServer struct {
	root string
	log  *log.Logger
}

func (s *Stack) ServeTFTP() error {
	t := &tftpServer{root: s.cfg.TFTPRoot, log: s.logger("tftp")}
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: s.cfg.TFTPPort})
	if err != nil {
		return err
	}
	defer c.Close()
	t.log.Printf("TFTP on 0.0.0.0:%d root=%s", s.cfg.TFTPPort, t.root)

	buf := make([]byte, 4096)
	for {
		n, addr, err := c.ReadFromUDP(buf)
		if err != nil {
			return err
		}
		req := append([]byte(nil), buf[:n]...)
		safeGo(t.log, func() { t.handle(req, addr) })
	}
}

func (t *tftpServer) handle(req []byte, addr *net.UDPAddr) {
	if len(req) < 4 {
		return
	}
	if binary.BigEndian.Uint16(req[:2]) != tftpRRQ {
		if s, err := net.DialUDP("udp4", nil, addr); err == nil {
			t.sendError(s, 4, "Only RRQ supported")
			_ = s.Close()
		}
		return
	}

	parts := bytes.Split(req[2:], []byte{0})
	if len(parts) < 2 {
		return
	}
	filename := string(parts[0])
	opts := map[string]string{}
	for i := 2; i+1 < len(parts); i += 2 {
		if len(parts[i]) == 0 {
			break
		}
		opts[strings.ToLower(string(parts[i]))] = string(parts[i+1])
	}

	name := strings.ReplaceAll(filename, "\\", "/")
	name = filepath.Clean("/" + name) // kills any ".." component
	full := filepath.Join(t.root, name)

	f, err := os.Open(full)
	if err != nil {
		t.log.Printf("RRQ %q from %s: %v", filename, addr.IP, err)
		if s, derr := net.DialUDP("udp4", nil, addr); derr == nil {
			code := uint16(1) // file not found
			if os.IsPermission(err) {
				code = 2
			}
			t.sendError(s, code, "File not found")
			_ = s.Close()
		}
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		if s, derr := net.DialUDP("udp4", nil, addr); derr == nil {
			t.sendError(s, 1, "File not found")
			_ = s.Close()
		}
		return
	}

	s, err := net.DialUDP("udp4", nil, addr)
	if err != nil {
		t.log.Printf("dial %s: %v", addr.IP, err)
		return
	}
	defer s.Close()

	blksize := 512
	if v, ok := opts["blksize"]; ok {
		if n, err := strconv.Atoi(v); err == nil {
			if n < 8 {
				n = 8
			}
			if n > 1468 {
				n = 1468
			}
			blksize = n
		}
	}
	t.log.Printf("RRQ %q from %s opts=%v size=%d blk=%d", filename, addr.IP, opts, st.Size(), blksize)

	_, wantBlk := opts["blksize"]
	_, wantSize := opts["tsize"]
	if wantBlk || wantSize {
		var oack bytes.Buffer
		_ = binary.Write(&oack, binary.BigEndian, uint16(tftpOACK))
		if wantBlk {
			oack.WriteString("blksize\x00" + strconv.Itoa(blksize) + "\x00")
		}
		if wantSize {
			oack.WriteString("tsize\x00" + strconv.FormatInt(st.Size(), 10) + "\x00")
		}
		if !t.exchange(s, oack.Bytes(), 0) {
			t.log.Printf("OACK not acked for %s", filename)
			return
		}
	}

	buf := make([]byte, blksize)
	block := uint16(1)
	var sent int64
	for {
		n, err := io.ReadFull(f, buf)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			t.log.Printf("read %s: %v", filename, err)
			return
		}
		pkt := make([]byte, 4+n)
		binary.BigEndian.PutUint16(pkt[0:2], tftpDATA)
		binary.BigEndian.PutUint16(pkt[2:4], block)
		copy(pkt[4:], buf[:n])
		if !t.exchange(s, pkt, block) {
			t.log.Printf("timeout after %d bytes for %s", sent, filename)
			return
		}
		sent += int64(n)
		if n < blksize {
			break
		}
		block++
	}
	t.log.Printf("sent %s -> %s (%d/%d bytes, blk=%d)", filename, addr.IP, sent, st.Size(), blksize)
}

// exchange sends pkt and waits for the matching ACK, retransmitting a few
// times. block == 0 means "expect ACK 0" (OACK handshake).
func (t *tftpServer) exchange(s *net.UDPConn, pkt []byte, block uint16) bool {
	ack := make([]byte, 128)
	for attempt := 0; attempt < 6; attempt++ {
		if _, err := s.Write(pkt); err != nil {
			return false
		}
		_ = s.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, err := s.Read(ack)
		if err != nil {
			continue
		}
		if n >= 4 && binary.BigEndian.Uint16(ack[:2]) == tftpACK &&
			binary.BigEndian.Uint16(ack[2:4]) == block {
			return true
		}
	}
	return false
}

func (t *tftpServer) sendError(s *net.UDPConn, code uint16, msg string) {
	pkt := make([]byte, 4, 4+len(msg)+1)
	binary.BigEndian.PutUint16(pkt[0:2], tftpERROR)
	binary.BigEndian.PutUint16(pkt[2:4], code)
	pkt = append(pkt, msg...)
	pkt = append(pkt, 0)
	_ = s.SetWriteDeadline(time.Now().Add(time.Second))
	if _, err := s.Write(pkt); err != nil {
		t.log.Printf("error reply to %s: %v", s.RemoteAddr(), err)
	}
}
