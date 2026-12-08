package preview

import "testing"

func TestParseHost(t *testing.T) {
	for _, tc := range []struct {
		host string
		want Host
		ok   bool
	}{
		{"preview-0123456789ab-3000.example.com", Host{"0123456789ab", 3000}, true},
		{"PREVIEW-0123456789AB-3000.Example.COM", Host{"0123456789ab", 3000}, true},
		{"preview-0123456789ab-1.example.com", Host{"0123456789ab", 1}, true},
		{"preview-0123456789ab-65535.example.com", Host{"0123456789ab", 65535}, true},
		{"preview-0123456789ab-3000.example.com:443", Host{}, false},
		{"x.preview-0123456789ab-3000.example.com", Host{}, false},
		{"example.com", Host{}, false},
		{".example.com", Host{}, false},
		{"preview-0123456789a-3000.example.com", Host{}, false},
		{"preview-0123456789abc-3000.example.com", Host{}, false},
		{"preview-0123456789ag-3000.example.com", Host{}, false},
		{"preview-0123456789ab-0.example.com", Host{"0123456789ab", 0}, true},
		{"preview-0123456789ab-00.example.com", Host{}, false},
		{"preview-0123456789ab-000000.example.com", Host{}, false},
		{"preview-0123456789ab-01.example.com", Host{}, false},
		{"preview-0123456789ab-123456.example.com", Host{}, false},
		{"preview-0123456789ab-65536.example.com", Host{}, false},
		{"preview-0123456789ab-03000.example.com", Host{}, false},
		{"preview-0123456789ab-+300.example.com", Host{}, false},
		{"preview-0123456789ab-.example.com", Host{}, false},
		{"preview-0123456789ab3000.example.com", Host{}, false},
		{"preview-0123456789ab-3000.example.net", Host{}, false},
		{"preview-0123456789ab-3000.badexample.com", Host{}, false},
		{"preview-0123456789ab-3000.example.com.evil.net", Host{}, false},
		{"flow-0123456789ab-3000.example.com", Host{}, false},
	} {
		got, ok := ParseHost(tc.host, "example.com")
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseHost(%q) = %+v, %v; want %+v, %v", tc.host, got, ok, tc.want, tc.ok)
		}
	}
	// The preview domain is Flow's own host.
	for _, tc := range []struct {
		host string
		want Host
		ok   bool
	}{
		{"preview-0123456789ab-3000.flow.example.com", Host{"0123456789ab", 3000}, true},
		{"flow.example.com", Host{}, false},
		{"x.preview-0123456789ab-3000.flow.example.com", Host{}, false},
		{"preview-0123456789ab-3000.example.com", Host{}, false},
	} {
		got, ok := ParseHost(tc.host, "flow.example.com")
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseHost(%q) under Flow's host = %+v, %v; want %+v, %v", tc.host, got, ok, tc.want, tc.ok)
		}
	}
	if _, ok := ParseHost("preview-0123456789ab-3000.", ""); ok {
		t.Error("an empty domain parsed")
	}
}

func TestShortIDAndURL(t *testing.T) {
	if s := ShortID("0190A1B2-c3d4-7e5f-8a9b-0123456789AB"); s != "0123456789ab" {
		t.Errorf("ShortID = %q", s)
	}
	for _, id := range []string{"", "a", "0190a1b2-c3d4-7e5f-8a9b-0123456789ag"} {
		if s := ShortID(id); s != "" {
			t.Errorf("ShortID(%q) = %q", id, s)
		}
	}
	h := Host{Short: "0123456789ab", Port: 5173}
	if u := URL(h, "example.com", "https", ""); u != "https://preview-0123456789ab-5173.example.com" {
		t.Errorf("URL = %q", u)
	}
	if u := URL(h, "localhost", "http", "8080"); u != "http://preview-0123456789ab-5173.localhost:8080" {
		t.Errorf("dev URL = %q", u)
	}
	if got, ok := ParseHost(h.Name("example.com"), "example.com"); !ok || got != h || got.Files() {
		t.Errorf("Name does not parse back: %+v, %v", got, ok)
	}
	files := Host{Short: "0123456789ab"}
	if got, ok := ParseHost(files.Name("example.com"), "example.com"); !ok || got != files || !got.Files() {
		t.Errorf("files host: %+v, %v", got, ok)
	}
}
