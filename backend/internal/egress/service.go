package egress

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/store"
)

// The times of a question. A connection on the explicit path waits about as long as its slowest common client keeps
// a CONNECT open (gh, Go 60 s, Chromium and apt 30 s); one the sandbox intercepted waits in its TLS handshake, which
// Node and docker pull give up after 10 s (measured). The question outlives both: the answer counts for the next try.
const (
	HoldExplicit    = 25 * time.Second
	HoldIntercepted = 8 * time.Second
	AskOpen         = 10 * time.Minute
	HourAllow       = time.Hour
)

// The waits between the tries to read the rules back after a failed Reload: doubled from the first up to the max.
const (
	reloadRetry    = time.Second
	reloadRetryMax = 30 * time.Second
)

// Answer is the owner's answer to a question.
type Answer string

// Answers: a rule that allows, an allowance for an hour (AllowHour), a rule that denies, a rule that allows
// the question's suggested pattern (a *.domain pattern or a label glob).
const (
	AnswerAlways  Answer = "always"
	AnswerHour    Answer = "hour"
	AnswerBlock   Answer = "block"
	AnswerPattern Answer = "pattern"
)

// Ask is an open question: a host no rule names, asked from a session (project and session set) or from the sandbox
// (both empty).
type Ask struct {
	ID                        string
	Host                      string
	Port                      int
	ProjectID, SessionID      string
	ProjectName, SessionTitle string
	AskedAt, ExpiresAt        time.Time
	// Pattern is what to offer to allow instead of the host (AnswerPattern), read anew from the rules and open
	// questions each time the question is read: for a generated name the *.domain pattern its siblings share
	// (Group), while no rule names it for the port; else the label glob (SuggestGlob), set while an allowing rule
	// for the port or another open question shares it.
	Pattern string
}

// ErrInvalid is a request the service refuses; Field names what is wrong.
type ErrInvalid struct{ Field, Why string }

func (e ErrInvalid) Error() string {
	if e.Why != "" {
		return "egress: invalid " + e.Field + ": " + e.Why
	}
	return "egress: invalid " + e.Field
}

// ParseNet reads an address rule's pattern: an IPv4 address or network, as its network (a.b.c.d/n, host bits
// cleared). ok false and no error: not an address, a host pattern then. An IPv6 address or network is an error: the
// proxy dials IPv4 only.
func ParseNet(s string) (p netip.Prefix, ok bool, err error) {
	if strings.Contains(s, ":") {
		if _, e := netip.ParsePrefix(s); e == nil {
			return p, false, ErrInvalid{Field: "pattern", Why: ipv6Why}
		}
		if _, e := netip.ParseAddr(s); e == nil {
			return p, false, ErrInvalid{Field: "pattern", Why: ipv6Why}
		}
		return p, false, nil
	}
	if a, e := netip.ParseAddr(s); e == nil {
		return netip.PrefixFrom(a, 32), true, nil
	}
	if !strings.Contains(s, "/") {
		return p, false, nil
	}
	pp, e := netip.ParsePrefix(s)
	if e != nil || !pp.Addr().Is4() {
		return p, false, ErrInvalid{Field: "pattern", Why: "not an IPv4 network such as 203.0.113.0/24"}
	}
	return pp.Masked(), true, nil
}

const ipv6Why = "Flow's proxy dials IPv4 only"

// Refuses reports whether an address rule covers a. Safe for concurrent use: the proxy asks per dialed address.
func (s *Service) Refuses(a netip.Addr) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	a = a.Unmap()
	for _, r := range s.rules {
		if r.Kind != KindNet {
			continue
		}
		if p, err := netip.ParsePrefix(r.Pattern); err == nil && p.Contains(a) {
			return true
		}
	}
	return false
}

type hostPort struct {
	host string
	port int
}

type ask struct {
	Ask
	done    chan struct{}
	verdict Verdict
	timer   *time.Timer
	// noted: its push note went out (or is on its way out); one note per suggested pattern and port, the state
	// dies with the question.
	noted bool
	// noteNext: its answer stores no pattern (always, hour, block): its close hands the push note to the next
	// oldest sibling. A close by expiry, a rule or the mode only passes the mark on.
	noteNext bool
}

// Service holds the sandbox's rules, mode and open questions: the proxy's policy (read per connection from memory)
// and its asker. Every change goes to the store first, then the memory is read back from it, then the open questions
// it decides are settled.
type Service struct {
	Store RuleStore
	// Names reads a project's name and a session's title for a question (empty where unknown); nil: none.
	Names func(ctx context.Context, projectID, sessionID string) (project, session string)
	// Asked is told about each new question (the push notification); nil: nobody. Called without the lock.
	Asked func(Ask)
	// Publish sends egress.asked and egress.settled; it must not block. nil: none.
	Publish func(apitypes.AppEvent)
	// Changed is told when a question opens or closes and after the rules or the mode changed (API.Changed); it may
	// be called with the lock held, so it must not block nor call back. nil: none.
	Changed func()
	Log     *slog.Logger
	// Now is the clock (tests); nil: time.Now. Open is how long a question stays open (0: AskOpen).
	Now  func() time.Time
	Open time.Duration
	// Hosts describes the hosts asked about and given a rule; nil: no descriptions.
	Hosts *Describer
	// Forget is handed, after a reload found host rules gone (a removal, a project's delete), the hosts and ports
	// they decided that no rule left nor the built-in list decides, and when: the target log drops their verdicts
	// up to then. nil: kept. Called without the lock.
	Forget func(ctx context.Context, match func(host string, port int) bool, at time.Time)

	// reloadMu orders the reloads: an older read swapped in after a newer one would take the newer one's rules for
	// gone.
	reloadMu sync.Mutex
	writeMu  sync.Mutex
	mu       sync.Mutex
	rules    []RuleRow
	mode     Mode
	// temp is the stored allowances by host and rule port (RulePort), the ended ones included until pruned.
	temp map[hostPort]Allowance
	asks map[hostPort]*ask
	// stopRetry ends the running tries to read the rules back (retryLocked); nil: none run.
	stopRetry context.CancelFunc
	retries   sync.WaitGroup
	closed    bool
}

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

// Load reads the rules, the hour allowances (the long ended ones pruned) and the mode; before it, the policy is no
// rules and mode off.
func (s *Service) Load(ctx context.Context) error {
	rules, err := s.Store.Rules(ctx)
	if err != nil {
		return err
	}
	mode, err := s.Store.Mode(ctx)
	if err != nil {
		return err
	}
	if err := s.Store.PruneAllowances(ctx, s.allowanceCut()); err != nil {
		return err
	}
	allowances, err := s.Store.Allowances(ctx)
	if err != nil {
		return err
	}
	temp := make(map[hostPort]Allowance, len(allowances))
	for _, a := range allowances {
		temp[hostPort{a.Host, a.Port}] = a
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rules, s.mode, s.temp = rules, mode, temp
	s.resettleLocked()
	return nil
}

// Reload reads the rules again after a change, also one made elsewhere (a project's delete took its rules). The change
// is stored already: the caller's cancellation does not stop the read, and a failed one is tried again in the
// background until one succeeds or Close.
func (s *Service) Reload(ctx context.Context) error {
	return s.reload(context.WithoutCancel(ctx))
}

// retryLocked starts the tries to read the rules back, unless they run already or the service is closed.
func (s *Service) retryLocked() {
	if s.closed || s.stopRetry != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.stopRetry = cancel
	s.retries.Go(func() {
		for wait := reloadRetry; ; wait = min(2*wait, reloadRetryMax) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			err := s.reload(ctx)
			if err == nil || ctx.Err() != nil {
				return
			}
			s.log().Warn("egress rules still not read back, the last ones read decide", logging.Err(err))
		}
	})
}

// reload is one read of the rules. Under reloadMu a failure starts the retry and a success ends it, so a failure after
// a success never counts on a retry that is about to end.
func (s *Service) reload(ctx context.Context) error {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	if err := ctx.Err(); err != nil {
		// A retry ended while it waited for the lock: what ended it read the rules, or the service is closed.
		return err
	}
	rules, err := s.Store.Rules(ctx)
	s.mu.Lock()
	if err != nil {
		s.retryLocked()
		s.mu.Unlock()
		return err
	}
	if s.stopRetry != nil {
		s.stopRetry()
		s.stopRetry = nil
	}
	var gone, left Rules
	for _, old := range s.rules {
		if old.Kind != KindNet && !slices.ContainsFunc(rules, func(r RuleRow) bool { return r.ID == old.ID }) {
			gone = append(gone, old.Rule())
		}
	}
	for _, r := range rules {
		if r.Kind != KindNet {
			left = append(left, r.Rule())
		}
	}
	s.rules = rules
	s.resettleLocked()
	at := s.now()
	s.mu.Unlock()
	if len(gone) > 0 && s.Forget != nil {
		// Not the caller's context: a request gone away must not leave the log half forgotten.
		s.Forget(context.WithoutCancel(ctx), func(host string, port int) bool {
			return gone.match(host, port) && !left.match(host, port) && !Builtin.match(host, port)
		}, at)
	}
	// After the forget: a count of the log before it would stand.
	s.changed()
	return nil
}

// Policy is the decision's input now: rules, the hour's allowances not run out, the mode.
func (s *Service) Policy() Policy {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.policyLocked()
}

func (s *Service) policyLocked() Policy {
	p := Policy{Mode: s.mode}
	if p.Mode == "" {
		p.Mode = ModeOff
	}
	for _, r := range s.rules {
		if r.Kind != KindNet {
			p.Rules = append(p.Rules, r.Rule())
		}
	}
	now := s.now()
	for _, a := range s.temp {
		if a.Running(now) {
			p.Temporary = append(p.Temporary, Rule{Pattern: a.Host, Port: a.Port, Allow: true})
		}
	}
	return p
}

// Allowances is every kept allowance, running and ended, newest first.
func (s *Service) Allowances() []Allowance {
	s.mu.Lock()
	out := slices.Collect(maps.Values(s.temp))
	s.mu.Unlock()
	slices.SortFunc(out, func(a, b Allowance) int {
		return cmp.Or(b.Since.Compare(a.Since), cmp.Compare(a.Host, b.Host), cmp.Compare(a.Port, b.Port))
	})
	return out
}

// allowedUntil is the end of host:port's kept allowance, past or to come; zero for none.
func (s *Service) allowedUntil(host string, port int) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.temp[hostPort{host, RulePort(port)}].Until
}

// AllowHour allows a single host on port (0: 443 and 80) for HourAllow from now, one already running begins anew, and
// settles its open questions. ErrInvalid for a pattern, an address or a bad host or port, and for a host a deny rule
// covers: every deny wins (Decide), the allowance would never hold.
func (s *Service) AllowHour(ctx context.Context, host string, port int) (Allowance, error) {
	host = NormalizeHost(strings.TrimSpace(host))
	switch {
	case strings.Contains(host, "*") || !ValidPattern(host):
		return Allowance{}, ErrInvalid{Field: "host"}
	case port < 0 || port > 65535:
		return Allowance{}, ErrInvalid{Field: "port"}
	}
	port = RulePort(port)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if c, ok := denying(s.RuleList(), host, port); ok {
		return Allowance{}, ErrInvalid{Field: "host",
			Why: fmt.Sprintf("the deny rule %s blocks this host", ruleName(c.Pattern, c.Port))}
	}
	a, err := s.allowHour(ctx, host, port)
	if err == nil {
		s.Hosts.Want(host)
	}
	return a, err
}

// allowHour stores the allowance and settles the questions it decides; writeMu held. Milliseconds, as stored: a
// restart must not move the end.
func (s *Service) allowHour(ctx context.Context, host string, port int) (Allowance, error) {
	now := s.now().UTC().Truncate(time.Millisecond)
	a := Allowance{Host: host, Port: port, Since: now, Until: now.Add(HourAllow)}
	if err := s.Store.PutAllowance(ctx, a); err != nil {
		return Allowance{}, err
	}
	s.log().Info("egress allowed for an hour", "host", host, "port", port)
	s.mu.Lock()
	if s.temp == nil {
		s.temp = map[hostPort]Allowance{}
	}
	s.temp[hostPort{host, port}] = a
	s.resettleLocked()
	s.mu.Unlock()
	s.changed()
	return a, nil
}

// EndAllowance ends the running allowance id (Allowance.ID) now; ErrNotFound for an unknown or ended one.
func (s *Service) EndAllowance(ctx context.Context, id string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	now := s.now()
	all := s.Allowances()
	i := slices.IndexFunc(all, func(a Allowance) bool { return a.ID() == id && a.Running(now) })
	if i < 0 {
		return ErrNotFound
	}
	a := all[i]
	a.Until = now.UTC().Truncate(time.Millisecond)
	if err := s.Store.EndAllowance(ctx, a.Host, a.Port, a.Until); err != nil {
		return err
	}
	s.log().Info("egress allowance ended", "host", a.Host, "port", a.Port)
	s.mu.Lock()
	s.temp[hostPort{a.Host, a.Port}] = a
	s.mu.Unlock()
	s.changed()
	return nil
}

// allowanceCut is the end before which an allowance is pruned: every connection it covered has left the Recent list.
func (s *Service) allowanceCut() time.Time {
	return s.now().Add(-RecentDays * 24 * time.Hour)
}

// pruneAllowances removes the allowances ended before allowanceCut; without one the store is not asked.
func (s *Service) pruneAllowances(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	cut := s.allowanceCut()
	old := func(a Allowance) bool { return a.Until.Before(cut) }
	if !slices.ContainsFunc(s.Allowances(), old) {
		return nil
	}
	if err := s.Store.PruneAllowances(ctx, cut); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.DeleteFunc(s.temp, func(_ hostPort, a Allowance) bool { return old(a) })
	return nil
}

// Mode is the mode in memory.
func (s *Service) Mode() Mode {
	return s.Policy().Mode
}

// RuleList is the rules in memory, newest first.
func (s *Service) RuleList() []RuleRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.rules)
}

// Asks are the open questions, oldest first.
func (s *Service) Asks() []Ask {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Ask, 0, len(s.asks))
	for _, a := range s.asks {
		q := a.Ask
		q.Pattern = s.suggestLocked(a)
		out = append(out, q)
	}
	slices.SortFunc(out, func(a, b Ask) int {
		if c := a.AskedAt.Compare(b.AskedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

// suggestLocked is what to offer to allow instead of a's host: for a generated name the *.domain pattern its
// siblings share (Group), while no rule names it for the port — offered on its first question, no sibling needed
// (a lens run resolved 180, then 265 hash names under one domain, a question each); else the label glob of
// SuggestGlob, when no rule names that glob yet and an allowing host rule for the same port or another open
// question shares it. Empty otherwise.
func (s *Service) suggestLocked(a *ask) string {
	if g := Group(a.Host); g != "" {
		port := RulePort(a.Port)
		for _, r := range s.rules {
			if r.Kind == KindHost && r.Pattern == g && r.Port == port {
				return ""
			}
		}
		return g
	}
	g := SuggestGlob(a.Host)
	if g == "" {
		return ""
	}
	port := RulePort(a.Port)
	sibling := false
	for _, r := range s.rules {
		if r.Kind != KindHost || r.Port != port {
			continue
		}
		if r.Pattern == g {
			return ""
		}
		sibling = sibling || r.Verdict == Allow && SuggestGlob(r.Pattern) == g
	}
	for _, o := range s.asks {
		sibling = sibling || o != a && RulePort(o.Port) == port && SuggestGlob(o.Host) == g
	}
	if !sibling {
		return ""
	}
	return g
}

// notePattern is the pattern push notes group by, read from the host alone: Group, else SuggestGlob. Unlike
// suggestLocked it does not turn empty once a rule names the pattern: what groups a note must not flip.
func notePattern(host string) string {
	if g := Group(host); g != "" {
		return g
	}
	return SuggestGlob(host)
}

// noteWantedLocked reports whether a's push note goes out: when no sibling of the same pattern and port
// (notePattern) holds the mark yet. The decision and the mark happen in one lock hold, so two questions
// inserted before either of their announcements ran still give exactly one note. A question with no pattern
// at all gets a note of its own.
func (s *Service) noteWantedLocked(a *ask) bool {
	p := notePattern(a.Host)
	if p == "" {
		return true
	}
	for _, o := range s.asks {
		if o != a && o.noted && RulePort(o.Port) == RulePort(a.Port) && notePattern(o.Host) == p {
			return false
		}
	}
	return true
}

// Hold asks the owner about host:port (or joins the open question for it) and waits up to wait, or until ctx ends,
// for the answer: the verdict then, Deny when none came. A policy changed since the caller decided is decided again
// first.
func (s *Service) Hold(ctx context.Context, host string, port int, o Origin, wait time.Duration) Verdict {
	k := hostPort{host, port}
	s.mu.Lock()
	if v := Decide(host, port, s.policyLocked()); v != AskOwner {
		s.mu.Unlock()
		return v
	}
	a, open := s.asks[k]
	if !open {
		if s.asks == nil {
			s.asks = map[hostPort]*ask{}
		}
		now := s.now()
		d := s.Open
		if d <= 0 {
			d = AskOpen
		}
		a = &ask{Ask: Ask{ID: store.NewID(), Host: host, Port: port, ProjectID: o.ProjectID, SessionID: o.SessionID,
			AskedAt: now, ExpiresAt: now.Add(d)}, done: make(chan struct{})}
		s.asks[k] = a
		a.timer = time.AfterFunc(d, func() { s.expire(a) })
	}
	s.mu.Unlock()
	if !open {
		s.announce(ctx, a)
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-a.done:
		return a.verdict
	case <-t.C:
	case <-ctx.Done():
	}
	return Deny
}

// announce names the question's project and session, then publishes it and hands out its push note — one per
// suggested pattern and port while questions are open — unless it was settled meanwhile.
func (s *Service) announce(ctx context.Context, a *ask) {
	var project, session string
	if s.Names != nil && (a.ProjectID != "" || a.SessionID != "") {
		nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		project, session = s.Names(nctx, a.ProjectID, a.SessionID)
		cancel()
	}
	s.Hosts.Want(a.Host)
	desc := s.Hosts.Description(a.Host)
	s.mu.Lock()
	if s.asks[hostPort{a.Host, a.Port}] != a {
		s.mu.Unlock()
		return
	}
	a.ProjectName, a.SessionTitle = project, session
	snap := a.Ask
	snap.Pattern = s.suggestLocked(a)
	note := !a.noted && s.noteWantedLocked(a)
	a.noted = a.noted || note
	s.publishLocked(apitypes.AppEvent{Kind: apitypes.AppEventKindEgressAsked, EgressAsk: askView(snap, desc)})
	s.mu.Unlock()
	s.changed()
	s.log().Info("egress asked", "host", snap.Host, "port", snap.Port, "project", snap.ProjectID,
		"session", snap.SessionID)
	if note && s.Asked != nil {
		s.Asked(snap)
	}
}

func (s *Service) publishLocked(e apitypes.AppEvent) {
	if s.Publish != nil {
		s.Publish(e)
	}
}

func (s *Service) changed() {
	if s.Changed != nil {
		s.Changed()
	}
}

func (s *Service) expire(a *ask) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.asks[hostPort{a.Host, a.Port}] == a {
		s.settleLocked(a, Deny, apitypes.EgressOutcomeExpired)
		// The mark only, no push: a note for a question already gone only asks again about something decided.
		s.noteNextLocked(a)
	}
}

// settleLocked closes the question: the connections waiting on it get v. Its note mark is the caller's to pass on
// (noteNextLocked).
func (s *Service) settleLocked(a *ask, v Verdict, outcome apitypes.EgressOutcome) {
	delete(s.asks, hostPort{a.Host, a.Port})
	a.timer.Stop()
	a.verdict = v
	close(a.done)
	s.publishLocked(apitypes.AppEvent{Kind: apitypes.AppEventKindEgressSettled, EgressAskID: a.ID,
		EgressOutcome: outcome})
	s.changed()
}

// noteNextLocked is the question to note once a closed: when questions sharing its pattern and port (notePattern)
// stay open and none of them was noted, the oldest of them (AskedAt, then ID); it is marked noted at once, so the
// note after its own close goes to the next one only. nil when none is due.
func (s *Service) noteNextLocked(a *ask) *ask {
	p := notePattern(a.Host)
	if p == "" {
		return nil
	}
	port := RulePort(a.Port)
	var oldest *ask
	noted := false
	for _, o := range s.asks {
		if RulePort(o.Port) != port || notePattern(o.Host) != p {
			continue
		}
		noted = noted || o.noted
		if oldest == nil || o.AskedAt.Before(oldest.AskedAt) ||
			o.AskedAt.Equal(oldest.AskedAt) && o.ID < oldest.ID {
			oldest = o
		}
	}
	if noted || oldest == nil {
		return nil
	}
	oldest.noted = true
	return oldest
}

// deliverNote hands the owner the push note for a: without the lock (Asked's contract), and not at all when the
// question closed meanwhile — a note after its answer would ask again about something already decided.
func (s *Service) deliverNote(a *ask) {
	s.mu.Lock()
	if s.asks[hostPort{a.Host, a.Port}] != a {
		s.mu.Unlock()
		return
	}
	snap := a.Ask
	snap.Pattern = s.suggestLocked(a)
	s.mu.Unlock()
	if s.Asked != nil {
		s.Asked(snap)
	}
}

// resettleLocked settles every open question the policy now decides. Only then, so that none about to close takes
// it, a question sharing a closed one's pattern and port that stays open without a note gets the mark — and the push
// note with it when an answer that stored no pattern closed one of them (dispatched on a goroutine: Asked is called
// without the lock).
func (s *Service) resettleLocked() {
	if len(s.asks) == 0 {
		return
	}
	p := s.policyLocked()
	var answered, others []*ask
	for _, a := range s.asks {
		v := Decide(a.Host, a.Port, p)
		switch {
		case v == AskOwner:
			continue
		case v.Allowed():
			s.settleLocked(a, v, apitypes.EgressOutcomeAllowed)
		default:
			s.settleLocked(a, v, apitypes.EgressOutcomeBlocked)
		}
		if a.noteNext {
			answered = append(answered, a)
		} else {
			others = append(others, a)
		}
	}
	// The answered first: the mark passed on for another one would keep their push back.
	for _, a := range answered {
		if next := s.noteNextLocked(a); next != nil {
			go s.deliverNote(next)
		}
	}
	for _, a := range others {
		s.noteNextLocked(a)
	}
}

// Answer answers the open question id. ErrNotFound when it is not open (answered, expired), ErrInvalid for an
// unknown answer, or pattern for a question with no suggestion. always and block store a rule for the host and
// port, pattern an allowing rule for the suggested pattern, a *.domain pattern or a label glob (it replaces the
// rules it covers), the question's project its first asker (none when that project was deleted meanwhile); hour
// allows it for HourAllow (Allowance).
func (s *Service) Answer(ctx context.Context, id string, ans Answer) error {
	if ans != AnswerAlways && ans != AnswerHour && ans != AnswerBlock && ans != AnswerPattern {
		return ErrInvalid{Field: "answer"}
	}
	s.mu.Lock()
	var a *ask
	for _, x := range s.asks {
		if x.ID == id {
			a = x
		}
	}
	pattern := ""
	if a != nil {
		pattern = s.suggestLocked(a)
		if ans != AnswerPattern {
			a.noteNext = true // its close hands the next oldest sibling the note
		}
	}
	s.mu.Unlock()
	if a == nil {
		return ErrNotFound
	}
	if ans == AnswerPattern && pattern == "" {
		return ErrInvalid{Field: "answer", Why: "the question has no pattern to allow"}
	}
	if ans == AnswerHour {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
		if _, ok := denying(s.RuleList(), a.Host, a.Port); ok {
			// Blocked since the look above: that settled the question.
			return ErrNotFound
		}
		_, err := s.allowHour(ctx, a.Host, RulePort(a.Port))
		return err
	}
	r := RuleRow{Pattern: a.Host, Port: a.Port, Verdict: Allow, ProjectID: a.ProjectID, SessionID: a.SessionID,
		Asked: true}
	switch ans {
	case AnswerBlock:
		r.Verdict = Deny
	case AnswerPattern:
		r.Pattern = pattern
	}
	_, err := s.Put(ctx, r)
	if errors.Is(err, ErrNoProject) {
		r.ProjectID, r.SessionID = "", ""
		_, err = s.Put(ctx, r)
	}
	return err
}

// Put stores a rule (Store.PutRule) and settles the questions it decides. ErrInvalid for a bad pattern, port or
// verdict.
func (s *Service) Put(ctx context.Context, r RuleRow) (RuleRow, error) {
	r.Pattern = NormalizeHost(strings.TrimSpace(r.Pattern))
	if p, ok, err := ParseNet(r.Pattern); ok || err != nil {
		switch {
		case err != nil:
			return RuleRow{}, err
		case r.Verdict != Deny:
			return RuleRow{}, ErrInvalid{Field: "verdict", Why: "an address can only be blocked"}
		case r.Port != 0:
			return RuleRow{}, ErrInvalid{Field: "port", Why: "an address rule covers every port"}
		}
		r.Kind, r.Pattern = KindNet, p.String()
		return s.store(ctx, r, nil, denyByHand(r))
	}
	r.Kind = KindHost
	switch {
	case !ValidPattern(r.Pattern):
		return RuleRow{}, ErrInvalid{Field: "pattern"}
	case r.Port < 0 || r.Port > 65535:
		return RuleRow{}, ErrInvalid{Field: "port"}
	case r.Verdict != Allow && r.Verdict != Deny:
		return RuleRow{}, ErrInvalid{Field: "verdict"}
	}
	r.Port = RulePort(r.Port)
	// One write at a time: the rules a glob or *.domain replaces are picked and deleted without another write
	// changing them.
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	stored := s.storedRule(r)
	covered := s.covered(r)
	owned := withOwner(r, stored, covered)
	// A stored rule keeps its owner by coalesce (PutRule); one the decision over the covered rules clears goes
	// through the global put, as does a deny by hand. Nothing covered: no decision, the stored rule keeps its first
	// asker.
	clearOwner := denyByHand(r) || len(covered) > 0 && stored != nil && owned.ProjectID == "" &&
		(stored.ProjectID != "" || stored.SessionID != "")
	out, err := s.store(ctx, owned, covered, clearOwner)
	if errors.Is(err, ErrNoProject) && r.ProjectID == "" && owned.ProjectID != "" {
		// The inherited asker's project went meanwhile (its rules with it): stored without one.
		r.Asked = owned.Asked
		out, err = s.store(ctx, r, s.covered(r), false)
	}
	if err == nil {
		s.Hosts.Want(out.Pattern)
	}
	return out, err
}

// AllowGlobal stores an allow rule for a single host and port (0: 443 and 80) that belongs to no project or session,
// one already there for them included: a central MCP server's (internal/mcpservers), which every session reaches
// through the transparent way out, and which a project's delete must not take (cascade). A deny there is turned into
// the allow, as Put would, and logged. ErrInvalid for a glob, an address or a bad host or port, and for a host another
// deny rule covers (a glob such as *.corp.example): every deny wins over every allow (Decide), so the allow would be
// stored and never hold; the owner removes or narrows that deny first.
func (s *Service) AllowGlobal(ctx context.Context, host string, port int) (RuleRow, error) {
	r := RuleRow{Kind: KindHost, Pattern: NormalizeHost(strings.TrimSpace(host)), Port: port, Verdict: Allow}
	if _, ok, err := ParseNet(r.Pattern); ok || err != nil {
		return RuleRow{}, ErrInvalid{Field: "pattern", Why: "an address can only be blocked"}
	}
	switch {
	case strings.Contains(r.Pattern, "*") || !ValidPattern(r.Pattern):
		return RuleRow{}, ErrInvalid{Field: "pattern"}
	case r.Port < 0 || r.Port > 65535:
		return RuleRow{}, ErrInvalid{Field: "port"}
	}
	r.Port = RulePort(r.Port)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	rules := s.RuleList()
	if c, ok := coveringDeny(rules, r); ok {
		// Decide checks every deny before any allow: stored beside this one, the allow would never take effect.
		return RuleRow{}, ErrInvalid{Field: "pattern",
			Why: fmt.Sprintf("the deny rule %s blocks this host", ruleName(c.Pattern, c.Port))}
	}
	if slices.ContainsFunc(rules, func(c RuleRow) bool {
		return c.Kind == KindHost && c.Pattern == r.Pattern && c.Port == r.Port && c.Verdict == Deny
	}) {
		s.log().Info("egress deny rule turned into a global allow", "host", r.Pattern, "port", r.Port)
	}
	r.CreatedAt = s.now()
	out, err := s.Store.PutGlobalRule(ctx, r)
	if err != nil {
		return RuleRow{}, err
	}
	s.log().Info("egress rule stored", "pattern", out.Pattern, "port", out.Port, "verdict", out.Verdict,
		"project", out.ProjectID)
	s.Hosts.Want(out.Pattern)
	return out, s.Reload(ctx)
}

// coveringDeny is a stored host deny other than r's own pattern and port (which r replaces) that matches r's host on
// a port r allows, as Decide matches it.
func coveringDeny(rules []RuleRow, r RuleRow) (RuleRow, bool) {
	return denying(slices.DeleteFunc(slices.Clone(rules), func(c RuleRow) bool {
		return c.Pattern == r.Pattern && c.Port == r.Port
	}), r.Pattern, r.Port)
}

// denying is a stored host deny that matches host on port, a rule's port: 0 is 443 and 80, a deny of either counts.
func denying(rules []RuleRow, host string, port int) (RuleRow, bool) {
	ports := []int{port}
	if port == 0 {
		ports = []int{443, 80}
	}
	for _, c := range rules {
		if c.Kind != KindHost || c.Verdict != Deny {
			continue
		}
		for _, p := range ports {
			if c.Rule().matches(host, p) {
				return c, true
			}
		}
	}
	return RuleRow{}, false
}

// ruleName is a rule as the egress view shows it: the pattern, and its port unless it is 443 and 80 (0).
func ruleName(pattern string, port int) string {
	if port == 0 {
		return pattern
	}
	return pattern + ":" + strconv.Itoa(port)
}

// denyByHand is a deny as the owner puts it by hand, no answer to a question. It never belongs to a project: the
// project's delete would open the host again, in mode off without asking.
func denyByHand(r RuleRow) bool {
	return r.Verdict == Deny && r.ProjectID == "" && !r.Asked
}

// withOwner is r as it replaces covered. A deny by hand gets no project (denyByHand). A project's delete takes its rules (cascade): the pattern keeps a project
// only when every rule it replaces had that one (r's own, when it names one), or one project's delete would take
// rules another project or the owner by hand added. The stored rule of r's own pattern and port (stored) counts
// among them when the pattern covers rules: PutRule keeps its owner by coalesce, so a mismatch must clear it (the
// global put). Its session is the oldest counted rule's (newest first). Asked when r or any counted rule was.
func withOwner(r RuleRow, stored *RuleRow, covered []RuleRow) RuleRow {
	if len(covered) == 0 {
		// Nothing covered: the stored rule keeps its first asker (PutRule's coalesce).
		return r
	}
	all := covered
	if stored != nil {
		all = append(slices.Clone(covered), *stored)
		slices.SortStableFunc(all, func(a, b RuleRow) int { return b.CreatedAt.Compare(a.CreatedAt) })
	}
	project, session := all[len(all)-1].ProjectID, all[len(all)-1].SessionID
	if denyByHand(r) {
		project = ""
	}
	for _, c := range all {
		r.Asked = r.Asked || c.Asked
		if c.ProjectID != project {
			project = ""
		}
	}
	switch {
	case r.ProjectID == "":
		r.ProjectID, r.SessionID = project, session
	case r.ProjectID != project:
		r.ProjectID, r.SessionID = "", ""
	}
	if r.ProjectID == "" {
		r.SessionID = ""
	}
	return r
}

// covered is what a label glob or *.domain rule replaces: the stored single-host rules (no '*' in the pattern) with
// its verdict and port whose host it matches, newest first. Nothing for any other rule.
func (s *Service) covered(r RuleRow) []RuleRow {
	if !IsLabelGlob(r.Pattern) && !strings.HasPrefix(r.Pattern, "*.") {
		return nil
	}
	rule := r.Rule()
	var out []RuleRow
	for _, c := range s.RuleList() {
		if c.Kind == KindHost && c.Verdict == r.Verdict && c.Port == r.Port && c.Pattern != r.Pattern &&
			!strings.Contains(c.Pattern, "*") && rule.matches(c.Pattern, cmp.Or(c.Port, 443)) {
			out = append(out, c)
		}
	}
	return out
}

// storedRule is the rule of r's own pattern and port already stored (nil: none): the rule r replaces in place,
// counted in the owner decision like the rules it covers.
func (s *Service) storedRule(r RuleRow) *RuleRow {
	for _, c := range s.RuleList() {
		if c.Kind == KindHost && c.Pattern == r.Pattern && c.Port == r.Port {
			return &c
		}
	}
	return nil
}

// store puts r — the global put when clearOwner, the rule it replaces in place must lose the project PutRule
// keeps by coalesce — then removes the rules it replaces, then reloads once. A removal that fails is only logged:
// r is stored and decides their hosts already, the rule left over is redundant, not wrong. A deny ends the running
// allowances it covers in the same write, or its removal within the hour would revive them; writeMu held for a host
// rule.
func (s *Service) store(ctx context.Context, r RuleRow, replaces []RuleRow, clearOwner bool) (RuleRow, error) {
	if r.CreatedAt.IsZero() {
		r.CreatedAt = s.now()
	}
	ended := s.endedBy(r)
	var out RuleRow
	var err error
	if clearOwner {
		out, err = s.Store.PutGlobalRule(ctx, r, ended...)
	} else {
		out, err = s.Store.PutRule(ctx, r, ended...)
	}
	if err != nil {
		return RuleRow{}, err
	}
	s.log().Info("egress rule stored", "pattern", out.Pattern, "port", out.Port, "verdict", out.Verdict,
		"project", out.ProjectID)
	for _, c := range replaces {
		if err := s.Store.DeleteRule(ctx, c.ID); err != nil {
			if !errors.Is(err, ErrNotFound) {
				s.log().Warn("egress rule not replaced", "pattern", c.Pattern, "by", out.Pattern, logging.Err(err))
			}
			continue
		}
		s.log().Info("egress rule replaced", "pattern", c.Pattern, "by", out.Pattern)
	}
	err = s.Reload(ctx)
	// After the reload: ended before the deny is in memory, a connection in between would ask the owner.
	s.mu.Lock()
	for _, a := range ended {
		s.temp[hostPort{a.Host, a.Port}] = a
	}
	s.mu.Unlock()
	for _, a := range ended {
		s.log().Info("egress allowance ended", "host", a.Host, "port", a.Port, "by", out.Pattern)
	}
	return out, err
}

// endedBy is the running allowances a host deny r covers, as they end now; none for any other rule.
func (s *Service) endedBy(r RuleRow) []Allowance {
	now := s.now()
	var out []Allowance
	for _, a := range s.Allowances() {
		if _, ok := denying([]RuleRow{r}, a.Host, a.Port); ok && a.Running(now) {
			a.Until = now.UTC().Truncate(time.Millisecond)
			out = append(out, a)
		}
	}
	return out
}

// Remove deletes rule id; ErrNotFound when there is none.
func (s *Service) Remove(ctx context.Context, id int64) error {
	if err := s.Store.DeleteRule(ctx, id); err != nil {
		// The rules are read back all the same: one not found may still decide from memory, and a cancelled delete
		// may have gone through. A failed read is retried.
		if rerr := s.Reload(ctx); rerr != nil {
			s.log().Warn("egress rules not read back after a failed removal", "id", id, logging.Err(rerr))
		}
		return err
	}
	s.log().Info("egress rule removed", "id", id)
	return s.Reload(ctx)
}

// SetMode stores the mode and settles the questions it decides. ErrInvalid for an unknown mode.
func (s *Service) SetMode(ctx context.Context, m Mode) error {
	if !m.Valid() {
		return ErrInvalid{Field: "mode"}
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.Store.SetMode(ctx, m); err != nil {
		return err
	}
	s.log().Info("egress mode set", "mode", m)
	s.mu.Lock()
	s.mode = m
	s.resettleLocked()
	s.mu.Unlock()
	s.changed()
	return nil
}

// GroupStored groups the stored single-host allow rules of generated host names into their *.domain pattern
// (Put replaces the single rules it covers). Only what repeats: two or more single rules per pattern and port,
// or one beside an allow rule that already names the pattern (its covered rules are just replaced); a lone rule
// stays as it is — grouping must never widen a single host. Once ever: the mark is set before the attempt, so
// exactly one runs. A failed Put is left to the overview's merge, which keeps offering the group. Deny rules are
// never grouped.
func (s *Service) GroupStored(ctx context.Context) error {
	if _, ok, err := s.Store.GroupedAt(ctx); err != nil || ok {
		return err
	}
	if err := s.Store.SetGroupedAt(ctx, s.now()); err != nil {
		return err
	}
	type key struct {
		pattern string
		port    int
	}
	singles := map[key][]RuleRow{}
	var keys []key
	rules := s.RuleList()
	for _, r := range rules {
		if r.Kind != KindHost || r.Verdict != Allow || strings.Contains(r.Pattern, "*") {
			continue
		}
		g := Group(r.Pattern)
		if g == "" {
			continue
		}
		k := key{g, r.Port}
		if _, seen := singles[k]; !seen {
			keys = append(keys, k)
		}
		singles[k] = append(singles[k], r)
	}
	for _, k := range keys {
		if slices.ContainsFunc(rules, func(c RuleRow) bool {
			return c.Kind == KindHost && c.Pattern == k.pattern && c.Port == k.port && c.Verdict == Deny
		}) {
			// Put would turn that rule's verdict: the deny keeps the whole group out. An allow naming the pattern
			// is stored again below, so the single rules it covers go.
			continue
		}
		naming := slices.ContainsFunc(rules, func(c RuleRow) bool {
			return c.Kind == KindHost && c.Pattern == k.pattern && c.Port == k.port && c.Verdict == Allow
		})
		if len(singles[k]) < 2 && !naming {
			continue
		}
		if _, err := s.Put(ctx, RuleRow{Pattern: k.pattern, Port: k.port, Verdict: Allow}); err != nil {
			s.log().Warn("stored rules not grouped", "pattern", k.pattern, "port", k.port, logging.Err(err))
		}
	}
	return nil
}

// Close settles every open question as refused, stops their timers, and ends the tries to read the rules back and waits
// for them (shutdown, tests).
func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	if s.stopRetry != nil {
		s.stopRetry()
	}
	for _, a := range s.asks {
		s.settleLocked(a, Deny, apitypes.EgressOutcomeExpired)
	}
	s.mu.Unlock()
	s.retries.Wait()
}

func askView(a Ask, description string) *apitypes.EgressAsk {
	return &apitypes.EgressAsk{ID: a.ID, Host: a.Host, Port: a.Port, ProjectID: a.ProjectID,
		ProjectName: a.ProjectName, SessionID: a.SessionID, SessionTitle: a.SessionTitle, AskedAt: a.AskedAt,
		ExpiresAt: a.ExpiresAt, Description: description, Pattern: a.Pattern}
}
