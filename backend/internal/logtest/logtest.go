// Package logtest records what code under test logs, for assertions on a line's level, message and attributes.
package logtest

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
)

// line is one record: its attributes, the logger's and its own, by key.
type line struct {
	level slog.Level
	msg   string
	attrs map[string]string
}

// Log holds the records of the logger New made; safe for concurrent use.
type Log struct {
	mu    sync.Mutex
	lines []line
}

// New is a logger and the Log it writes to, every level included.
func New() (*slog.Logger, *Log) {
	l := &Log{}
	return slog.New(handler{log: l}), l
}

type handler struct {
	log   *Log
	attrs []slog.Attr
}

func (h handler) Enabled(context.Context, slog.Level) bool { return true }

func (h handler) Handle(_ context.Context, r slog.Record) error {
	n := line{level: r.Level, msg: r.Message, attrs: map[string]string{}}
	add := func(a slog.Attr) bool {
		n.attrs[a.Key] = a.Value.Resolve().String()
		return true
	}
	for _, a := range h.attrs {
		add(a)
	}
	r.Attrs(add)
	h.log.mu.Lock()
	defer h.log.mu.Unlock()
	h.log.lines = append(h.log.lines, n)
	return nil
}

func (h handler) WithAttrs(as []slog.Attr) slog.Handler {
	h.attrs = append(slices.Clone(h.attrs), as...)
	return h
}

func (h handler) WithGroup(string) slog.Handler { return h }

// Count is how many records have the level, the message and every attribute of kv (key, value, …). Values are equal as
// text; an "err" holds its value somewhere, as errors are wrapped.
func (l *Log) Count(level slog.Level, msg string, kv ...string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, r := range l.lines {
		ok := r.level == level && r.msg == msg
		for i := 0; ok && i+1 < len(kv); i += 2 {
			got, has := r.attrs[kv[i]]
			ok = has && (got == kv[i+1] || kv[i] == "err" && strings.Contains(got, kv[i+1]))
		}
		if ok {
			n++
		}
	}
	return n
}

// Want fails the test unless exactly one record matches (Count).
func (l *Log) Want(t testing.TB, level slog.Level, msg string, kv ...string) {
	t.Helper()
	if n := l.Count(level, msg, kv...); n != 1 {
		t.Errorf("%d lines %s %q with %q, want one, in:\n%s", n, level, msg, kv, l)
	}
}

// String is every record, a line each.
func (l *Log) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var b strings.Builder
	for _, r := range l.lines {
		fmt.Fprintf(&b, "%s %q %v\n", r.level, r.msg, r.attrs)
	}
	return b.String()
}
