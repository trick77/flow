package egress

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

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

// Answer is the owner's answer to a question.
type Answer string

// Answers: a rule that allows, an allowance for an hour kept in memory only, a rule that denies.
const (
	AnswerAlways Answer = "always"
	AnswerHour   Answer = "hour"
	AnswerBlock  Answer = "block"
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
	mu       sync.Mutex
	rules    []RuleRow
	mode     Mode
	temp     map[hostPort]time.Time
	asks     map[hostPort]*ask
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

// Load reads the rules and the mode; before it, the policy is no rules and mode off.
func (s *Service) Load(ctx context.Context) error {
	rules, err := s.Store.Rules(ctx)
	if err != nil {
		return err
	}
	mode, err := s.Store.Mode(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rules, s.mode = rules, mode
	s.resettleLocked()
	return nil
}

// Reload reads the rules again after a change made elsewhere (a project's delete took its rules).
func (s *Service) Reload(ctx context.Context) error {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	rules, err := s.Store.Rules(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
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
	for k, until := range s.temp {
		if !now.Before(until) {
			delete(s.temp, k)
			continue
		}
		p.Temporary = append(p.Temporary, Rule{Pattern: k.host, Port: k.port, Allow: true})
	}
	return p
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
		out = append(out, a.Ask)
	}
	slices.SortFunc(out, func(a, b Ask) int {
		if c := a.AskedAt.Compare(b.AskedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

// Hold asks the owner about host:port (or joins the open question for it) and waits up to wait, or until ctx ends,
// for the answer: the verdict then, Deny when none came. A policy changed since the caller decided is decided again
// first.
func (s *Service) Hold(ctx context.Context, host string, port int, o Origin, wait time.Duration) Verdict {
	k := hostPort{host, port}
	s.mu.Lock()
	if v := Decide(host, port, o, s.policyLocked()); v != AskOwner {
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

// announce names the question's project and session, then publishes it, unless it was settled meanwhile.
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
	s.publishLocked(apitypes.AppEvent{Kind: apitypes.AppEventKindEgressAsked, EgressAsk: askView(snap, desc)})
	s.mu.Unlock()
	s.log().Info("egress asked", "host", snap.Host, "port", snap.Port, "project", snap.ProjectID,
		"session", snap.SessionID)
	if s.Asked != nil {
		s.Asked(snap)
	}
}

func (s *Service) publishLocked(e apitypes.AppEvent) {
	if s.Publish != nil {
		s.Publish(e)
	}
}

func (s *Service) expire(a *ask) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.asks[hostPort{a.Host, a.Port}] == a {
		s.settleLocked(a, Deny, apitypes.EgressOutcomeExpired)
	}
}

// settleLocked closes the question: the connections waiting on it get v.
func (s *Service) settleLocked(a *ask, v Verdict, outcome apitypes.EgressOutcome) {
	delete(s.asks, hostPort{a.Host, a.Port})
	a.timer.Stop()
	a.verdict = v
	close(a.done)
	s.publishLocked(apitypes.AppEvent{Kind: apitypes.AppEventKindEgressSettled, EgressAskID: a.ID,
		EgressOutcome: outcome})
}

// resettleLocked settles every open question the policy now decides.
func (s *Service) resettleLocked() {
	if len(s.asks) == 0 {
		return
	}
	p := s.policyLocked()
	for _, a := range s.asks {
		v := Decide(a.Host, a.Port, Origin{ProjectID: a.ProjectID, SessionID: a.SessionID}, p)
		switch {
		case v == AskOwner:
		case v.Allowed():
			s.settleLocked(a, v, apitypes.EgressOutcomeAllowed)
		default:
			s.settleLocked(a, v, apitypes.EgressOutcomeBlocked)
		}
	}
}

// Answer answers the open question id. ErrNotFound when it is not open (answered, expired), ErrInvalid for an
// unknown answer. always and block store a rule for the host and port, the question's project its first asker (none
// when that project was deleted meanwhile); hour allows it for HourAllow in memory.
func (s *Service) Answer(ctx context.Context, id string, ans Answer) error {
	if ans != AnswerAlways && ans != AnswerHour && ans != AnswerBlock {
		return ErrInvalid{Field: "answer"}
	}
	s.mu.Lock()
	var a *ask
	for _, x := range s.asks {
		if x.ID == id {
			a = x
		}
	}
	s.mu.Unlock()
	if a == nil {
		return ErrNotFound
	}
	if ans == AnswerHour {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.temp == nil {
			s.temp = map[hostPort]time.Time{}
		}
		s.temp[hostPort{a.Host, RulePort(a.Port)}] = s.now().Add(HourAllow)
		s.log().Info("egress allowed for an hour", "host", a.Host, "port", a.Port)
		s.resettleLocked()
		return nil
	}
	r := RuleRow{Pattern: a.Host, Port: a.Port, Verdict: Allow, ProjectID: a.ProjectID, SessionID: a.SessionID,
		Asked: true}
	if ans == AnswerBlock {
		r.Verdict = Deny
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
		return s.store(ctx, r)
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
	out, err := s.store(ctx, r)
	if err == nil {
		s.Hosts.Want(out.Pattern)
	}
	return out, err
}

func (s *Service) store(ctx context.Context, r RuleRow) (RuleRow, error) {
	if r.CreatedAt.IsZero() {
		r.CreatedAt = s.now()
	}
	out, err := s.Store.PutRule(ctx, r)
	if err != nil {
		return RuleRow{}, err
	}
	s.log().Info("egress rule stored", "pattern", out.Pattern, "port", out.Port, "verdict", out.Verdict,
		"project", out.ProjectID)
	return out, s.Reload(ctx)
}

// SeedEnv stores each network of the retired BACKEND_EGRESS_DENY as an address rule marked from .env, once: a
// pattern a rule already names is left as it is. It returns how many it added.
func (s *Service) SeedEnv(ctx context.Context, nets []netip.Prefix) (int, error) {
	n := 0
	for _, p := range nets {
		pattern := p.Masked().String()
		if slices.ContainsFunc(s.RuleList(), func(r RuleRow) bool { return r.Pattern == pattern }) {
			continue
		}
		if _, err := s.Put(ctx, RuleRow{Pattern: pattern, Verdict: Deny, FromEnv: true}); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// Remove deletes rule id; ErrNotFound when there is none.
func (s *Service) Remove(ctx context.Context, id int64) error {
	if err := s.Store.DeleteRule(ctx, id); err != nil {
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
	if err := s.Store.SetMode(ctx, m); err != nil {
		return err
	}
	s.log().Info("egress mode set", "mode", m)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mode = m
	s.resettleLocked()
	return nil
}

// Close settles every open question as refused and stops their timers (shutdown, tests).
func (s *Service) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.asks {
		s.settleLocked(a, Deny, apitypes.EgressOutcomeExpired)
	}
}

func askView(a Ask, description string) *apitypes.EgressAsk {
	return &apitypes.EgressAsk{ID: a.ID, Host: a.Host, Port: a.Port, ProjectID: a.ProjectID,
		ProjectName: a.ProjectName, SessionID: a.SessionID, SessionTitle: a.SessionTitle, AskedAt: a.AskedAt,
		ExpiresAt: a.ExpiresAt, Description: description}
}
