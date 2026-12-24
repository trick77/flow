package logstore

import (
	"context"
	"log/slog"
	"strings"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/redact"
)

// maxValue caps one attr value, and the message, as stored.
const maxValue = 4 << 10

// accessMsg is the access log's message; its records are stored from warn up only, or every request would push the
// rest out.
const accessMsg = "http_request"

// defaultArea is a record's area when no area attr names one.
const defaultArea = "server"

// Attrs with a column of their own, read at the top level only.
const (
	keyArea    = "area"
	keyProject = "project"
	keySandbox = "sandbox"
	keySession = "session"
)

// tee passes every record to next unchanged (stderr stays as it was) and queues the ones worth keeping for the
// database. It remembers WithAttrs and WithGroup so area and the columns come out right for derived loggers.
type tee struct {
	s    *Store
	next slog.Handler
	// prefix is the open groups as "a.b." (empty at the top level).
	prefix string
	// attrs are the flattened attrs added through WithAttrs, cols their top-level area, project, sandbox and session.
	attrs map[string]string
	cols  columns
}

// columns are the attrs stored in a column of their own; nil when not set.
type columns struct {
	area, project, sandbox, session *string
}

// Handler returns a handler that passes every record to next and queues the info-and-above ones for the database
// (Attach writes them). It never blocks: with the queue full a record is dropped and counted.
func (s *Store) Handler(next slog.Handler) slog.Handler {
	s.own.Store(slog.New(next))
	return &tee{s: s, next: next}
}

// Enabled is next's answer, and true from info up: those are stored whatever the stderr level.
func (t *tee) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelInfo || t.next.Enabled(ctx, l)
}

func (t *tee) Handle(ctx context.Context, r slog.Record) error {
	var err error
	if t.next.Enabled(ctx, r.Level) {
		err = t.next.Handle(ctx, r)
	}
	if keep(r) {
		t.s.enqueue(t.record(ctx, r))
	}
	return err
}

// keep is whether r goes to the database: info and above, the access log from warn.
func keep(r slog.Record) bool {
	if r.Level < slog.LevelInfo {
		return false
	}
	return r.Message != accessMsg || r.Level >= slog.LevelWarn
}

func (t *tee) WithAttrs(as []slog.Attr) slog.Handler {
	c := t.clone()
	c.next = t.next.WithAttrs(as)
	for _, a := range as {
		c.add(c.attrs, &c.cols, a)
	}
	return c
}

func (t *tee) WithGroup(name string) slog.Handler {
	if name == "" {
		return t
	}
	c := t.clone()
	c.next = t.next.WithGroup(name)
	c.prefix += name + "."
	return c
}

func (t *tee) clone() *tee {
	c := *t
	c.attrs = make(map[string]string, len(t.attrs))
	for k, v := range t.attrs {
		c.attrs[k] = v
	}
	return &c
}

// add flattens a under the open groups into attrs; at the top level a column attr goes to cols instead.
func (t *tee) add(attrs map[string]string, cols *columns, a slog.Attr) {
	if t.prefix == "" {
		if p := cols.slot(a.Key); p != nil {
			if a.Value.Kind() != slog.KindGroup {
				v := value(a.Value.Resolve())
				*p = &v
				return
			}
		}
	}
	flatten(attrs, t.prefix, a)
}

// slot is where the column attr key goes; nil for any other key.
func (c *columns) slot(key string) **string {
	switch key {
	case keyArea:
		return &c.area
	case keyProject:
		return &c.project
	case keySandbox:
		return &c.sandbox
	case keySession:
		return &c.session
	}
	return nil
}

// flatten writes a into m under prefix: groups as a.b, empty attrs dropped, a group without a key inlined.
func flatten(m map[string]string, prefix string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return
	}
	if a.Value.Kind() == slog.KindGroup {
		p := prefix
		if a.Key != "" {
			p += a.Key + "."
		}
		for _, g := range a.Value.Group() {
			flatten(m, p, g)
		}
		return
	}
	m[prefix+a.Key] = value(a.Value)
}

// value is v as stored: an error's text, otherwise slog's string form; redacted and capped.
func value(v slog.Value) string {
	var s string
	if e, ok := v.Any().(error); ok && v.Kind() == slog.KindAny && e != nil {
		s = e.Error()
	} else {
		s = v.String()
	}
	return capValue(redact.String(s))
}

func capValue(s string) string {
	if len(s) <= maxValue {
		return s
	}
	return strings.ToValidUTF8(s[:maxValue], "")
}

// levelName maps a slog level to the stored one; anything above error is ERROR.
func levelName(l slog.Level) string {
	switch {
	case l >= slog.LevelError:
		return "ERROR"
	case l >= slog.LevelWarn:
		return "WARN"
	}
	return "INFO"
}

// record is r as stored: the tee's attrs and columns, over them the attrs bound to ctx (kit's logging.With, the
// request_id among them; kit's own handler adds them on the stderr path only, after the tee), latest binding winning,
// and over all r's own.
func (t *tee) record(ctx context.Context, r slog.Record) pending {
	bound := logging.Bound(ctx)
	attrs := make(map[string]string, len(t.attrs)+len(bound)+r.NumAttrs())
	for k, v := range t.attrs {
		attrs[k] = v
	}
	cols := t.cols
	for _, a := range bound {
		t.add(attrs, &cols, a)
	}
	r.Attrs(func(a slog.Attr) bool {
		t.add(attrs, &cols, a)
		return true
	})
	at := r.Time
	if at.IsZero() {
		at = t.s.now()
	}
	area := defaultArea
	if cols.area != nil && *cols.area != "" {
		area = *cols.area
	}
	return pending{level: r.Level, rec: Record{At: at, Level: levelName(r.Level), Area: area,
		Msg: capValue(redact.String(r.Message)), Attrs: attrs, Project: cols.project, Sandbox: cols.sandbox,
		Session: cols.session}}
}
