//go:build !linux

package egressd

import (
	"errors"
	"net"
	"net/netip"
)

// OrigDst is Linux only.
func OrigDst(net.Conn) (netip.AddrPort, error) {
	return netip.AddrPort{}, errors.New("original destination: Linux only")
}
