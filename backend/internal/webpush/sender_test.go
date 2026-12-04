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
		"Content-Type":     "application/octet-stream",
		"Ttl":              "90",
		"Urgency":          "high",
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
	if got := decrypt(t, b.key, b.auth, r.body); !bytes.Equal(got, payload) {
		t.Errorf("body decrypts to %q", got)
	}

	// Defaults: TTL 24 h, urgency normal, no Topic header.
	if err := s.Send(context.Background(), b.subscription(ts.URL+secretPath), Message{Payload: payload}); err != nil {
		t.Fatal(err)
	}
	r = <-ts.got
	if got := r.header.Get("TTL"); got != "86400" {
		t.Errorf("default TTL %q", got)
	}
	if got := r.header.Get("Urgency"); got != "normal" {
		t.Errorf("default Urgency %q", got)
	}
	if _, ok := r.header["Topic"]; ok {
		t.Error("Topic header sent without a topic")
	}
}

func TestSendStatuses(t *testing.T) {
	cases := []struct {
		status int
		body   string
		gone   bool
		ok     bool
	}{
		{http.StatusCreated, "", false, true},
		{http.StatusOK, "", false, true},
		{http.StatusNotFound, "", true, false},
		{http.StatusGone, "", true, false},
		{http.StatusForbidden, "bad jwt " + strings.Repeat("x", 600), false, false},
	}
	for _, c := range cases {
		ts := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.status)
			io.WriteString(w, c.body)
		})
		s := testSender(t, ts)
		err := s.Send(context.Background(), newBrowser().subscription(ts.URL+secretPath), Message{Payload: []byte("hi")})
		switch {
		case c.ok:
			if err != nil {
				t.Errorf("%d: %v", c.status, err)
			}
		case c.gone:
			if !errors.Is(err, ErrGone) {
				t.Errorf("%d: %v, want ErrGone", c.status, err)
			}
		default:
			if err == nil || errors.Is(err, ErrGone) {
				t.Fatalf("%d: %v", c.status, err)
			}
			msg := err.Error()
			if !strings.Contains(msg, "403") || !strings.Contains(msg, "bad jwt") {
				t.Errorf("error lacks status or body: %s", msg)
			}
			if strings.Contains(msg, strings.Repeat("x", 505)) {
				t.Errorf("error quotes more than 512 bytes of the body")
			}
			if strings.Contains(msg, secretPath) || strings.Contains(msg, "device-capability") {
				t.Errorf("error leaks the endpoint path: %s", msg)
			}
		}
	}
}

func TestSendDoesNotFollowRedirect(t *testing.T) {
	var followed atomic.Bool
	ts := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed.Store(true)
			w.WriteHeader(http.StatusCreated)
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	s := testSender(t, ts)
	err := s.Send(context.Background(), newBrowser().subscription(ts.URL+secretPath), Message{Payload: []byte("hi")})
	if err == nil || !strings.Contains(err.Error(), "307") {
		t.Fatalf("redirect answer: %v", err)
	}
	if followed.Load() || ts.count.Load() != 1 {
		t.Fatal("redirect was followed")
	}
}

func TestSendRefusesBeforeRequest(t *testing.T) {
	ts := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
	b := newBrowser()
	good := b.subscription(ts.URL + secretPath)

	// The real endpoint check refuses the local server.
	real := testSender(t, ts)
	real.checkEndpoint = ValidEndpoint
	if err := real.Send(context.Background(), good, Message{Payload: []byte("hi")}); err == nil {
		t.Error("non-allowed endpoint accepted")
	}

	s := testSender(t, ts)
	badKey := good
	badKey.Auth = "AAAA"
	badURL := b.subscription("https://x/%zz")
	cases := map[string]struct {
		sub Subscription
		msg Message
	}{
		"bad key":      {badKey, Message{}},
		"urgency":      {good, Message{Urgency: "very-low"}},
		"topic chars":  {good, Message{Topic: "a b"}},
		"topic length": {good, Message{Topic: strings.Repeat("a", 33)}},
		"negative ttl": {good, Message{TTL: -time.Second}},
		"oversized":    {good, Message{Payload: make([]byte, MaxPayload+1)}},
		"bad url":      {badURL, Message{}},
	}
	for name, c := range cases {
		if err := s.Send(context.Background(), c.sub, c.msg); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if n := ts.count.Load(); n != 0 {
		t.Fatalf("%d requests made", n)
	}
}

func nilContext() context.Context { return nil }

func TestSendRequestBuildFails(t *testing.T) {
	ts := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
	s := testSender(t, ts)
	err := s.Send(nilContext(), newBrowser().subscription(ts.URL+secretPath), Message{})
	if err == nil {
		t.Fatal("no error")
	}
	if strings.Contains(err.Error(), secretPath) {
		t.Errorf("error leaks the endpoint path: %s", err)
	}
}

func TestSendTransportError(t *testing.T) {
	ts := newTestServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
	s := testSender(t, ts)
	endpoint := ts.URL + secretPath
	ts.Close()
	err := s.Send(context.Background(), newBrowser().subscription(endpoint), Message{Payload: []byte("hi")})
	if err == nil {
		t.Fatal("no error from a closed server")
	}
	if strings.Contains(err.Error(), secretPath) {
		t.Errorf("error leaks the endpoint path: %s", err)
	}
}

func TestNewSenderClient(t *testing.T) {
	v, err := DeriveVAPID(testSecret(9), "mailto:ops@example.com")
	if err != nil {
		t.Fatal(err)
	}
	s := NewSender(v)
	if s.client == http.DefaultClient || s.client.Timeout != 15*time.Second {
		t.Errorf("client %+v", s.client)
	}
	if s.PublicKey() != v.PublicKey() {
		t.Error("PublicKey differs from the VAPID key")
	}
}
