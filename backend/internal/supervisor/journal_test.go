package supervisor

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// journalRunner answers journalctl with out and records every command's arguments.
type journalRunner struct {
	mu   sync.Mutex
	out  string
	err  error
	cmds []Cmd
}

func (r *journalRunner) Run(_ context.Context, c Cmd) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cmds = append(r.cmds, c)
	if c.Name != "journalctl" {
		return nil, errors.New("unexpected command " + c.Name)
	}
	return []byte(r.out), r.err
}

func (r *journalRunner) last(t *testing.T) Cmd {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.cmds) == 0 {
		t.Fatal("no command ran")
	}
	return r.cmds[len(r.cmds)-1]
}

func journalSupervisor(run Runner) *Supervisor {
	return New(Options{Root: "/nonexistent", Units: janitorUnits{}, Run: run, Log: slog.New(slog.DiscardHandler)})
}

// Only the units flowd names are read: a unit outside them runs nothing.
func TestJournalUnitNames(t *testing.T) {
	t.Parallel()
	run := &journalRunner{}
	if _, err := journalSupervisor(run).Journal(context.Background(), flowdproto.JournalQuery{Unit: "session:s-1"}); err != nil {
		t.Fatal(err)
	}
	if args := run.last(t).Args; args[0] != "-u" || args[1] != layout.HostUnit("s-1") {
		t.Errorf("args %q", args)
	}
	for _, name := range []string{"session:../x", "sshd", "-u"} {
		run := &journalRunner{}
		_, err := journalSupervisor(run).Journal(context.Background(), flowdproto.JournalQuery{Unit: name})
		if !errors.Is(err, flowdproto.ErrInvalid) || len(run.cmds) != 0 {
			t.Errorf("%q: %v, ran %v", name, err, run.cmds)
		}
	}
}

// The docker source reads the system unit, or on a rootless image the agent's user unit by its journal fields.
func TestJournalDocker(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	run := &journalRunner{}
	s := New(Options{Root: root, Units: janitorUnits{}, Run: run, Log: slog.New(slog.DiscardHandler)})
	q := flowdproto.JournalQuery{Unit: "docker", Lines: 20}
	if _, err := s.Journal(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	if got, want := run.last(t).Args, []string{"-u", "docker.service", "-o", "short-iso", "-n", "20", "--no-pager",
		"-q"}; !slices.Equal(got, want) {
		t.Errorf("system unit: %q, want %q", got, want)
	}
	writeDockerUserUnit(t, root)
	since := time.Date(2026, 12, 3, 15, 4, 5, 0, time.UTC)
	q.Since = since
	if _, err := s.Journal(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	if got, want := run.last(t).Args, []string{"_SYSTEMD_USER_UNIT=docker.service", "_UID=65532", "+",
		"USER_UNIT=docker.service", "_SYSTEMD_USER_UNIT=init.scope", "_UID=65532", "-o", "short-iso", "-n", "20", "--no-pager", "-q", "--since", "2026-12-03 15:04:05 UTC", "--utc"}; !slices.Equal(got, want) {
		t.Errorf("rootless: %q, want %q", got, want)
	}
	// Every other source keeps -u on a rootless image.
	if _, err := s.Journal(context.Background(), flowdproto.JournalQuery{Unit: "flowd"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(run.last(t).Args, " "); got != "-u flowd.service -o short-iso -n 500 --no-pager -q" {
		t.Errorf("flowd on rootless: %q", got)
	}
}

func TestJournalLines(t *testing.T) {
	t.Parallel()
	for out, want := range map[string][]string{
		"":                 {},
		"a\n":              {"a"},
		"a\nb\n":           {"a", "b"},
		"a\nb":             {"a", "b"},
		"a\n\nb\n":         {"a", "", "b"},
		"2026-12-03T14:04": {"2026-12-03T14:04"},
	} {
		got, err := journalSupervisor(&journalRunner{out: out}).Journal(context.Background(),
			flowdproto.JournalQuery{Unit: "docker"})
		if err != nil || !slices.Equal(got, want) || got == nil {
			t.Errorf("%q: %q, %v, want %q", out, got, err, want)
		}
	}
	// Output past the limit keeps its newest lines and loses the oldest, cut-off one.
	long := "old\n" + strings.Repeat("x", journalOutput-3) + "\nyy\nnewest\n"
	got, err := journalSupervisor(&journalRunner{out: long}).Journal(context.Background(),
		flowdproto.JournalQuery{Unit: "docker"})
	if err != nil || !slices.Equal(got, []string{"yy", "newest"}) {
		t.Errorf("cut output: %d lines %.20q, %v", len(got), got, err)
	}
	run := &journalRunner{}
	_, _ = journalSupervisor(run).Journal(context.Background(), flowdproto.JournalQuery{Unit: "docker"})
	if cmd := run.last(t); !cmd.Tail || cmd.Limit != journalOutput {
		t.Errorf("journalctl asked with limit %d, tail %v", cmd.Limit, cmd.Tail)
	}
	if _, err := journalSupervisor(&journalRunner{err: errors.New("boom")}).Journal(context.Background(),
		flowdproto.JournalQuery{Unit: "docker"}); err == nil {
		t.Error("runner failure not reported")
	}
}

func TestJournalRoundTrip(t *testing.T) {
	t.Parallel()
	run := &journalRunner{out: "one\ntwo\n"}
	srv := httptest.NewServer(journalSupervisor(run).Handler("tok"))
	t.Cleanup(srv.Close)
	api := flowdclient.NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "tok"})
	ctx := context.Background()

	since := time.Date(2026, 12, 3, 15, 4, 5, 0, time.FixedZone("CET", 3600))
	got, err := api.Journal(ctx, flowdproto.JournalQuery{Unit: "session:s1", Lines: 50, Since: since})
	if err != nil || !slices.Equal(got, []string{"one", "two"}) {
		t.Fatalf("%q, %v", got, err)
	}
	want := "-u " + layout.HostUnit("s1") + " -o short-iso -n 50 --no-pager -q --since 2026-12-03 14:04:05 UTC --utc"
	if args := strings.Join(run.last(t).Args, " "); args != want {
		t.Errorf("args %q, want %q", args, want)
	}

	if _, err := api.Journal(ctx, flowdproto.JournalQuery{Unit: "flowd"}); err != nil {
		t.Fatal(err)
	}
	if args := strings.Join(run.last(t).Args, " "); args != "-u flowd.service -o short-iso -n 500 --no-pager -q" {
		t.Errorf("default args %q", args)
	}

	if _, err := api.Journal(ctx, flowdproto.JournalQuery{Unit: "sshd"}); !errors.Is(err, flowdproto.ErrInvalid) {
		t.Errorf("unknown unit: %v", err)
	}

	for _, q := range []string{"unit=flowd&lines=x", "unit=flowd&since=yesterday"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v1/journal?"+q, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer tok")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status %d", q, resp.StatusCode)
		}
	}
}

// A command's output past Limit keeps its end with Tail, its start without.
func TestExecRunner_tail(t *testing.T) {
	t.Parallel()
	for tail, want := range map[bool]string{false: "0123", true: "6789"} {
		out, err := ExecRunner{}.Run(context.Background(), Cmd{Name: "sh",
			Args: []string{"-c", "printf 01; printf 234; printf 56789"}, Limit: 3, Tail: tail})
		if err != nil || string(out) != want {
			t.Errorf("tail %v: %q, %v, want %q", tail, out, err, want)
		}
	}
}
