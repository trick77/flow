package apitypes

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestCutBytes(t *testing.T) {
	for _, tc := range []struct {
		in   string
		n    int
		want string
	}{
		{"short", 10, "short"},
		{"exact", 5, "exact"},
		{"abcdef", 3, "abc"},
		{"aéb", 2, "a"}, // é is two bytes: the cut steps back to its start
		{"éé", 1, ""},
		{"", 0, ""},
	} {
		if got := CutBytes(tc.in, tc.n); got != tc.want {
			t.Errorf("CutBytes(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
		}
	}
}

func TestErrorCodeStatus(t *testing.T) {
	want := map[ErrorCode]int{
		ErrorCodeNotImplemented:     http.StatusNotImplemented,
		ErrorCodeUnauthenticated:    http.StatusUnauthorized,
		ErrorCodeForbidden:          http.StatusForbidden,
		ErrorCodePreviewOrigin:      http.StatusForbidden,
		ErrorCodeNotFound:           http.StatusNotFound,
		ErrorCodeInvalidRequest:     http.StatusBadRequest,
		ErrorCodeModeAboveCap:       http.StatusBadRequest,
		ErrorCodeUpstream:           http.StatusBadGateway,
		ErrorCodeSandboxUnavailable: http.StatusServiceUnavailable,
		// The host's bridge is gone: the service, not the request.
		ErrorCodeSandboxNetworkMissing: http.StatusServiceUnavailable,
		ErrorCodeInternal:              http.StatusInternalServerError,
		ErrorCodeTooManySessions:       http.StatusTooManyRequests,
		// The interval's text is the request's: the owner rephrases it.
		ErrorCodeScheduleNotUnderstood: http.StatusBadRequest,
		ErrorCodeScheduleTooOften:      http.StatusBadRequest,
		ErrorCodeScheduleNeverRuns:     http.StatusBadRequest,
	}
	for _, c := range ErrorCodeValues {
		status := c.Status()
		if w, ok := want[c]; ok && status != w {
			t.Errorf("%s: %d, want %d", c, status, w)
		}
		if !ok(want, c) && status != http.StatusConflict {
			t.Errorf("%s: %d, want 409 for a state error", c, status)
		}
	}
}

func ok(m map[ErrorCode]int, c ErrorCode) bool { _, found := m[c]; return found }

func TestError(t *testing.T) {
	if got := Fail(ErrorCodeConflict, "").Error(); got != "conflict" {
		t.Errorf("Error() = %q", got)
	}
	if got := Fail(ErrorCodeUpstream, "github 502").Error(); got != "upstream: github 502" {
		t.Errorf("Error() = %q", got)
	}
}

// A model id: at most 200 bytes, no white space, no control or invisible character; the zero-width joiner and
// non-ASCII letters stay. A default model is empty, orchestrated or such an id.
func TestValidModel(t *testing.T) {
	r := func(c rune) string { return string(c) }
	for m, want := range map[string]bool{
		"claude-opus-5-5": true, "deepseek/deepseek-flash": true, "any-model-not-in-the-catalog": true,
		strings.Repeat("m", 200): true, "zwj" + r(0x200d) + "ok": true, "umlaut" + r(0xfc): true,
		"": false, strings.Repeat("m", 201): false, "has space": false, "tab\there": false, "line\nbreak": false,
		"del\x7fx": false, "nbsp" + r(0xa0) + "x": false, "bidi" + r(0x202e) + "x": false,
		"zero" + r(0x200b) + "width": false, "bom" + r(0xfeff) + "x": false, "c1" + r(0x85) + "x": false,
	} {
		if got := ValidModel(m); got != want {
			t.Errorf("ValidModel(%q) = %t, want %t", m, got, want)
		}
		if got := ValidDefaultModel(m); got != (want || m == "") {
			t.Errorf("ValidDefaultModel(%q) = %t", m, got)
		}
	}
	if !ValidDefaultModel(Orchestrated) {
		t.Error("orchestrated refused as a default")
	}
}

func TestOrSandboxUnavailable(t *testing.T) {
	if OrSandboxUnavailable(nil) != nil {
		t.Error("nil not kept")
	}
	own := Fail(ErrorCodeConflict, "x")
	if got := OrSandboxUnavailable(fmt.Errorf("wrapped: %w", own)); !errors.Is(got, own) {
		t.Errorf("an *Error not passed through: %v", got)
	}
	var ae *Error
	if got := OrSandboxUnavailable(errors.New("dial")); !errors.As(got, &ae) || ae.Code != ErrorCodeSandboxUnavailable ||
		ae.Detail != "dial" {
		t.Errorf("other error: %v", got)
	}
}
