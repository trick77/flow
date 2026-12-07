package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/profile"
	"github.com/trick77/flow/internal/webpush"
)

const serverKey = "server"

type sentMsg struct {
	endpoint string
	msg      webpush.Message
}

// fakeSender records what it is given; errs answers by endpoint, gate (when set) holds every send until closed.
type fakeSender struct {
	key  string
	errs map[string]error
	gate chan struct{}

	mu   sync.Mutex
	sent []sentMsg
}

func (f *fakeSender) PublicKey() string { return f.key }

func (f *fakeSender) Send(_ context.Context, sub webpush.Subscription, msg webpush.Message) error {
	if f.gate != nil {
		<-f.gate
	}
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

// faultStore is the SQL store with failures put in.
type faultStore struct {
	SQL
	listErr, staleErr, markErr error
}

func (f faultStore) List(ctx context.Context) ([]Subscription, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.SQL.List(ctx)
}

func (f faultStore) DeleteStale(ctx context.Context, s Subscription) error {
	if f.staleErr != nil {
		return f.staleErr
	}
	return f.SQL.DeleteStale(ctx, s)
}

func (f faultStore) MarkSent(ctx context.Context, endpoint string, at time.Time) error {
	if f.markErr != nil {
		return f.markErr
	}
	return f.SQL.MarkSent(ctx, endpoint, at)
}

func allOn() profile.Profile {
	return profile.Profile{NotifyNeedsYou: true, NotifyTurnDone: true, NotifyTurnFailed: true, NotifySystem: true}
}

type fixture struct {
	svc    *Service
	db     SQL
	sender *fakeSender
	clock  *clock
	log    *bytes.Buffer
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
	var buf bytes.Buffer
	sender := &fakeSender{key: serverKey}
	svc := &Service{Store: db, Sender: sender, Presence: &Presence{Now: c.Now}, Now: c.Now,
		Log:     slog.New(slog.NewTextHandler(&buf, nil)),
		Profile: func(context.Context) (profile.Profile, error) { return allOn(), nil }}
	return &fixture{svc: svc, db: db, sender: sender, clock: c, log: &buf}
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
	// No tag: no topic, no tag in the payload, normal urgency.
	f = newFixture(t)
	f.notify(t, Note{Kind: KindSystem, Title: "Sandbox", Body: "Setup failed.", URL: "/"})
	s := f.sender.sent[0]
	if s.msg.Topic != "" || s.msg.Urgency != webpush.UrgencyNormal || bytes.Contains(s.msg.Payload, []byte(`"tag"`)) {
		t.Errorf("untagged: topic %q urgency %s, tag in payload %t", s.msg.Topic, s.msg.Urgency,
			bytes.Contains(s.msg.Payload, []byte(`"tag"`)))
	}
}

// Each kind reads its own switch; an unknown kind is never sent.
func TestNotify_Switches(t *testing.T) {
	kinds := []Kind{KindNeedsYou, KindTurnDone, KindTurnFailed, KindSystem}
	off := []func(*profile.Profile){
		func(p *profile.Profile) { p.NotifyNeedsYou = false },
		func(p *profile.Profile) { p.NotifyTurnDone = false },
		func(p *profile.Profile) { p.NotifyTurnFailed = false },
		func(p *profile.Profile) { p.NotifySystem = false },
	}
	for i, k := range kinds {
		for j, o := range off {
			f := newFixture(t)
			p := allOn()
			o(&p)
			f.svc.Profile = func(context.Context) (profile.Profile, error) { return p, nil }
			f.notify(t, Note{Kind: k, Title: "t"})
			if sent := f.sender.count() > 0; sent != (i != j) {
				t.Errorf("kind %s with switch %d off: sent %t", k, j, sent)
			}
		}
	}
	f := newFixture(t)
	f.notify(t, Note{Kind: "other", Title: "t"})
	if f.sender.count() != 0 {
		t.Error("an unknown kind was sent")
	}
}

// While a Flow tab is in front nothing is pushed; once it stopped reporting, notes go out again.
func TestNotify_Presence(t *testing.T) {
	f := newFixture(t)
	f.svc.Presence.Mark("tab", true)
	f.notify(t, Note{Kind: KindTurnDone, Title: "t"})
	if f.sender.count() != 0 {
		t.Error("sent while a tab is in front")
	}
	f = newFixture(t)
	f.svc.Presence.Mark("tab", true)
	f.clock.add(presenceTTL)
	f.notify(t, Note{Kind: KindTurnDone, Title: "t"})
	if f.sender.count() != 2 {
		t.Errorf("%d sends after the tab went quiet", f.sender.count())
	}
}

// A row under another server key is forgotten without a send; a gone one is forgotten without a log line; any other
// failure is logged without the endpoint's path and the row stays.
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
	if f.stored(t, 3) {
		t.Error("the row under another server key stayed")
	}
	if f.stored(t, 1) {
		t.Error("the gone row stayed")
	}
	if !f.stored(t, 2) {
		t.Error("the failed row went")
	}
	out := f.log.String()
	if strings.Count(out, "msg=\"push delivery\"") != 1 || strings.Contains(out, "/fcm/send/") {
		t.Errorf("log: %d delivery lines, endpoint path in it %t", strings.Count(out, "push delivery"),
			strings.Contains(out, "/fcm/send/"))
	}
}

// A failing profile read, list, record or delete is logged; nothing is sent where it cannot be.
func TestNotify_StoreFailures(t *testing.T) {
	boom := errors.New("boom")
	f := newFixture(t)
	f.svc.Profile = func(context.Context) (profile.Profile, error) { return profile.Profile{}, boom }
	f.notify(t, Note{Kind: KindNeedsYou, Title: "t"})
	if f.sender.count() != 0 || !strings.Contains(f.log.String(), "reading the profile") {
		t.Errorf("profile failure: %d sends, log %q", f.sender.count(), f.log.String())
	}
	f = newFixture(t)
	f.svc.Store = faultStore{SQL: f.db, listErr: boom}
	f.notify(t, Note{Kind: KindNeedsYou, Title: "t"})
	if f.sender.count() != 0 || !strings.Contains(f.log.String(), "listing the subscriptions") {
		t.Errorf("list failure: %d sends, log %q", f.sender.count(), f.log.String())
	}
	f = newFixture(t)
	f.svc.Store = faultStore{SQL: f.db, markErr: boom, staleErr: boom}
	f.sender.errs = map[string]error{row(1, t0).Endpoint: webpush.ErrGone}
	f.notify(t, Note{Kind: KindNeedsYou, Title: "t"})
	if out := f.log.String(); !strings.Contains(out, "recording a delivery") ||
		!strings.Contains(out, "forgetting a subscription") {
		t.Errorf("record and delete failures not logged: %q", out)
	}
}

// Title and body are cut to their limits, the cut marked; a tag's topic is at most 32 characters, the same for the
// same tag.
func TestNotify_Cuts(t *testing.T) {
	f := newFixture(t)
	f.notify(t, Note{Kind: KindNeedsYou, Title: strings.Repeat("ä", 130), Body: strings.Repeat("b", 310)})
	var p map[string]string
	if err := json.Unmarshal(f.sender.sent[0].msg.Payload, &p); err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(p["title"]) != maxTitle || !strings.HasSuffix(p["title"], "…") {
		t.Errorf("title %d runes", utf8.RuneCountInString(p["title"]))
	}
	if utf8.RuneCountInString(p["body"]) != maxBody || !strings.HasSuffix(p["body"], "…") {
		t.Errorf("body %d runes", utf8.RuneCountInString(p["body"]))
	}
	if cut("short", 10, "…") != "short" {
		t.Error("a short text was cut")
	}
	long := strings.Repeat("x", 500)
	if a, b := topicOf(long), topicOf(long); len(a) != topicLen || a != b || a == topicOf("other") {
		t.Errorf("topic %q, %q", a, b)
	}
}

// Wait waits for the sends under way and says whether they ended; Notify after it sends nothing.
func TestService_Wait(t *testing.T) {
	f := newFixture(t)
	f.sender.gate = make(chan struct{})
	f.svc.Notify(Note{Kind: KindNeedsYou, Title: "t"})
	if f.svc.Wait(20 * time.Millisecond) {
		t.Error("Wait returned true with a send held")
	}
	close(f.sender.gate)
	if !f.svc.Wait(waittest.HangGuard) {
		t.Fatal("Wait returned false after the sends ended")
	}
	before := f.sender.count()
	f.svc.Notify(Note{Kind: KindNeedsYou, Title: "t"})
	if !f.svc.Wait(waittest.HangGuard) || f.sender.count() != before {
		t.Errorf("Notify after Wait sent: %d → %d", before, f.sender.count())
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

// Subscribe stores under the server's key with the first 200 runes of the user agent; without a clock or a logger
// the defaults serve.
func TestService_Subscribe(t *testing.T) {
	db := openSQL(t)
	svc := &Service{Store: db, Sender: &fakeSender{key: serverKey}}
	sub := webpush.Subscription{Endpoint: "https://fcm.googleapis.com/fcm/send/x", P256dh: "p", Auth: "a"}
	if err := svc.Subscribe(t.Context(), sub, strings.Repeat("ü", 250)); err != nil {
		t.Fatal(err)
	}
	got, err := db.Get(t.Context(), sub.Endpoint)
	if err != nil || got.ID == "" || got.VAPIDKey != serverKey || utf8.RuneCountInString(got.UserAgent) != maxUserAgent ||
		got.CreatedAt.IsZero() || !got.CreatedAt.Equal(got.UpdatedAt) {
		t.Errorf("stored id %q key %q ua %d runes created %v, %v", got.ID, got.VAPIDKey,
			utf8.RuneCountInString(got.UserAgent), got.CreatedAt, err)
	}
	if svc.log() != slog.Default() {
		t.Error("no logger: not slog's default")
	}
}

// Test sends to one stored browser and tells taken, not stored (also gone or under another key: then forgotten) and
// refused apart.
func TestService_Test(t *testing.T) {
	f := newFixture(t)
	stale := row(3, t0)
	stale.VAPIDKey = "old"
	if err := f.db.Save(t.Context(), stale); err != nil {
		t.Fatal(err)
	}
	f.sender.errs = map[string]error{row(2, t0).Endpoint: webpush.ErrGone}
	ctx := t.Context()
	if err := f.svc.Test(ctx, row(1, t0).Endpoint); err != nil {
		t.Errorf("taken: %v", err)
	}
	if s := f.sender.sent[0]; s.endpoint != row(1, t0).Endpoint || s.msg.Topic != topicOf("test") {
		t.Errorf("sent to the wrong row or without the test topic")
	}
	if err := f.svc.Test(ctx, row(2, t0).Endpoint); !errors.Is(err, ErrNotFound) || f.stored(t, 2) {
		t.Errorf("gone: %v, stored %t", err, f.stored(t, 2))
	}
	if err := f.svc.Test(ctx, stale.Endpoint); !errors.Is(err, ErrNotFound) || f.stored(t, 3) {
		t.Errorf("stale key: %v, stored %t", err, f.stored(t, 3))
	}
	if err := f.svc.Test(ctx, "https://fcm.googleapis.com/fcm/send/none"); !errors.Is(err, ErrNotFound) {
		t.Errorf("not stored: %v", err)
	}
	f.sender.errs[row(1, t0).Endpoint] = errors.New("webpush: refused")
	if err := f.svc.Test(ctx, row(1, t0).Endpoint); !errors.Is(err, ErrRefused) || !f.stored(t, 1) {
		t.Errorf("refused: %v, stored %t", err, f.stored(t, 1))
	}
}
