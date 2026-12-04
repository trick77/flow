package sandboxes

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/sandbox"
)

// MigrationPending reports whether the switch from the per-project sandboxes to the one sandbox is not finished: the
// one sandbox is not made by anyone but Migrate until then (its bring-up is sandbox_migration_blocked).
func (m *Manager) MigrationPending() bool {
	return m.Legacy != nil && !m.migDone.Load()
}

func errMigrationBlocked() error {
	return apitypes.Fail(apitypes.ErrorCodeSandboxMigrationBlocked,
		"the switch to one sandbox waits for every session to be archived and copied")
}

// legacyWork is the work directory of the per-project sandboxes, on their root filesystem.
const legacyWork = layout.Home + "/work"

// legacySpecFile is a session's spec.json in a per-project sandbox.
func legacySpecFile(sessionID string) string {
	return path.Join(layout.State, "sessions", sessionID, "spec.json")
}

// legacyInstance matches the per-project sandboxes' instance names.
var legacyInstance = regexp.MustCompile(`^flow-[0-9a-f]+$`)

// copyTimeout bounds one session's copy (its log and its spec), and its push into the one sandbox.
const copyTimeout = 5 * time.Minute

// pushStage is where a copy is pushed in the one sandbox before it is installed with flowd's owners: the file API
// would make every missing parent root's 0755, and the work volume's root and sessions directory are not.
const pushStage = layout.Run + "-migration"

// Migrate switches from the per-project sandboxes to the one sandbox, each step safe to run again after a Flow
// restart:
//
//	(a) every archived session of every old sandbox is copied into MigrationDir; refused while any session is not
//	    archived: worktrees lie on the old instances' root filesystems, never on a work volume, so an open session
//	    would lose its unpushed work. A failure here leaves everything as it is.
//	(b) each old instance is removed (its NIC and address with it), then its row;
//	(c) old-looking instances no row names (a project deleted before the migration cascaded its row) are logged;
//	(d) the one sandbox is brought up (work volume, its address, setup);
//	(e) the copies are pushed into it with flowd's owners and checked through its flowd;
//	(f) the copied sessions' pending cleanups are cleared: host and worktrees went with the old instances;
//	(g) MigrationDir goes, then legacy_sandboxes.
//
// MigrationDir exists from (b) on until (g): with no row left it says the switch is under way and resumes at (c).
// Without rows and without it there is nothing to switch (no old sandbox ever, or the switch done).
func (m *Manager) Migrate(ctx context.Context) error {
	if !m.MigrationPending() {
		return nil
	}
	m.migMu.Lock()
	defer m.migMu.Unlock()
	rows, err := m.Legacy.LegacyList(ctx)
	if err != nil {
		return fmt.Errorf("legacy sandboxes: %w", err)
	}
	if len(rows) == 0 && (m.MigrationDir == "" || !isDir(m.MigrationDir)) {
		return m.finishMigration(ctx)
	}
	if m.MigrationDir == "" || m.ActiveSessions == nil || m.ArchivedSessions == nil || m.CleanedUp == nil {
		return errors.New("one-sandbox migration not configured")
	}
	if len(rows) > 0 {
		n, err := m.ActiveSessions(ctx)
		if err != nil {
			return fmt.Errorf("open sessions: %w", err)
		}
		if n > 0 {
			m.Log.Debug("one-sandbox migration waits for every session to be archived", "open", n)
			return nil
		}
		copied := 0
		for _, l := range rows {
			k, err := m.migrateLegacy(ctx, l)
			if err != nil {
				return fmt.Errorf("one-sandbox migration, %s: %w", l.Instance, err)
			}
			copied += k
		}
		m.Log.Info("one-sandbox migration: every archived session copied", "copied", copied, "dir", m.MigrationDir)
		if err := os.MkdirAll(m.MigrationDir, 0o750); err != nil {
			return err
		}
		for _, l := range rows {
			if err := m.dropLegacy(ctx, l); err != nil {
				return fmt.Errorf("one-sandbox migration, removing %s: %w", l.Instance, err)
			}
		}
	}
	m.legacyOrphans(ctx)
	api, err := m.bringUp(ctx, true, true)
	if err != nil {
		return fmt.Errorf("one-sandbox migration, bring-up: %w", err)
	}
	ids, err := m.copies()
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := m.pushCopy(ctx, api, id); err != nil {
			return fmt.Errorf("one-sandbox migration, session %s: %w", id, err)
		}
	}
	for _, id := range ids {
		if err := m.CleanedUp(ctx, id); err != nil {
			return fmt.Errorf("one-sandbox migration, cleanup of session %s: %w", id, err)
		}
	}
	if err := os.RemoveAll(m.MigrationDir); err != nil {
		return err
	}
	m.Log.Info("one-sandbox migration done", "sessions", len(ids))
	return m.finishMigration(ctx)
}

// finishMigration drops legacy_sandboxes and lifts the block.
func (m *Manager) finishMigration(ctx context.Context) error {
	if err := m.Legacy.LegacyDrop(ctx); err != nil {
		return fmt.Errorf("legacy sandboxes: %w", err)
	}
	m.migDone.Store(true)
	m.changed()
	return nil
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// dropLegacy removes an old sandbox's instance, then its row: a row stays until its instance is gone, so a restart
// in between removes it again.
func (m *Manager) dropLegacy(ctx context.Context, l LegacySandbox) error {
	rctx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()
	if err := m.removeInstance(rctx, l.Instance); err != nil {
		return err
	}
	if err := m.Legacy.LegacyDelete(ctx, l.ID); err != nil {
		return err
	}
	m.Log.Info("old sandbox removed", "sandbox", l.Instance, "address", l.IPv4)
	return nil
}

// legacyOrphans logs the old-looking instances left once every row is gone. Never removed: Flow cannot tell one a
// project delete left behind from one that is not its own (a dev and a production Flow may share the project).
func (m *Manager) legacyOrphans(ctx context.Context) {
	states, err := m.Runtime.List(ctx)
	if err != nil {
		m.Log.Warn("one-sandbox migration: listing instances", "err", err)
		return
	}
	for _, st := range states {
		if legacyInstance.MatchString(st.Name) {
			m.Log.Warn("one-sandbox migration: old sandbox no row names, left as it is", "instance", st.Name,
				"status", st.Status, "hint", "remove it by hand if it is this Flow's")
		}
	}
}

// copies lists the complete copies in MigrationDir by session id (a temporary directory of a cut-off copy is not one).
func (m *Manager) copies() ([]string, error) {
	entries, err := os.ReadDir(m.MigrationDir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() && layout.ValidName(e.Name()) && !strings.HasPrefix(e.Name(), ".") {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}

// pushCopy puts one copy where flowd keeps a session's log and spec, with the owners and modes flowd gives them (the
// directory and log the agent's, the spec the agent's 0600), and checks flowd reads it back. A copy with nothing in
// it is skipped. Pushing again overwrites: a restart mid-way repeats it.
func (m *Manager) pushCopy(ctx context.Context, api flowdproto.API, id string) error {
	ctx, cancel := context.WithTimeout(ctx, copyTimeout)
	defer cancel()
	dir := filepath.Join(m.MigrationDir, id)
	log, err := readOptional(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		return err
	}
	spec, err := readOptional(filepath.Join(dir, "spec.json"))
	if err != nil {
		return err
	}
	if log == nil && spec == nil {
		return nil
	}
	stage := path.Join(pushStage, id)
	script := []string{"set -e", "install -d" + agentOwner + " -m 0750 " + layout.SessionLogDir(id)}
	var files []sandbox.File
	if log != nil {
		files = append(files, sandbox.File{Path: stage + "/events.jsonl", Content: log, Mode: 0o600})
		script = append(script, "install"+agentOwner+" -m 0644 "+stage+"/events.jsonl "+layout.EventLog(id))
	}
	if spec != nil {
		files = append(files, sandbox.File{Path: stage + "/spec.json", Content: spec, Mode: 0o600})
		script = append(script, "install"+agentOwner+" -m 0600 "+stage+"/spec.json "+layout.SessionSpecFile(id))
	}
	script = append(script, "rm -rf "+stage)
	if err := m.Runtime.Push(ctx, InstanceName, files...); err != nil {
		return fmt.Errorf("push: %w", err)
	}
	res, err := m.Runtime.Exec(ctx, InstanceName, sandbox.Command{Args: []string{"sh", "-c",
		strings.Join(script, "; ")}, Timeout: time.Minute})
	if err != nil {
		return fmt.Errorf("install: %w", err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("install: exit %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	if spec == nil {
		return nil // flowd knows no session without its spec
	}
	ss, err := api.Session(ctx, id)
	if err != nil {
		return fmt.Errorf("flowd does not read the copy: %w", err)
	}
	if want := int64(bytes.Count(log, []byte("\n"))); ss.LastSeq != want {
		return fmt.Errorf("flowd reads the copy to seq %d, not %d", ss.LastSeq, want)
	}
	return nil
}

// agentOwner is install's owner arguments for the agent user.
var agentOwner = " -o " + strconv.Itoa(layout.AgentUID) + " -g " + strconv.Itoa(layout.AgentGID)

func readOptional(p string) ([]byte, error) {
	b, err := os.ReadFile(p) //nolint:gosec // MigrationDir and a checked session id
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// KickMigrate makes GoMigrate run a pass now (an archive may have closed the last open session).
func (m *Manager) KickMigrate() {
	select {
	case m.kick() <- struct{}{}:
	default:
	}
}

func (m *Manager) kick() chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.migKick == nil {
		m.migKick = make(chan struct{}, 1)
	}
	return m.migKick
}

// GoMigrate runs Migrate at once, then every MigrateEvery and on every KickMigrate until it has finished, so the
// switch follows the last archive without a Flow restart. In the background: a pass with a bring-up takes minutes
// (setup scripts), and Flow serves meanwhile, the sandbox blocked. A failed pass is logged and tried again.
func (m *Manager) GoMigrate(ctx context.Context) {
	if !m.MigrationPending() {
		return
	}
	kick := m.kick()
	go func() {
		t := time.NewTicker(cmp.Or(m.MigrateEvery, time.Minute))
		defer t.Stop()
		for m.MigrationPending() {
			if err := m.Migrate(ctx); err != nil {
				m.Log.Error("one-sandbox migration failed", "err", err)
			}
			if !m.MigrationPending() {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			case <-kick:
			}
		}
	}()
}

// migrated reports whether a session's copy is complete: its directory appears only by the final rename.
func (m *Manager) migrated(id string) bool {
	fi, err := os.Stat(filepath.Join(m.MigrationDir, id))
	return err == nil && fi.IsDir()
}

// migrateLegacy copies the archived sessions of one old sandbox not copied yet and returns how many. Its instance is
// started only for that, on its old address and with its old flowd (never a delivery: the logs are read the way that
// flowd wrote them), and stopped again after. A token this seal key cannot open fails before the instance is touched.
func (m *Manager) migrateLegacy(ctx context.Context, l LegacySandbox) (int, error) {
	ids, err := m.ArchivedSessions(ctx, l.ProjectID)
	if err != nil {
		return 0, fmt.Errorf("archived sessions: %w", err)
	}
	var todo []string
	for _, id := range ids {
		if !layout.ValidName(id) {
			return 0, fmt.Errorf("session id %q is no directory name", id)
		}
		if !m.migrated(id) {
			todo = append(todo, id)
		}
	}
	if len(todo) == 0 {
		return 0, nil
	}
	token, err := m.Sealer.Open(l.FlowdToken)
	if err != nil {
		return 0, fmt.Errorf("flowd token unreadable with this seal key: %w", err)
	}
	st, err := m.Runtime.State(ctx, l.Instance)
	if errors.Is(err, sandbox.ErrNotFound) {
		// Nothing left to read: recorded as copied with nothing in it, or every pass would look again.
		m.Log.Warn("old sandbox gone, its archived sessions have nothing to copy", "sandbox", l.Instance,
			"sessions", len(todo))
		for _, id := range todo {
			if err := m.commitCopy(id, nil, nil); err != nil {
				return 0, err
			}
		}
		return len(todo), nil
	}
	if err == nil && st.Status == sandbox.StatusOther {
		st, err = m.poll(ctx, func() (sandbox.State, bool, error) {
			st, err := m.Runtime.State(ctx, l.Instance)
			return st, st.Status != sandbox.StatusOther, err
		})
	}
	if err != nil {
		return 0, err
	}
	addr, err := netip.ParseAddr(l.IPv4)
	if err != nil {
		return 0, fmt.Errorf("no address recorded: %q", l.IPv4)
	}
	if st.Status != sandbox.StatusRunning {
		if !m.Network.Configured() {
			return 0, errors.New("sandbox network not configured")
		}
		if err := m.start(ctx, st, m.Network.NIC(addr)); err != nil {
			return 0, err
		}
		defer func() {
			if err := m.Runtime.Stop(context.WithoutCancel(ctx), l.Instance, 30*time.Second); err != nil {
				m.Log.Warn("stopping an old sandbox after its copy", "sandbox", l.Instance, "err", err)
			}
		}()
	}
	if _, err := m.poll(ctx, func() (sandbox.State, bool, error) {
		st, err := m.Runtime.State(ctx, l.Instance)
		return st, st.IPv4 == addr.String(), err
	}); err != nil {
		return 0, fmt.Errorf("address %s not up in the guest: %w", addr, err)
	}
	api := m.Dialer.Dial(legacyEndpoint(l.Instance, addr.String(), string(token)))
	if err := m.legacyHello(ctx, api); err != nil {
		return 0, fmt.Errorf("hello: %w", err) // the error names flowd already
	}
	// A host left running (archived where Flow could not reach it) would write on past the LastSeq read below.
	for _, id := range todo {
		if err := api.StopSession(ctx, id, false); err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
			return 0, fmt.Errorf("stopping session %s: %w", id, err)
		}
	}
	m.Log.Info("copying archived sessions of an old sandbox; OpenCode drop markers are not copied",
		"sandbox", l.Instance, "sessions", len(todo))
	for _, id := range todo {
		if err := m.copySession(ctx, api, l, id); err != nil {
			return 0, fmt.Errorf("session %s: %w", id, err)
		}
	}
	return len(todo), nil
}

// LegacyAPI is the flowd of a project's old sandbox while the migration is pending: until Migrate ran, the hosts of
// the project's sessions run there, where Warm never looks. nil and no error when there is none (the migration done,
// the project without an old sandbox): the one sandbox is the session's. Like Migrate it only dials the old instance
// on its old address with its old token: never a start, a delivery or an ensure. ErrNotWarm when the instance is
// gone or stopped (nothing of the project runs); ErrMayRun when it runs without its address up yet, or in a state
// between.
func (m *Manager) LegacyAPI(ctx context.Context, projectID string) (flowdproto.API, error) {
	if !m.MigrationPending() {
		return nil, nil
	}
	rows, err := m.Legacy.LegacyList(ctx)
	if err != nil {
		return nil, fmt.Errorf("legacy sandboxes: %w", err)
	}
	for _, l := range rows {
		if l.ProjectID != projectID {
			continue
		}
		st, err := m.Runtime.State(ctx, l.Instance)
		switch {
		case errors.Is(err, sandbox.ErrNotFound):
			return nil, fmt.Errorf("%w: old sandbox %s is gone", ErrNotWarm, l.Instance)
		case err != nil:
			return nil, fmt.Errorf("%w: old sandbox %s: %w", ErrMayRun, l.Instance, err)
		case st.Status == sandbox.StatusStopped:
			return nil, fmt.Errorf("%w: old sandbox %s is stopped", ErrNotWarm, l.Instance)
		case st.Status != sandbox.StatusRunning || l.IPv4 == "" || st.IPv4 != l.IPv4:
			return nil, fmt.Errorf("%w: old sandbox %s is %s on %q", ErrMayRun, l.Instance, st.Status, st.IPv4)
		}
		token, err := m.Sealer.Open(l.FlowdToken)
		if err != nil {
			return nil, fmt.Errorf("old sandbox %s: flowd token unreadable with this seal key: %w", l.Instance, err)
		}
		return m.Dialer.Dial(legacyEndpoint(l.Instance, l.IPv4, string(token))), nil
	}
	return nil, nil
}

// legacyEndpoint is an old sandbox's flowd: it was never redeployed and speaks the protocol of its day, so the
// connection accepts flowdproto.LegacyProtocol (only the calls that kept their shape go to it).
func legacyEndpoint(instance, ipv4, token string) flowdproto.Endpoint {
	return flowdproto.Endpoint{Sandbox: instance, Address: net.JoinHostPort(ipv4, strconv.Itoa(flowdproto.Port)),
		Token: token, MinProtocol: flowdproto.LegacyProtocol}
}

// legacyHello waits for an old flowd to answer. Not hello: what an old flowd reports must not reach the sandbox's
// state (its Claude login). A flowd outside LegacyProtocol..Protocol fails at once.
func (m *Manager) legacyHello(ctx context.Context, api flowdproto.API) error {
	deadline := time.Now().Add(m.Wait)
	for {
		hctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err := api.Hello(hctx)
		cancel()
		if err == nil || errors.Is(err, flowdproto.ErrUnauthorized) || errors.Is(err, flowdproto.ErrProtocol) ||
			time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.Poll):
		}
	}
}

// copySession copies one session's log and spec from its old flowd. One that flowd does not know has nothing to copy.
func (m *Manager) copySession(ctx context.Context, api flowdproto.API, l LegacySandbox, id string) error {
	ctx, cancel := context.WithTimeout(ctx, copyTimeout)
	defer cancel()
	ss, err := api.Session(ctx, id)
	if errors.Is(err, flowdproto.ErrNotFound) {
		m.Log.Info("archived session unknown to its old sandbox, nothing to copy", "sandbox", l.Instance, "session", id)
		return m.commitCopy(id, nil, nil)
	}
	if err != nil {
		return err
	}
	log, err := pullLog(ctx, api, id, ss.LastSeq)
	if err != nil {
		return err
	}
	res, err := m.Runtime.Exec(ctx, l.Instance, sandbox.Command{Args: []string{"cat", legacySpecFile(id)},
		Timeout: 30 * time.Second})
	if err != nil {
		return fmt.Errorf("spec: %w", err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("spec: exit %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	spec, err := rewriteSpec(res.Stdout, func() (string, error) {
		p, err := m.Projects.Get(ctx, l.ProjectID)
		return p.Dir, err
	})
	if err != nil {
		return fmt.Errorf("spec: %w", err)
	}
	return m.commitCopy(id, log, spec)
}

// pullLog reads a session's durable events 1..lastSeq as log lines. A stream that catches up before lastSeq is a
// torn log and fails.
func pullLog(ctx context.Context, api flowdproto.API, id string, lastSeq int64) ([]byte, error) {
	var buf bytes.Buffer
	var last int64
	if lastSeq <= 0 {
		return buf.Bytes(), nil
	}
	for e, err := range api.Events(ctx, id, 0) {
		if err != nil {
			return nil, fmt.Errorf("events: %w", err)
		}
		if e.Kind == event.KindStreamCaughtUp {
			break
		}
		if e.Seq <= 0 {
			continue
		}
		line, err := e.Line()
		if err != nil {
			return nil, err
		}
		buf.Write(line)
		last = e.Seq
		if last >= lastSeq {
			break
		}
	}
	if last != lastSeq {
		return nil, fmt.Errorf("log ends at seq %d, flowd reports %d", last, lastSeq)
	}
	return buf.Bytes(), nil
}

// commitCopy writes a session's copy into a temporary directory, checks the log is gapless from 1, and renames it
// into place: a copy directory is complete or absent. nil log and spec: nothing to copy, an empty directory.
func (m *Manager) commitCopy(id string, log, spec []byte) error {
	if err := os.MkdirAll(m.MigrationDir, 0o750); err != nil {
		return err
	}
	tmp := filepath.Join(m.MigrationDir, "."+id+".tmp")
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.Mkdir(tmp, 0o750); err != nil {
		return err
	}
	if log != nil {
		events := filepath.Join(tmp, "events.jsonl")
		if err := os.WriteFile(events, log, 0o600); err != nil {
			return err
		}
		if err := checkLog(events); err != nil {
			_ = os.RemoveAll(tmp)
			return err
		}
	}
	if spec != nil {
		if err := os.WriteFile(filepath.Join(tmp, "spec.json"), spec, 0o600); err != nil {
			return err
		}
	}
	return os.Rename(tmp, filepath.Join(m.MigrationDir, id))
}

// checkLog opens a copied log as flowd will and refuses one that is not seq 1..n without gaps or lost lines.
func checkLog(file string) error {
	before, err := os.Stat(file)
	if err != nil {
		return err
	}
	w, events, err := eventlog.Open(file)
	if err != nil {
		return fmt.Errorf("log: %w", err)
	}
	_ = w.Close()
	for i, e := range events {
		if e.Seq != int64(i)+1 {
			return fmt.Errorf("log: seq %d at line %d", e.Seq, i+1)
		}
	}
	// Open cuts an unreadable last line.
	if after, err := os.Stat(file); err != nil || after.Size() != before.Size() {
		return fmt.Errorf("log: torn after seq %d", len(events))
	}
	return nil
}

// rewriteSpec moves a spec's paths from the old sandboxes' work directory to the work volume: dir, cwd and every
// worktree's path. A spec from before project directories has its session directories right under the old work
// directory: they move into the project's (projectDir, from the database), which the spec then names. Fields this
// build does not know are kept.
func rewriteSpec(raw []byte, projectDir func() (string, error)) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var spec map[string]any
	if err := dec.Decode(&spec); err != nil {
		return nil, err
	}
	if spec == nil {
		return nil, errors.New("empty spec")
	}
	sess, _ := spec["session"].(map[string]any)
	to := layout.Work
	if dir, _ := sess["projectDir"].(string); dir == "" {
		dir, err := projectDir()
		if err != nil {
			return nil, fmt.Errorf("project dir: %w", err)
		}
		if !layout.ValidProjectDir(dir) {
			return nil, fmt.Errorf("project dir %q", dir)
		}
		if sess == nil {
			sess = map[string]any{}
			spec["session"] = sess
		}
		sess["projectDir"], to = dir, layout.ProjectWork(dir)
	}
	move := func(v any) any {
		s, ok := v.(string)
		if !ok {
			return v
		}
		if s == legacyWork {
			return to
		}
		if rest, ok := strings.CutPrefix(s, legacyWork+"/"); ok {
			return path.Join(to, rest)
		}
		return s
	}
	for _, k := range []string{"dir", "cwd"} {
		if v, ok := spec[k]; ok {
			spec[k] = move(v)
		}
	}
	if wts, ok := spec["worktrees"].([]any); ok {
		for _, w := range wts {
			if wt, ok := w.(map[string]any); ok {
				if v, ok := wt["path"]; ok {
					wt["path"] = move(v)
				}
			}
		}
	}
	return json.Marshal(spec)
}
