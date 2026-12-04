package preview

import (
	"testing"
	"time"
)

const hostA, hostB = "flow-0123456789ab-3000.example.com", "flow-bbbbbbbbbbbb-3000.example.com"

func TestTickets(t *testing.T) {
	ts := NewTickets()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return now }

	tok, exp := ts.Issue(hostA)
	if len(tok) != 43 || !exp.Equal(now.Add(TicketTTL)) {
		t.Errorf("token %q, expiry %v", tok, exp)
	}
	if !ts.Redeem(tok, hostA) {
		t.Fatal("a fresh ticket was refused")
	}
	if ts.Redeem(tok, hostA) {
		t.Error("a ticket was redeemed twice")
	}

	tok, _ = ts.Issue(hostA)
	if ts.Redeem(tok, hostB) {
		t.Error("a ticket was redeemed on another host")
	}
	if ts.Redeem(tok, hostA) {
		t.Error("a ticket tried on another host stayed usable")
	}

	tok, _ = ts.Issue(hostA)
	now = now.Add(TicketTTL)
	if ts.Redeem(tok, hostA) {
		t.Error("an expired ticket was redeemed")
	}
	if ts.Redeem("", hostA) || ts.Redeem("nonsense", hostA) {
		t.Error("an unknown token was redeemed")
	}

	// Expired tickets are pruned on the next access.
	ts.Issue(hostA)
	now = now.Add(2 * TicketTTL)
	ts.Issue(hostB)
	if n := len(ts.m); n != 1 {
		t.Errorf("%d tickets kept, want 1", n)
	}
}
