package course

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

// implement is an implementer Agent call briefed as title.
func (l *log) implement(id, title string) *log {
	return l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Agent", Kind: event.ToolKindSubagent,
		AgentType: "implementer", Description: title})
}

// edit is a subagent's write of path and its end, with its lines.
func (l *log) edit(parent, id, path string, added, removed int) *log {
	l.parent = parent
	defer func() { l.parent = "" }()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Edit", Kind: event.ToolKindEdit, Path: path})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusOk,
		Result: &event.ToolResult{Added: added, Removed: removed}})
}

// ended is the end of a call with status and the duration the tool reported (0: none).
func (l *log) ended(id string, st event.ToolStatus, ms int64) *log {
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: st, DurationMs: ms})
}

func oneUnit(t *testing.T, l *log) event.CourseUnit {
	t.Helper()
	u := l.f.Units()
	if len(u) != 1 {
		t.Fatalf("units %+v, want one", u)
	}
	return u[0]
}

func TestUnits_doneWithFilesAndLines(t *testing.T) {
	l := newLog(t).proposed().approved().implement("u1", "server: add the thing")
	start := l.at
	l.edit("u1", "e1", "a.go", 10, 2).edit("u1", "e2", "b.go", 5, 0).edit("u1", "e3", "a.go", 1, 1)
	got := oneUnit(t, l)
	// While it runs its writes change nothing: the figures come with its end.
	if got.State != event.CourseUnitStateRunning || got.Ms != 0 || got.Files != 0 || got.Added != 0 || got.Removed != 0 {
		t.Fatalf("running unit %+v", got)
	}
	l.ended("u1", event.ToolStatusOk, 4321)
	want := event.CourseUnit{ID: "u1", Step: event.CourseStepIdUnits, Title: "server: add the thing",
		State: event.CourseUnitStateDone, Files: 2, Added: 16, Removed: 3, At: start, Ms: 4321}
	if got := oneUnit(t, l); !reflect.DeepEqual(got, want) {
		t.Fatalf("unit %+v, want %+v", got, want)
	}
}

func TestUnits_failedAndRunning(t *testing.T) {
	l := newLog(t).proposed().approved().implement("u1", "x").edit("u1", "e1", "a.go", 1, 0)
	start := l.at.Add(-2 * time.Second)
	l.ended("u1", event.ToolStatusError, 0)
	if u := oneUnit(t, l); u.State != event.CourseUnitStateFailed || u.Ms != 3000 || !u.At.Equal(start) {
		t.Fatalf("failed unit %+v (start %v)", u, start)
	}
	l.implement("u2", "y")
	u := l.f.Units()
	if len(u) != 2 || u[1].State != event.CourseUnitStateRunning || u[1].Ms != 0 || u[1].Files != 0 {
		t.Fatalf("units %+v", u)
	}
}

func TestUnits_titleCutOnARune(t *testing.T) {
	title := strings.Repeat("a", 199) + "é"
	l := newLog(t).proposed().approved().implement("u1", title).edit("u1", "e1", "a.go", 1, 0)
	if u := oneUnit(t, l); u.Title != strings.Repeat("a", 199) {
		t.Fatalf("title %q", u.Title)
	}
}

func TestUnits_startedSession(t *testing.T) {
	l := newLog(t).proposed().approved()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"prompt": "unit"})})
	start := l.at
	l.add(event.KindChildStarted, event.ChildStarted{Session: "a", Title: "ui: the strip"})
	if u := oneUnit(t, l); u.State != event.CourseUnitStateRunning || !u.Session || u.Title != "ui: the strip" {
		t.Fatalf("session unit %+v", u)
	}
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeNeedsUser})
	if u := oneUnit(t, l); u.State != event.CourseUnitStateRunning {
		t.Fatalf("ended while it waits for the owner: %+v", u)
	}
	l.add(event.KindChildReported, event.ChildReported{Session: "a", Outcome: event.ReportOutcomeFailed})
	want := event.CourseUnit{ID: "a", Step: event.CourseStepIdUnits, Title: "ui: the strip",
		State: event.CourseUnitStateFailed, Session: true, At: start, Ms: 3000}
	if got := oneUnit(t, l); !reflect.DeepEqual(got, want) {
		t.Fatalf("unit %+v, want %+v", got, want)
	}
}

// A report that waits in the queue is of the unit before it: the session's next unit, handed out meanwhile, runs on when
// it is delivered and ends with its own report.
func TestUnits_queuedReportEndsOnlyItsUnit(t *testing.T) {
	done := event.ChildReport{Session: "S", Outcome: event.ReportOutcomeDone, Summary: "unit 1"}
	l := newLog(t).proposed().approved().session("c1", "S", "").
		add(event.KindMessageQueued, event.MessageQueued{MessageID: "r1", Origin: event.MessageOriginChildReport,
			FromSession: "S", Report: &done}).
		send("s1", "S").
		add(event.KindMessageDequeued, event.MessageDequeued{MessageID: "r1", Reason: event.DequeueReasonSent}).
		add(event.KindChildReported, event.ChildReported(done))
	if !l.f.unitRuns() {
		t.Errorf("the first unit's report ended the second: %+v", l.f.Units())
	}
	if s, ok := stepOf(l.f.Steps(nil), event.CourseStepIdUnits); !ok || s.State != event.CourseStateRunning || s.Count != 2 {
		t.Errorf("units step %+v, want the second running", s)
	}
	l.add(event.KindChildReported, event.ChildReported{Session: "S", Outcome: event.ReportOutcomeDone})
	if l.f.unitRuns() {
		t.Error("the second unit still runs after its own report")
	}
}

func TestMocks_rounds(t *testing.T) {
	l := newLog(t).proposed().approved().implement("m1", "mock").edit("m1", "e1", mockPage, 40, 0)
	if u := l.f.Units(); u != nil {
		t.Fatalf("a mock run in units: %+v", u)
	}
	// The page is listed while its run writes it; its lines come with the run's end.
	first := []event.CourseMockFile{{Round: 1, File: mockPage, Open: true}}
	if m := l.f.Mocks(); !reflect.DeepEqual(m, first) {
		t.Fatalf("mocks while it runs %+v", m)
	}
	l.edit("m1", "e2", mockPage, 3, 1).done("m1")
	first[0].Added, first[0].Removed, first[0].Open = 43, 1, false
	if m := l.f.Mocks(); !reflect.DeepEqual(m, first) {
		t.Fatalf("mocks %+v", m)
	}
	l.turnEnded()
	l.turn = "t2"
	l.implement("m2", "mock again").edit("m2", "e3", mockPage, 2, 2).done("m2")
	want := append(first, event.CourseMockFile{Round: 2, File: mockPage, Added: 2, Removed: 2})
	if m := l.f.Mocks(); !reflect.DeepEqual(m, want) || l.f.Units() != nil {
		t.Fatalf("mocks %+v units %+v", m, l.f.Units())
	}
	// The final plan keeps the mock and its pages; its units follow.
	l.proposed().approved().implement("u1", "x").edit("u1", "e4", "a.go", 1, 0).done("u1")
	if m := l.f.Mocks(); !reflect.DeepEqual(m, want) || len(l.f.Units()) != 1 {
		t.Fatalf("after the plan: mocks %+v units %+v", m, l.f.Units())
	}
}

func TestMocks_byTheOrchestrator(t *testing.T) {
	l := newLog(t)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w1", Name: "Write", Kind: event.ToolKindWrite, Path: "m.html"})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "w1", Status: event.ToolStatusOk,
		Result: &event.ToolResult{Added: 7}})
	want := []event.CourseMockFile{{Round: 1, File: "m.html", Added: 7}}
	if m := l.f.Mocks(); !reflect.DeepEqual(m, want) {
		t.Fatalf("mocks %+v", m)
	}
	// The page written again in the same round: no lines while that write runs, the sum with its end.
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w2", Name: "Edit", Kind: event.ToolKindEdit, Path: "m.html"})
	if m := l.f.Mocks(); !reflect.DeepEqual(m, []event.CourseMockFile{{Round: 1, File: "m.html", Open: true}}) {
		t.Fatalf("mocks while the write runs %+v", m)
	}
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "w2", Status: event.ToolStatusOk,
		Result: &event.ToolResult{Added: 2, Removed: 1}})
	want[0].Added, want[0].Removed = 9, 1
	if m := l.f.Mocks(); !reflect.DeepEqual(m, want) {
		t.Fatalf("mocks %+v", m)
	}
}

func TestMocks_failedOrEmptyWrite(t *testing.T) {
	write := func(l *log, id, path string, st event.ToolStatus, r *event.ToolResult) {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Write", Kind: event.ToolKindWrite, Path: path})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: st, Result: r})
	}
	// A failed write of a new page leaves no entry.
	l := newLog(t)
	write(l, "w1", "m.html", event.ToolStatusError, nil)
	if m := l.f.Mocks(); m != nil {
		t.Fatalf("failed new page: %+v", m)
	}
	// A page that only lost lines ends closed, with no lines added.
	write(l, "w2", "m.html", event.ToolStatusOk, &event.ToolResult{Removed: 4})
	want := []event.CourseMockFile{{Round: 1, File: "m.html", Removed: 4}}
	if m := l.f.Mocks(); !reflect.DeepEqual(m, want) {
		t.Fatalf("deleting edit: %+v", m)
	}
	// A failed write of a page written before closes it, its lines kept.
	write(l, "w3", "m.html", event.ToolStatusError, nil)
	if m := l.f.Mocks(); !reflect.DeepEqual(m, want) {
		t.Fatalf("failed write of a known page: %+v", m)
	}
	// Two writes of a new page at once: the one that failed leaves the entry to the other.
	l = newLog(t)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "a", Name: "Write", Kind: event.ToolKindWrite, Path: "n.html"})
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "b", Name: "Edit", Kind: event.ToolKindEdit, Path: "n.html"})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "a", Status: event.ToolStatusError})
	if m := l.f.Mocks(); !reflect.DeepEqual(m, []event.CourseMockFile{{Round: 1, File: "n.html", Open: true}}) {
		t.Fatalf("one of two failed: %+v", m)
	}
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "b", Status: event.ToolStatusError})
	if m := l.f.Mocks(); m != nil {
		t.Fatalf("both failed: %+v", m)
	}
}

func TestUnits_filesCountOnlyWrittenPaths(t *testing.T) {
	l := newLog(t).proposed().approved().implement("u1", "x").edit("u1", "e1", "a.go", 3, 0)
	l.parent = "u1"
	// b.go: its only write failed. c.go: a failed write, then one that ended ok without lines.
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "e2", Name: "Edit", Kind: event.ToolKindEdit, Path: "b.go"})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "e2", Status: event.ToolStatusError})
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "e3", Name: "Edit", Kind: event.ToolKindEdit, Path: "c.go"})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "e3", Status: event.ToolStatusError})
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "e4", Name: "Edit", Kind: event.ToolKindEdit, Path: "c.go"})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "e4", Status: event.ToolStatusOk})
	l.parent = ""
	l.ended("u1", event.ToolStatusOk, 0)
	if u := oneUnit(t, l); u.Files != 2 || u.Added != 3 {
		t.Fatalf("unit %+v, want 2 files", u)
	}
}

func TestMocks_previewPath(t *testing.T) {
	l := newLog(t)
	l.add(event.KindSessionStarted, event.SessionStarted{Provider: event.ProviderClaude, Model: "m",
		Mode: event.PermissionModeAuto, Cwd: "/work/s1/flow"})
	l.add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/flow", Branch: "b", Path: "/work/s1/flow",
		BaseRef: "origin/master"})
	l.proposed().approved().implement("m1", "mock").
		edit("m1", "e1", "docs/a.html", 1, 0).
		edit("m1", "e2", "/work/s1/flow/docs/b.html", 1, 0).
		edit("m1", "e3", "/tmp/c.html", 1, 0).
		edit("m1", "e4", "../../x/d.html", 1, 0).
		edit("m1", "e5", "/work/s1/.scratch/mock/e.html", 1, 0).
		edit("m1", "e6", "../.scratch/f.html", 1, 0).
		edit("m1", "e7", "../.scratch/50% a#1?.html", 1, 0).
		done("m1")
	var to []string
	for _, m := range l.f.Mocks() {
		to = append(to, m.To)
	}
	// The scratch directory beside the worktree is in the session directory too: where a mock goes.
	if want := []string{"/flow/docs/a.html", "/flow/docs/b.html", "", "", "/.scratch/mock/e.html",
		"/.scratch/f.html", "/.scratch/50%25%20a%231%3F.html"}; !reflect.DeepEqual(to, want) {
		t.Fatalf("to %q, want %q", to, want)
	}
}

func TestMocks_pageThenCodeIsAUnit(t *testing.T) {
	l := newLog(t).proposed().approved().implement("u1", "x").edit("u1", "e1", mockPage, 5, 0)
	if len(l.f.Mocks()) != 1 {
		t.Fatalf("mocks %+v", l.f.Mocks())
	}
	l.edit("u1", "e2", "a.go", 1, 0).done("u1")
	if m := l.f.Mocks(); m != nil {
		t.Fatalf("mocks %+v", m)
	}
	if u := oneUnit(t, l); u.Files != 2 || u.Added != 6 || u.State != event.CourseUnitStateDone {
		t.Fatalf("unit %+v", u)
	}
}

func TestUnits_capDropsTheOldest(t *testing.T) {
	l := newLog(t).proposed().approved()
	for i := range maxUnits + 1 {
		id := fmt.Sprintf("u%d", i)
		l.implement(id, id).edit(id, id+"e", "a.go", 1, 0).done(id)
	}
	u := l.f.Units()
	if len(u) != maxUnits || u[0].ID != "u1" || u[len(u)-1].ID != fmt.Sprintf("u%d", maxUnits) {
		t.Fatalf("%d units, first %s", len(u), u[0].ID)
	}
}
