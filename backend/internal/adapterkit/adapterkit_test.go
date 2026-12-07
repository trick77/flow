package adapterkit_test

import (
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// TestQueueKeepsEveryCommandInPusherOrder pushes from several goroutines while another takes: nothing is lost and
// each pusher's commands keep their order.
func TestQueueKeepsEveryCommandInPusherOrder(t *testing.T) {
	const pushers, per = 8, 200
	q := adapterkit.NewQueue()
	var wg sync.WaitGroup
	for p := 0; p < pushers; p++ {
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			for i := 0; i < per; i++ {
				q.Push(event.Command{ID: strconv.Itoa(p) + "-" + strconv.Itoa(i)})
			}
		}(p)
	}
	total := pushers * per
	got := make([]event.Command, 0, total)
	deadline := time.After(waittest.HangGuard)
	for len(got) < total {
		got = append(got, q.Take()...)
		if len(got) >= total {
			break
		}
		select {
		case <-q.Wake():
		case <-deadline:
			t.Fatalf("took %d of %d commands", len(got), total)
		}
	}
	wg.Wait()

	next := make([]int, pushers)
	for _, c := range got {
		ps, is, ok := strings.Cut(c.ID, "-")
		if !ok {
			t.Fatalf("command id %q has no pusher", c.ID)
		}
		p, errP := strconv.Atoi(ps)
		i, errI := strconv.Atoi(is)
		if errP != nil || errI != nil || p < 0 || p >= pushers {
			t.Fatalf("command id %q is no pusher number", c.ID)
		}
		if i != next[p] {
			t.Fatalf("pusher %d: got %d after %d", p, i, next[p])
		}
		next[p]++
	}
	for p, n := range next {
		if n != per {
			t.Fatalf("pusher %d: %d of %d commands", p, n, per)
		}
	}
}

// TestQueueWakeReadableOncePerPush checks Wake carries one reach after one or more pushes and no more until the next.
func TestQueueWakeReadableOncePerPush(t *testing.T) {
	q := adapterkit.NewQueue()
	q.Push(event.Command{ID: "1"})
	select {
	case <-q.Wake():
	default:
		t.Fatal("Wake not readable after a push")
	}
	select {
	case <-q.Wake():
		t.Fatal("Wake readable twice for one push")
	default:
	}
	if got := q.Take(); len(got) != 1 {
		t.Fatalf("Take returned %d commands, want 1", len(got))
	}
	q.Push(event.Command{ID: "2"})
	select {
	case <-q.Wake():
	default:
		t.Fatal("Wake not readable after the next push")
	}
}

// TestPushNeverBlocksWithoutAWaiter pushes past the wake channel's capacity with nobody reading Wake.
func TestPushNeverBlocksWithoutAWaiter(t *testing.T) {
	q := adapterkit.NewQueue()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 1000; i++ {
			q.Push(event.Command{ID: strconv.Itoa(i)})
		}
	}()
	select {
	case <-done:
	case <-time.After(waittest.HangGuard):
		t.Fatal("Push blocked with nobody reading Wake")
	}
	if got := q.Take(); len(got) != 1000 {
		t.Fatalf("took %d of 1000 commands", len(got))
	}
}

func TestTurnEndedKeepsTheCodeUnlessInterrupted(t *testing.T) {
	for _, tc := range []struct {
		outcome event.TurnOutcome
		code    string
		want    string
	}{
		{event.TurnOutcomeError, adapterkit.CodeExited, adapterkit.CodeExited},
		{event.TurnOutcomeInterrupted, adapterkit.CodeExited, ""},
	} {
		t.Run(string(tc.outcome), func(t *testing.T) {
			d := adapterkit.TurnEnded(tc.outcome, tc.code)
			if d.Kind != event.KindTurnEnded {
				t.Fatalf("kind %q, want %q", d.Kind, event.KindTurnEnded)
			}
			p, err := event.Event{Kind: d.Kind, Data: d.Data}.Payload()
			if err != nil {
				t.Fatalf("payload does not decode as %s: %v", d.Kind, err)
			}
			te, ok := p.(*event.TurnEnded)
			if !ok {
				t.Fatalf("payload is %T, want *event.TurnEnded", p)
			}
			if te.Outcome != tc.outcome || te.ErrorCode != tc.want {
				t.Fatalf("outcome %q code %q, want outcome %q code %q", te.Outcome, te.ErrorCode, tc.outcome, tc.want)
			}
		})
	}
}

func TestNotRunNotice(t *testing.T) {
	d := adapterkit.NotRun("m1")
	if d.Kind != event.KindNotice {
		t.Fatalf("kind %q, want %q", d.Kind, event.KindNotice)
	}
	p, err := event.Event{Kind: d.Kind, Data: d.Data}.Payload()
	if err != nil {
		t.Fatalf("payload does not decode as %s: %v", d.Kind, err)
	}
	n, ok := p.(*event.Notice)
	if !ok {
		t.Fatalf("payload is %T, want *event.Notice", p)
	}
	if n.Code != adapterkit.NoticeNotRun || n.Level != event.NoticeLevelError || n.Params["messageId"] != "m1" {
		t.Fatalf("notice %+v", n)
	}
}
