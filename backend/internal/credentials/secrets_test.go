package credentials

import (
	"bytes"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
)

func TestSecrets(t *testing.T) {
	s, changes, logged := newService(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return at }
	first, err := s.SetSecret(ctx, "flow-api-token", " fake-value-1\n")
	if err != nil || first.Name != "flow-api-token" || *changes != 1 {
		t.Fatalf("SetSecret = %+v, %v (changes %d)", first, err, *changes)
	}
	// A key of several lines ends in one newline, as a session secret does.
	if _, err := s.SetSecret(ctx, "deploy.key", "\n-----BEGIN-----\nfake-key\n-----END-----\n\n"); err != nil {
		t.Fatal(err)
	}
	at = at.Add(time.Hour)
	again, err := s.SetSecret(ctx, "flow-api-token", "fake-value-2")
	if err != nil || !again.CreatedAt.Equal(first.CreatedAt) || !again.UpdatedAt.Equal(at) {
		t.Fatalf("replace = %+v, %v; first %+v", again, err, first)
	}
	list, err := s.ListSecrets(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "deploy.key" || list[1].Name != "flow-api-token" {
		t.Fatalf("list %+v %v", list, err)
	}
	e, err := s.Env(ctx)
	if err != nil || e.Secrets["flow-api-token"] != "fake-value-2" ||
		e.Secrets["deploy.key"] != "-----BEGIN-----\nfake-key\n-----END-----\n" {
		t.Fatalf("env %+v %v", e.Secrets, err)
	}
	if err := s.DeleteSecret(ctx, "deploy.key"); err != nil || *changes != 4 {
		t.Fatalf("delete %v (changes %d)", err, *changes)
	}
	if err := s.DeleteSecret(ctx, "deploy.key"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete %v", err)
	}
	// Sealed under another key: left out of the list and the set, logged by name only.
	s.Sealer, _ = NewAESSealer(bytes.Repeat([]byte{4}, 32))
	if e, err := s.current(ctx); err != nil || len(e.Secrets) != 0 {
		t.Errorf("unreadable secrets in the set: %+v %v", e.Secrets, err)
	}
	if list, _ := s.ListSecrets(ctx); len(list) != 0 {
		t.Errorf("unreadable secrets listed: %+v", list)
	}
	if out := logged.String(); strings.Contains(out, "fake-") || !strings.Contains(out, "flow-api-token") {
		t.Errorf("log %s", out)
	}
	// Nor does it take room: the bounds count what opens.
	if _, err := s.SetSecret(ctx, "fresh", strings.Repeat("f", flowdproto.MaxSecret-100)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetSecret(ctx, "fresh2", strings.Repeat("f", flowdproto.MaxSecret-100)); err != nil {
		t.Errorf("an unreadable secret counted toward the total: %v", err)
	}
}

// A body the decoder refuses is invalid_request on value, without the decoder's words, which may quote the value.
func TestSecretsAPI_badBody(t *testing.T) {
	s, _, _ := newService(t)
	req := httptest.NewRequest("PUT", "/", strings.NewReader(`{"value":"fake\q"}`))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("secretName", "x")
	w := httptest.NewRecorder()
	(&SecretsAPI{Service: s}).PutOwnerSecret(w, req)
	if w.Code != 400 || strings.Contains(w.Body.String(), "q") && strings.Contains(w.Body.String(), "escape") ||
		!strings.Contains(w.Body.String(), `"value"`) {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

// A refused secret is invalid_request with its field, never quotes the value, and announces no change.
func TestSecrets_refusals(t *testing.T) {
	s, changes, _ := newService(t)
	ctx := t.Context()
	check := func(what, field string, err error) {
		t.Helper()
		var ae *apitypes.Error
		if !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeInvalidRequest || ae.Field != field ||
			strings.Contains(err.Error(), "fake") {
			t.Errorf("%s: %v", what, err)
		}
	}
	for _, name := range []string{"", "Upper", ".hidden", "a/b", strings.Repeat("a", 64)} {
		_, err := s.SetSecret(ctx, name, "fake")
		check("name "+name, "name", err)
	}
	_, err := s.SetSecret(ctx, "blank", " \n"+string(rune(0xFEFF))+string(rune(0x85)))
	check("blank", "value", err)
	_, err = s.SetSecret(ctx, "big", strings.Repeat("f", flowdproto.MaxSecret+1))
	check("too large", "value", err)
	// The total bound: two values of the largest size fit, a third does not, and replacing one still does.
	big := strings.Repeat("f", flowdproto.MaxSecret-100)
	for _, n := range []string{"one", "two"} {
		if _, err := s.SetSecret(ctx, n, big); err != nil {
			t.Fatal(n, err)
		}
	}
	_, err = s.SetSecret(ctx, "three", big)
	check("total", "value", err)
	if _, err := s.SetSecret(ctx, "two", big); err != nil {
		t.Errorf("replacing at the bound: %v", err)
	}
	for _, n := range []string{"one", "two"} {
		_ = s.DeleteSecret(ctx, n)
	}
	for i := range MaxSecrets {
		if _, err := s.SetSecret(ctx, fmt.Sprintf("s%d", i), "fake"); err != nil {
			t.Fatal(i, err)
		}
	}
	_, err = s.SetSecret(ctx, "one-more", "fake")
	check("count", "secrets", err)
	if *changes != 4+MaxSecrets+1 {
		t.Errorf("changes %d", *changes)
	}
}

// Without a SecretStore: nothing listed, none in the set, storing one is not_implemented.
func TestSecrets_noStore(t *testing.T) {
	s, _, _ := newService(t)
	s.Secrets = nil
	if list, err := s.ListSecrets(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("list %+v %v", list, err)
	}
	if e, err := s.Env(t.Context()); err != nil || e.Secrets != nil {
		t.Errorf("env %+v %v", e.Secrets, err)
	}
	var ae *apitypes.Error
	if _, err := s.SetSecret(t.Context(), "x", "fake"); !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeNotImplemented {
		t.Errorf("set %v", err)
	}
}

func TestSecretsAPI(t *testing.T) {
	s, _, _ := newService(t)
	a := &SecretsAPI{Service: s}
	req := httptest.NewRequest("PUT", "/api/secrets/flow-api-token", strings.NewReader(`{"value":"fake-secret"}`))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("secretName", "flow-api-token")
	w := httptest.NewRecorder()
	a.PutOwnerSecret(w, req)
	if w.Code != 200 || strings.Contains(w.Body.String(), "fake-secret") ||
		!strings.Contains(w.Body.String(), `"flow-api-token"`) {
		t.Fatalf("put: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	a.ListOwnerSecrets(w, httptest.NewRequest("GET", "/api/secrets", nil))
	if w.Code != 200 || strings.Contains(w.Body.String(), "fake-secret") ||
		!strings.Contains(w.Body.String(), `"name":"flow-api-token"`) {
		t.Errorf("list: %d %s", w.Code, w.Body)
	}
	for _, want := range []int{204, 404} {
		req = httptest.NewRequest("DELETE", "/", nil)
		req.SetPathValue("secretName", "flow-api-token")
		w = httptest.NewRecorder()
		a.DeleteOwnerSecret(w, req)
		if w.Code != want {
			t.Errorf("delete: %d, want %d", w.Code, want)
		}
	}
}
