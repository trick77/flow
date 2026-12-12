package preview

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func withCookie(c *http.Cookie) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	return r
}

func TestCookies(t *testing.T) {
	secret := strings.Repeat("s", 32)
	c, err := NewCookies(secret, true)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }

	ck := c.Issue(hostA)
	if ck.Name != CookieName || !ck.Secure || !ck.HttpOnly || ck.Domain != "" ||
		ck.SameSite != http.SameSiteNoneMode || !ck.Partitioned {
		t.Errorf("cookie attributes: %+v", ck)
	}
	if !c.Valid(withCookie(ck), hostA) {
		t.Fatal("own cookie refused")
	}
	if c.Valid(withCookie(ck), hostB) {
		t.Error("cookie of another host admitted")
	}

	// The same secret signs the same (a restart keeps previews signed in), another one does not.
	same, _ := NewCookies(secret, true)
	same.now = c.now
	if !same.Valid(withCookie(ck), hostA) {
		t.Error("same secret, new process: refused")
	}
	other, _ := NewCookies(strings.Repeat("t", 32), true)
	other.now = c.now
	if other.Valid(withCookie(ck), hostA) {
		t.Error("cookie of another secret admitted")
	}

	_, mac, _ := strings.Cut(ck.Value, ".")
	if c.Valid(withCookie(&http.Cookie{Name: CookieName, Value: "9999999999." + mac}), hostA) {
		t.Error("tampered expiry admitted")
	}

	now = now.Add(CookieTTL)
	if c.Valid(withCookie(ck), hostA) {
		t.Error("expired cookie admitted")
	}
}
