package sessions

import (
	"context"
	"strings"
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

// doingSaw takes what a mirrored event means for the running turn's words: the agent's text and the tasks it hands to
// subagents feed them, a turn's end or a status at rest drops them. A subagent's own text does not count.
func (s *Service) doingSaw(se Session, e event.Event) {
	if s.Doings == nil {
		return
	}
	switch e.Kind {
	case event.KindAssistantText:
		if e.ParentTool != "" {
			return
		}
		if p, err := e.Payload(); err == nil {
			s.doingText(se, e.Turn, p.(*event.AssistantText).Text, e.TS)
		}
	case event.KindToolStarted:
		if e.ParentTool != "" {
			return
		}
		if p, err := e.Payload(); err == nil {
			if t := p.(*event.ToolStarted); t.Kind == event.ToolKindSubagent && t.Description != "" {
				s.doingText(se, e.Turn, "Handed to a helper: "+t.Description, e.TS)
			}
		}
	case event.KindTurnEnded:
		s.doingEnd(se.ID)
	case event.KindSessionStatus:
		if p, err := e.Payload(); err == nil {
			switch p.(*event.SessionStatusChanged).Status {
			case event.SessionStatusIdle, event.SessionStatusDone, event.SessionStatusFailed:
				s.doingEnd(se.ID)
			}
		}
	}
}

// doingText adds text of turn and asks for new words when the last call is DoingEvery ago, else once it is.
func (s *Service) doingText(se Session, turn, text string, at time.Time) {
	text = strings.TrimSpace(text)
	if turn == "" || text == "" || time.Since(at) > doingFresh {
		return
	}
	s.doingMu.Lock()
	if s.doings == nil {
		s.doings = map[string]*doing{}
	}
	d := s.doings[se.ID]
	if d == nil || d.turn != turn {
		if d != nil && d.timer != nil {
			d.timer.Stop()
		}
		d = &doing{turn: turn, project: se.ProjectID}
		s.doings[se.ID] = d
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
	start := s.doingKick(se.ID, d)
	s.doingMu.Unlock()
	if start != nil {
		start()
	}
}

// doingKick readies a call for d's text when none runs and the last began DoingEvery ago: the returned start (nil:
// none) runs it, called after doingMu is released (it takes mu, which a summary may hold while it asks doingOf).
// Else, when none waits, it arms the timer for when it may. Callers hold doingMu.
func (s *Service) doingKick(id string, d *doing) (start func()) {
	if d.busy || d.timer != nil || len(d.text) == 0 {
		return nil
	}
	if wait := time.Until(d.last.Add(DoingEvery)); wait > 0 {
		d.timer = time.AfterFunc(wait, func() {
			s.doingMu.Lock()
			d.timer = nil
			var start func()
			if s.doings[id] == d {
				start = s.doingKick(id, d)
			}
			s.doingMu.Unlock()
			if start != nil {
				start()
			}
		})
		return nil
	}
	input := strings.Join(d.text, "\n\n")
	d.text, d.busy, d.last = nil, true, time.Now()
	return func() { s.doingCall(id, d, input) }
}

// doingCall asks Doings for d's words in the background and publishes the session when they changed.
func (s *Service) doingCall(id string, d *doing, input string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flushing { // shutting down
		s.doingMu.Lock()
		d.busy = false
		s.doingMu.Unlock()
		return
	}
	ctx := s.base
	if ctx == nil {
		ctx = context.Background()
	}
	s.titling.Go(func() {
		words, ok := s.Doings.Doing(ctx, id, d.project, input)
		s.doingMu.Lock()
		d.busy = false
		current := s.doings[id] == d
		changed := current && ok && words != d.words
		if changed {
			d.words = words
		}
		var next func()
		if current {
			next = s.doingKick(id, d) // text that came meanwhile
		}
		s.doingMu.Unlock()
		if next != nil {
			next()
		}
		if changed && ctx.Err() == nil {
			s.Publish(ctx, id)
		}
	})
}

// doingEnd drops a session's words and anything waiting for a call: its turn is over. A call still running finds
// nothing to store.
func (s *Service) doingEnd(id string) {
	s.doingMu.Lock()
	defer s.doingMu.Unlock()
	if d := s.doings[id]; d != nil {
		if d.timer != nil {
			d.timer.Stop()
			d.timer = nil
		}
		delete(s.doings, id)
	}
}

// doingOf is a session's running turn's words, "" when none.
func (s *Service) doingOf(id string) string {
	s.doingMu.Lock()
	defer s.doingMu.Unlock()
	if d := s.doings[id]; d != nil {
		return d.words
	}
	return ""
}
