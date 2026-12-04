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
	if ck.Name != CookieName || !ck.Secure || !ck.HttpOnly || ck.Path != "/" || ck.Domain != "" ||
		ck.SameSite != http.SameSiteNoneMode || !ck.Partitioned || ck.MaxAge != 12*3600 {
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

	unix, mac, _ := strings.Cut(ck.Value, ".")
	for _, v := range []string{
		unix + "." + mac[:len(mac)-1] + "A",
		"9999999999." + mac,
		"0" + unix + "." + mac,
		unix,
		"",
		"." + mac,
	} {
		if c.Valid(withCookie(&http.Cookie{Name: CookieName, Value: v}), hostA) {
			t.Errorf("tampered value %q admitted", v)
		}
	}
	if c.Valid(withCookie(&http.Cookie{Name: DevCookieName, Value: ck.Value}), hostA) {
		t.Error("value under the dev name admitted over https")
	}

	now = now.Add(CookieTTL)
	if c.Valid(withCookie(ck), hostA) {
		t.Error("expired cookie admitted")
	}
}

func TestCookies_dev(t *testing.T) {
	c, err := NewCookies("", false)
	if err != nil {
		t.Fatal(err)
	}
	ck := c.Issue(hostA)
	// http: no Secure, so no SameSite=None or Partitioned (both need it).
	if ck.Name != DevCookieName || ck.Secure || ck.SameSite != http.SameSiteLaxMode || ck.Partitioned {
		t.Errorf("dev cookie: %+v", ck)
	}
	if !c.Valid(withCookie(ck), hostA) {
		t.Error("dev cookie refused")
	}
	// A key per process: another process does not take it.
	d, _ := NewCookies("", false)
	if d.Valid(withCookie(ck), hostA) {
		t.Error("another process's random key admitted the cookie")
	}
}
