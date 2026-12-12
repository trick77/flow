package notify

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/profile"
	"github.com/trick77/flow/internal/webpush"
)

const serverKey = "server"

type sentMsg struct {
	endpoint string
	msg      webpush.Message
}

// fakeSender records what it is given; errs answers by endpoint.
type fakeSender struct {
	key  string
	errs map[string]error

	mu   sync.Mutex
	sent []sentMsg
}

func (f *fakeSender) PublicKey() string { return f.key }

func (f *fakeSender) Send(_ context.Context, sub webpush.Subscription, msg webpush.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sentMsg{sub.Endpoint, msg})
	return f.errs[sub.Endpoint]
}

func (f *fakeSender) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

func allOn() profile.Profile {
	return profile.Profile{NotifyNeedsYou: true, NotifyTurnDone: true, NotifyTurnFailed: true, NotifySystem: true}
}

type fixture struct {
	svc    *Service
	db     SQL
	sender *fakeSender
}

// newFixture is a service on a fresh database with every switch on, rows 1 and 2 stored under the server's key.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := openSQL(t)
	for i := 1; i <= 2; i++ {
		if err := db.Save(t.Context(), row(i, t0)); err != nil {
			t.Fatal(err)
		}
	}
	c := &clock{now: t0}
	sender := &fakeSender{key: serverKey}
	svc := &Service{Store: db, Sender: sender, Presence: &Presence{Now: c.Now}, Now: c.Now,
		Log:     slog.New(slog.DiscardHandler),
		Profile: func(context.Context) (profile.Profile, error) { return allOn(), nil }}
	return &fixture{svc: svc, db: db, sender: sender}
}

// notify sends one note and waits for it; the service takes none after.
func (f *fixture) notify(t *testing.T, n Note) {
	t.Helper()
	f.svc.Notify(n)
	if !f.svc.Wait(waittest.HangGuard) {
		t.Fatal("the send did not end")
	}
}

func (f *fixture) stored(t *testing.T, n int) bool {
	t.Helper()
	_, err := f.db.Get(t.Context(), row(n, t0).Endpoint)
	if err != nil && !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	return err == nil
}

// A note reaches every stored browser: the payload the service worker reads, 4 h to live, the urgency asked for,
// a topic from the tag; each delivery is recorded.
func TestNotify_Delivers(t *testing.T) {
	f := newFixture(t)
	f.notify(t, Note{Kind: KindTurnDone, Title: "Done", Body: "The turn ended.", URL: "/sessions/s1", Tag: "s1",
		Urgent: true})
	if len(f.sender.sent) != 2 {
		t.Fatalf("%d sends, want 2", len(f.sender.sent))
	}
	for _, s := range f.sender.sent {
		var p map[string]string
		if err := json.Unmarshal(s.msg.Payload, &p); err != nil || p["title"] != "Done" ||
			p["body"] != "The turn ended." || p["url"] != "/sessions/s1" || p["tag"] != "s1" {
			t.Errorf("payload does not carry the note (%d bytes, %v)", len(s.msg.Payload), err)
		}
		if s.msg.TTL != 4*time.Hour || s.msg.Urgency != webpush.UrgencyHigh || s.msg.Topic != topicOf("s1") {
			t.Errorf("message ttl %v urgency %s topic %q", s.msg.TTL, s.msg.Urgency, s.msg.Topic)
		}
	}
	for i := 1; i <= 2; i++ {
		got, err := f.db.Get(t.Context(), row(i, t0).Endpoint)
		if err != nil || got.LastSuccessAt == nil || !got.LastSuccessAt.Equal(t0) {
			t.Errorf("row %d: last success %v, %v", i, got.LastSuccessAt, err)
		}
	}
}

// Each kind reads its own switch.
func TestNotify_Switches(t *testing.T) {
	for k, off := range map[Kind]func(*profile.Profile){
		KindNeedsYou:   func(p *profile.Profile) { p.NotifyNeedsYou = false },
		KindTurnDone:   func(p *profile.Profile) { p.NotifyTurnDone = false },
		KindTurnFailed: func(p *profile.Profile) { p.NotifyTurnFailed = false },
		KindSystem:     func(p *profile.Profile) { p.NotifySystem = false },
	} {
		f := newFixture(t)
		p := allOn()
		off(&p)
		f.svc.Profile = func(context.Context) (profile.Profile, error) { return p, nil }
		f.notify(t, Note{Kind: k, Title: "t"})
		if f.sender.count() != 0 {
			t.Errorf("kind %s sent with its switch off", k)
		}
	}
}

// While a Flow tab is in front nothing is pushed.
func TestNotify_Presence(t *testing.T) {
	f := newFixture(t)
	f.svc.Presence.Mark("tab", true)
	f.notify(t, Note{Kind: KindTurnDone, Title: "t"})
	if f.sender.count() != 0 {
		t.Error("sent while a tab is in front")
	}
}

// A row under another server key is forgotten without a send; a gone one is forgotten; any other failure keeps the row.
func TestNotify_Failures(t *testing.T) {
	f := newFixture(t)
	stale := row(3, t0)
	stale.VAPIDKey = "old"
	if err := f.db.Save(t.Context(), stale); err != nil {
		t.Fatal(err)
	}
	f.sender.errs = map[string]error{
		row(1, t0).Endpoint: webpush.ErrGone,
		row(2, t0).Endpoint: errors.New("webpush: fcm.googleapis.com answered 500"),
	}
	f.notify(t, Note{Kind: KindNeedsYou, Title: "t"})
	for _, s := range f.sender.sent {
		if s.endpoint == stale.Endpoint {
			t.Error("sent to a row under another server key")
		}
	}
	if f.stored(t, 3) || f.stored(t, 1) || !f.stored(t, 2) {
		t.Errorf("stored: stale %t, gone %t, failed %t", f.stored(t, 3), f.stored(t, 1), f.stored(t, 2))
	}
}

// Without a sender push is off: nothing is read or sent.
func TestService_Off(t *testing.T) {
	svc := &Service{Profile: func(context.Context) (profile.Profile, error) {
		t.Error("the profile was read with push off")
		return profile.Profile{}, nil
	}}
	if svc.Available() || svc.PublicKey() != "" {
		t.Errorf("available %t, key %q", svc.Available(), svc.PublicKey())
	}
	svc.Notify(Note{Kind: KindNeedsYou})
	if !svc.Wait(waittest.HangGuard) {
		t.Error("Wait")
	}
}
