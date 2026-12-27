package egress

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
)

// RecentDays is how far back the Recent list and a rule's last use look.
const RecentDays = 7

// maxRecent bounds the Recent list.
const maxRecent = 500

// API implements httpapi.Egress.
type API struct {
	Service *Service
	Watch   *Watch
	// Own is Flow's own addresses, shown read-only; nil: none.
	Own *Own
	// Pending is what the recorder holds but has not written yet (Recorder.Pending): today's counts and the Recent
	// list include it. nil: none.
	Pending func() []LogRow
	// Now is the clock (tests); nil: time.Now.
	Now func() time.Time
	// Publish sends egress.unseen; it must not block. nil: none.
	Publish func(apitypes.AppEvent)
	// Preview is the proxy's (Proxy.Preview): a preview host it lets through as Flow's own is never unapproved.
	// nil: none.
	Preview func(host string) bool

	nudgeOnce sync.Once
	nudge     chan struct{}
	// unseenMu orders the recounts: an older count published after a newer one would stand.
	unseenMu sync.Mutex
	unseen   int
	counted  bool
}

var _ httpapi.Egress = (*API)(nil)

func (a *API) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// fail maps the service's errors to the API's.
func fail(w http.ResponseWriter, err error) {
	var inv ErrInvalid
	switch {
	case errors.As(err, &inv):
		e := apitypes.Invalid(inv.Field)
		e.Detail = inv.Why
		err = e
	case errors.Is(err, ErrNoProject):
		err = apitypes.Invalid("projectId")
	case errors.Is(err, ErrNotFound):
		err = apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	httpapi.WriteError(w, err)
}

// GetEgress implements httpapi.Egress.
func (a *API) GetEgress(w http.ResponseWriter, r *http.Request) {
	o, err := a.Overview(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, o)
}

// CheckEgress implements httpapi.Egress.
func (a *API) CheckEgress(w http.ResponseWriter, r *http.Request) {
	if a.Watch != nil {
		// No answer kept: sandbox_unavailable, the last state still stands (GET /api/egress).
		if err := a.Watch.CheckNow(r.Context()); err != nil {
			httpapi.WriteError(w, apitypes.OrSandboxUnavailable(err))
			return
		}
	}
	a.GetEgress(w, r)
}

// Overview is the egress page's state: the mode, the rules counted, the built-in patterns, Flow's own addresses,
// today's connections and what waits for the owner's answer.
func (a *API) Overview(ctx context.Context) (apitypes.EgressOverview, error) {
	o := apitypes.EgressOverview{Mode: apitypes.EgressMode(a.Service.Mode()), State: apitypes.EgressStateOff,
		Builtin: make([]apitypes.EgressBuiltin, 0, len(Builtin)), Own: []apitypes.EgressOwnAddress{}}
	for _, own := range a.Own.List() {
		o.Own = append(o.Own, apitypes.EgressOwnAddress{Address: own.Addr.String(), Name: own.Name})
	}
	if a.Watch != nil {
		o.Enabled = a.Watch.On
		var at time.Time
		o.State, o.Reason, at = a.Watch.Status()
		if !at.IsZero() {
			o.CheckedAt = &at
		}
	}
	rules := a.Service.RuleList()
	for _, r := range rules {
		if r.Verdict == Allow {
			o.Allowed++
		} else {
			o.Blocked++
		}
	}
	o.Merge = merges(rules)
	hosts := a.Service.Hosts
	patterns := make([]string, 0, len(Builtin))
	for _, r := range Builtin {
		o.Builtin = append(o.Builtin, apitypes.EgressBuiltin{Pattern: r.Pattern, Why: r.Why,
			Description: hosts.Description(r.Pattern)})
		patterns = append(patterns, r.Pattern)
	}
	hosts.Want(patterns...)
	today := a.now().UTC().Format(time.DateOnly)
	rows, err := a.log(ctx, today)
	if err != nil {
		return o, err
	}
	for _, row := range rows {
		if row.Day != today {
			continue
		}
		o.Today.Connections += row.Count
		if row.Verdict == Deny {
			o.Today.Blocked += row.Count
		}
	}
	o.Today.Waiting = len(a.Service.Asks())
	return o, nil
}

// merges groups the single-host rules sharing a pattern, verdict and port; groups of two or more, in the order of
// their newest rule. The pattern is the *.domain of generated names for allowing rules only (a block stays per
// host), else the label glob. A pattern any rule for the port already names is not offered: storing it would turn
// that rule's verdict. Count is what the merge replaces (Service.covered): every single-host rule of the verdict
// and port the pattern matches, not only the group.
func merges(rules []RuleRow) []apitypes.EgressMerge {
	type key struct {
		pattern string
		port    int
		verdict Verdict
	}
	type named struct {
		pattern string
		port    int
	}
	have := map[named]bool{}
	for _, r := range rules {
		if r.Kind == KindHost {
			have[named{r.Pattern, r.Port}] = true
		}
	}
	var order []key
	count := map[key]int{}
	for _, r := range rules {
		if r.Kind != KindHost {
			continue
		}
		g := ""
		if r.Verdict == Allow {
			g = Group(r.Pattern)
		}
		if g == "" {
			g = SuggestGlob(r.Pattern)
		}
		k := key{g, r.Port, r.Verdict}
		if g == "" || have[named{g, r.Port}] {
			continue
		}
		if count[k] == 0 {
			order = append(order, k)
		}
		count[k]++
	}
	out := []apitypes.EgressMerge{}
	for _, k := range order {
		if count[k] < 2 {
			continue
		}
		glob := Rule{Pattern: k.pattern, Port: k.port}
		n := 0
		for _, r := range rules {
			if r.Kind == KindHost && r.Verdict == k.verdict && r.Port == k.port &&
				!strings.Contains(r.Pattern, "*") && glob.matches(r.Pattern, cmp.Or(r.Port, 443)) {
				n++
			}
		}
		out = append(out, apitypes.EgressMerge{Pattern: k.pattern, Port: k.port,
			Verdict: apitypes.EgressVerdict(k.verdict), Count: n})
	}
	return out
}

// log is the stored log from day on with what the recorder still holds.
func (a *API) log(ctx context.Context, day string) ([]LogRow, error) {
	rows, err := a.Service.Store.LogSince(ctx, day)
	if err != nil {
		return nil, err
	}
	if a.Pending != nil {
		for _, row := range a.Pending() {
			if row.Day >= day {
				rows = append(rows, row)
			}
		}
	}
	return rows, nil
}

// SetEgressMode implements httpapi.Egress.
func (a *API) SetEgressMode(w http.ResponseWriter, r *http.Request) {
	var in apitypes.EgressModeUpdate
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if err := a.Service.SetMode(r.Context(), Mode(in.Mode)); err != nil {
		fail(w, err)
		return
	}
	a.GetEgress(w, r)
}

func ruleView(r RuleRow, used time.Time) apitypes.EgressRule {
	kind := r.Kind
	if kind == "" {
		kind = KindHost
	}
	v := apitypes.EgressRule{ID: strconv.FormatInt(r.ID, 10), Kind: apitypes.EgressRuleKind(kind), Pattern: r.Pattern,
		Port: r.Port, Verdict: apitypes.EgressVerdict(r.Verdict), ProjectID: r.ProjectID, SessionID: r.SessionID,
		Asked: r.Asked, CreatedAt: r.CreatedAt}
	if !used.IsZero() {
		v.LastUsed = &used
	}
	return v
}

// ListEgressRules implements httpapi.Egress.
func (a *API) ListEgressRules(w http.ResponseWriter, r *http.Request) {
	out, err := a.Rules(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// Rules is every rule with its pattern's description and its last use, the newest log row it decides that way.
func (a *API) Rules(ctx context.Context) ([]apitypes.EgressRule, error) {
	rows, err := a.log(ctx, a.since())
	if err != nil {
		return nil, err
	}
	rules := a.Service.RuleList()
	out := make([]apitypes.EgressRule, 0, len(rules))
	hosts := a.Service.Hosts
	var patterns []string
	for _, rule := range rules {
		var used time.Time
		rr := rule.Rule()
		for _, row := range rows {
			if (row.Verdict == Deny) == (rule.Verdict == Deny) && rr.matches(row.Host, row.Port) &&
				row.LastSeen.After(used) {
				used = row.LastSeen
			}
		}
		v := ruleView(rule, used)
		if rule.Kind != KindNet {
			v.Description = hosts.Description(rule.Pattern)
			patterns = append(patterns, rule.Pattern)
		}
		out = append(out, v)
	}
	hosts.Want(patterns...)
	return out, nil
}

func (a *API) since() string {
	return a.now().UTC().AddDate(0, 0, -(RecentDays - 1)).Format(time.DateOnly)
}

// CreateEgressRule implements httpapi.Egress.
func (a *API) CreateEgressRule(w http.ResponseWriter, r *http.Request) {
	var in apitypes.EgressRuleCreate
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	rule, err := a.Service.Put(r.Context(), RuleRow{Pattern: in.Pattern, Port: in.Port, Verdict: Verdict(in.Verdict),
		ProjectID: in.ProjectID})
	if err != nil {
		fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusCreated, ruleView(rule, time.Time{}))
}

// DeleteEgressRule implements httpapi.Egress.
func (a *API) DeleteEgressRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("ruleId"), 10, 64)
	if err != nil {
		fail(w, ErrNotFound)
		return
	}
	if err := a.Service.Remove(r.Context(), id); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListEgressAllowances implements httpapi.Egress.
func (a *API) ListEgressAllowances(w http.ResponseWriter, _ *http.Request) {
	now := a.now()
	out := []apitypes.EgressAllowance{}
	hosts := a.Service.Hosts
	var want []string
	for _, al := range a.Service.Allowances() {
		if al.Running(now) {
			out = append(out, allowanceView(al, hosts.Description(al.Host)))
			want = append(want, al.Host)
		}
	}
	hosts.Want(want...)
	httpapi.WriteJSON(w, http.StatusOK, out)
}

func allowanceView(a Allowance, description string) apitypes.EgressAllowance {
	return apitypes.EgressAllowance{ID: a.ID(), Host: a.Host, Port: a.Port, Since: a.Since, Until: a.Until,
		Description: description}
}

// CreateEgressAllowance implements httpapi.Egress.
func (a *API) CreateEgressAllowance(w http.ResponseWriter, r *http.Request) {
	var in apitypes.EgressAllowanceCreate
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	al, err := a.Service.AllowHour(r.Context(), in.Host, in.Port)
	if err != nil {
		fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusCreated, allowanceView(al, a.Service.Hosts.Description(al.Host)))
}

// EndEgressAllowance implements httpapi.Egress.
func (a *API) EndEgressAllowance(w http.ResponseWriter, r *http.Request) {
	if err := a.Service.EndAllowance(r.Context(), r.PathValue("allowanceId")); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListEgressLog implements httpapi.Egress.
func (a *API) ListEgressLog(w http.ResponseWriter, r *http.Request) {
	out, err := a.Recent(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// Recent is the log per host and port over RecentDays, its result now (open question, denying rule, built-in,
// allowing rule or allowance), else what the newest row says.
func (a *API) Recent(ctx context.Context) ([]apitypes.EgressLogEntry, error) {
	out, err := a.entries(ctx)
	if err != nil {
		return nil, err
	}
	if len(out) > maxRecent {
		out = out[:maxRecent]
	}
	a.describe(out)
	return out, nil
}

// describe sets the entries' descriptions and wants the hosts not described yet.
func (a *API) describe(out []apitypes.EgressLogEntry) {
	hosts := a.Service.Hosts
	want := make([]string, 0, len(out))
	for i := range out {
		out[i].Description = hosts.Description(out[i].Host)
		want = append(want, out[i].Host)
	}
	hosts.Want(want...)
}

// span is a stretch a host:port was seen in: a log row's first and last seen, an open question's time.
type span struct{ first, last time.Time }

// runStart is where the latest run of spans starts: a gap of more than RecentDays between one span's end and the next
// one's start begins a new run. Zero times are not counted; zero for none.
func runStart(spans []span) time.Time {
	spans = slices.DeleteFunc(spans, func(s span) bool { return s.first.IsZero() && s.last.IsZero() })
	for i, s := range spans {
		if s.first.IsZero() {
			spans[i].first = s.last
		} else if s.last.IsZero() {
			spans[i].last = s.first
		}
	}
	if len(spans) == 0 {
		return time.Time{}
	}
	slices.SortFunc(spans, func(x, y span) int { return x.first.Compare(y.first) })
	start, end := spans[0].first, spans[0].last
	for _, s := range spans[1:] {
		if s.first.Sub(end) > RecentDays*24*time.Hour {
			start = s.first
		}
		end = maxTime(end, s.last)
	}
	return earliest(time.Time{}, start)
}

// spansAfter cuts the spans to what lies after end, an allowance's: the connections it covered are decided. The spans
// as they are when nothing lies after it, or with no end (zero).
func spansAfter(spans []span, end time.Time) []span {
	var out []span
	for _, s := range spans {
		if s.first.Before(end) && !s.last.After(end) {
			continue
		}
		out = append(out, span{maxTime(s.first, end), s.last})
	}
	if end.IsZero() || len(out) == 0 {
		return spans
	}
	return out
}

// entries is Recent uncut and undescribed: waiting first, then the most recent first. Which entries there are and their
// count, last seen and result come from the RecentDays; firstSeen is the start of the latest run over the kept log
// (runStart), so a host knocking every day keeps its firstSeen while the window moves on. A host back after its
// allowance ended starts anew there (spansAfter).
func (a *API) entries(ctx context.Context) ([]apitypes.EgressLogEntry, error) {
	since := a.since()
	rows, err := a.log(ctx, a.now().UTC().Add(-LogKeep).Format(time.DateOnly))
	if err != nil {
		return nil, err
	}
	type agg struct {
		e        apitypes.EgressLogEntry
		last     Verdict
		projects map[string]bool
	}
	byKey := map[hostPort]*agg{}
	spans := map[hostPort][]span{}
	for _, row := range rows {
		k := hostPort{row.Host, row.Port}
		spans[k] = append(spans[k], span{row.FirstSeen, row.LastSeen})
		if row.Day < since {
			continue
		}
		g := byKey[k]
		if g == nil {
			g = &agg{e: apitypes.EgressLogEntry{Host: row.Host, Port: row.Port}, projects: map[string]bool{}}
			byKey[k] = g
		}
		g.e.Count += row.Count
		if !row.LastSeen.Before(g.e.LastSeen) {
			g.e.LastSeen, g.last = row.LastSeen, row.Verdict
		}
		if row.ProjectID != "" {
			g.projects[row.ProjectID] = true
		}
	}
	waiting := map[hostPort]bool{}
	for _, q := range a.Service.Asks() {
		k := hostPort{q.Host, q.Port}
		waiting[k] = true
		if byKey[k] == nil {
			byKey[k] = &agg{e: apitypes.EgressLogEntry{Host: q.Host, Port: q.Port, LastSeen: q.AskedAt},
				projects: map[string]bool{q.ProjectID: q.ProjectID != ""}}
		}
		spans[k] = append(spans[k], span{q.AskedAt, q.AskedAt})
	}
	p := a.Service.Policy()
	out := make([]apitypes.EgressLogEntry, 0, len(byKey))
	for k, g := range byKey {
		g.e.ProjectIds = []string{}
		for id, ok := range g.projects {
			if ok {
				g.e.ProjectIds = append(g.e.ProjectIds, id)
			}
		}
		slices.Sort(g.e.ProjectIds)
		g.e.Result = result(k, g.last, waiting[k], p)
		g.e.Ruleable = ValidPattern(k.host)
		g.e.Pattern = Group(k.host)
		seen := spansAfter(spans[k], a.Service.allowedUntil(k.host, k.port))
		if g.e.FirstSeen = runStart(seen); g.e.FirstSeen.IsZero() {
			g.e.FirstSeen = earliest(time.Time{}, g.e.LastSeen)
		}
		out = append(out, g.e)
	}
	slices.SortFunc(out, func(x, y apitypes.EgressLogEntry) int {
		if wx, wy := x.Result == apitypes.EgressResultWaiting, y.Result == apitypes.EgressResultWaiting; wx != wy {
			if wx {
				return -1
			}
			return 1
		}
		return cmp.Or(y.LastSeen.Compare(x.LastSeen), cmp.Compare(x.Host, y.Host), cmp.Compare(x.Port, y.Port))
	})
	return out, nil
}

// earliest is the earlier of the two, a zero one not counted. Milliseconds, as stored: a mark set from it (SeenAt)
// compares equal, not before.
func earliest(a, b time.Time) time.Time {
	b = b.UTC().Truncate(time.Millisecond)
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}

// result is a host's result now: what the policy says when a rule, the built-in list or an allowance names it, else
// the newest logged verdict (unlisted: mode off let it through). A removed rule took its hosts' log along
// (Recorder.Forget), so no verdict here is one a rule gone now made, nor one from before that rule.
func result(k hostPort, last Verdict, waiting bool, p Policy) apitypes.EgressResult {
	if waiting {
		return apitypes.EgressResultWaiting
	}
	// Decide's order without the mode: a deny rule, then the built-in list, then an allowing rule or allowance.
	p.Mode = ModeOff
	switch Decide(k.host, k.port, p) {
	case Deny:
		return apitypes.EgressResultBlocked
	case Allow:
		if Builtin.match(k.host, k.port) {
			return apitypes.EgressResultBuiltin
		}
		return apitypes.EgressResultAllowed
	}
	if last == Deny {
		return apitypes.EgressResultRefused
	}
	return apitypes.EgressResultUnlisted
}

// ListEgressAsks implements httpapi.Egress.
func (a *API) ListEgressAsks(w http.ResponseWriter, r *http.Request) {
	httpapi.WriteJSON(w, http.StatusOK, a.Asks(r.Context()))
}

// Asks is what waits for the owner's answer, each with its host's description.
func (a *API) Asks(_ context.Context) []apitypes.EgressAsk {
	asks := a.Service.Asks()
	out := make([]apitypes.EgressAsk, 0, len(asks))
	hosts := a.Service.Hosts
	want := make([]string, 0, len(asks))
	for _, q := range asks {
		out = append(out, *askView(q, hosts.Description(q.Host)))
		want = append(want, q.Host)
	}
	hosts.Want(want...)
	return out
}

// AnswerEgressAsk implements httpapi.Egress.
func (a *API) AnswerEgressAsk(w http.ResponseWriter, r *http.Request) {
	var in apitypes.EgressAnswer
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if err := a.Service.Answer(r.Context(), r.PathValue("askId"), Answer(in.Answer)); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// unapproved is what no rule, the built-in list nor the proxy's own preview hosts decide, and no allowance decided
// until its end: a host not tried since then waits for nothing.
func (a *API) unapproved(e apitypes.EgressLogEntry) bool {
	if OwnPreview(a.Preview, e.Host, e.Port) {
		return false
	}
	switch e.Result {
	case apitypes.EgressResultWaiting:
		// Asked since the end (an allowance settles its questions), though lastSeen is the log's, from before it.
		return true
	case apitypes.EgressResultUnlisted, apitypes.EgressResultRefused:
		// Milliseconds, as the end is stored: a connection just before it is not after it.
		return e.LastSeen.IsZero() ||
			e.LastSeen.Truncate(time.Millisecond).After(a.Service.allowedUntil(e.Host, e.Port))
	}
	return false
}

// snapshot is the unapproved entries in Recent's order, uncut and undescribed, the owner's mark (marked false: none
// set yet), and its time, a millisecond back (the mark's precision): an entry landing in the read's own millisecond
// stays unseen when it is posted back.
type snapshot struct {
	entries []apitypes.EgressLogEntry
	seen    time.Time
	marked  bool
	at      time.Time
}

func (a *API) snapshot(ctx context.Context) (snapshot, error) {
	// Before the reads: what is recorded after them is recorded after this (Entry.At).
	s := snapshot{at: a.now().UTC().Truncate(time.Millisecond).Add(-time.Millisecond)}
	all, err := a.entries(ctx)
	if err != nil {
		return snapshot{}, err
	}
	if s.seen, s.marked, err = a.Service.Store.SeenAt(ctx); err != nil {
		return snapshot{}, err
	}
	s.entries = slices.DeleteFunc(all, func(e apitypes.EgressLogEntry) bool { return !a.unapproved(e) })
	for i, e := range s.entries {
		s.entries[i].New = !s.marked || e.FirstSeen.After(s.seen)
	}
	return s, nil
}

// unseen counts the new entries: first seen after the mark, every one without a mark.
func (s snapshot) unseen() int {
	n := 0
	for _, e := range s.entries {
		if e.New {
			n++
		}
	}
	return n
}

// GetEgressUnapproved implements httpapi.Egress.
func (a *API) GetEgressUnapproved(w http.ResponseWriter, r *http.Request) {
	out, err := a.Unapproved(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// Unapproved is the Unapproved tab: the unapproved entries, at most maxRecent described, the count of all, the
// unseen ones, and the watermark to post back once shown: the read's time (snapshot.at). An entry's firstSeen can
// still move after the read (a question's refused row), the read's time does not.
func (a *API) Unapproved(ctx context.Context) (apitypes.EgressUnapproved, error) {
	s, err := a.snapshot(ctx)
	if err != nil {
		return apitypes.EgressUnapproved{}, err
	}
	out := apitypes.EgressUnapproved{Total: len(s.entries), Unseen: s.unseen(), Through: s.at}
	out.Entries = s.entries[:min(len(s.entries), maxRecent)]
	a.describe(out.Entries)
	return out, nil
}

// GetEgressUnseen implements httpapi.Egress.
func (a *API) GetEgressUnseen(w http.ResponseWriter, r *http.Request) {
	s, err := a.snapshot(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, apitypes.EgressUnseen{Count: s.unseen()})
}

// MarkEgressSeen implements httpapi.Egress: the mark moves to through, never back nor past now.
func (a *API) MarkEgressSeen(w http.ResponseWriter, r *http.Request) {
	var in apitypes.EgressSeen
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if in.Through.IsZero() {
		httpapi.WriteError(w, apitypes.Invalid("through"))
		return
	}
	if err := a.Service.Store.SetSeenAt(r.Context(), minTime(in.Through, a.now())); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
	a.Changed()
}

func (a *API) nudges() chan struct{} {
	a.nudgeOnce.Do(func() { a.nudge = make(chan struct{}, 1) })
	return a.nudge
}

// Changed asks Run to count the unseen entries again; it never blocks, nudges meanwhile fold into one.
func (a *API) Changed() {
	select {
	case a.nudges() <- struct{}{}:
	default:
	}
}

// unseenEvery is how often Run counts again unasked: entries leave the window and an hour's allowance runs out with
// no event.
const unseenEvery = time.Minute

// Run counts the unseen entries again after each Changed and every unseenEvery, the long ended allowances pruned
// then, until ctx ends.
func (a *API) Run(ctx context.Context) {
	nudge := a.nudges()
	t := time.NewTicker(unseenEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-nudge:
		case <-t.C:
			if err := a.Service.pruneAllowances(ctx); err != nil && ctx.Err() == nil {
				a.Service.log().Warn("ended allowances not pruned", logging.Err(err))
			}
		}
		if err := a.refreshUnseen(ctx); err != nil && ctx.Err() == nil {
			a.Service.log().Warn("unseen targets not counted", logging.Err(err))
		}
	}
}

// refreshUnseen counts the unseen entries and publishes egress.unseen when the count is not the last one counted.
// Never called from the Service's lock: the count reads its questions and policy.
func (a *API) refreshUnseen(ctx context.Context) error {
	a.unseenMu.Lock()
	defer a.unseenMu.Unlock()
	s, err := a.snapshot(ctx)
	if err != nil {
		return err
	}
	n := s.unseen()
	if a.counted && n == a.unseen {
		return nil
	}
	a.unseen, a.counted = n, true
	if a.Publish != nil {
		a.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindEgressUnseen, EgressUnseen: n})
	}
	return nil
}
