package usage

import (
	"cmp"
	"slices"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/chats"
	"github.com/trick77/flow/internal/metering"
)

// timeKind is what a held status counts as.
type timeKind int

const (
	notCounted timeKind = iota
	agentTime
	ownerWait
)

// timeKinds classes each session status by what holding it means: the agent works (queued is a message it has
// taken on, held back by the provider or the check queue), or the session waits for its owner, mid-turn (approval,
// plan, question) or between turns (idle, done, failed). A status not listed counts nowhere.
var timeKinds = map[string]timeKind{
	"working": agentTime, "queued": agentTime,
	"approval": ownerWait, "plan": ownerWait, "question": ownerWait,
	"idle": ownerWait, "done": ownerWait, "failed": ownerWait,
}

// betweenTurns are the statuses a session holds between turns. A started session's next message comes from the
// agent that started it, not from the owner: for it they count nowhere.
var betweenTurns = map[string]bool{"idle": true, "done": true, "failed": true}

// kindOf is what holding status means for a session; started says another session started it.
func kindOf(status string, started bool) timeKind {
	if started && betweenTurns[status] {
		return notCounted
	}
	return timeKinds[status]
}

// idleCap is the most of one wait for the owner that between-turn statuses count; its first part counts, the rest
// not: a reply hours later means the owner was away, not that the session needed that long.
const idleCap = 2 * time.Hour

// longestSessions is how many sessions UsageTime.Longest lists.
const longestSessions = 8

// sessionTime is one session's time in the window.
type sessionTime struct {
	projectID string
	agent     int64
	waiting   int64
}

// piece is the part of a held status that counts in the window; wait numbers the session's joined wait it is part
// of, -1 for agent time.
type piece struct {
	session    string
	start, end time.Time
	wait       int
}

// timeOf adds the status changes' held intervals up, each cut to the window [from, to); a row without a held status
// (the session's first) is skipped, and the status a session still holds has no row yet, so it counts nowhere.
//
// changes reach back idleCap before from (SQL.WindowStatusChanges), so a wait that began before the window has used
// its cap there. A wait for the owner is a session's run of consecutive owner-wait rows (approval then idle, idle
// re-sent as idle), joined and its between-turn part capped at idleCap before it is cut to the window. A started
// session (started: a ledger turn names a parent; or the live row does) waits for its parent between turns (kindOf).
// Only sessions with agent time in the window count, their waits too: hero, tiles and the session count cover one
// set. The session medians take only the ones of that set that merged in the window (SessionFact.Merges): work that
// got no merge says little about how long work takes, and a merge from before the window is not this window's work.
// turns are the window's ended turns.
func timeOf(changes []metering.StatusChange, turns []WindowTurn, started map[string]bool, from, to time.Time,
	loc *time.Location, facts map[string]SessionFact, names map[string]string,
	titles map[string]string) apitypes.UsageTime {
	out := apitypes.UsageTime{Daily: []apitypes.UsageTimeDay{}, Longest: []apitypes.UsageTimeSession{}}
	isStarted := func(id string) bool {
		f, ok := facts[id]
		return started[id] || ok && f.ParentID != nil
	}
	changes = slices.Clone(changes)
	slices.SortStableFunc(changes, func(x, y metering.StatusChange) int {
		return cmp.Or(cmp.Compare(x.SessionID, y.SessionID), cmp.Compare(x.Seq, y.Seq))
	})
	var pieces []piece
	projectOf := map[string]string{}
	agentOf := map[string]int64{}
	waits := 0
	// run is the open wait for the owner: its session, where its last row ended (the next one continues it from
	// there) and the between-turn time it has used of idleCap.
	var run struct {
		session string
		end     time.Time
		between time.Duration
		open    bool
	}
	for _, c := range changes {
		kind := kindOf(c.FromStatus, isStarted(c.SessionID))
		if run.open && (run.session != c.SessionID || kind != ownerWait || c.FromAt == nil ||
			!c.FromAt.Equal(run.end)) {
			run.open = false
		}
		if c.FromAt == nil || kind == notCounted {
			continue
		}
		held, until := *c.FromAt, c.At
		wait := -1
		if kind == ownerWait {
			if !run.open {
				run.session, run.between, run.open = c.SessionID, 0, true
				waits++
			}
			run.end, wait = c.At, waits-1
			if betweenTurns[c.FromStatus] {
				until = earlier(until, held.Add(max(0, idleCap-run.between)))
				run.between += max(0, until.Sub(held))
			}
		}
		start, end := later(held, from), earlier(until, to)
		if !start.Before(end) {
			continue
		}
		projectOf[c.SessionID] = c.ProjectID
		if kind == agentTime {
			agentOf[c.SessionID] += end.Sub(start).Milliseconds()
		}
		pieces = append(pieces, piece{session: c.SessionID, start: start, end: end, wait: wait})
	}

	sessions := map[string]*sessionTime{}
	days := map[string]*apitypes.UsageTimeDay{}
	waitMs := make([]int64, waits)
	for _, p := range pieces {
		if agentOf[p.session] == 0 {
			continue
		}
		ms := p.end.Sub(p.start).Milliseconds()
		s := sessions[p.session]
		if s == nil {
			s = &sessionTime{projectID: projectOf[p.session]}
			sessions[p.session] = s
		}
		if p.wait < 0 {
			s.agent += ms
			out.AgentMs += ms
		} else {
			s.waiting += ms
			out.WaitingMs += ms
			waitMs[p.wait] += ms
		}
		splitDays(p.start, p.end, loc, func(day string, ms int64) {
			d := days[day]
			if d == nil {
				d = &apitypes.UsageTimeDay{Day: day}
				days[day] = d
			}
			if p.wait < 0 {
				d.AgentMs += ms
			} else {
				d.WaitingMs += ms
			}
		})
	}
	var counted []int64
	for _, ms := range waitMs {
		if ms > 0 {
			counted = append(counted, ms)
		}
	}
	for _, d := range days {
		out.Daily = append(out.Daily, *d)
	}
	slices.SortFunc(out.Daily, func(x, y apitypes.UsageTimeDay) int { return cmp.Compare(x.Day, y.Day) })

	turnsOf := map[string]int{}
	turnMs := make([]int64, 0, len(turns))
	for _, t := range turns {
		turnsOf[t.SessionID]++
		turnMs = append(turnMs, t.DurationMs)
	}
	out.Turns, out.MedianTurnMs, out.MedianWaitMs = len(turns), median(turnMs), median(counted)

	var agent, total []int64
	for id, s := range sessions {
		if slices.ContainsFunc(facts[id].Merges, func(at time.Time) bool { return !at.Before(from) && at.Before(to) }) {
			agent, total = append(agent, s.agent), append(total, s.agent+s.waiting)
		}
		row := apitypes.UsageTimeSession{SessionID: id, ProjectID: s.projectID, AgentMs: s.agent,
			WaitingMs: s.waiting, Turns: turnsOf[id], ProjectName: names[s.projectID]}
		if fact, ok := facts[id]; ok {
			row.Title, row.Archived = fact.Title, fact.ArchivedAt != nil
		} else {
			row.Deleted = true
			switch {
			case titles[id] != "":
				row.Title = titles[id]
			case row.ProjectID == chats.UsageProject:
				row.Title = chats.UsageName
			}
		}
		out.Longest = append(out.Longest, row)
	}
	out.Sessions, out.MergedSessions = len(sessions), len(agent)
	out.MedianSessionAgentMs, out.MedianSessionMs = median(agent), median(total)
	slices.SortFunc(out.Longest, func(x, y apitypes.UsageTimeSession) int {
		return cmp.Or(cmp.Compare(y.AgentMs, x.AgentMs), cmp.Compare(x.SessionID, y.SessionID))
	})
	out.Longest = out.Longest[:min(len(out.Longest), longestSessions)]
	return out
}

// splitDays hands each local calendar day's share of [start, end) to add, cut at local midnight.
func splitDays(start, end time.Time, loc *time.Location, add func(day string, ms int64)) {
	for start.Before(end) {
		l := start.In(loc)
		next := earlier(dayStart(l.Year(), l.Month(), l.Day()+1, loc), end)
		add(l.Format(time.DateOnly), next.Sub(start).Milliseconds())
		start = next
	}
}

// dayStart is the first moment of a local calendar day; a day out of the month's range counts on, as in time.Date.
// Where the clocks go forward at midnight (America/Santiago, America/Havana) that day has no 0:00, and time.Date may
// answer 23:00 of the day before: the day then starts at the zone's change.
func dayStart(year int, month time.Month, day int, loc *time.Location) time.Time {
	t := time.Date(year, month, day, 0, 0, 0, 0, loc)
	if t.Day() != time.Date(year, month, day, 12, 0, 0, 0, loc).Day() {
		_, t = t.ZoneBounds()
	}
	return t
}

// median is the middle value, the mean of the two middle ones for an even count; 0 for none.
func median(xs []int64) int64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
