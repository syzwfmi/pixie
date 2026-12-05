//go:build !darwin

package proxyx

// Заглушка для не-Darwin сборок (тесты и панель на Windows): utun — это
// PF_SYSTEM/route-socket механизм iOS/macOS, больше нигде его нет. Режим
// "utun" просто не поднимется, и туннель останется на netstack.

import (
	"errors"
	"net/netip"

	"golang.zx2c4.com/wireguard/tun"
)

type utunTunnel struct{}

func openUtun(int, netip.Addr) (*utunTunnel, error) {
	return nil, errors.New("utun: поддерживается только на Darwin/iOS")
}

func (u *utunTunnel) Device() tun.Device { return nil }
func (u *utunTunnel) Name() string       { return "" }
func (u *utunTunnel) Index() int         { return 0 }
func (u *utunTunnel) Close()             {}

func newUtunDialer(string, *utunTunnel, []netip.Addr) *tunDialer { return nil }
