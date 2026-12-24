package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// mcpName is the name the flow tool server is registered under. Measured on opencode 2.4.2: the model calls a tool
// through serve's own execute tool as tools.flow.<tool>() (it found list_projects from the session's hint as worded);
// "flow_<tool>" is only the name in a permission request's action.
const mcpName = "flow"

const (
	// mcpRetryTimeout bounds what syncMCP waits before a turn: for the registration in flight, or for its own.
	mcpRetryTimeout = 5 * time.Second
	// mcpUnregisterTimeout bounds the removal at the end of Run, whose context is cancelled by then.
	mcpUnregisterTimeout = 5 * time.Second
)

// The states of the session's tools and plan entries as this run last left them (mcpServers.mcpHint, planHint).
const (
	hintUnknown = iota // not touched by this run yet, or the last call failed
	hintSet
	hintRemoved
)

// foreignTries bounds the status reads before an implementer's session is ensured, foreignWait spaces them. Measured,
// serve 2.6.3: the first GET of a directory whose MCP servers serve has not loaded answers an empty list, like a
// directory without any, and starts the load; about 0.3 s later the list is there. So an empty answer is read again
// up to the bound, and then taken as none: a server that turns up later comes with mcp.status.changed (mcpChanged).
const (
	foreignTries = 6
	foreignWait  = 150 * time.Millisecond
)

// mcpCaller is what mcpServers calls of the server (Client).
type mcpCaller interface {
	RegisterMCP(ctx context.Context, directory, name string, command []string, env map[string]string) error
	RegisterRemoteMCP(ctx context.Context, directory, name, url string, headers map[string]string) error
	UnregisterMCP(ctx context.Context, directory, name string) error
	MCPStatus(ctx context.Context, directory string) ([]MCPState, error)
	SetInstruction(ctx context.Context, sessionID, key, value string) error
	RemoveInstruction(ctx context.Context, sessionID, key string) error
	SetPermissions(ctx context.Context, sessionID string, rules []Rule) error
}

// mcpConfig are the Config's fields mcpServers works by, under their names there; toolsText is the tools entry's text
// (Adapter.toolsText).
type mcpConfig struct {
	dir         string
	command     []string
	env         map[string]string
	remote      []RemoteMCP
	implementer bool
	reviewer    string
	toolsText   string
}

// mcpServers are the MCP servers of a session's directory: the registrations of the flow tool server and the central
// ones, the session's entries that tell the model of them, their status, and for an implementer the servers it is
// denied. The run's loop owns it: only the registrations and the status reads run off the loop, touch nothing of it,
// and come back through answers and states, which the loop hands to answered and statusAnswered.
type mcpServers struct {
	ctx   context.Context
	calls mcpCalls
	// sid is the OpenCode session whose entries and rules are set.
	sid string
	// emit sends a draft to the host; false when the host stopped taking drafts.
	emit func(event.EventDraft) bool
	// flow is the flow tool server's registration (registerMCP, syncMCP), remote that of every central one together
	// (registerRemote, syncRemote).
	flow, remote registration
	// answers brings each registration's answer back, outstanding counts those not read yet, older connects' included.
	// A registration sends without a way out, and that cannot block for good: its calls end with the run's context at
	// the latest, and the loop reads answers until unregister, which reads all that are outstanding. No registration
	// starts after the loop.
	answers     chan mcpAnswer
	outstanding int
	// askDue, planDue: an answer was applied, so the status is read and the plan entry synced once the loop comes to
	// it (settled); an answer read while a prompt waits leaves both for after the prompt.
	askDue, planDue bool
	// mcpHint is what this run last left the session's tools entry at (hintUnknown, hintSet, hintRemoved), planHint the
	// same for the plan entry (syncPlan).
	mcpHint, planHint int
	// keep: something of the session still ran when the host stopped, so the registrations stay (unregister).
	keep bool
	// remoteDone are the central names this run registered, which unregister removes.
	remoteDone map[string]bool
	// stale are the central names the log last reported that Config.RemoteMCP no longer carries (staleNames): an
	// earlier host's registrations it left behind (keep, a killed host), removed at a connect before the current ones
	// are registered (mcpCalls.dropStale), each name once it is gone.
	stale []string
	// foreign are the MCP servers serve lists for an implementer's directory (its parent's, flow aside), read when
	// the session is ensured and again behind each turn's end and on mcp.status.changed: its rules deny their tools
	// (run.rules), as they are the parent's, not the brief's. foreignUnset: a grown list's rules did not reach the
	// session or one of its subagents yet (applyForeign); the next prompt waits for them.
	foreign      []string
	foreignUnset bool
	// states brings each status read's answer back into the loop. busy: a read is in flight, one at most; again: an ask
	// came meanwhile, so another read follows; readDone is closed once the last read's goroutine is over (nil before
	// the first). sent is the list this run last sent (mcp.status), sentOnce that it sent one: a new run reports again.
	// logged: a failed read was logged as a warning.
	states      chan mcpStatusAnswer
	busy, again bool
	readDone    chan struct{}
	sent        []event.McpServerState
	sentOnce    bool
	logged      bool
}

// registration is a registration's state across connects: gen is the current connect's number, inFlight that its
// registration has not answered, ok that the servers are registered since that connect.
type registration struct {
	gen          uint64
	inFlight, ok bool
}

// connect starts a new connect's registration and returns its number: serve may have forgotten the last one's.
func (g *registration) connect() uint64 {
	g.gen++
	g.inFlight, g.ok = true, false
	return g.gen
}

// answered takes the answer of connect gen's registration and reports whether that is the current one; an older
// connect's says nothing of what serve holds now.
func (g *registration) answered(gen uint64, ok bool) bool {
	if gen != g.gen {
		return false
	}
	g.inFlight, g.ok = false, ok
	return true
}

// mcpAnswer is how a registration returned: that of the central servers (remote) or flow's, for connect gen.
type mcpAnswer struct {
	gen    uint64
	remote bool
	ok     bool
	names  remoteNames // the central ones' only
}

// remoteNames are the central names a registration left with serve (registered) and the stale ones it took away.
type remoteNames struct {
	registered, removed []string
}

// mcpStatusAnswer is how an MCPStatus read returned.
type mcpStatusAnswer struct {
	states []MCPState
	err    error
}

// newMCPServers returns the MCP servers of the session sid, none registered yet; ctx is the run's, whose end ends the
// calls in flight. central are the central names the session's log last reported.
func newMCPServers(ctx context.Context, log *slog.Logger, client mcpCaller, sid string, cfg mcpConfig,
	central []string, emit func(event.EventDraft) bool) mcpServers {
	return mcpServers{ctx: ctx, calls: mcpCalls{client: client, log: log, cfg: cfg}, sid: sid, emit: emit,
		stale: staleNames(cfg, central), answers: make(chan mcpAnswer), states: make(chan mcpStatusAnswer, 1)}
}

// staleNames are the names of central, the ones the log last reported, that this session no longer gets: neither
// flow nor a name Config.RemoteMCP carries. None for an implementer or a reviewer: the registrations of their
// directory are the parent's.
func staleNames(cfg mcpConfig, central []string) []string {
	if cfg.implementer || cfg.reviewer != "" {
		return nil
	}
	var out []string
	for _, n := range central {
		if n == "" || n == mcpName || slices.Contains(out, n) ||
			slices.ContainsFunc(cfg.remote, func(s RemoteMCP) bool { return s.Name == n }) {
			continue
		}
		out = append(out, n)
	}
	return out
}

// mcpCalls are the registration calls, on the loop or off it: nothing of it changes after newMCPServers.
type mcpCalls struct {
	client mcpCaller
	log    *slog.Logger
	cfg    mcpConfig
}

// registerFlow registers the flow tool server; true when serve took it.
func (c mcpCalls) registerFlow(ctx context.Context) bool {
	if err := c.client.RegisterMCP(ctx, c.cfg.dir, mcpName, c.cfg.command, c.cfg.env); err != nil {
		c.log.Warn("opencode flow tool server not registered", logging.Err(err))
		return false
	}
	return true
}

// dropStale removes the stale central servers from serve's directory (a 404 is gone already) and returns those that
// are; true when none is left. Before the registrations: a server switched off for the project must not reach the
// next turn because an earlier host left it registered.
func (c mcpCalls) dropStale(ctx context.Context, stale []string) ([]string, bool) {
	var removed []string
	for _, name := range stale {
		if err := c.client.UnregisterMCP(ctx, c.cfg.dir, name); err != nil {
			if ctx.Err() == nil {
				c.log.Warn("opencode MCP server switched off but not unregistered",
					append([]any{"server", name}, remoteErr(err)...)...)
			}
			continue
		}
		removed = append(removed, name)
	}
	return removed, len(removed) == len(stale)
}

// registerRemoteAll removes the stale central servers (dropStale) and registers every current one, each on its own:
// one refused leaves the others registered. true when all were taken. A name counts as registered unless serve
// answered with a refusal: a call cut off by the stop may have landed all the same.
func (c mcpCalls) registerRemoteAll(ctx context.Context, stale []string) (remoteNames, bool) {
	var names remoteNames
	var ok bool
	names.removed, ok = c.dropStale(ctx, stale)
	for _, s := range c.cfg.remote {
		err := c.client.RegisterRemoteMCP(ctx, c.cfg.dir, s.Name, s.URL, s.Headers)
		var refused *APIError
		if !errors.As(err, &refused) {
			names.registered = append(names.registered, s.Name)
		}
		if err != nil {
			ok = false
			if ctx.Err() == nil {
				c.log.Warn("opencode MCP server not registered", append([]any{"server", s.Name}, remoteErr(err)...)...)
			}
		}
	}
	return names, ok
}

// remoteErr is a registration's error as logged: serve's refusal by status and tag only, as its message may quote the
// body, headers included.
func remoteErr(err error) []any {
	var ae *APIError
	if errors.As(err, &ae) {
		return []any{"status", ae.Status, "tag", ae.Tag}
	}
	return []any{logging.Err(err)}
}

// registerMCP registers the flow tool server with serve for the session's directory, off the frame path (the call is
// bounded by the client's call timeout and ends with the run). Every connect does it: serve keeps the registration in
// memory only, so a restarted one has forgotten it, and a repeat keeps the running process. A failure leaves the
// session without the tools, never the turn without its prompt: an older opencode answers 404, and syncMCP tries
// again before the next turn.
func (m *mcpServers) registerMCP() {
	if m.calls.cfg.command == nil {
		return
	}
	gen := m.flow.connect()
	m.outstanding++
	ctx, calls, answers := m.ctx, m.calls, m.answers
	go func() { answers <- mcpAnswer{gen: gen, ok: calls.registerFlow(ctx)} }()
}

// registerRemote registers the session's central MCP servers with serve for its directory at a connect, beside
// flow and off the frame path, in a goroutine of their own: a slow or refused one holds up neither flow's
// registration nor a turn. Serve answers at once and connects behind it (RegisterRemoteMCP), so a server that is down
// or refuses its headers is no failure here; one is a serve that did not take the registration, tried again before
// the next turn (syncRemote). The stale ones go first (dropStale), and a connect with only those to remove runs too.
func (m *mcpServers) registerRemote() {
	if !m.remoteWanted() {
		return
	}
	gen := m.remote.connect()
	m.outstanding++
	ctx, calls, answers, stale := m.ctx, m.calls, m.answers, slices.Clone(m.stale)
	go func() {
		names, ok := calls.registerRemoteAll(ctx, stale)
		answers <- mcpAnswer{gen: gen, remote: true, ok: ok, names: names}
	}()
}

// remoteWanted says a connect has central servers to register or stale ones to remove.
func (m *mcpServers) remoteWanted() bool { return len(m.calls.cfg.remote) > 0 || len(m.stale) > 0 }

// answered applies a registration's answer, wherever it was read: the loop, a wait before a prompt or the stop. An
// older connect's registers nothing for the current one, but what it did at serve counts all the same (tookNames).
func (m *mcpServers) answered(a mcpAnswer) {
	m.outstanding--
	m.askDue = true
	if a.remote {
		m.tookNames(a.names)
		m.remote.answered(a.gen, a.ok)
		return
	}
	if m.flow.answered(a.gen, a.ok) {
		// A change into plan while the registration was in flight left the plan entry out.
		m.planDue = true
	}
}

// tookNames takes in what a registration of the central servers did at serve.
func (m *mcpServers) tookNames(n remoteNames) {
	for _, name := range n.registered {
		if m.remoteDone == nil {
			m.remoteDone = map[string]bool{}
		}
		m.remoteDone[name] = true
	}
	m.stale = slices.DeleteFunc(m.stale, func(name string) bool { return slices.Contains(n.removed, name) })
}

// settled returns what the answers applied since the last call leave to do, the first first: read the status
// (askMCP), sync the plan entry (syncPlan).
func (m *mcpServers) settled() (ask, plan bool) {
	ask, plan = m.askDue, m.planDue
	m.askDue, m.planDue = false, false
	return ask, plan
}

// await waits, at most mcpRetryTimeout, for the current connect's registration g while it is in flight. Every answer
// it reads is applied, the other registration's and an older connect's too.
func (m *mcpServers) await(g *registration) {
	if !g.inFlight {
		return
	}
	t := time.NewTimer(mcpRetryTimeout)
	defer t.Stop()
	for g.inFlight {
		select {
		case a := <-m.answers:
			m.answered(a)
		case <-t.C:
			return
		case <-m.ctx.Done():
			return
		}
	}
}

// mcpNeedsSync says the tools or the plan entry may not match the registration before a turn in mode: the server is
// not registered, or an entry was not left as it should be. A matching state costs no call.
func (m *mcpServers) mcpNeedsSync(mode event.PermissionMode) bool {
	return m.calls.cfg.command != nil && (!m.flow.ok || m.mcpHint != hintSet || m.planHint != m.planWant(mode))
}

// planWant is the state the plan entry should have: set in plan mode with the flow tool server registered, which an
// implementer or a reviewer never has.
func (m *mcpServers) planWant(mode event.PermissionMode) int {
	if m.calls.cfg.command != nil && m.flow.ok && mode == event.PermissionModePlan {
		return hintSet
	}
	return hintRemoved
}

// syncPlan makes the session's plan entry match the mode and the registration; a matching state costs no call. Only a
// hint, like the tools entry: a failed call is logged, and the next turn tries again.
func (m *mcpServers) syncPlan(ctx context.Context, mode event.PermissionMode) {
	want := m.planWant(mode)
	if m.planHint == want {
		return
	}
	var err error
	if want == hintSet {
		err = m.calls.client.SetInstruction(writes(ctx), m.sid, planInstructionKey, planInstruction)
	} else {
		err = m.calls.client.RemoveInstruction(writes(ctx), m.sid, planInstructionKey)
	}
	m.planHint = want
	if err != nil {
		m.planHint = hintUnknown
		m.calls.log.Warn("opencode plan instruction not updated", "set", want == hintSet, logging.Err(err))
	}
}

// syncMCP makes the session's tools entry match the registration, then the plan entry (syncPlan). One not in place
// since the last connect is waited for while it is in flight, and tried once more only when none is: never a second
// registration beside the connect's. Both waits are bounded by mcpRetryTimeout. The model is told of the server only
// when it is registered, and the entry is touched only when it does not match already (mcpHint). It is only a hint, so
// neither a failed removal nor a failed set stops the turn: the session then merely lacks it, and the next turn tries
// again.
func (m *mcpServers) syncMCP(mode event.PermissionMode) {
	defer m.syncPlan(m.ctx, mode) // last: it follows the registration as this leaves it
	m.await(&m.flow)
	if !m.flow.ok && !m.flow.inFlight {
		ctx, cancel := context.WithTimeout(m.ctx, mcpRetryTimeout)
		m.flow.ok = m.calls.registerFlow(ctx) // on the loop, like registerMCP's connect: no newer connect came between
		cancel()
	}
	if !m.flow.ok {
		if m.mcpHint == hintRemoved {
			return
		}
		m.mcpHint = hintRemoved
		if err := m.calls.client.RemoveInstruction(m.ctx, m.sid, toolsInstructionKey); err != nil {
			m.mcpHint = hintUnknown
			m.calls.log.Warn("opencode flow tools instruction not removed", logging.Err(err))
		}
		return
	}
	if m.mcpHint == hintSet {
		return
	}
	m.mcpHint = hintSet
	if err := m.calls.client.SetInstruction(m.ctx, m.sid, toolsInstructionKey, m.calls.cfg.toolsText); err != nil {
		m.mcpHint = hintUnknown
		m.calls.log.Warn("opencode flow tools instruction not set", logging.Err(err))
	}
}

// adopt brings the tools and plan entries of a session just found again or created in line: it holds whatever an
// earlier life left, of which this run knows nothing.
func (m *mcpServers) adopt(mode event.PermissionMode) {
	m.planHint = hintUnknown
	m.mcpHint = hintUnknown
	if m.calls.cfg.command != nil {
		m.syncMCP(mode)
		return
	}
	// A session without the server registered must not be told of it. The entry is only a hint, so a failed removal does
	// not stop the turn: the session then merely keeps it.
	if err := m.calls.client.RemoveInstruction(m.ctx, m.sid, toolsInstructionKey); err != nil {
		m.calls.log.Warn("opencode flow tools instruction not removed", logging.Err(err))
	}
	m.syncPlan(m.ctx, mode)
}

// syncRemote brings the central servers in before a prompt, the first one of a life included: serve builds a turn's
// tools from what is registered when the prompt arrives, so a prompt ahead of the connect's registration would run
// that turn without them. The registration in flight is waited for, and tried once more only when none is, as
// syncMCP does for flow; each wait bounded by mcpRetryTimeout. A timeout or failure is logged and the prompt goes
// out all the same: the servers are an addition, never a reason a turn cannot run.
func (m *mcpServers) syncRemote() {
	if !m.remoteWanted() || m.remote.ok {
		return
	}
	if m.remote.inFlight {
		m.await(&m.remote)
		if m.remote.ok || m.ctx.Err() != nil {
			return
		}
		if m.remote.inFlight {
			m.calls.log.Warn("opencode MCP servers still registering; the turn starts without waiting further")
			return
		}
	}
	ctx, cancel := context.WithTimeout(m.ctx, mcpRetryTimeout)
	defer cancel()
	names, ok := m.calls.registerRemoteAll(ctx, m.stale)
	m.tookNames(names)
	m.remote.ok = ok // on the loop, as syncMCP's: no newer connect came between
}

// unregister removes the flow tool server's registration when the host stops, which ends the directory's flowd mcp
// process (each session has its own directory); the next host start registers it again. Best effort, on a context
// of its own: the run's is cancelled by now. The registrations in flight answer first, so none lands after the removal
// and every name they registered is removed; a status read in flight ends first too, so nothing outlives the run.
// Only an idle session's host removes it (keep): when the host stops or restarts with something of the session
// still running on serve, that run goes on until the stop's interrupt lands, and its tool call in flight must not
// lose the process under it; the next host's connect registers again and finds the process running.
// The central servers go by the same rule, and only those this run registered: a name it never got through is not
// its to remove (serve may hold the directory's opencode.json entry under it).
func (m *mcpServers) unregister() {
	for m.outstanding > 0 {
		m.answered(<-m.answers)
	}
	if m.readDone != nil {
		<-m.readDone
	}
	if m.keep {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(m.ctx), mcpUnregisterTimeout)
	defer cancel()
	if m.calls.cfg.command != nil {
		if err := m.calls.client.UnregisterMCP(ctx, m.calls.cfg.dir, mcpName); err != nil {
			m.calls.log.Debug("opencode flow tool server not unregistered", logging.Err(err))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(m.remoteDone)) {
		if err := m.calls.client.UnregisterMCP(ctx, m.calls.cfg.dir, name); err != nil {
			m.calls.log.Debug("opencode MCP server not unregistered",
				append([]any{"server", name}, remoteErr(err)...)...)
		}
	}
}

// askMCP reads the directory's MCP servers' status in the background; the answer comes back into the loop
// (statusAnswered), which never waits for it, and unregister waits for the read's end, so none outlives the run. Only
// a run that registers MCP servers reports them: an implementer or a reviewer has none of its own. An implementer
// reads all the same, for its denies (foreignAnswered). An ask while a read is in flight is kept for once that one
// answered, since the read in flight may predate what the ask is for.
func (m *mcpServers) askMCP() {
	if (m.calls.cfg.command == nil && len(m.calls.cfg.remote) == 0 && !m.denyForeign()) || m.ctx.Err() != nil {
		return
	}
	if m.busy {
		m.again = true
		return
	}
	m.busy = true
	done := make(chan struct{})
	m.readDone = done
	ctx, client, dir, answers := m.ctx, m.calls.client, m.calls.cfg.dir, m.states
	go func() {
		defer close(done)
		states, err := client.MCPStatus(ctx, dir)
		select {
		case answers <- mcpStatusAnswer{states: states, err: err}:
		case <-ctx.Done(): // the host stops: the loop reads no more
		}
	}()
}

// mcpChanged reads the status again on serve's mcp.status.changed for the session's directory while it may still
// say pending. Measured on 2.6.3: a registration answers 204 with the server pending and connects behind it, and the
// frames (location.directory, data.server) follow each step of that, so without this read the chip would show
// pending until the first turn ends. A change once nothing was pending waits for the next registration or turn end,
// as before.
func (m *mcpServers) mcpChanged(env Envelope) {
	var f struct {
		Location struct {
			Directory string `json:"directory"`
		} `json:"location"`
	}
	if json.Unmarshal(env.Raw, &f) == nil && f.Location.Directory != "" && f.Location.Directory != m.calls.cfg.dir {
		return
	}
	if m.denyForeign() {
		// Every change: a server the parent registers, or one serve loads late, must be denied before it is used.
		m.askMCP()
		return
	}
	if m.sentOnce && !m.busy && !slices.ContainsFunc(m.sent, func(s event.McpServerState) bool {
		return s.Status == event.McpServerStatusPending
	}) {
		return
	}
	m.askMCP()
}

// statusAnswered sends the servers' status as mcp.status when it differs from what this run last sent. A failed read
// is only logged (a warning once a run): the next registration or turn end reads again. An implementer's read goes to
// its denies instead (foreignAnswered); grown is called when they grew, before a read that was asked for meanwhile.
func (m *mcpServers) statusAnswered(a mcpStatusAnswer, grown func()) {
	m.busy = false
	if m.again {
		m.again = false
		defer m.askMCP()
	}
	if m.denyForeign() {
		if m.foreignAnswered(a) {
			grown()
		}
		return
	}
	if a.err != nil {
		if m.ctx.Err() != nil {
			return
		}
		if !m.logged {
			m.logged = true
			m.calls.log.Warn("opencode MCP status not read", remoteErr(a.err)...)
		} else {
			m.calls.log.Debug("opencode MCP status not read", remoteErr(a.err)...)
		}
		return
	}
	servers := mcpStates(a.states, m.calls.cfg.remote)
	if m.sentOnce && slices.Equal(servers, m.sent) {
		return
	}
	if m.emit(adapterkit.Draft(event.KindMCPStatus, event.McpStatus{Servers: servers})) {
		m.sent, m.sentOnce = servers, true
	}
}

// mcpStates is serve's list as mcp.status carries it, sorted by name: every server serve lists, central when the
// start spec names it, and a central one serve does not list as unknown. Serve counts no tools.
func mcpStates(states []MCPState, central []RemoteMCP) []event.McpServerState {
	isCentral := make(map[string]bool, len(central))
	for _, s := range central {
		isCentral[s.Name] = true
	}
	listed := map[string]bool{}
	out := make([]event.McpServerState, 0, len(states)+len(central))
	for _, s := range states {
		if s.Name == "" || listed[s.Name] {
			continue
		}
		listed[s.Name] = true
		out = append(out, event.McpServerState{Name: s.Name, Status: mcpStatusOf(s.Status), Central: isCentral[s.Name],
			Error: s.Error})
	}
	for _, s := range central {
		if !listed[s.Name] {
			listed[s.Name] = true
			out = append(out, event.McpServerState{Name: s.Name, Status: event.McpServerStatusUnknown, Central: true})
		}
	}
	slices.SortFunc(out, func(a, b event.McpServerState) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// mcpStatusOf maps serve's status word; one it did not have on 2.6.3 is unknown.
func mcpStatusOf(s string) event.McpServerStatus {
	switch s {
	case "connected":
		return event.McpServerStatusConnected
	case "pending":
		return event.McpServerStatusPending
	case "disabled":
		return event.McpServerStatusDisabled
	case "failed":
		return event.McpServerStatusFailed
	case "needs_auth":
		return event.McpServerStatusNeedsAuth
	}
	return event.McpServerStatusUnknown
}

// denyForeign says the run denies the MCP servers of its directory: an implementer works in its parent's directory,
// where serve holds the parent's servers (one registration per name and directory). A reviewer's rules deny every
// tool already.
func (m *mcpServers) denyForeign() bool { return m.calls.cfg.implementer && m.calls.cfg.reviewer == "" }

// readForeignMCP reads, for an implementer, the MCP servers serve has for its directory into foreign, which its
// rules deny (withMCPDenies). A failed read is tried again like an empty one; an error only when no read succeeded,
// which fails the ensure: the implementer does not run without the denies.
func (m *mcpServers) readForeignMCP() error {
	if !m.denyForeign() {
		return nil
	}
	var last error
	read := false
	for i := range foreignTries {
		if i > 0 {
			t := time.NewTimer(foreignWait)
			select {
			case <-t.C:
			case <-m.ctx.Done():
				t.Stop()
				return m.ctx.Err()
			}
		}
		states, err := m.calls.client.MCPStatus(m.ctx, m.calls.cfg.dir)
		if err != nil {
			last = err
			m.calls.log.Debug("opencode MCP servers of the directory not read", remoteErr(err)...)
			continue
		}
		read = true
		m.foreign = foreignNames(m.foreign, states)
		if len(states) > 0 {
			return nil
		}
	}
	if read {
		return nil
	}
	m.calls.log.Warn("opencode MCP servers of the directory not read; the implementer does not start",
		remoteErr(last)...)
	return last
}

// foreignNames are the servers an implementer denies, sorted: those it denies already and every one of a status list
// but flow, whose tools its rules deny or ask already. The list only grows: a deny of a server that went is harmless,
// and a read that answers after a newer one must not take a deny away.
func foreignNames(held []string, states []MCPState) []string {
	names := slices.Clone(held)
	for _, s := range states {
		if s.Name != "" && s.Name != mcpName && !slices.Contains(names, s.Name) {
			names = append(names, s.Name)
		}
	}
	slices.Sort(names)
	return names
}

// foreignAnswered takes an implementer's status read behind a turn's end or an mcp.status.changed and reports whether
// it names a server the rules do not deny yet (the parent registered one, or serve loaded the directory late): the
// rules then go out again (applyForeign). A failed read keeps the rules as they are.
func (m *mcpServers) foreignAnswered(a mcpStatusAnswer) bool {
	if a.err != nil {
		if m.ctx.Err() == nil {
			m.calls.log.Debug("opencode MCP servers of the directory not read", remoteErr(a.err)...)
		}
		return false
	}
	names := foreignNames(m.foreign, a.states)
	if slices.Equal(names, m.foreign) {
		return false
	}
	m.foreign = names
	return true
}

// applyForeign sends the rules with the current denies to the session and childRules to its children; foreignUnset
// stays set until each of them took them, since a child left out would keep the tools of a server its parent is
// denied: a failed send is tried before the next prompt, which does not go out without it. A child the server no
// longer has (404) counts as done: it runs nothing, and waiting for it would hold back every prompt for good.
func (m *mcpServers) applyForeign(rules, childRules []Rule, children []string) bool {
	m.foreignUnset = true
	if err := m.calls.client.SetPermissions(m.ctx, m.sid, rules); err != nil {
		m.calls.log.Warn("opencode implementer rules with the directory's MCP servers not set", logging.Err(err))
		return false
	}
	taken := true
	for _, id := range children {
		if err := m.calls.client.SetPermissions(m.ctx, id, childRules); err != nil && !IsNotFound(err) {
			m.calls.log.Warn("opencode subagent rules not set", "session", id, logging.Err(err))
			taken = false
		}
	}
	m.foreignUnset = !taken
	return taken
}
