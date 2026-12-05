package pxe

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-billy/v5/osfs"
	nfs "github.com/willscott/go-nfs"
	nfshelper "github.com/willscott/go-nfs/helpers"
	"golang.org/x/sys/unix"
)

// ServeNFS exports the persist directory over NFSv3. MOUNT runs on the same
// TCP port as NFS, so the client mounts with
//
//	mount -t nfs -o vers=3,proto=tcp,port=2049,mountport=2049,nolock <ip>:/persist /persist
//
// and never needs rpcbind or rpc.statd. NFSv4 is disabled on purpose: the
// client in the ТЗ falls back v4.2 -> v4.1 -> v4.0 but never to v3, and the
// scripts are written for v3.
func (s *Stack) ServeNFS() error {
	l2 := s.logger("nfs")

	// BoundOS, not the default ChrootOS: ChrootOS resolves every symlink
	// through securejoin, which mangles absolute symlinks inside an rsync
	// mirror. BoundOS keeps the path inside the root without rewriting links.
	fs := &changeFS{
		Filesystem: osfs.New(s.cfg.NFSRoot, osfs.WithBoundOS()),
		root:       s.cfg.NFSRoot,
	}
	handler := nfshelper.NewNullAuthHandler(fs)
	cache := nfshelper.NewCachingHandler(handler, 8192)

	l, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", s.cfg.NFSPort))
	if err != nil {
		return err
	}
	defer l.Close()
	l = &allowListener{Listener: l, nets: s.cfg.Allow, log: l2}
	l = &countingListener{Listener: l, g: gauge("nfs")}

	srv := &nfs.Server{
		Handler:            cache,
		EnabledNFSVersions: []uint32{3},
	}
	l2.Printf("NFSv3 export %s on 0.0.0.0:%d (MOUNT on the same port)", s.cfg.NFSRoot, s.cfg.NFSPort)
	return srv.Serve(l)
}

// changeFS adds the metadata operations of billy.Change to an osfs filesystem.
//
// billy's osfs.BoundOS only implements chmod/rename/remove/symlink, so without
// this wrapper the NFS handler sees no Change implementation at all and every
// SETATTR comes back NFS3ERR_NOTSUPP. rsync -a sends exactly SETATTR for
// ownership, mode and mtime, so persistence would silently lose all of it.
//
// UnixChange (MKNOD/MKFIFO/SOCKET/LINK) has to be implemented as well: rsync
// creates the temp file of a replaced entry with mknod(S_IFREG), and when the
// interface is missing go-nfs answers NFS3ERR_ACCES, which rsync reports as
// "mknod ... failed: Permission denied". Link is the one exception — go-nfs
// passes the raw file handle of the source instead of a path, so there is
// nothing safe to resolve here; a clean error makes rsync fall back to copy.
type changeFS struct {
	billy.Filesystem
	root string
}

func (f *changeFS) abs(p string) (string, error) {
	clean := filepath.Clean("/" + filepath.ToSlash(p))
	full := filepath.Join(f.root, clean)
	root := filepath.Clean(f.root)
	if full != root && !strings.HasPrefix(full, root+string(os.PathSeparator)) {
		return "", os.ErrPermission
	}
	return full, nil
}

func (f *changeFS) Chmod(path string, mode os.FileMode) error {
	p, err := f.abs(path)
	if err != nil {
		return err
	}
	// chmod on a symlink is a no-op on Linux, and os.Chmod follows the link:
	// for a dangling link with an absolute Linux target (/usr/lib/...) that is
	// ENOENT. go-nfs applies the sattr of a SYMLINK request through here and
	// turns any error into NFS3ERR_IO, which made rsync fail every symlink in
	// the persist mirror ("symlink ... failed: Input/output error").
	if fi, lerr := os.Lstat(p); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	return os.Chmod(p, mode)
}

func (f *changeFS) Chown(path string, uid, gid int) error {
	p, err := f.abs(path)
	if err != nil {
		return err
	}
	return os.Chown(p, uid, gid)
}

func (f *changeFS) Lchown(path string, uid, gid int) error {
	p, err := f.abs(path)
	if err != nil {
		return err
	}
	return os.Lchown(p, uid, gid)
}

func (f *changeFS) Chtimes(path string, atime, mtime time.Time) error {
	p, err := f.abs(path)
	if err != nil {
		return err
	}
	// Same story as Chmod: set the times on the link itself, otherwise a
	// dangling symlink makes SETATTR (and therefore the whole rsync item) fail.
	if fi, lerr := os.Lstat(p); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
		ts := []unix.Timespec{
			unix.NsecToTimespec(atime.UnixNano()),
			unix.NsecToTimespec(mtime.UnixNano()),
		}
		if uerr := unix.UtimesNanoAt(unix.AT_FDCWD, p, ts, unix.AT_SYMLINK_NOFOLLOW); uerr != nil {
			return uerr
		}
		return nil
	}
	return os.Chtimes(p, atime, mtime)
}

// Mknod creates the special file requested by an NFSv3 MKNOD. mode carries the
// file type in the high bits (S_IFREG for the temp file rsync uses, S_IFIFO,
// S_IFSOCK, or a device). S_IFREG is a plain empty file: Apple platforms do not
// allow mknod() for regular files from user space.
func (f *changeFS) Mknod(path string, mode uint32, major, minor uint32) error {
	p, err := f.abs(path)
	if err != nil {
		return err
	}
	perm := os.FileMode(mode & 07777)
	switch mode & unix.S_IFMT {
	case unix.S_IFREG:
		fh, oerr := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
		if oerr != nil {
			return oerr
		}
		return fh.Close()
	default:
		return unix.Mknod(p, mode, int(unix.Mkdev(major, minor)))
	}
}

// Mkfifo backs the NFSv3 MKNOD with FTYPE_NF3FIFO.
func (f *changeFS) Mkfifo(path string, mode uint32) error {
	p, err := f.abs(path)
	if err != nil {
		return err
	}
	return unix.Mkfifo(p, mode&07777)
}

// Socket backs FTYPE_NF3SOCK. There is no user-space mknod(S_IFSOCK) on darwin,
// so ask the kernel for a socket node through Mknod and ignore the rest: the
// process that needs the socket binds to the path itself, a stale node would
// only get in the way.
func (f *changeFS) Socket(path string) error {
	return &os.PathError{Op: "socket", Path: path, Err: unix.ENOTSUP}
}

// Link is not usable through go-nfs: onLink hands over the opaque file handle of
// the source inode rather than a path. Fail so the client falls back to a copy.
func (f *changeFS) Link(path, link string) error {
	return &os.LinkError{Op: "link", Old: path, New: link, Err: unix.ENOTSUP}
}
