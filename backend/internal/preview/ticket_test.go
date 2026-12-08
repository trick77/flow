package preview

import (
	"strings"
	"testing"
	"time"
)

const hostA, hostB = "preview-0123456789ab-3000.example.com", "preview-bbbbbbbbbbbb-3000.example.com"

func TestTickets(t *testing.T) {
	ts := NewTickets()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	ts.now = func() time.Time { return now }
	redeems := func(tok, host string) bool {
		_, ok := ts.Redeem(tok, host)
		return ok
	}

	tok, exp := ts.Issue(hostA, "")
	if len(tok) != 43 || !exp.Equal(now.Add(TicketTTL)) {
		t.Errorf("token %q, expiry %v", tok, exp)
	}
	if to, ok := ts.Redeem(tok, hostA); !ok || to != "/" {
		t.Fatalf("a fresh ticket: %q, %v", to, ok)
	}
	if redeems(tok, hostA) {
		t.Error("a ticket was redeemed twice")
	}

	tok, _ = ts.Issue(hostA, "/repo/docs/index.html?x=1")
	if to, ok := ts.Redeem(tok, hostA); !ok || to != "/repo/docs/index.html?x=1" {
		t.Errorf("a ticket with a path: %q, %v", to, ok)
	}

	tok, _ = ts.Issue(hostA, "")
	if redeems(tok, hostB) {
		t.Error("a ticket was redeemed on another host")
	}
	if redeems(tok, hostA) {
		t.Error("a ticket tried on another host stayed usable")
	}

	tok, _ = ts.Issue(hostA, "")
	now = now.Add(TicketTTL)
	if redeems(tok, hostA) {
		t.Error("an expired ticket was redeemed")
	}
	if redeems("", hostA) || redeems("nonsense", hostA) {
		t.Error("an unknown token was redeemed")
	}

	// Expired tickets are pruned on the next access.
	ts.Issue(hostA, "")
	now = now.Add(2 * TicketTTL)
	ts.Issue(hostB, "")
	if n := len(ts.m); n != 1 {
		t.Errorf("%d tickets kept, want 1", n)
	}
}

func TestValidTo(t *testing.T) {
	for _, tc := range []struct {
		to string
		ok bool
	}{
		{"/", true},
		{"/repo/index.html", true},
		{"/repo/page.html?a=1&b=%2F", true},
		{"/" + strings.Repeat("a", maxTo-1), true},
		{"/" + strings.Repeat("a", maxTo), false},
		{"", false},
		{"repo/index.html", false},
		{"//evil.example/", false},
		{"https://evil.example/", false},
		{`/\evil.example/`, false},
		{"/a\\b", false},
		{"/a\tb", false},
		{"/a\nb", false},
		{"/a\x00b", false},
		{"/a\x7fb", false},
	} {
		if got := validTo(tc.to); got != tc.ok {
			t.Errorf("validTo(%q) = %v, want %v", tc.to, got, tc.ok)
		}
	}
}
