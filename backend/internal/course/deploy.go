package course

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/trick77/flow/internal/event"
)

// deployDone is the state of a run the server's agent reported done.
const deployDone = "done"

// deployFailed is the state of a run the server's agent reported failed.
const deployFailed = "failed"

// deployLine is the first line of a deploy answer about one run, as sessions' runText writes it:
// deploy <id> <state> <server> <project>/<service>[ <before> -> <after>].
var deployLine = regexp.MustCompile(`^deploy (\S+) (done|failed|running) (.+) (\S*)/(\S*)(?: (\S+) -> (\S+))?$`)

// listedRun is a target's last run in the list of targets (sessions' deployTargets): ... last deploy <id> <state>,
// the state as the agent sent it (spaces kept).
var listedRun = regexp.MustCompile(` last deploy (\S+)`)

// listedTarget is one line of the list of targets with a last run: <server> <project>/<service> <image>
// version=<version> <state>[...] last deploy <id> <state>, the version the target runs now.
var listedTarget = regexp.MustCompile(`^(.+) (\S*)/(\S*) \S+ version=(\S+) (.*) last deploy (\S+) (.+)$`)

// listedUp is the state of a listed target that runs and passes its health check. One without a check has no health
// in its line, which proves nothing.
const listedUp = "running/healthy"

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
		sameVersion(c.version, r.after)
}

// sameVersion compares two versions, a leading v aside.
func sameVersion(a, b string) bool {
	return strings.TrimPrefix(a, "v") == strings.TrimPrefix(b, "v")
}

// listedClaim finds in a list of targets the last run the lost start claims, ended done, its target now running the
// version the start asked for: after a self deploy the agent cannot know the run's id, the list is all it reads. A
// failed or rolled back run keeps the old version and claims nothing here. The version is the target's, not the
// run's: a done run of the same version by someone else, never named to this session, is taken too. Accepted: the
// step stands for the released version running on the target, and it does.
func (f *Fold) listedClaim(output string) (runLine, bool) {
	for _, l := range strings.Split(output, "\n") {
		m := listedTarget.FindStringSubmatch(strings.TrimRight(l, "\r"))
		if m == nil || m[7] != deployDone {
			continue
		}
		r := runLine{id: m[6], state: m[7], server: m[1], project: m[2], service: m[3], after: m[4]}
		if f.claims(*f.lostStart, r) {
			return r, true
		}
	}
	return runLine{}, false
}

// listedHealthy finds in a list of targets the session's last run, reported failed, its target now healthy on the
// version the start asked for: the agent gives up on a container slower than its health check allows, the container
// comes up all the same, and nothing ever corrects the run. The run is then done. A rolled back target runs another
// version; a start that asked for none leaves nothing to compare. Nor does a run from the asked version, or from one
// not known: the healthy container may be the old one, never replaced.
func (f *Fold) listedHealthy(output string) (runLine, bool) {
	asked, before := f.deployRuns[f.deployedRun].version, f.deployedBefore
	if f.deployed == nil || f.deployed.State != event.CourseDeployStateFailed || asked == "" || before == "" ||
		before == "?" || sameVersion(asked, before) {
		return runLine{}, false
	}
	for l := range strings.Lines(output) {
		m := listedTarget.FindStringSubmatch(strings.TrimRight(l, "\r\n"))
		if m != nil && m[6] == f.deployedRun && m[7] == deployFailed && m[5] == listedUp &&
			m[1] == f.deployed.Server && m[2]+"/"+m[3] == f.deployed.Target && sameVersion(asked, m[4]) {
			return runLine{id: m[6], state: deployDone, server: m[1], project: m[2], service: m[3], after: m[4]}, true
		}
	}
	return runLine{}, false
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

// deployFinished takes a deploy call's end: a start's answer makes its run this session's (from the call's begin);
// a run of this session reported done stamps the step, its pass from m (the call's start), unless its start began
// before the release it would deploy, or a merge put the release back to pending and no new one is done. A stale
// call's answer records nothing but that the project has a target (targetSeen).
//
// A start whose answer names no run may still have started one: Flow deploying itself restarts under the call, the
// new flowd drops it and the tool answers flowd_unreachable while the run goes on. The next run of its server,
// target and asked version a later answer reports, no call begun before the start had named, is taken as that
// start's (claims). A failed run whose target a later list shows healthy on the asked version is done
// (listedHealthy), and stays done: a status query goes on answering failed.
func (f *Fold) deployFinished(c deployCall, ok bool, output string, m mark, at time.Time) {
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
	// A call begun before the lost start names only runs that were there before it.
	claiming := f.lostStart != nil && !c.at.Before(f.lostStart.at)
	r, found := deployRun(output)
	if !found && !c.start && claiming {
		r, found = f.listedClaim(output)
	}
	if !found && !c.start {
		r, found = f.listedHealthy(output)
		f.deployLate = found
	}
	if !found {
		if c.start && strings.Contains(output, lostAnswer) {
			f.lostStart = &c
		}
		return
	}
	id, state := r.id, r.state
	if state == deployFailed && f.deployedRun == id && f.deployed != nil &&
		f.deployed.State == event.CourseDeployStateDone {
		return // found healthy since
	}
	_, known := f.deployRuns[id]
	switch {
	case c.start:
		if !known {
			f.deployRuns[id] = c
		}
		f.lostStart = nil // a later start answered: the lost one is not looked for any more
	case !known && claiming && f.claims(*f.lostStart, r):
		f.deployRuns[id] = *f.lostStart
		f.lostStart = nil
	}
	start, mine := f.deployRuns[id]
	if mine {
		f.targetSeen = true // a lost start's run, claimed from a query
		// The tool writes a version it does not know as "?": the event leaves it out.
		version := r.after
		if version == "?" {
			version = ""
		}
		if state == deployFailed && (f.deployedRun != id || f.deployed == nil ||
			f.deployed.State != event.CourseDeployStateFailed) {
			f.deployFails++ // a run found failed now, not a later answer on one that was already
		}
		f.deployedRun, f.deployedBefore = id, r.before
		f.deployed = &event.CourseDeploy{State: event.CourseDeployState(state), Version: version, Server: r.server,
			Target: r.project + "/" + r.service, At: at}
	}
	if !ok || !mine || state != deployDone || f.anyUnreleased() {
		return
	}
	if rel := f.steps[event.CourseStepIdRelease]; rel.state == event.CourseStateDone && !start.at.After(rel.at) {
		return
	}
	f.finishFrom(event.CourseStepIdDeploy, m, at)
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
	f.lostStart = nil
	f.deployed, f.deployedRun, f.deployedBefore = nil, "", ""
}
