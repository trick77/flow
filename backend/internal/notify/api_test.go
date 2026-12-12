package notify

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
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
}

// A valid subscription under the server's key is stored with the browser's user agent; an endpoint that is no push
// service is refused (the server would post to it).
func TestAPI_SavePushSubscription(t *testing.T) {
	f := newFixture(t)
	a := &API{Service: f.svc}
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p256dh, auth := base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(make([]byte, 16))
	if w := callAPI(t, a.SavePushSubscription, subscriptionBody(t, endpoint, p256dh, auth, serverKey)); w.Code != http.StatusNoContent {
		t.Fatalf("save: %d", w.Code)
	}
	got, err := f.db.Get(t.Context(), endpoint)
	if err != nil || got.P256dh != p256dh || got.VAPIDKey != serverKey || got.UserAgent != "Firefox/140" {
		t.Errorf("stored ua %q key %q, %v", got.UserAgent, got.VAPIDKey, err)
	}
	w := callAPI(t, a.SavePushSubscription, subscriptionBody(t, "https://evil.example.com/x", p256dh, auth, serverKey))
	if w.Code != 400 || !strings.Contains(w.Body.String(), `"endpoint"`) {
		t.Errorf("foreign endpoint: %d %s", w.Code, w.Body)
	}
}

func TestAPI_DeletePushSubscription(t *testing.T) {
	f := newFixture(t)
	a := &API{Service: f.svc}
	if w := callAPI(t, a.DeletePushSubscription, `{"endpoint":"`+row(1, t0).Endpoint+`"}`); w.Code != http.StatusNoContent {
		t.Errorf("delete: %d", w.Code)
	}
	if f.stored(t, 1) || !f.stored(t, 2) {
		t.Error("deleted the wrong row")
	}
}

// The test notification: taken 204; gone 404, and the row forgotten.
func TestAPI_TestPush(t *testing.T) {
	f := newFixture(t)
	a := &API{Service: f.svc}
	f.sender.errs = map[string]error{row(2, t0).Endpoint: webpush.ErrGone}
	body := func(n int) string { return `{"endpoint":"` + row(n, t0).Endpoint + `"}` }
	if w := callAPI(t, a.TestPush, body(1)); w.Code != http.StatusNoContent || f.sender.count() != 1 {
		t.Errorf("taken: %d, %d sends", w.Code, f.sender.count())
	}
	if w := callAPI(t, a.TestPush, body(2)); w.Code != 404 || f.stored(t, 2) {
		t.Errorf("gone: %d, stored %t", w.Code, f.stored(t, 2))
	}
}

// A tab reports whether push is on or off; its id is checked.
func TestAPI_MarkPresence(t *testing.T) {
	f := newFixture(t)
	f.svc.Sender = nil
	a := &API{Service: f.svc}
	if w := callAPI(t, a.MarkPresence, `{"tab":"tab_1-A","active":true}`); w.Code != http.StatusNoContent ||
		!f.svc.Presence.Active() {
		t.Errorf("active: %d, present %t", w.Code, f.svc.Presence.Active())
	}
	if w := callAPI(t, a.MarkPresence, `{"tab":"a b","active":true}`); w.Code != 400 {
		t.Errorf("bad tab: %d", w.Code)
	}
}
