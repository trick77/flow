package webpush

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type pushRequest struct {
	header http.Header
	path   string
	body   []byte
}

// testServer answers every push request with handler after recording it.
type testServer struct {
	*httptest.Server
	got   chan pushRequest
	count atomic.Int32
}

func newTestServer(t *testing.T, handler func(http.ResponseWriter, *http.Request)) *testServer {
	t.Helper()
	ts := &testServer{got: make(chan pushRequest, 4)}
	ts.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts.count.Add(1)
		body, _ := io.ReadAll(r.Body)
		ts.got <- pushRequest{header: r.Header.Clone(), path: r.URL.Path, body: body}
		handler(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

type browser struct {
	key  *ecdh.PrivateKey
	auth []byte
}

func newBrowser() browser {
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	return browser{key: k, auth: auth}
}

func (b browser) subscription(endpoint string) Subscription {
	return Subscription{
		Endpoint: endpoint,
		P256dh:   base64.RawURLEncoding.EncodeToString(b.key.PublicKey().Bytes()),
		Auth:     base64.RawURLEncoding.EncodeToString(b.auth),
	}
}

// testSender returns a sender whose client trusts ts and whose endpoint check
// lets the local server through.
func testSender(t *testing.T, ts *testServer) *Sender {
	t.Helper()
	v, err := DeriveVAPID(testSecret(9), "mailto:ops@example.com")
	if err != nil {
		t.Fatal(err)
	}
	s := NewSender(v)
	s.client.Transport = ts.Client().Transport
	s.checkEndpoint = func(string) error { return nil }
	return s
}

const secretPath = "/push/device-capability-token"

func TestSendDelivers(t *testing.T) {
	ts := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
	s := testSender(t, ts)
	b := newBrowser()
	payload := []byte(`{"title":"done"}`)

	err := s.Send(context.Background(), b.subscription(ts.URL+secretPath), Message{
		Payload: payload, TTL: 90 * time.Second, Urgency: UrgencyHigh, Topic: "session-7",
	})
	if err != nil {
		t.Fatal(err)
	}
	r := <-ts.got
	if r.path != secretPath {
		t.Errorf("path %q", r.path)
	}
	want := map[string]string{
		"Content-Encoding": "aes128gcm",
		"Ttl":              "90",
		"Topic":            "session-7",
	}
	for k, v := range want {
		if got := r.header.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	authz := r.header.Get("Authorization")
	if !strings.HasPrefix(authz, "vapid t=") || !strings.HasSuffix(authz, ", k="+s.PublicKey()) {
		t.Errorf("Authorization %q", authz)
	}
	if len(r.body) <= len(payload) || bytes.Contains(r.body, payload) {
		t.Errorf("body %x is not the encrypted payload", r.body)
	}
}

// A gone subscription is told apart from other failures, so the caller drops it.
func TestSendGone(t *testing.T) {
	ts := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusGone) })
	err := testSender(t, ts).Send(context.Background(), newBrowser().subscription(ts.URL+secretPath),
		Message{Payload: []byte("hi")})
	if !errors.Is(err, ErrGone) {
		t.Errorf("410: %v, want ErrGone", err)
	}
}

// The endpoint check and the refusal to follow a redirect both keep the push away from hosts the owner did not name.
func TestSendStaysOnTheEndpoint(t *testing.T) {
	var followed atomic.Bool
	ts := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed.Store(true)
			w.WriteHeader(http.StatusCreated)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	sub := newBrowser().subscription(ts.URL + secretPath)
	s := testSender(t, ts)
	if err := s.Send(context.Background(), sub, Message{Payload: []byte("hi")}); err == nil || followed.Load() {
		t.Fatalf("redirect answer: %v, followed %v", err, followed.Load())
	}
	s.checkEndpoint = ValidEndpoint
	if err := s.Send(context.Background(), sub, Message{Payload: []byte("hi")}); err == nil || ts.count.Load() != 1 {
		t.Errorf("non-allowed endpoint: %v, %d requests", err, ts.count.Load())
	}
}

// A bad subscription or message is refused before any request goes out.
func TestSendRefusesBeforeRequest(t *testing.T) {
	ts := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
	b := newBrowser()
	good := b.subscription(ts.URL + secretPath)
	badKey := good
	badKey.Auth = "AAAA"
	s := testSender(t, ts)
	for name, c := range map[string]struct {
		sub Subscription
		msg Message
	}{
		"bad key":      {badKey, Message{}},
		"urgency":      {good, Message{Urgency: "very-low"}},
		"topic":        {good, Message{Topic: "a b"}},
		"negative ttl": {good, Message{TTL: -time.Second}},
		"oversized":    {good, Message{Payload: make([]byte, MaxPayload+1)}},
		"bad url":      {b.subscription("https://x/%zz"), Message{}},
	} {
		if err := s.Send(context.Background(), c.sub, c.msg); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if n := ts.count.Load(); n != 0 {
		t.Fatalf("%d requests made", n)
	}
}
