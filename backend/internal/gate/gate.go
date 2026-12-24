package gate

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ErrCanceled means the session that made the waiting call was interrupted (Cancel): the interrupt stops the call, it
// does not run.
var ErrCanceled = errors.New("gate: canceled")

// Sample is the sandbox's load as its cgroup shows it: PSI avg10 in percent, memory in bytes (MemMax 0: no limit).
type Sample struct {
	CPUSomeAvg10 float64
	CPUFullAvg10 float64
	MemCurrent   int64
	MemMax       int64
}

// Pressure reads the sandbox's load now.
type Pressure interface {
	Pressure() (Sample, error)
}

// Config holds the admission thresholds.
type Config struct {
	// CPUSomeAvg10 (percent) above which the sandbox counts as under pressure. Memory is sampled but not judged:
	// memory.current includes the page cache, so a sandbox that built anything sits near memory.max for good.
	CPUSomeAvg10 float64
	// Settle: avg10 lags about 10 s and a check takes a while to reach full load, so right after a heavy admission
	// the reading says nothing yet about the run just let in.
	Settle time.Duration
	// MaxWait: a call held this long runs anyway; a check at 10 min still fits the 15 min a hook was measured to hold.
	MaxWait time.Duration
	// Poll is how often a waiting call reads the pressure again: a drop has no event.
	Poll time.Duration
	// HeavyCoreSeconds: a command whose runs use this much CPU time counts as heavy. A run is the CPU time of its
	// Request.Unit meanwhile, so a sleep stays light only where nothing else of note runs in that unit: a session's own
	// unit, where an overlapping admitted run voids the measurement. In a unit others share it would take on their
	// work, so such a request carries no Usage and teaches nothing.
	HeavyCoreSeconds float64
	// MaxEntries caps the learning table; the entries seen longest ago go first.
	MaxEntries int
	// MaxHeld: a ticket held this long is dropped (no learning). A caller whose end never comes (a hook process
	// stuck, a background task whose end message got lost) must not count as running heavy for ever and hold every
	// later heavy call to MaxWait; a light one would mark every later run in its unit overlapped, so none is learnt.
	// Longer than any check's run. 0: no cap.
	MaxHeld time.Duration
}

// DefaultConfig returns the thresholds. CPUSomeAvg10 from the pressure sampler (deploy/pressure-sample.sh, 9.12.): one
// check alone (go test, vitest, the gate; 4-6.6 of 7 cores) reads 20-30 % at its peak (30.5 the highest, briefly);
// two at once average 33-40 % over their runs (deploy/gate-measure.sh, 7.12.), and the journal read 31.5 and 34.6
// when another came (10.12., few readings, capped by the then threshold of 35, which let it in). At 30 a second check
// mostly runs beside the first (about +35 % throughput, measured) and a third mostly waits; the ranges barely part,
// so a second can wait while the first peaks and a third get in while two dip. The journal's admissions with
// running=2 show how often.
func DefaultConfig() Config {
	return Config{
		CPUSomeAvg10:     30,
		Settle:           20 * time.Second,
		MaxWait:          10 * time.Minute,
		Poll:             2 * time.Second,
		HeavyCoreSeconds: 120,
		MaxEntries:       500,
		MaxHeld:          time.Hour,
	}
}

// Pressured reports whether the sandbox is under pressure by the sample.
func (c Config) Pressured(s Sample) bool { return s.CPUSomeAvg10 > c.CPUSomeAvg10 }

// Request is one call asking to run. Repo is the repository of its working directory ("" when none).
type Request struct {
	Session string
	// Origin is the session that made the call when it is not Session: an OpenCode subagent's own session, whose
	// calls count as its root's. Cancel matches it; "" is Session.
	Origin  string
	ToolID  string
	Command string
	Repo    string
	// Unit names the cgroup Usage reads; runs overlapping in one unit cannot be told apart, so none of them is learnt.
	Unit string
	// Usage reads the CPU time the unit has used so far; nil: the run is not measured.
	Usage func() (time.Duration, error)
	// Waiting, when set, hears the call's place in the queue (1 runs next) when it is held and whenever its place
	// changes, as far as the waiting call sees it (on each Poll). Called on Admit's goroutine without the lock: it must
	// not block. A call admitted at once is never told.
	Waiting func(position int)
}

func (r Request) origin() string {
	if r.Origin != "" {
		return r.Origin
	}
	return r.Session
}

// Waiter is a call held now, for display. Position counts from 1.
type Waiter struct {
	Session  string
	ToolID   string
	Position int
	Since    time.Time
}

// Admitter decides; safe for concurrent use. Its queue is in memory: after a flowd restart the hooks' connections
// are gone and their calls run.
type Admitter struct {
	cfg      Config
	pressure Pressure
	path     string
	log      *slog.Logger

	mu      sync.Mutex
	table   map[string]entry
	queue   []*waiter
	running int // admitted heavy tickets not yet released
	// lastHeavy is when a heavy call was last admitted (Settle counts from it).
	lastHeavy time.Time
	// sample is the pressure last read, for the journal.
	sample Sample
	// stopped is why the last dispatch left the queue's head waiting ("settle" or "pressure"), for the journal.
	stopped string
	units   map[string]map[*Ticket]struct{}

	// persistMu orders the table's writes: each writes the table as it is once it holds the lock.
	persistMu sync.Mutex
}

type waiter struct {
	req    Request
	learn  segment
	since  time.Time
	done   chan struct{} // closed under mu with ticket or err set
	ticket *Ticket
	err    error
	// Why it was admitted, for the journal (set under mu with ticket): how many heavy calls already ran, the rule
	// that let it in, and the pressure read for it (read false: none was read).
	beside int
	why    string
	sample Sample
	read   bool
}

// admitted is the journal's account of a heavy call's admission: beside how many, why, at which pressure.
func (w *waiter) admitted() []any {
	attrs := []any{"session", w.req.Session, "running", w.beside, "reason", w.why}
	if w.read {
		attrs = append(attrs, "cpu_some_avg10", w.sample.CPUSomeAvg10)
	}
	return attrs
}

// New returns an Admitter with the learning table at path (loaded now; a missing or broken file is an empty table).
func New(cfg Config, p Pressure, path string, log *slog.Logger) *Admitter {
	if log == nil {
		log = slog.Default()
	}
	a := &Admitter{cfg: cfg, pressure: p, path: path, log: log, units: map[string]map[*Ticket]struct{}{}}
	a.table = loadTable(path, cfg.MaxEntries)
	return a
}

// classifyLocked decides a call by its chain's commands: heavy when one of them is (learnt heavy, or listed and not
// yet measured), or the whole chain was learnt heavy. It learns under one key: a lone command's own; in a chain, its
// one heavy command, or, with none, the whole chain (an unlisted check only ever run inside the same chain); a chain
// with several heavy commands teaches nothing, since its CPU time cannot be put on one.
func (a *Admitter) classifyLocked(segs []segment, whole segment) (heavy bool, learn segment) {
	var heavies []segment
	for _, s := range segs {
		if a.heavySegmentLocked(s) {
			heavies = append(heavies, s)
		}
	}
	if len(segs) == 1 {
		return len(heavies) > 0, segs[0]
	}
	switch len(heavies) {
	case 0:
		learn = whole
	case 1:
		learn = heavies[0]
	}
	learn.chain = true
	return len(heavies) > 0 || a.heavySegmentLocked(whole), learn
}

// Admit returns once the call may run, or with ctx's error or ErrCanceled. A returned ticket must be released.
func (a *Admitter) Admit(ctx context.Context, req Request) (*Ticket, error) {
	segs := segments(req.Repo, req.Command)
	// Without the push collapse: `git push && npm run build` is not a push.
	var whole segment
	if c := Normalize(dropHeredocs(req.Command)); c != "" {
		whole.key = req.Repo + ":" + c
	}
	a.mu.Lock()
	heavy, learn := a.classifyLocked(segs, whole)
	if !heavy {
		t := a.ticketLocked(req, learn, false, 0)
		a.mu.Unlock()
		t.begin()
		return t, nil
	}
	w := &waiter{req: req, learn: learn, since: time.Now(), done: make(chan struct{})}
	a.queue = append(a.queue, w)
	a.dispatchLocked()
	pos := a.positionLocked(w)
	// Held: still queued after the first dispatch. Waited alone is not it: an admission at once takes its microseconds.
	held := pos > 0
	running, sample, stopped := a.running, a.sample, a.stopped
	a.mu.Unlock()
	switch {
	case held && stopped == "settle":
		a.log.Info("gate holds a call", "session", req.Session, "command", head(segs), "running", running,
			"reason", "settle")
	case held:
		a.log.Info("gate holds a call", "session", req.Session, "command", head(segs), "running", running,
			"reason", "pressure", "cpu_some_avg10", sample.CPUSomeAvg10)
	}
	shown := 0
	show := func(p int) {
		if p > 0 && p != shown && req.Waiting != nil {
			shown = p
			req.Waiting(p)
		}
	}
	show(pos)

	tick := time.NewTicker(a.cfg.Poll)
	defer tick.Stop()
	for {
		select {
		case <-w.done:
		case <-tick.C:
			a.mu.Lock()
			a.dispatchLocked()
			pos := a.positionLocked(w)
			a.mu.Unlock()
			show(pos)
			continue
		case <-ctx.Done():
			a.mu.Lock()
			if w.ticket == nil && w.err == nil {
				a.removeLocked(w)
				a.dispatchLocked()
				a.mu.Unlock()
				return nil, ctx.Err()
			}
			a.mu.Unlock() // admitted or canceled at the same moment: done is closed
		}
		break
	}
	if w.err != nil {
		return nil, w.err
	}
	// Every heavy admission, held or not: whether the threshold fits shows in the pressure the calls were let in at
	// (10.12.: three gates at once ran, none held, and nothing told the pressure they were admitted at).
	if held {
		a.log.Info("gate admits a held call", append(w.admitted(), "command", head(segs),
			"waited", w.ticket.Waited.Round(100*time.Millisecond))...)
	} else {
		a.log.Info("gate admits a heavy call", append(w.admitted(), "command", head(segs))...)
	}
	w.ticket.begin()
	return w.ticket, nil
}

// head names a call in the journal by its repository and each command's program and subcommand.
func head(segs []segment) string {
	if len(segs) == 0 {
		return ""
	}
	repo, _, _ := strings.Cut(segs[0].key, ":")
	names := make([]string, 0, len(segs))
	for _, s := range segs {
		_, cmd, _ := strings.Cut(s.key, ":")
		names = append(names, commandName(cmd))
	}
	return repo + ":" + strings.Join(names, "; ")
}

func keyHead(key string) string {
	repo, cmd, _ := strings.Cut(key, ":")
	return repo + ":" + commandName(cmd)
}

var (
	programWord    = regexp.MustCompile(`^[A-Za-z0-9_./+-]{1,40}$`)
	subcommandWord = regexp.MustCompile(`^[a-z][a-z0-9-]{0,19}$`)
	// withSubcommand are programs whose second word names what runs, not data.
	withSubcommand = map[string]bool{"go": true, "git": true, "make": true, "npm": true, "npx": true, "pnpm": true,
		"yarn": true, "bunx": true, "cargo": true, "docker": true, "gh": true, "uv": true}
)

// commandName is a command's program and, for a program known to take one, its subcommand (`go test`, `make check`):
// never an argument, an assignment or a quoted word, which can hold a secret (`export GH_TOKEN=…`, `echo <token>`).
func commandName(cmd string) string {
	f := strings.Fields(cmd)
	if len(f) == 0 || !programWord.MatchString(f[0]) {
		return "?"
	}
	if len(f) > 1 && withSubcommand[f[0]] && subcommandWord.MatchString(f[1]) {
		return f[0] + " " + f[1]
	}
	return f[0]
}

// dispatchLocked admits waiters from the head of the queue for as long as the rule lets them.
func (a *Admitter) dispatchLocked() {
	now := time.Now()
	read, pressured := false, false
	var sample Sample
	var readErr error
	for len(a.queue) > 0 {
		w := a.queue[0]
		w.beside, w.read = a.running, false
		switch {
		case a.running == 0:
			w.why = "alone"
		case now.Sub(w.since) >= a.cfg.MaxWait:
			w.why = "max wait"
		default:
			if now.Sub(a.lastHeavy) < a.cfg.Settle {
				a.stopped = "settle"
				return
			}
			if !read {
				sample, readErr = a.pressure.Pressure()
				pressured, read = readErr == nil && a.cfg.Pressured(sample), true
				if readErr == nil {
					a.sample = sample
				}
			}
			if pressured {
				a.stopped = "pressure"
				return
			}
			if readErr != nil {
				w.why = "pressure unreadable"
			} else {
				w.why, w.sample, w.read = "below threshold", sample, true
			}
		}
		a.queue = a.queue[1:]
		w.ticket = a.ticketLocked(w.req, w.learn, true, now.Sub(w.since))
		a.running++
		a.lastHeavy = now
		close(w.done)
	}
}

// positionLocked is w's place in the queue counted from 1; 0 once it left.
func (a *Admitter) positionLocked(w *waiter) int {
	for i, q := range a.queue {
		if q == w {
			return i + 1
		}
	}
	return 0
}

func (a *Admitter) removeLocked(w *waiter) {
	for i, q := range a.queue {
		if q == w {
			a.queue = append(a.queue[:i], a.queue[i+1:]...)
			return
		}
	}
}

// Cancel ends every call the session made itself (Origin, else Session) still waiting with ErrCanceled and returns
// how many there were. Its subagents' calls, counted as its own, wait on: their sessions were not interrupted.
func (a *Admitter) Cancel(session string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	kept := a.queue[:0]
	for _, w := range a.queue {
		if w.req.origin() != session {
			kept = append(kept, w)
			continue
		}
		w.err = ErrCanceled
		close(w.done)
		n++
	}
	clear(a.queue[len(kept):])
	a.queue = kept
	a.dispatchLocked()
	return n
}

// Waiting lists the calls held now, in queue order.
func (a *Admitter) Waiting() []Waiter {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]Waiter, 0, len(a.queue))
	for i, w := range a.queue {
		out = append(out, Waiter{Session: w.req.Session, ToolID: w.req.ToolID, Position: i + 1, Since: w.since})
	}
	return out
}

// heavySegmentLocked: a measured command by its runs, an unmeasured one by the list.
func (a *Admitter) heavySegmentLocked(s segment) bool {
	if s.key == "" {
		return false
	}
	if e, ok := a.table[s.key]; ok {
		return e.CoreSeconds >= a.cfg.HeavyCoreSeconds
	}
	return s.listed
}

// Ticket is an admitted call's run; Release or Drop ends it.
type Ticket struct {
	a      *Admitter
	learn  segment
	unit   string
	heavy  bool
	usage  func() (time.Duration, error)
	Waited time.Duration

	start    time.Duration
	measured bool
	// overlapped: another run in the same unit ran meanwhile (under a.mu), so this one's usage is not its own.
	overlapped bool
	// held drops the ticket at MaxHeld; stopped (under a.mu) when it ends.
	held *time.Timer
	once sync.Once
}

func (a *Admitter) ticketLocked(req Request, learn segment, heavy bool, waited time.Duration) *Ticket {
	t := &Ticket{a: a, learn: learn, unit: req.Unit, heavy: heavy, usage: req.Usage, Waited: waited}
	if t.unit != "" {
		others := a.units[t.unit]
		if others == nil {
			others = map[*Ticket]struct{}{}
			a.units[t.unit] = others
		}
		for o := range others {
			o.overlapped, t.overlapped = true, true
		}
		others[t] = struct{}{}
	}
	if a.cfg.MaxHeld > 0 {
		t.held = time.AfterFunc(a.cfg.MaxHeld, t.Drop)
	}
	return t
}

// begin reads the unit's usage at admission, not at the request: a held call's wait is not its run.
func (t *Ticket) begin() {
	if t.usage == nil {
		return
	}
	if u, err := t.usage(); err == nil {
		t.start, t.measured = u, true
	}
}

// Heavy reports whether the call counted as heavy when it was admitted.
func (t *Ticket) Heavy() bool { return t.heavy }

// Release ends the run and learns from the CPU time it used.
func (t *Ticket) Release() { t.end(true) }

// Drop ends the run without learning: it did not end on its own (flowd stopping, the caller gone before it ran).
func (t *Ticket) Drop() { t.end(false) }

func (t *Ticket) end(learn bool) {
	t.once.Do(func() {
		var used time.Duration
		if learn && t.measured {
			u, err := t.usage()
			learn, used = err == nil && u >= t.start, u-t.start
		} else {
			learn = false
		}
		a := t.a
		a.mu.Lock()
		if t.held != nil {
			t.held.Stop()
		}
		if others := a.units[t.unit]; others != nil {
			delete(others, t)
			if len(others) == 0 {
				delete(a.units, t.unit)
			}
		}
		if t.heavy {
			a.running--
		}
		changed := learn && !t.overlapped && a.learnLocked(t.learn, used.Seconds(), time.Now())
		var now float64
		if changed {
			now = a.table[t.learn.key].CoreSeconds
		}
		a.dispatchLocked()
		a.mu.Unlock()
		switch {
		case changed:
			a.log.Info("gate learnt", "command", keyHead(t.learn.key), "took", used.Round(time.Second),
				"core_seconds", now)
			a.persist()
		case learn && t.overlapped && t.learn.key != "" && (t.heavy || t.learn.listed):
			a.log.Info("gate learns nothing: another run overlapped in its unit", "command", keyHead(t.learn.key))
		}
	})
}

// learnLocked folds a run into the command's entry: an EWMA, so one cached or cut-short run does not flip a heavy check
// to light. A new key is kept only when its run was heavy or it is listed: an unknown unlisted one is light already,
// and the many light commands would push the heavy ones out of the capped table; a listed one measured light must be
// kept to override the list, but starts from a heavy prior (twice the line), so it takes two light runs (an all-cached
// go test, a push with nothing new) to turn it. A chain's run lowers an entry at a quarter of the weight: the hook
// does not hear the exit status, and a step failing before the heavy command (`npm run lint && npx vitest run`) ends
// the run cheap; one such run must not turn a check light, yet a check only ever chained and always light (a push
// with no gate hook) must turn light in the end (three runs from the prior).
func (a *Admitter) learnLocked(s segment, coreSeconds float64, now time.Time) bool {
	if s.key == "" {
		return false
	}
	e, ok := a.table[s.key]
	switch {
	case ok:
	case s.listed:
		e.CoreSeconds = 2 * a.cfg.HeavyCoreSeconds
	case coreSeconds >= a.cfg.HeavyCoreSeconds:
		e.CoreSeconds = coreSeconds
		e.Seen = now
		a.table[s.key] = e
		trimTable(a.table, a.cfg.MaxEntries)
		return true
	default:
		return false
	}
	if s.chain && coreSeconds < e.CoreSeconds {
		e.CoreSeconds = (3*e.CoreSeconds + coreSeconds) / 4
	} else {
		e.CoreSeconds = (e.CoreSeconds + coreSeconds) / 2
	}
	e.Seen = now
	a.table[s.key] = e
	trimTable(a.table, a.cfg.MaxEntries)
	return true
}
