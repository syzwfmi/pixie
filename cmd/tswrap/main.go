//go:build darwin && arm64

// tswrap — крошечная обёртка над tailscaled для iOS.
//
// Зачем: launchd выдаёт любому стороннему демону жёсткий per-process jetsam
// лимит (6 МБ на этом устройстве) и игнорирует JetsamProperties в plist.
// tailscaled в userspace-режиме держит netstack и WireGuard, то есть десятки
// мегабайт, и без поднятого лимита его убивает при первом же всплеске.
//
// Обёртка поднимает лимит тем же memorystatus_control(440), что и сам pixie
// (jetsam_darwin.go), и делает exec: процесс остаётся тем же, поэтому лимит
// действует на tailscaled. Никакой логики больше нет.
//
//	tswrap -memlimit 512 /var/jb/usr/bin/tailscaled --tun=userspace-networking …
package main

import (
	"flag"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

const (
	sysMemorystatusControl   = 440
	cmdSetMemlimitProperties = 7
	memlimitAttrFatal        = 1
)

type memlimitProperties struct {
	active       int32
	activeAttr   uint32
	inactive     int32
	inactiveAttr uint32
}

func raiseMemoryLimit(mb int) error {
	if mb <= 0 {
		return nil
	}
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

func main() {
	mem := flag.Int("memlimit", 512, "jetsam memory limit in MB, 0 to leave it alone")
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: tswrap [-memlimit MB] program [args...]")
		os.Exit(2)
	}
	if err := raiseMemoryLimit(*mem); err != nil {
		fmt.Fprintf(os.Stderr, "tswrap: memlimit %d MB: %v\n", *mem, err)
	}
	if err := syscall.Exec(args[0], args, os.Environ()); err != nil {
		fmt.Fprintf(os.Stderr, "tswrap: exec %s: %v\n", args[0], err)
		os.Exit(1)
	}
}
