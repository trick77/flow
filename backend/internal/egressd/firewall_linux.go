//go:build linux

package egressd

import (
	"net"
	"net/netip"

	"github.com/google/nftables"
	"github.com/google/nftables/binaryutil"
	"github.com/google/nftables/expr"
	"golang.org/x/sys/unix"
)

// NFT is the Firewall through netlink (google/nftables), in flowd's own network namespace, the sandbox's.
type NFT struct{}

// Apply implements Firewall: one batch deletes the old table (when there is one) and makes the new one.
func (NFT) Apply(pool netip.Prefix, port uint16) error {
	c, err := nftables.New()
	if err != nil {
		return err
	}
	if err := delTable(c); err != nil {
		return err
	}
	t := c.AddTable(&nftables.Table{Family: nftables.TableFamilyIPv4, Name: TableName})
	natOut := c.AddChain(&nftables.Chain{Name: "nat_output", Table: t, Type: nftables.ChainTypeNAT,
		Hooknum: nftables.ChainHookOutput, Priority: nftables.ChainPriorityNATDest})
	natPre := c.AddChain(&nftables.Chain{Name: "nat_prerouting", Table: t, Type: nftables.ChainTypeNAT,
		Hooknum: nftables.ChainHookPrerouting, Priority: nftables.ChainPriorityNATDest})
	filOut := c.AddChain(&nftables.Chain{Name: "filter_output", Table: t, Type: nftables.ChainTypeFilter,
		Hooknum: nftables.ChainHookOutput, Priority: nftables.ChainPriorityFilter})
	filFwd := c.AddChain(&nftables.Chain{Name: "filter_forward", Table: t, Type: nftables.ChainTypeFilter,
		Hooknum: nftables.ChainHookForward, Priority: nftables.ChainPriorityFilter})
	redirect := append(match(unix.IPPROTO_TCP, pool),
		&expr.Immediate{Register: 1, Data: binaryutil.BigEndian.PutUint16(port)},
		&expr.Redir{RegisterProtoMin: 1})
	reject := append(match(unix.IPPROTO_UDP, pool),
		&expr.Reject{Type: unix.NFT_REJECT_ICMP_UNREACH, Code: 3}) // ICMP port unreachable
	for _, ch := range []*nftables.Chain{natOut, natPre} {
		c.AddRule(&nftables.Rule{Table: t, Chain: ch, Exprs: redirect})
	}
	for _, ch := range []*nftables.Chain{filOut, filFwd} {
		c.AddRule(&nftables.Rule{Table: t, Chain: ch, Exprs: reject})
	}
	return c.Flush()
}

// match is "meta l4proto proto ip daddr pool".
func match(proto byte, pool netip.Prefix) []expr.Any {
	mask := net.CIDRMask(pool.Bits(), 32)
	return []expr.Any{
		&expr.Meta{Key: expr.MetaKeyL4PROTO, Register: 1},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: []byte{proto}},
		&expr.Payload{DestRegister: 1, Base: expr.PayloadBaseNetworkHeader, Offset: 16, Len: 4},
		&expr.Bitwise{SourceRegister: 1, DestRegister: 1, Len: 4, Mask: mask, Xor: []byte{0, 0, 0, 0}},
		&expr.Cmp{Op: expr.CmpOpEq, Register: 1, Data: pool.Masked().Addr().AsSlice()},
	}
}

// Remove implements Firewall.
func (NFT) Remove() error {
	c, err := nftables.New()
	if err != nil {
		return err
	}
	if err := delTable(c); err != nil {
		return err
	}
	return c.Flush()
}

func delTable(c *nftables.Conn) error {
	tables, err := c.ListTablesOfFamily(nftables.TableFamilyIPv4)
	if err != nil {
		return err
	}
	for _, t := range tables {
		if t.Name == TableName {
			c.DelTable(t)
		}
	}
	return nil
}
