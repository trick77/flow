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

	tok, _ := ts.Issue(hostA, "/repo/docs/index.html?x=1")
	if to, ok := ts.Redeem(tok, hostA); !ok || to != "/repo/docs/index.html?x=1" {
		t.Fatalf("a fresh ticket: %q, %v", to, ok)
	}
	if redeems(tok, hostA) {
		t.Error("a ticket was redeemed twice")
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
}

func TestValidTo(t *testing.T) {
	for _, tc := range []struct {
		to string
		ok bool
	}{
		{"/repo/page.html?a=1&b=%2F", true},
		{"/" + strings.Repeat("a", maxTo), false},
		{"repo/index.html", false},
		{"//evil.example/", false},
		{"https://evil.example/", false},
		{`/\evil.example/`, false},
		{"/a\nb", false},
	} {
		if got := validTo(tc.to); got != tc.ok {
			t.Errorf("validTo(%q) = %v, want %v", tc.to, got, tc.ok)
		}
	}
}
