package notify

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/profile"
	"github.com/trick77/flow/internal/store"
	"github.com/trick77/flow/internal/webpush"
)

// Kind is a kind of notification; each has its own switch in the owner's profile.
type Kind string

// The kinds of notification.
const (
	// KindNeedsYou: a session waits for an approval, an answer or a plan decision (Profile.NotifyNeedsYou).
	KindNeedsYou Kind = "needs_you"
	// KindTurnDone: a session's turn ended (Profile.NotifyTurnDone).
	KindTurnDone Kind = "turn_done"
	// KindTurnFailed: a session's turn failed (Profile.NotifyTurnFailed).
	KindTurnFailed Kind = "turn_failed"
	// KindSystem: the sandbox or a repository's setup failed, or GitHub was lost (Profile.NotifySystem).
	KindSystem Kind = "system"
)

// MaxSubscriptions is how many browsers are remembered; a new one beyond it pushes out the one renewed longest ago.
const MaxSubscriptions = 10

const (
	maxTitle     = 120 // runes of a note's title
	maxBody      = 300 // runes of a note's body
	maxUserAgent = 200 // runes of a stored User-Agent
	// notifyTimeout bounds one Notify from the profile read to the last delivery.
	notifyTimeout = 30 * time.Second
	// sendTimeout bounds one delivery to one browser.
	sendTimeout = 20 * time.Second
	// messageTTL is how long a push service keeps a message for a browser that is offline: older news is no news.
	messageTTL = 4 * time.Hour
	// maxQueue is how many notes wait for the worker at most.
	maxQueue = 64
	// topicLen is the longest topic a push service takes (RFC 8030: 32 characters of base64url).
	topicLen = 32
)

var (
	// ErrNotFound is the Store's answer for a missing subscription.
	ErrNotFound = errors.New("notify: subscription not found")
	// ErrRefused is Test's answer when the push service did not take the message.
	ErrRefused = errors.New("notify: the push service refused the message")
	// errStaleKey: the subscription was made under another server key; it was forgotten without a send.
	errStaleKey = errors.New("notify: subscribed under another server key")
)

// Store keeps the subscriptions.
type Store interface {
	// Save inserts a subscription or renews the one with its endpoint, and keeps only the MaxSubscriptions newest.
	Save(ctx context.Context, s Subscription) error
	// Delete forgets the subscription with this endpoint; no error when there is none.
	Delete(ctx context.Context, endpoint string) error
	// DeleteStale forgets s only while its endpoint and keys are still stored as they are in s: a subscription the
	// browser renewed meanwhile stays.
	DeleteStale(ctx context.Context, s Subscription) error
	// List is every subscription, newest first.
	List(ctx context.Context) ([]Subscription, error)
	// Get is the subscription with this endpoint, ErrNotFound for none.
	Get(ctx context.Context, endpoint string) (Subscription, error)
	// MarkSent records a delivery the push service accepted.
	MarkSent(ctx context.Context, endpoint string, at time.Time) error
}

// Sender delivers one message to one browser (webpush.Sender).
type Sender interface {
	PublicKey() string
	Send(ctx context.Context, sub webpush.Subscription, msg webpush.Message) error
}

// Note is one notification.
type Note struct {
	Kind Kind
	// Title is shown as the notification's title; cut to 120 runes.
	Title string
	// Body is cut to 300 runes.
	Body string
	// URL is a path inside Flow, opened when the notification is clicked.
	URL string
	// Tag: a newer note with the same tag replaces the older one on the device.
	Tag string
	// Urgent asks the push service to deliver at once (webpush.UrgencyHigh).
	Urgent bool
	// Still makes a note that waits for the owner deferrable: suppressed while a Flow tab is in front, it is kept
	// (the newest per Tag) and delivered once nobody is present if Still then reports true, forgotten if false.
	// nil: a suppressed note is dropped.
	Still func(ctx context.Context) bool
}

// Service sends notes to the owner's browsers.
type Service struct {
	Store Store
	// Sender delivers; nil: push is off.
	Sender Sender
	// Profile reads the owner's switches.
	Profile func(ctx context.Context) (profile.Profile, error)
	// Presence says whether a Flow tab is in front; required.
	Presence *Presence
	// Log takes the records about deliveries; nil is slog's default.
	Log *slog.Logger
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	mu sync.Mutex
	// waiting: Wait began, no Notify queues any more (guarded by mu, as sends.Go is).
	waiting bool
	// queue holds the notes not delivered yet, oldest first; working: the worker runs (both guarded by mu). One
	// worker delivers them in the order Notify took them: two notes of one tag reach the push service in that order,
	// so a device keeps the newer.
	queue   []Note
	working bool
	sends   sync.WaitGroup
	// RecheckEvery is how often the kept notes are looked at while a tab is present (0: DefaultRecheck).
	RecheckEvery time.Duration
	// kept holds the deferrable notes presence suppressed, one per Tag, oldest first, at most maxKept; recheck is
	// the one timer that looks at them again (nil: none armed); recheckDue tells the worker to look now (all guarded
	// by mu). Presence is only ever asked without mu held, and Presence calls PresenceEnded after releasing its
	// own lock: the two locks are never held together.
	kept       []Note
	recheck    *time.Timer
	recheckDue bool
}

// DefaultRecheck is how often the kept notes are looked at while a Flow tab is present.
const DefaultRecheck = 15 * time.Second

// maxKept bounds the deferred notes: one per Tag, the oldest dropped.
const maxKept = 32

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// Available reports whether push is on.
func (s *Service) Available() bool { return s.Sender != nil }

// PublicKey is the server key a browser subscribes with; "" when push is off.
func (s *Service) PublicKey() string {
	if !s.Available() {
		return ""
	}
	return s.Sender.PublicKey()
}

// Subscribe remembers a browser's subscription (validated by the caller) under the server's current key, or renews
// it. Push must be on.
func (s *Service) Subscribe(ctx context.Context, sub webpush.Subscription, userAgent string) error {
	now := s.now()
	return s.Store.Save(ctx, Subscription{ID: store.NewID(), Endpoint: sub.Endpoint, P256dh: sub.P256dh,
		Auth: sub.Auth, VAPIDKey: s.Sender.PublicKey(), UserAgent: cut(userAgent, maxUserAgent, ""),
		CreatedAt: now, UpdatedAt: now})
}

// Notify queues note for every remembered browser and returns at once; one worker delivers the queue in order.
// With maxQueue notes waiting the oldest waiting one is dropped. Nothing is sent when push is off, the owner
// switched note.Kind off, a Flow tab is in front (it shows the news itself), or Wait began.
func (s *Service) Notify(note Note) {
	if !s.Available() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting {
		return
	}
	if len(s.queue) >= maxQueue {
		s.log().Warn("too many notes waiting, the oldest dropped", "kind", s.queue[0].Kind, "tag", s.queue[0].Tag)
		s.queue = s.queue[1:]
	}
	s.queue = append(s.queue, note)
	s.startLocked()
}

// startLocked starts the worker unless it runs. Called with mu held.
func (s *Service) startLocked() {
	if !s.working {
		s.working = true
		s.sends.Go(s.work)
	}
}

// work delivers the queued notes one after the other, and looks at the kept ones when that is due, until there is
// nothing left to do.
func (s *Service) work() {
	for {
		s.mu.Lock()
		if s.recheckDue {
			s.recheckDue = false
			s.mu.Unlock()
			s.recheckKept()
			continue
		}
		if len(s.queue) == 0 {
			s.working = false
			s.mu.Unlock()
			return
		}
		note := s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()
		// Not the caller's context: a request that ended must not cut the delivery off.
		ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
		s.notify(ctx, note)
		cancel()
	}
}

// Go runs f in the background, tracked as the sends are: Wait waits for it, and once Wait began (or with push off)
// f does not run. For a hook that must not read the database under its caller's lock before it calls Notify.
func (s *Service) Go(f func()) {
	if !s.Available() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting {
		return
	}
	s.sends.Go(f)
}

// PresenceEnded has the kept notes looked at now: the last Flow tab said it is no longer in front.
func (s *Service) PresenceEnded() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.recheck != nil {
		s.recheck.Stop()
		s.recheck = nil
	}
	if s.waiting || len(s.kept) == 0 {
		return
	}
	s.recheckDue = true
	s.startLocked()
}

// recheckKept looks at the kept notes: while a tab is present they wait on, unless Wait began; else each whose Still
// holds is delivered, the rest forgotten.
func (s *Service) recheckKept() {
	present := s.Presence.Active()
	s.mu.Lock()
	if present && !s.waiting {
		s.armRecheckLocked()
		s.mu.Unlock()
		return
	}
	kept := s.kept
	s.kept = nil
	s.mu.Unlock()
	for _, note := range kept {
		ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
		if note.Still(ctx) {
			s.notify(ctx, note)
		}
		cancel()
	}
}

// armRecheckLocked arms the re-check timer while notes are kept and none is armed. Called with mu held.
func (s *Service) armRecheckLocked() {
	if s.recheck != nil || s.waiting || len(s.kept) == 0 {
		return
	}
	s.recheck = time.AfterFunc(cmp.Or(s.RecheckEvery, DefaultRecheck), s.PresenceEnded)
}

// suppressed handles a note while a tab is present: it replaces a kept note of its tag, and is kept itself when
// deferrable. false: a deferrable one once Wait began, to be sent now, since nothing remembers it after the stop.
func (s *Service) suppressed(note Note) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetKeptLocked(note.Tag)
	if note.Still == nil || s.waiting {
		return note.Still == nil
	}
	s.kept = append(s.kept, note)
	if len(s.kept) > maxKept {
		s.kept = s.kept[1:]
	}
	s.armRecheckLocked()
	return true
}

// forgetKeptLocked drops the kept note of a tag: a newer one replaces it. Called with mu held.
func (s *Service) forgetKeptLocked(tag string) {
	s.kept = slices.DeleteFunc(s.kept, func(n Note) bool { return n.Tag == tag })
}

func (s *Service) notify(ctx context.Context, note Note) {
	p, err := s.Profile(ctx)
	if err != nil {
		s.log().Warn("reading the profile", logging.Err(err))
		return
	}
	if !wanted(p, note.Kind) {
		return
	}
	if s.Presence.Active() && s.suppressed(note) {
		return
	}
	s.mu.Lock()
	s.forgetKeptLocked(note.Tag)
	s.mu.Unlock()
	subs, err := s.Store.List(ctx)
	if err != nil {
		s.log().Warn("listing the subscriptions", logging.Err(err))
		return
	}
	s.deliver(ctx, subs, note)
}

// wanted reports whether the owner's switch for k is on; an unknown kind is never sent.
func wanted(p profile.Profile, k Kind) bool {
	switch k {
	case KindNeedsYou:
		return p.NotifyNeedsYou
	case KindTurnDone:
		return p.NotifyTurnDone
	case KindTurnFailed:
		return p.NotifyTurnFailed
	case KindSystem:
		return p.NotifySystem
	}
	return false
}

// Wait waits up to d for the worker to deliver the notes queued and under way, at shutdown before the database
// closes (and for the tracked hooks, Go). Notify queues nothing from now on; the kept notes go out with them, tab in
// front or not, each while its Still holds. false when d ran out first.
func (s *Service) Wait(d time.Duration) bool {
	s.mu.Lock()
	s.waiting = true
	if s.recheck != nil {
		s.recheck.Stop()
		s.recheck = nil
	}
	if len(s.kept) > 0 {
		s.recheckDue = true
		s.startLocked()
	}
	s.mu.Unlock()
	ch := make(chan struct{})
	go func() { s.sends.Wait(); close(ch) }()
	select {
	case <-ch:
		return true
	case <-time.After(d):
		return false
	}
}

// Test sends a test notification to the browser with this endpoint and waits for the push service's answer.
// ErrNotFound: no such subscription (also when the push service said it is gone, or it was made under another
// server key: both are forgotten). ErrRefused: the push service did not take it. Push must be on.
func (s *Service) Test(ctx context.Context, endpoint string) error {
	sub, err := s.Store.Get(ctx, endpoint)
	if err != nil {
		return err
	}
	err = s.deliver(ctx, []Subscription{sub}, Note{Title: "Flow", Body: "Notifications work on this device.",
		URL: "/", Tag: "test"})[0]
	switch {
	case err == nil:
		return nil
	case errors.Is(err, webpush.ErrGone), errors.Is(err, errStaleKey):
		return ErrNotFound
	}
	return fmt.Errorf("%w: %w", ErrRefused, err)
}

// payload is what the service worker shows (ui/public/sw.js).
type payload struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	URL   string `json:"url"`
	Tag   string `json:"tag,omitempty"`
}

// deliver sends note to each of subs at once, each in its own goroutine with its own timeout, and returns their
// outcomes in the order of subs. No switch or presence check: the caller decided.
func (s *Service) deliver(ctx context.Context, subs []Subscription, note Note) []error {
	// Strings only: Marshal cannot fail.
	body, _ := json.Marshal(payload{Title: cut(note.Title, maxTitle, "…"), Body: cut(note.Body, maxBody, "…"),
		URL: note.URL, Tag: note.Tag})
	msg := webpush.Message{Payload: body, TTL: messageTTL, Urgency: webpush.UrgencyNormal, Topic: topicOf(note.Tag)}
	if note.Urgent {
		msg.Urgency = webpush.UrgencyHigh
	}
	errs := make([]error, len(subs))
	var wg sync.WaitGroup
	for i, sub := range subs {
		wg.Go(func() { errs[i] = s.send(ctx, sub, msg) })
	}
	wg.Wait()
	return errs
}

// send delivers msg to one browser. A subscription under another server key, or one the push service calls gone,
// is forgotten; a delivery taken is recorded.
func (s *Service) send(ctx context.Context, sub Subscription, msg webpush.Message) error {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if sub.VAPIDKey != s.Sender.PublicKey() {
		s.forget(ctx, sub)
		return errStaleKey
	}
	err := s.Sender.Send(ctx, webpush.Subscription{Endpoint: sub.Endpoint, P256dh: sub.P256dh, Auth: sub.Auth}, msg)
	switch {
	case err == nil:
		if err := s.Store.MarkSent(ctx, sub.Endpoint, s.now()); err != nil {
			s.log().Warn("recording a delivery", logging.Err(err))
		}
	case errors.Is(err, webpush.ErrGone):
		s.forget(ctx, sub)
	default:
		// webpush's errors name the push service's host, never the endpoint's path; nothing is added that does.
		s.log().Warn("push delivery", logging.Err(err))
	}
	return err
}

// forget deletes a subscription that is of no use any more, unless the browser renewed it meanwhile.
func (s *Service) forget(ctx context.Context, sub Subscription) {
	if err := s.Store.DeleteStale(ctx, sub); err != nil {
		s.log().Warn("forgetting a subscription", logging.Err(err))
	}
}

// topicOf is the push topic of a tag, so a push service holding an undelivered note of the same tag keeps only the
// newer: the first topicLen characters of the tag's hex sha256 (a topic takes only a few characters, a tag any).
// "" for no tag.
func topicOf(tag string) string {
	if tag == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(tag))
	return hex.EncodeToString(sum[:])[:topicLen]
}

// cut keeps the first n runes of v; a longer v ends in mark, within the n.
func cut(v string, n int, mark string) string {
	r := []rune(v)
	if len(r) <= n {
		return v
	}
	return string(r[:n-utf8.RuneCountInString(mark)]) + mark
}
