//go:build !linux

package egressd

import (
	"errors"
	"net/netip"
)

// NFT is Linux only.
type NFT struct{}

var errLinuxOnly = errors.New("nftables: Linux only")

// Apply implements Firewall.
func (NFT) Apply(netip.Prefix, uint16) error { return errLinuxOnly }

// Remove implements Firewall.
func (NFT) Remove() error { return nil }
