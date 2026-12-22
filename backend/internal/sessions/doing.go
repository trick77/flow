package sessions

import (
	"context"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/trick77/flow/internal/event"
)

// Doer sums up in a few words what a running turn's agent wrote since it was last summed up (*helper.Service is
// one): ok false keeps the last words. It bounds its own call.
type Doer interface {
	Doing(ctx context.Context, sessionID, projectID, text string) (words string, ok bool)
}

const (
	// DoingEvery is how often one session's running turn is summed up at most: a call only when the agent wrote
	// something since the last.
	DoingEvery = time.Minute
	// doingFresh: text older than this (a follower catching up after a restart) is not summed up, its turn may be
	// long over.
	doingFresh = 2 * time.Minute
	// doingKeepRunes bounds the text kept between two calls, the newest kept.
	doingKeepRunes = 4000
)

// doing is one session's running turn as the sidebar sums it up, in memory only: the words go with the turn.
type doing struct {
	turn, project string
	words         string
	text          []string  // written since the last call
	last          time.Time // when the last call began
	busy          bool
	timer         *time.Timer
}

// doingTracker sums up the running turns. doer, background and publish are set once, before the first event
// (Service.doingSaw); doingEnd and doingOf work without them.
type doingTracker struct {
	wired sync.Once
	doer  Doer
	// background runs call beside the caller, with a context that ends at shutdown, and has the shutdown wait for it;
	// false: shutting down, call does not run (Service.goTitling).
	background func(call func(ctx context.Context)) bool
	// publish tells the browsers a session changed.
	publish func(ctx context.Context, id string)

	// mu guards byID and what it holds. Never held across background or publish: both take the Service's mutex, which
	// a summary may hold while it asks doingOf.
	mu   sync.Mutex
	byID map[string]*doing
}

// doingSaw hands a mirrored event to the running turns' words; nothing without Doings.
func (s *Service) doingSaw(se Session, e event.Event) {
	if s.Doings == nil {
		return
	}
	s.words.wired.Do(func() {
		s.words.doer, s.words.background, s.words.publish = s.Doings, s.goTitling, s.Publish
	})
	s.words.doingSaw(se, e)
}

// goTitling runs call in the background with the base context, held for FlushTitles; false once that began: no call
// is counted after its wait started.
func (s *Service) goTitling(call func(ctx context.Context)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flushing {
		return false
	}
	ctx := s.base
	if ctx == nil {
		ctx = context.Background()
	}
	s.titling.Go(func() { call(ctx) })
	return true
}

// doingSaw takes what a mirrored event means for the running turn's words: the agent's text and the tasks it hands to
// subagents feed them, a turn's end or a status at rest drops them. A subagent's own text does not count.
func (w *doingTracker) doingSaw(se Session, e event.Event) {
	switch e.Kind {
	case event.KindAssistantText:
		if e.ParentTool != "" {
			return
		}
		if p, err := e.Payload(); err == nil {
			w.doingText(se, e.Turn, p.(*event.AssistantText).Text, e.TS)
		}
	case event.KindToolStarted:
		if e.ParentTool != "" {
			return
		}
		if p, err := e.Payload(); err == nil {
			if t := p.(*event.ToolStarted); t.Kind == event.ToolKindSubagent && t.Description != "" {
				w.doingText(se, e.Turn, "Handed to a helper: "+t.Description, e.TS)
			}
		}
	case event.KindTurnEnded:
		w.doingEnd(se.ID)
	case event.KindSessionStatus:
		if p, err := e.Payload(); err == nil {
			switch p.(*event.SessionStatusChanged).Status {
			case event.SessionStatusIdle, event.SessionStatusDone, event.SessionStatusFailed:
				w.doingEnd(se.ID)
			}
		}
	}
}

// doingText adds text of turn and asks for new words when the last call is DoingEvery ago, else once it is.
func (w *doingTracker) doingText(se Session, turn, text string, at time.Time) {
	text = strings.TrimSpace(text)
	if turn == "" || text == "" || time.Since(at) > doingFresh {
		return
	}
	w.mu.Lock()
	if w.byID == nil {
		w.byID = map[string]*doing{}
	}
	d := w.byID[se.ID]
	if d == nil || d.turn != turn {
		if d != nil && d.timer != nil {
			d.timer.Stop()
		}
		d = &doing{turn: turn, project: se.ProjectID}
		w.byID[se.ID] = d
	}
	d.text = append(d.text, text)
	for n := 0; len(d.text) > 1; d.text = d.text[1:] {
		n = 0
		for _, t := range d.text {
			n += utf8.RuneCountInString(t)
		}
		if n <= doingKeepRunes {
			break
		}
	}
	start := w.doingKick(se.ID, d)
	w.mu.Unlock()
	if start != nil {
		start()
	}
}

// doingKick readies a call for d's text when none runs and the last began DoingEvery ago: the returned start (nil:
// none) runs it, called after mu is released (it calls background). Else, when none waits, it arms the timer for when
// it may. Callers hold mu.
func (w *doingTracker) doingKick(id string, d *doing) (start func()) {
	if d.busy || d.timer != nil || len(d.text) == 0 {
		return nil
	}
	if wait := time.Until(d.last.Add(DoingEvery)); wait > 0 {
		d.timer = time.AfterFunc(wait, func() {
			w.mu.Lock()
			d.timer = nil
			var start func()
			if w.byID[id] == d {
				start = w.doingKick(id, d)
			}
			w.mu.Unlock()
			if start != nil {
				start()
			}
		})
		return nil
	}
	input := strings.Join(d.text, "\n\n")
	d.text, d.busy, d.last = nil, true, time.Now()
	return func() { w.doingCall(id, d, input) }
}

// doingCall asks doer for d's words in the background and publishes the session when they changed.
func (w *doingTracker) doingCall(id string, d *doing, input string) {
	started := w.background(func(ctx context.Context) {
		words, ok := w.doer.Doing(ctx, id, d.project, input)
		w.mu.Lock()
		d.busy = false
		current := w.byID[id] == d
		changed := current && ok && words != d.words
		if changed {
			d.words = words
		}
		var next func()
		if current {
			next = w.doingKick(id, d) // text that came meanwhile
		}
		w.mu.Unlock()
		if next != nil {
			next()
		}
		if changed && ctx.Err() == nil {
			w.publish(ctx, id)
		}
	})
	if !started { // shutting down
		w.mu.Lock()
		d.busy = false
		w.mu.Unlock()
	}
}

// doingEnd drops a session's words and anything waiting for a call: its turn is over. A call still running finds
// nothing to store.
func (w *doingTracker) doingEnd(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if d := w.byID[id]; d != nil {
		if d.timer != nil {
			d.timer.Stop()
			d.timer = nil
		}
		delete(w.byID, id)
	}
}

// doingOf is a session's running turn's words, "" when none.
func (w *doingTracker) doingOf(id string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if d := w.byID[id]; d != nil {
		return d.words
	}
	return ""
}
