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
		{"preview-0123456789ab-0.example.com", Host{"0123456789ab", 0}, true},
		{"x.preview-0123456789ab-3000.example.com", Host{}, false},
		{"preview-0123456789ag-3000.example.com", Host{}, false},
		{"preview-0123456789ab-03000.example.com", Host{}, false},
		{"preview-0123456789ab-65536.example.com", Host{}, false},
		{"preview-0123456789ab-3000.badexample.com", Host{}, false},
		{"preview-0123456789ab-3000.example.com.evil.net", Host{}, false},
	} {
		got, ok := ParseHost(tc.host, "example.com")
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseHost(%q) = %+v, %v; want %+v, %v", tc.host, got, ok, tc.want, tc.ok)
		}
	}
}
