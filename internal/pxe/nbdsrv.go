package pxe

// NBD server: fixed-newstyle handshake + transmission phase.
//
// This is a straight port of the earlier Python implementation that the PXE
// client has been booting from for months, because go-nbd's server.Handle does
// not survive the kernel's nbd-client handshake (the connection just sits there
// until TCP gives up) and it answers FLUSH with EINVAL, which ext4 on the
// writable overlay does not like.
//
// Wire format follows doc/proto.md: newstyle negotiation with NBD_OPT_GO /
// NBD_OPT_INFO / NBD_OPT_EXPORT_NAME, then simple (non-structured) replies.

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"

	"golang.org/x/sys/unix"
)

const (
	nbdMagic            = uint64(0x4e42444d41474943) // "NBDMAGIC"
	nbdOptionMagic      = uint64(0x49484156454f5054) // "IHAVEOPT"
	nbdReplyMagic       = uint64(0x3e889045565a9)
	nbdRequestMagic     = uint32(0x25609513)
	nbdSimpleReplyMagic = uint32(0x67446698)

	nbdHandshakeFixedNewstyle = uint16(1 << 0)
	nbdClientNoZeroes         = uint32(1 << 1)

	nbdFlagHasFlags = uint16(1 << 0)
	nbdFlagReadOnly = uint16(1 << 1)
	nbdFlagFlush    = uint16(1 << 2)
	nbdFlagFUA      = uint16(1 << 3)
	nbdFlagTrim     = uint16(1 << 5)

	nbdOptExportName = uint32(1)
	nbdOptAbort      = uint32(2)
	nbdOptList       = uint32(3)
	nbdOptInfo       = uint32(6)
	nbdOptGo         = uint32(7)

	nbdRepAck        = uint32(1)
	nbdRepServer     = uint32(2)
	nbdRepInfo       = uint32(3)
	nbdRepErrUnsup   = uint32(1<<31 | 1)
	nbdRepErrUnknown = uint32(1<<31 | 6)

	nbdInfoExport = uint16(0)

	nbdCmdRead        = uint16(0)
	nbdCmdWrite       = uint16(1)
	nbdCmdDisc        = uint16(2)
	nbdCmdFlush       = uint16(3)
	nbdCmdTrim        = uint16(4)
	nbdCmdWriteZeroes = uint16(6)
)

// maxNBDRequest caps a single request; the kernel never sends more than
// max_hw_sectors, and refusing huge ones keeps the allocation bounded.
const maxNBDRequest = 32 << 20

type nbdTarget struct {
	name string
	size int64
	ro   bool
	be   *fileBackend
}

func (t *nbdTarget) flags() uint16 {
	if t.ro {
		return nbdFlagHasFlags | nbdFlagReadOnly
	}
	return nbdFlagHasFlags | nbdFlagFlush | nbdFlagTrim | nbdFlagFUA
}

func lookupTarget(targets []*nbdTarget, name string) *nbdTarget {
	for _, t := range targets {
		if t.name == name {
			return t
		}
	}
	return nil
}

func nbdOptionReply(conn net.Conn, opt, typ uint32, data []byte) error {
	var hdr [20]byte
	binary.BigEndian.PutUint64(hdr[0:], nbdReplyMagic)
	binary.BigEndian.PutUint32(hdr[8:], opt)
	binary.BigEndian.PutUint32(hdr[12:], typ)
	binary.BigEndian.PutUint32(hdr[16:], uint32(len(data)))
	if _, err := conn.Write(hdr[:]); err != nil {
		return err
	}
	if len(data) > 0 {
		if _, err := conn.Write(data); err != nil {
			return err
		}
	}
	return nil
}

func nbdSimpleReply(conn net.Conn, errno uint32, handle uint64, payload []byte) error {
	var hdr [16]byte
	binary.BigEndian.PutUint32(hdr[0:], nbdSimpleReplyMagic)
	binary.BigEndian.PutUint32(hdr[4:], errno)
	binary.BigEndian.PutUint64(hdr[8:], handle)
	if len(payload) == 0 {
		_, err := conn.Write(hdr[:])
		return err
	}
	buf := make([]byte, 0, len(hdr)+len(payload))
	buf = append(buf, hdr[:]...)
	buf = append(buf, payload...)
	_, err := conn.Write(buf)
	return err
}

// serveNBDConn speaks NBD on an accepted connection until the client hangs up.
func serveNBDConn(conn net.Conn, targets []*nbdTarget) error {
	hs := make([]byte, 18)
	binary.BigEndian.PutUint64(hs[0:], nbdMagic)
	binary.BigEndian.PutUint64(hs[8:], nbdOptionMagic)
	binary.BigEndian.PutUint16(hs[16:], nbdHandshakeFixedNewstyle)
	if _, err := conn.Write(hs); err != nil {
		return err
	}

	var cf [4]byte
	if _, err := io.ReadFull(conn, cf[:]); err != nil {
		return err
	}
	clientFlags := binary.BigEndian.Uint32(cf[:])

	var tgt *nbdTarget
	for tgt == nil {
		var oh [16]byte
		if _, err := io.ReadFull(conn, oh[:]); err != nil {
			return err
		}
		if magic := binary.BigEndian.Uint64(oh[0:]); magic != nbdOptionMagic {
			return fmt.Errorf("nbd: bad option magic %#x", magic)
		}
		opt := binary.BigEndian.Uint32(oh[8:])
		length := binary.BigEndian.Uint32(oh[12:])

		var data []byte
		if length > 0 {
			if length > 1<<20 {
				return fmt.Errorf("nbd: option %d too long (%d)", opt, length)
			}
			data = make([]byte, length)
			if _, err := io.ReadFull(conn, data); err != nil {
				return err
			}
		}

		switch opt {
		case nbdOptExportName:
			tgt = lookupTarget(targets, string(data))
			if tgt == nil {
				return fmt.Errorf("nbd: unknown export %q", data)
			}
			reply := make([]byte, 10)
			binary.BigEndian.PutUint64(reply[0:], uint64(tgt.size))
			binary.BigEndian.PutUint16(reply[8:], tgt.flags())
			if clientFlags&nbdClientNoZeroes == 0 {
				reply = append(reply, make([]byte, 124)...)
			}
			if _, err := conn.Write(reply); err != nil {
				return err
			}

		case nbdOptAbort:
			if err := nbdOptionReply(conn, opt, nbdRepAck, nil); err != nil {
				return err
			}
			return nil

		case nbdOptList:
			var list bytes.Buffer
			for _, t := range targets {
				_ = binary.Write(&list, binary.BigEndian, uint32(len(t.name)))
				list.WriteString(t.name)
			}
			if err := nbdOptionReply(conn, opt, nbdRepServer, list.Bytes()); err != nil {
				return err
			}
			if err := nbdOptionReply(conn, opt, nbdRepAck, nil); err != nil {
				return err
			}

		case nbdOptInfo, nbdOptGo:
			name := ""
			if len(data) >= 4 {
				nl := binary.BigEndian.Uint32(data[:4])
				if int(nl) <= len(data)-4 {
					name = string(data[4 : 4+nl])
				}
			}
			t := lookupTarget(targets, name)
			if t == nil {
				if err := nbdOptionReply(conn, opt, nbdRepErrUnknown, nil); err != nil {
					return err
				}
				continue
			}
			info := make([]byte, 12)
			binary.BigEndian.PutUint16(info[0:], nbdInfoExport)
			binary.BigEndian.PutUint64(info[2:], uint64(t.size))
			binary.BigEndian.PutUint16(info[10:], t.flags())
			if err := nbdOptionReply(conn, opt, nbdRepInfo, info); err != nil {
				return err
			}
			if err := nbdOptionReply(conn, opt, nbdRepAck, nil); err != nil {
				return err
			}
			if opt == nbdOptGo {
				tgt = t
			}

		default:
			if err := nbdOptionReply(conn, opt, nbdRepErrUnsup, nil); err != nil {
				return err
			}
		}
	}

	// Transmission phase.
	buf := make([]byte, 0, 1<<20)
	for {
		var rh [28]byte
		if _, err := io.ReadFull(conn, rh[:]); err != nil {
			return err
		}
		if magic := binary.BigEndian.Uint32(rh[0:]); magic != nbdRequestMagic {
			return fmt.Errorf("nbd: bad request magic %#x", magic)
		}
		typ := binary.BigEndian.Uint16(rh[6:])
		handle := binary.BigEndian.Uint64(rh[8:])
		offset := binary.BigEndian.Uint64(rh[16:])
		length := binary.BigEndian.Uint32(rh[24:])
		if length > maxNBDRequest {
			return fmt.Errorf("nbd: request too large (%d)", length)
		}

		switch typ {
		case nbdCmdRead:
			if cap(buf) < int(length) {
				buf = make([]byte, length)
			}
			buf = buf[:length]
			if _, err := tgt.be.ReadAt(buf, int64(offset)); err != nil {
				return err
			}
			if err := nbdSimpleReply(conn, 0, handle, buf); err != nil {
				return err
			}

		case nbdCmdWrite:
			if cap(buf) < int(length) {
				buf = make([]byte, length)
			}
			buf = buf[:length]
			if _, err := io.ReadFull(conn, buf); err != nil {
				return err
			}
			if tgt.ro {
				if err := nbdSimpleReply(conn, uint32(unix.EPERM), handle, nil); err != nil {
					return err
				}
				break
			}
			if _, err := tgt.be.WriteAt(buf, int64(offset)); err != nil {
				if err := nbdSimpleReply(conn, uint32(unix.EIO), handle, nil); err != nil {
					return err
				}
				break
			}
			if err := nbdSimpleReply(conn, 0, handle, nil); err != nil {
				return err
			}

		case nbdCmdFlush:
			if !tgt.ro {
				_ = tgt.be.Sync()
			}
			if err := nbdSimpleReply(conn, 0, handle, nil); err != nil {
				return err
			}

		case nbdCmdTrim, nbdCmdWriteZeroes:
			if tgt.ro {
				if err := nbdSimpleReply(conn, uint32(unix.EPERM), handle, nil); err != nil {
					return err
				}
				break
			}
			if err := nbdSimpleReply(conn, 0, handle, nil); err != nil {
				return err
			}

		case nbdCmdDisc:
			_ = tgt.be.Sync()
			_ = nbdSimpleReply(conn, 0, handle, nil)
			return nil

		default:
			if err := nbdSimpleReply(conn, uint32(unix.EINVAL), handle, nil); err != nil {
				return err
			}
		}
	}
}
