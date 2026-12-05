//go:build darwin && arm64

package jetsam

// Per-process jetsam memory limit.
//
// iOS assigns every launchd daemon a hard per-process limit (6 MB for a plain
// third-party daemon on this device: launchctl print system/com.pxe.pxed shows
// "jetsam memory limit (active, soft) = 6 MB"). Exceeding it is a fatal kill:
// "last exit reason = JETSAM_REASON_MEMORY_PERPROCESSLIMIT". launchd ignores
// JetsamProperties/JetsamCurrent in the plist of a job that lives outside
// /System/Library/LaunchDaemons, so the limit has to be raised from inside the
// process.
//
// memorystatus_control(440) is allowed for euid 0 without any entitlement
// (bsd/kern/kern_memorystatus.c: "Need to be root or have entitlement"), and
// MEMORYSTATUS_CMD_SET_MEMLIMIT_PROPERTIES (7) takes a struct of
// {active MB, active attr, inactive MB, inactive attr}. Both limits are set to
// the same value and marked fatal, which is what "no limit" looks like for a
// process of this class. A Go binary with an HTTP + NBD + NFS server inside
// sits around 7-20 MB, so the default 6 MB is not survivable.

import (
	"syscall"
	"unsafe"
)

const (
	sysMemorystatusControl   = 440
	cmdSetMemlimitProperties = 7
	cmdGetMemlimitProperties = 8
	memlimitAttrFatal        = 1
)

type memlimitProperties struct {
	active       int32
	activeAttr   uint32
	inactive     int32
	inactiveAttr uint32
}

func Raise(mb int) error {
	if mb <= 0 {
		return nil
	}
	// Heap allocated: syscall.Syscall6 copies the pointer value out, and a
	// stack address could in principle be invalidated while it is in use.
	p := new(memlimitProperties)
	p.active = int32(mb)
	p.activeAttr = memlimitAttrFatal
	p.inactive = int32(mb)
	p.inactiveAttr = memlimitAttrFatal

	_, _, errno := syscall.Syscall6(sysMemorystatusControl, cmdSetMemlimitProperties,
		uintptr(syscall.Getpid()), 0, uintptr(unsafe.Pointer(p)), unsafe.Sizeof(*p), 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// Current reads back the limits the kernel has for this process, so the
// startup log shows whether the call actually took effect.
func Current() (active, inactive int32, err error) {
	p := new(memlimitProperties)
	_, _, errno := syscall.Syscall6(sysMemorystatusControl, cmdGetMemlimitProperties,
		uintptr(syscall.Getpid()), 0, uintptr(unsafe.Pointer(p)), unsafe.Sizeof(*p), 0)
	if errno != 0 {
		return 0, 0, errno
	}
	return p.active, p.inactive, nil
}
