package course

import (
	"cmp"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/versions"
)

// deployDone is the state of a run the server's agent reported done.
const deployDone = "done"

// deployFailed is the state of a run the server's agent reported failed.
const deployFailed = "failed"

// deployRunning is the state of a run that had not ended when the tool answered.
const deployRunning = "running"

// deployLine is the first line of a deploy answer about one run, as sessions' runText writes it:
// deploy <id> <state> <server> <project>/<service>[ <before> -> <after>].
var deployLine = regexp.MustCompile(`^deploy (\S+) (done|failed|running) (.+) (\S*)/(\S*)(?: (\S+) -> (\S+))?$`)

// listedRun is a target's last run in the list of targets (sessions' deployTargets): ... last deploy <id> <state>,
// the state as the agent sent it (spaces kept).
var listedRun = regexp.MustCompile(` last deploy (\S+)`)

// listedTarget is one line of the list of targets with a last run: <server> <project>/<service> <image>
// version=<version> <state>[...] last deploy <id> <state>, the version the target runs now.
var listedTarget = regexp.MustCompile(`^(.+) (\S*)/(\S*) \S+ version=(\S+) .* last deploy (\S+) (.+)$`)

// listedHealth is the line of a listed target that runs and passes its health check, with a last run or without. One
// without a check has no health in its line, which proves nothing.
var listedHealth = regexp.MustCompile(`^(.+) (\S*)/(\S*) \S+ version=(\S+) running/healthy(?: last deploy .*)?$`)

// targetLine is any target's line in that list, with a last run or without. The list names only the project's own.
var targetLine = regexp.MustCompile(`^.+ \S*/\S* \S+ version=\S+ `)

// unlabelled is in the line of a target not known to carry the deploy label, by the agent's reason; stopped in one
// that is only when it was never deployed (deploy's Target.Labelled).
var (
	unlabelled = regexp.MustCompile(` not deployable: (?:self|no_label)(?: |$)`)
	stopped    = regexp.MustCompile(` not deployable: not_running(?: |$)`)
)

// listedImage is any target's line in that list, with its image.
var listedImage = regexp.MustCompile(`^(.+ \S*/\S*) (\S+) version=\S+ `)

// seeImages keeps the images of a list of targets, in place of the last list's; an answer that lists none (a run's)
// changes nothing.
func (f *Fold) seeImages(output string) {
	images := map[string]string{}
	for l := range strings.Lines(output) {
		if m := listedImage.FindStringSubmatch(l); m != nil {
			images[m[1]] = m[2]
		}
	}
	if len(images) > 0 {
		f.images = images
	}
}

// publishedFrom reports whether image is repo's ("owner/name") own: ghcr.io/<owner>/<name>. Not one with a -suffix,
// which deploy.Owners takes for the repository's too: it may be another repository's of the project
// (trick77/ship-kit beside trick77/ship), and a session host does not know them all.
func publishedFrom(image, repo string) bool {
	image, _, _ = strings.Cut(strings.ToLower(image), "@")
	if i := strings.LastIndexByte(image, ':'); i > strings.LastIndexByte(image, '/') {
		image = image[:i]
	}
	return image == "ghcr.io/"+strings.ToLower(repo)
}

// OwnRelease is a release workflow run a command of this session dispatched, and its repository.
type OwnRelease struct{ Repo, Run string }

// OwnReleases are the cycle's releases a deploy to the target may be of: dispatched by a command of this session, in
// the repository that publishes the image the last list of targets named for it, no merge since. How the run ended
// and which version it made is GitHub's and origin's to say, not the fold's: a tag that holds the merge may be
// another session's.
func (f *Fold) OwnReleases(server, project, service string) []OwnRelease {
	image := f.images[server+" "+project+"/"+service]
	if image == "" || f.spec {
		return nil
	}
	var out []OwnRelease
	look := func(repo string, unreleased bool, rel *event.CourseRelease) {
		if rel != nil && !unreleased && f.ownRuns[rel.Run] && publishedFrom(image, repo) &&
			strings.HasPrefix(strings.ToLower(rel.Run), "https://github.com/"+strings.ToLower(repo)+"/actions/") {
			out = append(out, OwnRelease{Repo: repo, Run: rel.Run})
		}
	}
	look(f.mainRepo(), f.unreleased, f.sh.release)
	for _, o := range f.others {
		look(o.repo, o.unreleased, o.rel)
	}
	return out
}

// provesTarget reports whether the answer of call c says the project has a target: a start had a run, or a call that
// is no run's answer listed a labelled one.
func provesTarget(c deployCall, output string) bool {
	if _, run := deployRun(output); run {
		return c.start
	}
	for l := range strings.Lines(output) {
		l = strings.TrimRight(l, "\r\n")
		if targetLine.MatchString(l) && !unlabelled.MatchString(l) &&
			(!stopped.MatchString(l) || listedRun.MatchString(l)) {
			return true
		}
	}
	return false
}

// lostAnswer is in the deploy tool's answer when the connection to flowd stood and the answer was lost: the start may
// have started a run all the same. When flowd could not be reached at all, the answer says nothing was started and
// carries no marker; a refusal (busy, not deployable, …) started none either.
const lostAnswer = "(flowd_unreachable)"

// startRefused is in the answer to a start that proves no run began: the codes of a refusal ("code: detail", mcp's
// relay; sessions' deployErr), its two failures before the agent was asked to start, flowd's bare ones, and what the
// tool server and Claude Code say of a call that never went out. Any other error proves nothing: "upstream: the deploy
// server could not be asked" also stands for a start request that timed out after the agent took it.
var startRefused = regexp.MustCompile(
	`(?:^|[\s>])(?:conflict|not_found|forbidden|invalid_request|not_implemented): ` +
		`|no deploy agent answers at that server's URL|the server's token is unreadable|nothing was started` +
		`|^(?:invalid|unauthorized)$|^The arguments do not fit|^A deploy needs |^This session cannot start sessions` +
		`|InputValidationError|^Permission for this action was denied`)

// beganNoRun reports whether a start that ended with this status and answer began no run for sure.
func beganNoRun(status event.ToolStatus, output string) bool {
	return status == event.ToolStatusDenied || status == event.ToolStatusError &&
		!strings.Contains(output, lostAnswer) && startRefused.MatchString(output)
}

// runLine is a run as the first line of a deploy answer names it; before and after are "" when the line has no
// versions, "?" when one is not known.
type runLine struct {
	id, state, server, project, service, before, after string
}

// deployRun reads the run of a deploy answer, ok only when its first line is a run's.
func deployRun(output string) (runLine, bool) {
	first, _, _ := strings.Cut(output, "\n")
	m := deployLine.FindStringSubmatch(strings.TrimRight(first, "\r"))
	if m == nil {
		return runLine{}, false
	}
	return runLine{id: m[1], state: m[2], server: m[3], project: m[4], service: m[5], before: m[6],
		after: m[7]}, true
}

// deployCall is a deploy or deploy_status call running: whether it is a start, when it began, and whether it is stale (it began
// before a release, merge or new cycle that came while it ran). A start keeps the target and version it named.
type deployCall struct {
	start                             bool
	at                                time.Time
	stale                             bool
	server, project, service, version string
}

// deployStarted reads a deploy call's input. A start is a call without id that names a project or a service. The
// targets and a run are read with deploy_status, never a start (its caller clears start); older logs carry both as a
// deploy call, without arguments and with an id (a status query, whatever else is set).
func deployStarted(input json.RawMessage, at time.Time) deployCall {
	var in struct {
		ID      string `json:"id"`
		Server  string `json:"server"`
		Project string `json:"project"`
		Service string `json:"service"`
		Version string `json:"version"`
	}
	_ = json.Unmarshal(input, &in)
	return deployCall{start: in.ID == "" && (in.Project != "" || in.Service != ""), at: at, server: in.Server,
		project: in.Project, service: in.Service, version: in.Version}
}

// claims reports whether r can be the run of start c, whose answer was lost: no call that began before c had it in
// its answer, the same server (as c named it: a server named by id, which the answer prints by name, claims
// nothing), the same target, and the version c asked for. A start without a version claims nothing: the lost call may
// never have reached Flow, and only the asked version tells its run from an older one of the target.
func (f *Fold) claims(c deployCall, r runLine) bool {
	if seen, ok := f.runsSeen[r.id]; ok && seen.Before(c.at) {
		return false
	}
	return c.version != "" && c.server == r.server && (c.project == "" || c.project == r.project) &&
		(c.service == "" || c.service == r.service) &&
		versions.Same(c.version, r.after)
}

// listedClaim finds in the list of targets call c answered the last runs the open starts claim, ended done, their
// target now running the version the start asked for: after a self deploy the agent cannot know the run's id, the list
// is all it reads. A failed or rolled back run keeps the old version and claims nothing here. The version is the
// target's, not the run's: a done run of the same version by someone else, never named to this session, is taken too.
// Accepted: the step stands for the released version running on the target, and it does.
func (f *Fold) listedClaim(c deployCall, output string) []runLine {
	var out []runLine
	for l := range strings.Lines(output) {
		m := listedTarget.FindStringSubmatch(strings.TrimRight(l, "\r\n"))
		if m == nil || m[6] != deployDone {
			continue
		}
		r := runLine{id: m[5], state: m[6], server: m[1], project: m[2], service: m[3], after: m[4]}
		if f.claim(c, r) {
			out = append(out, r)
		}
	}
	return out
}

// claim gives run r, named in the answer of call c, to the open start it can be the run of (claims), the latest of
// them; false: none. A call begun before the start names only runs that were there before it. A run of the session's
// already is claimed by no other start.
func (f *Fold) claim(c deployCall, r runLine) bool {
	if _, known := f.deployRuns[r.id]; known {
		return false
	}
	for i := len(f.openStarts) - 1; i >= 0; i-- {
		s := f.openStarts[i]
		if c.at.Before(s.at) || !f.claims(s, r) {
			continue
		}
		f.deployRuns[r.id] = s
		f.openStarts = slices.Delete(f.openStarts, i, i+1)
		f.supersede(s, r)
		return true
	}
	return false
}

// listedHealthy finds in a list of targets those whose last run of the session's was reported failed and that are now
// healthy on what its start asked for or on a newer release (versions.Reached), whoever's run is the target's last:
// the agent gives up on a container slower than its health check allows, or finds a newer version than asked, and
// nothing ever corrects the run. The run is then done, on the version the target runs.
func (f *Fold) listedHealthy(output string) []runLine {
	var out []runLine
	for l := range strings.Lines(output) {
		m := listedHealth.FindStringSubmatch(strings.TrimRight(l, "\r\n"))
		if m == nil {
			continue
		}
		i := slices.IndexFunc(f.deployTargets, func(t deployTarget) bool {
			return t.state == deployFailed && t.server == m[1] && t.project == m[2] && t.service == m[3]
		})
		if i < 0 {
			continue
		}
		if t := f.deployTargets[i]; versions.Reached(f.deployRuns[t.run].version, t.before, m[4]) {
			out = append(out, runLine{id: t.run, state: deployDone, server: m[1], project: m[2], service: m[3],
				after: m[4]})
		}
	}
	return out
}

// seeRuns records the runs answer names, in its first line or as targets' last runs, at the begin of the call that
// had them (they were there by then).
func (f *Fold) seeRuns(output string, at time.Time) {
	ids := []string{}
	if r, ok := deployRun(output); ok {
		ids = append(ids, r.id)
	}
	for _, m := range listedRun.FindAllStringSubmatch(output, -1) {
		ids = append(ids, m[1])
	}
	for _, id := range ids {
		if _, ok := f.runsSeen[id]; !ok {
			f.runsSeen[id] = at
		}
	}
}

// deployFinished takes a deploy call's end: a start's answer makes its run this session's (from the call's begin) and
// its target's last; an answer on a run of this session tells how its target stands (deployTold), a pass of the step
// from m (the call's start) when the run is done. The step follows from the targets (stampDeploy). A stale call's
// answer records nothing but that the project has a target (targetSeen).
//
// A start whose answer names no run may still have started one: Flow deploying itself restarts under the call, the
// new flowd drops it and the tool answers flowd_unreachable while the run goes on; the agent may have taken a request
// Flow got no answer to; an interrupted call's run goes on too. It stays open (openStarts): the next run of its server,
// target and asked version a later answer reports, no call begun before the start had named, is taken as that start's
// (claims). One refused started none: what stood before stands.
//
// A target's failed run is done once a later list shows the target healthy on the asked version or a newer one
// (listedHealthy), and stays done: a status query goes on answering failed.
func (f *Fold) deployFinished(c deployCall, status event.ToolStatus, output string, m mark, at time.Time) {
	ok := status == event.ToolStatusOk
	defer f.seeRuns(output, c.at) // after the claim: a run first named in this answer is not one seen before
	if provesTarget(c, output) {
		f.targetSeen = true
	}
	if ok && !c.start {
		f.seeImages(output)
	}
	if c.stale {
		return
	}
	r, found := deployRun(output)
	switch {
	case found && c.start:
		if _, known := f.deployRuns[r.id]; !known {
			f.deployRuns[r.id] = c
		}
		f.supersede(c, r)
		f.deployTold(r, ok, m, at)
	case found:
		f.claim(c, r)
		f.deployTold(r, ok, m, at)
	case c.start && !beganNoRun(status, output):
		f.leaveOpen(c)
	case !c.start:
		claimed, healthy := f.listedClaim(c, output), f.listedHealthy(output)
		for _, l := range slices.Concat(claimed, healthy) {
			f.deployTold(l, ok, m, at)
		}
		f.deployLate = len(claimed) == 0 && len(healthy) > 0
	}
	f.stampDeploy()
}

// deployShown reports whether the course lists the deploy step: once the session called deploy or deploy_status in a
// project with a target. The call alone says nothing: the agent lists the targets (deploy_status, in older logs deploy
// without arguments) after every release, in a project that deploys nowhere too. An answer that proves a target counts without Deployable, which stays false for the host's life when a
// deploy server did not answer at its start or the target came later.
func (f *Fold) deployShown() bool {
	return f.deploySeen && (f.Deployable || f.targetSeen)
}

// deploying reports whether tool is a deploy or deploy_status call running.
func (f *Fold) deploying(tool string) bool {
	_, ok := f.deploys[tool]
	return ok
}

// forgetDeploys drops the runs this session started and marks its deploy calls running stale: a new release, merge
// or cycle is deployed by a later start. A stale call stays known, so its end is still taken as a deploy call's.
func (f *Fold) forgetDeploys() {
	for tool, c := range f.deploys {
		c.stale = true
		f.deploys[tool] = c
	}
	f.deployRuns = map[string]deployCall{}
	f.failedRuns, f.openStarts, f.deployTargets = nil, nil, nil
	f.stampDeploy()
}

// maxDeploys bounds each list of a release's deploys (deployTargets, openStarts, failedRuns): beyond it the oldest
// goes, of the targets a done one first, so that forgetting one never makes the step done.
const maxDeploys = 64

// deployTarget is a target the session deployed in the current release, by the last of its own starts there: that
// start's run, when the start began, the run's state (deployDone, deployFailed, deployRunning) and when an answer
// first told it. before: the version the target ran before the run, as its last answer said. counted: the run's pass of
// the step is recorded.
type deployTarget struct {
	server, project, service    string
	run, state, version, before string
	began, at                   time.Time
	counted                     bool
}

// deployTold takes an answer on run r of the session's (another's changes nothing): its target's state when r is the
// target's last run, a pass of the step from m when it is done. ok: the call ended ok; one that did not tells no done
// run.
func (f *Fold) deployTold(r runLine, ok bool, m mark, at time.Time) {
	start, mine := f.deployRuns[r.id]
	if !mine {
		return
	}
	began := start.at
	f.targetSeen = true // a lost start's run, claimed from a query
	if r.state == deployFailed && slices.ContainsFunc(f.deployTargets, func(o deployTarget) bool {
		return o.run == r.id && o.state == deployDone
	}) {
		return // found healthy since
	}
	if r.state == deployFailed && !slices.Contains(f.failedRuns, r.id) {
		f.deployFails++ // a run found failed now, not a later answer on one that was already
		f.failedRuns = append(f.failedRuns, r.id)
		f.failedRuns = slices.Delete(f.failedRuns, 0, max(len(f.failedRuns)-maxDeploys, 0))
	}
	// The tool writes a version it does not know as "?": the event leaves it out.
	version := r.after
	if version == "?" {
		version = ""
	}
	state := r.state
	if state == deployDone && !ok {
		state = deployRunning
	}
	t := deployTarget{server: r.server, project: r.project, service: r.service, run: r.id, state: state,
		version: version, before: r.before, began: began, at: at}
	i := slices.IndexFunc(f.deployTargets, func(o deployTarget) bool {
		return o.run == r.id || o.server == r.server && o.project == r.project && o.service == r.service
	})
	if i >= 0 {
		was := f.deployTargets[i]
		switch {
		case was.run != r.id && began.Before(was.began):
			return // an older run of the target
		case was.run == r.id && state == deployRunning && was.state != deployRunning:
			return // answered late: the run has ended
		case was.run == r.id && state == was.state:
			t = was // told already: its time stays
			t.version, t.before = cmp.Or(version, was.version), r.before
		case was.run == r.id:
			t.counted = was.counted
		}
	}
	if t.state == deployDone && !t.counted && f.deployCounts(t) {
		f.steps[event.CourseStepIdDeploy].rounds = max(f.steps[event.CourseStepIdDeploy].rounds, 1)
		f.addRepoSpan(event.CourseStepIdDeploy, "", m, at)
		t.counted = true
	}
	if i >= 0 && f.deployTargets[i].run == t.run && f.deployTargets[i].state == t.state {
		f.deployTargets[i] = t
		return
	}
	if i >= 0 {
		f.deployTargets = slices.Delete(f.deployTargets, i, i+1)
	}
	f.deployTargets = append(f.deployTargets, t) // the last answered last
	if len(f.deployTargets) > maxDeploys {
		old := max(slices.IndexFunc(f.deployTargets, func(o deployTarget) bool { return o.state == deployDone }), 0)
		f.deployTargets = slices.Delete(f.deployTargets, old, old+1)
	}
}

// deployCounts reports whether a target's run deploys the current release: it began after that release was done, and
// no merge put the release back to pending with no new one done.
func (f *Fold) deployCounts(t deployTarget) bool {
	rel := f.steps[event.CourseStepIdRelease]
	return !f.anyUnreleased() && (rel.state != event.CourseStateDone || t.began.After(rel.at))
}

// leaveOpen keeps a start that ended without naming a run, by when the starts began.
func (f *Fold) leaveOpen(c deployCall) {
	f.openStarts = append(f.openStarts, c)
	slices.SortStableFunc(f.openStarts, func(a, b deployCall) int { return a.at.Compare(b.at) })
	f.openStarts = slices.Delete(f.openStarts, 0, max(len(f.openStarts)-maxDeploys, 0))
}

// supersede drops the open starts of the target start c was answered for with run r, begun no later than c: the
// target's last start is c. A start may name its server by id, the answer names it: c's own word matches it too.
func (f *Fold) supersede(c deployCall, r runLine) {
	f.openStarts = slices.DeleteFunc(f.openStarts, func(s deployCall) bool {
		return !s.at.After(c.at) && (s.server == r.server || s.server == c.server) &&
			(s.project == "" || s.project == r.project) && (s.service == "" || s.service == r.service)
	})
}

// deploysGone ends the deploy calls still open with their turn, unanswered: a start's run may go on (openStarts).
func (f *Fold) deploysGone() {
	for _, tool := range slices.Sorted(maps.Keys(f.deploys)) {
		if c := f.deploys[tool]; c.start && !c.stale {
			f.leaveOpen(c)
		}
	}
	clear(f.deploys)
	f.stampDeploy()
}

// stampDeploy derives the deploy step from the release's deploys: done, at the last answer that told a target done,
// when every target's last run is done and counts for the release (deployCounts), no start is out and none is left
// open; else pending.
func (f *Fold) stampDeploy() {
	done := len(f.deployTargets) > 0 && len(f.openStarts) == 0
	for _, c := range f.deploys {
		done = done && (!c.start || c.stale)
	}
	var at time.Time
	for _, t := range f.deployTargets {
		done = done && t.state == deployDone && f.deployCounts(t)
		if t.at.After(at) {
			at = t.at
		}
	}
	if !done {
		f.reset(event.CourseStepIdDeploy)
		return
	}
	s := f.steps[event.CourseStepIdDeploy]
	s.state, s.at, s.rounds = event.CourseStateDone, at, max(s.rounds, 1)
}

// Deploy is the deploy to show of the release's targets: the last found failed, else the last still running, else the
// last answered (nil: none, or a release, merge or cycle since).
func (f *Fold) Deploy() *event.CourseDeploy {
	if len(f.deployTargets) == 0 {
		return nil
	}
	t := f.deployTargets[len(f.deployTargets)-1]
	for _, state := range []string{deployRunning, deployFailed} { // failed last: it overrules running
		for _, o := range f.deployTargets {
			if o.state == state {
				t = o
			}
		}
	}
	return &event.CourseDeploy{State: event.CourseDeployState(t.state), Version: t.version, Server: t.server,
		Target: t.project + "/" + t.service, At: t.at}
}
