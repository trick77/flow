package notify

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/webpush"
)

const endpoint = "https://fcm.googleapis.com/fcm/send/device-1"

func callAPI(t *testing.T, h http.HandlerFunc, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/api/push", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "Firefox/140")
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func apiError(t *testing.T, w *httptest.ResponseRecorder) apitypes.Error {
	t.Helper()
	var e apitypes.Error
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("not an error body (%d bytes): %v", w.Body.Len(), err)
	}
	return e
}

// browserKeys are a P-256 public key and an auth secret as a browser makes them.
func browserKeys(t *testing.T) (p256dh, auth string) {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(make([]byte, 16))
}

func subscriptionBody(t *testing.T, endpoint, p256dh, auth, key string) string {
	t.Helper()
	b, err := json.Marshal(apitypes.PushSubscription{Endpoint: endpoint,
		Keys: apitypes.PushKeys{P256dh: p256dh, Auth: auth}, ApplicationServerKey: key})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAPI_GetPush(t *testing.T) {
	f := newFixture(t)
	a := &API{Service: f.svc}
	w := callAPI(t, a.GetPush, "")
	var c apitypes.PushConfig
	if err := json.Unmarshal(w.Body.Bytes(), &c); w.Code != 200 || err != nil || !c.Available || c.PublicKey != serverKey {
		t.Errorf("on: %d %+v, %v", w.Code, c, err)
	}
	f.svc.Sender = nil
	w = callAPI(t, a.GetPush, "")
	c = apitypes.PushConfig{}
	if err := json.Unmarshal(w.Body.Bytes(), &c); w.Code != 200 || err != nil || c.Available || c.PublicKey != "" {
		t.Errorf("off: %d %+v, %v", w.Code, c, err)
	}
}

// A valid subscription under the server's key is stored with the browser's user agent; everything else is refused
// with the field at fault, and nothing is stored while push is off.
func TestAPI_SavePushSubscription(t *testing.T) {
	f := newFixture(t)
	a := &API{Service: f.svc}
	p256dh, auth := browserKeys(t)
	w := callAPI(t, a.SavePushSubscription, subscriptionBody(t, endpoint, p256dh, auth, serverKey))
	if w.Code != http.StatusNoContent {
		t.Fatalf("save: %d", w.Code)
	}
	got, err := f.db.Get(t.Context(), endpoint)
	if err != nil || got.P256dh != p256dh || got.Auth != auth || got.VAPIDKey != serverKey || got.UserAgent != "Firefox/140" {
		t.Errorf("stored ua %q key %q, %v", got.UserAgent, got.VAPIDKey, err)
	}
	for name, c := range map[string]struct{ body, field string }{
		"endpoint":   {subscriptionBody(t, "https://evil.example.com/x", p256dh, auth, serverKey), "endpoint"},
		"p256dh":     {subscriptionBody(t, endpoint, "AAAA", auth, serverKey), "keys.p256dh"},
		"auth":       {subscriptionBody(t, endpoint, p256dh, "AAAA", serverKey), "keys.auth"},
		"server key": {subscriptionBody(t, endpoint, p256dh, auth, "old"), "applicationServerKey"},
		// The browser's expirationTime is not taken: the UI sends only the spec's fields.
		"extra field": {`{"endpoint":"` + endpoint + `","expirationTime":null}`, ""},
	} {
		w := callAPI(t, a.SavePushSubscription, c.body)
		if e := apiError(t, w); w.Code != 400 || e.Code != apitypes.ErrorCodeInvalidRequest ||
			(c.field != "" && e.Field != c.field) {
			t.Errorf("%s: %d %s field %q", name, w.Code, e.Code, e.Field)
		}
	}
	// A store failure is internal.
	_ = f.db.DB.Close()
	if w := callAPI(t, a.SavePushSubscription, subscriptionBody(t, endpoint, p256dh, auth, serverKey)); w.Code != 500 {
		t.Errorf("store failure: %d", w.Code)
	}
	f.svc.Sender = nil
	w = callAPI(t, a.SavePushSubscription, subscriptionBody(t, endpoint, p256dh, auth, ""))
	if e := apiError(t, w); w.Code != 409 || e.Code != apitypes.ErrorCodeConflict {
		t.Errorf("push off: %d %s", w.Code, e.Code)
	}
}

// Delete forgets a stored browser and answers 204 for one that is not stored too.
func TestAPI_DeletePushSubscription(t *testing.T) {
	f := newFixture(t)
	a := &API{Service: f.svc}
	body := `{"endpoint":"` + row(1, t0).Endpoint + `"}`
	for range 2 {
		if w := callAPI(t, a.DeletePushSubscription, body); w.Code != http.StatusNoContent {
			t.Errorf("delete: %d", w.Code)
		}
	}
	if f.stored(t, 1) || !f.stored(t, 2) {
		t.Error("deleted the wrong row")
	}
	if w := callAPI(t, a.DeletePushSubscription, `{"endpoint":1}`); w.Code != 400 {
		t.Errorf("bad body: %d", w.Code)
	}
	_ = f.db.DB.Close()
	if w := callAPI(t, a.DeletePushSubscription, body); w.Code != 500 {
		t.Errorf("store failure: %d", w.Code)
	}
}

// The test notification: taken 204, not stored or gone 404, refused 502, push off 409.
func TestAPI_TestPush(t *testing.T) {
	f := newFixture(t)
	a := &API{Service: f.svc}
	f.sender.errs = map[string]error{
		row(2, t0).Endpoint: webpush.ErrGone,
	}
	body := func(n int) string { return `{"endpoint":"` + row(n, t0).Endpoint + `"}` }
	if w := callAPI(t, a.TestPush, body(1)); w.Code != http.StatusNoContent || f.sender.count() != 1 {
		t.Errorf("taken: %d, %d sends", w.Code, f.sender.count())
	}
	for name, c := range map[string]struct {
		body   string
		status int
		code   apitypes.ErrorCode
	}{
		"gone":       {body(2), 404, apitypes.ErrorCodeNotFound},
		"not stored": {body(9), 404, apitypes.ErrorCodeNotFound},
		"bad body":   {`{}x`, 400, apitypes.ErrorCodeInvalidRequest},
	} {
		w := callAPI(t, a.TestPush, c.body)
		if e := apiError(t, w); w.Code != c.status || e.Code != c.code {
			t.Errorf("%s: %d %s", name, w.Code, e.Code)
		}
	}
	f.sender.errs[row(1, t0).Endpoint] = errors.New("webpush: refused")
	w := callAPI(t, a.TestPush, body(1))
	if e := apiError(t, w); w.Code != 502 || e.Code != apitypes.ErrorCodeUpstream {
		t.Errorf("refused: %d %s", w.Code, e.Code)
	}
	_ = f.db.DB.Close()
	if w := callAPI(t, a.TestPush, body(1)); w.Code != 500 {
		t.Errorf("store failure: %d", w.Code)
	}
	f.svc.Sender = nil
	w = callAPI(t, a.TestPush, body(1))
	if e := apiError(t, w); w.Code != 409 || e.Code != apitypes.ErrorCodeConflict {
		t.Errorf("push off: %d %s", w.Code, e.Code)
	}
}

// A tab reports with an id of 1 to 64 safe characters, whether push is on or off.
func TestAPI_MarkPresence(t *testing.T) {
	f := newFixture(t)
	f.svc.Sender = nil
	a := &API{Service: f.svc}
	if w := callAPI(t, a.MarkPresence, `{"tab":"tab_1-A","active":true}`); w.Code != http.StatusNoContent ||
		!f.svc.Presence.Active() {
		t.Errorf("active: %d, present %t", w.Code, f.svc.Presence.Active())
	}
	if w := callAPI(t, a.MarkPresence, `{"tab":"tab_1-A","active":false}`); w.Code != http.StatusNoContent ||
		f.svc.Presence.Active() {
		t.Errorf("inactive: %d, present %t", w.Code, f.svc.Presence.Active())
	}
	for _, tab := range []string{"", strings.Repeat("a", 65), "a b", "ä", "a/b"} {
		w := callAPI(t, a.MarkPresence, `{"tab":"`+tab+`","active":true}`)
		if e := apiError(t, w); w.Code != 400 || e.Field != "tab" {
			t.Errorf("tab %q: %d field %q", tab, w.Code, e.Field)
		}
	}
	if w := callAPI(t, a.MarkPresence, `{"tab":"a","active":"yes"}`); w.Code != 400 {
		t.Errorf("bad body: %d", w.Code)
	}
}
