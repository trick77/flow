// Package egressd is flowd's side of the sandbox's way out (docs/architecture.md, "Sandbox egress"): the sandbox's
// DNS answering every public name with a fake address from Pool, the nftables rules that redirect TCP to those
// addresses to flowd's listener, the listener that turns each such connection into a CONNECT name:port at Flow's
// proxy, and the switch of the sandbox's resolvers.
package egressd

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// PoolPrefix holds the fake addresses: the benchmark network, never a real host (Flow's proxy refuses it).
var PoolPrefix = netip.MustParsePrefix("198.18.0.0/15")

// Reuse rules: an address a connection went through stays its name's for UsedHold after the last one (a client's
// cache must never land on another host); one never connected to is free again FreshHold after it was last handed
// out (a loop over random names must not drain the pool). AnswerTTL is the TTL DNS answers carry, well below both.
const (
	UsedHold  = 24 * time.Hour
	FreshHold = 5 * time.Minute
	AnswerTTL = 60
)

// ErrPoolFull is returned when every address is held.
var ErrPoolFull = errors.New("egressd: fake address pool exhausted")

type poolEntry struct {
	Name string    `json:"name"`
	Addr string    `json:"addr"`
	Seen time.Time `json:"seen"`          // last handed out by DNS
	Used time.Time `json:"used,omitzero"` // last connection through it; zero: never
}

// Pool maps names to fake addresses, stable per name while held. Kept in a file on /run (tmpfs): a flowd restart
// keeps the mapping clients cached, a sandbox reboot starts afresh with them.
type Pool struct {
	path string
	now  func() time.Time

	mu     sync.Mutex
	byName map[string]*poolEntry
	byAddr map[netip.Addr]*poolEntry
	next   uint32 // offset of the next address to try
	dirty  bool
}

// OpenPool reads the map at path (a missing or unreadable file starts empty).
func OpenPool(path string, now func() time.Time) *Pool {
	if now == nil {
		now = time.Now
	}
	p := &Pool{path: path, now: now, byName: map[string]*poolEntry{}, byAddr: map[netip.Addr]*poolEntry{}, next: 1}
	b, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return p
	}
	var entries []poolEntry
	if json.Unmarshal(b, &entries) != nil {
		return p
	}
	for i := range entries {
		e := &entries[i]
		a, err := netip.ParseAddr(e.Addr)
		if err != nil || !PoolPrefix.Contains(a) || e.Name == "" || p.byName[e.Name] != nil || p.byAddr[a] != nil {
			continue
		}
		p.byName[e.Name], p.byAddr[a] = e, e
	}
	return p
}

// Addr is name's fake address, handing out a new one when it has none.
func (p *Pool) Addr(name string) (netip.Addr, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if e, ok := p.byName[name]; ok {
		e.Seen = now
		p.dirty = true
		return netip.MustParseAddr(e.Addr), nil
	}
	size := uint32(1) << (32 - PoolPrefix.Bits())
	base := binary.BigEndian.Uint32(PoolPrefix.Addr().AsSlice())
	for range size {
		off := p.next
		p.next++
		if p.next >= size-1 { // neither the network's first nor its last address
			p.next = 1
		}
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], base+off)
		a := netip.AddrFrom4(b)
		if old, ok := p.byAddr[a]; ok {
			if p.held(old, now) {
				continue
			}
			delete(p.byName, old.Name)
		}
		e := &poolEntry{Name: name, Addr: a.String(), Seen: now}
		p.byName[name], p.byAddr[a] = e, e
		p.dirty = true
		return a, nil
	}
	return netip.Addr{}, ErrPoolFull
}

func (p *Pool) held(e *poolEntry, now time.Time) bool {
	if !e.Used.IsZero() {
		return now.Sub(e.Used) < UsedHold
	}
	return now.Sub(e.Seen) < FreshHold
}

// Name is the name a fake address stands for, marking it used (held UsedHold from now); ok false for an address no
// name holds.
func (p *Pool) Name(a netip.Addr) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.byAddr[a]
	if !ok {
		return "", false
	}
	e.Used = p.now()
	p.dirty = true
	return e.Name, true
}

// Len is the number of names held or recyclable.
func (p *Pool) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.byName)
}

// Save writes the map when it changed since the last save (atomically: temporary file, rename). Entries no longer
// held are left out.
func (p *Pool) Save() error {
	p.mu.Lock()
	if !p.dirty {
		p.mu.Unlock()
		return nil
	}
	now := p.now()
	entries := make([]poolEntry, 0, len(p.byName))
	for _, e := range p.byName {
		if p.held(e, now) {
			entries = append(entries, *e)
		}
	}
	p.dirty = false
	p.mu.Unlock()
	b, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(p.path, b, 0o600); err != nil {
		p.mu.Lock()
		p.dirty = true
		p.mu.Unlock()
		return err
	}
	return nil
}

func writeFileAtomic(path string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o711); err != nil { //nolint:gosec // traverse only, as /run/flow
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
