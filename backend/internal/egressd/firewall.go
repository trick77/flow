package egressd

import "net/netip"

// TableName is flowd's nftables table in the sandbox's network namespace (family ip): replaced whole on every
// apply, deleted on removal, so a flowd restart finds one table it owns, never stacked rules.
const TableName = "flow_egress"

// Firewall sets the interception rules.
type Firewall interface {
	// Apply replaces the table: TCP to pool, from the sandbox itself (output) or its inner containers
	// (prerouting), redirected to port on the sandbox; UDP to pool rejected (QUIC falls back to TCP).
	Apply(pool netip.Prefix, port uint16) error
	// Remove deletes the table; none there is no error.
	Remove() error
}
