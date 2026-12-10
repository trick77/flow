package schedules

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // as the server binary: every zone name loads, whatever the host's zoneinfo holds

	"github.com/trick77/toolkit/cron"
)

const zurich = "Europe/Zurich"

// reads is a gate that reads every text as template, counting its calls.
func reads(template string, calls *int) Gate {
	return func(context.Context, string) (string, bool, error) {
		if calls != nil {
			*calls++
		}
		return template, true, nil
	}
}

func seeded() *rand.Rand { return rand.New(rand.NewPCG(1, 2)) } //nolint:gosec // a fixed draw for the test

func TestInterpret(t *testing.T) {
	var asked string
	gate := func(_ context.Context, text string) (string, bool, error) {
		asked = text
		return "~  7~22 * * ~", true, nil
	}
	p, err := Interpret(t.Context(), " once a week ", zurich, gate, t0, seeded())
	if err != nil {
		t.Fatal(err)
	}
	if asked != "once a week" || p.Interval != "once a week" || p.Template != "~ 7~22 * * ~" || p.TimeZone != zurich {
		t.Errorf("preview = %+v, gate asked %q", p, asked)
	}
	if !strings.HasPrefix(p.Summary, "Weekly on ") {
		t.Errorf("summary = %q", p.Summary)
	}
	if len(p.NextRuns) != 3 || !p.NextRuns[0].After(t0) || p.NextRuns[1].Sub(p.NextRuns[0]) != 7*24*time.Hour ||
		p.NextRuns[2].Sub(p.NextRuns[1]) != 7*24*time.Hour {
		t.Errorf("next runs = %v, want three a week apart after %v", p.NextRuns, t0)
	}
	if h := p.NextRuns[0].In(mustZone(t, zurich)).Hour(); h < 7 || h > 22 {
		t.Errorf("first run at hour %d in Zurich, want 7 to 22", h)
	}
	// The slot drawn is one CheckDrawn takes back, and the same seed draws it again.
	if spec, err := CheckDrawn(p.Template, p.Cron, zurich, t0); err != nil || spec.String() != p.Cron {
		t.Errorf("CheckDrawn(%q, %q) = %q, %v", p.Template, p.Cron, spec.String(), err)
	}
	again, err := Interpret(t.Context(), "once a week", zurich, gate, t0, seeded())
	if err != nil || again.Cron != p.Cron {
		t.Errorf("same seed drew %q, %v; want %q", again.Cron, err, p.Cron)
	}
	// Another draw, with no rng given, is a slot of the template too.
	free, err := Interpret(t.Context(), "once a week", zurich, gate, t0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CheckDrawn(free.Template, free.Cron, zurich, t0); err != nil {
		t.Errorf("CheckDrawn of a free draw %q: %v", free.Cron, err)
	}
}

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestInterpret_fixedTime(t *testing.T) {
	p, err := Interpret(t.Context(), "every Friday at 18:00", zurich, reads("0 18 * * 5", nil), t0, seeded())
	if err != nil {
		t.Fatal(err)
	}
	// t0 is a Thursday: the next Friday 18:00 in Zurich's winter is 17:00 UTC.
	want := time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)
	if p.Cron != "0 18 * * 5" || p.Summary != "Weekly on Friday at 18:00" || !p.NextRuns[0].Equal(want) {
		t.Errorf("preview = %+v, want the first run at %v", p, want)
	}
	// An empty zone is UTC.
	p, err = Interpret(t.Context(), "every Friday at 18:00", "", reads("0 18 * * 5", nil), t0, seeded())
	if err != nil || p.TimeZone != "UTC" || !p.NextRuns[0].Equal(want.Add(time.Hour)) {
		t.Errorf("preview in UTC = %+v, %v", p, err)
	}
}

// Every zone name the profile takes runs a schedule, the ones without an area too: the preview's slot, the save's
// check and the worker's next slot all load it.
func TestInterpret_zonesWithoutAnArea(t *testing.T) {
	for zone, first := range map[string]time.Time{
		"CET":   time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC),
		"GMT":   time.Date(2026, 12, 11, 18, 0, 0, 0, time.UTC),
		"Japan": time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC),
		"UTC":   time.Date(2026, 12, 11, 18, 0, 0, 0, time.UTC),
	} {
		p, err := Interpret(t.Context(), "every Friday at 18:00", zone, reads("0 18 * * 5", nil), t0, seeded())
		if err != nil || p.TimeZone != zone || !p.NextRuns[0].Equal(first) {
			t.Errorf("%s: preview %+v, %v; want the first run at %v", zone, p, err, first)
			continue
		}
		if _, err := CheckDrawn(p.Template, p.Cron, zone, t0); err != nil {
			t.Errorf("%s: CheckDrawn: %v", zone, err)
		}
		if got := next(Schedule{Cron: p.Cron, TimeZone: zone}, t0); got == nil || !got.Equal(first) {
			t.Errorf("%s: next slot %v, want %v", zone, got, first)
		}
	}
}

func TestInterpret_errors(t *testing.T) {
	down := errors.New("down")
	for name, tc := range map[string]struct {
		interval, zone string
		gate           Gate
		want           error
		gateCalls      int
	}{
		"the gate's no": {"when it rains", zurich,
			func(context.Context, string) (string, bool, error) { return "", false, nil }, ErrNotUnderstood, 1},
		"no template":      {"x", zurich, reads("garbage", nil), ErrNotUnderstood, 1},
		"names in a field": {"x", zurich, reads("0 9 * * MON", nil), ErrNotUnderstood, 1},
		"every 5 minutes":  {"every 5 minutes", zurich, reads("*/5 * * * *", nil), cron.ErrTooOften, 1},
		"twice an hour":    {"twice an hour", zurich, reads("0,30 * * * *", nil), cron.ErrTooOften, 1},
		"never":            {"every February 30th", zurich, reads("0 9 30 2 *", nil), cron.ErrNeverRuns, 1},
		"gate down": {"daily", zurich,
			func(context.Context, string) (string, bool, error) { return "", false, down }, down, 1},
		"blank":        {"  ", zurich, reads("0 9 * * *", nil), ErrNotUnderstood, 0},
		"too long":     {strings.Repeat("x", MaxIntervalLength+1), zurich, reads("0 9 * * *", nil), ErrNotUnderstood, 0},
		"unknown zone": {"daily", "Mars/Olympus", reads("0 9 * * *", nil), ErrZone, 0},
		"server zone":  {"daily", "Local", reads("0 9 * * *", nil), ErrZone, 0},
		"host's file":  {"daily", "localtime", reads("0 9 * * *", nil), ErrZone, 0},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			gate := func(ctx context.Context, text string) (string, bool, error) {
				calls++
				return tc.gate(ctx, text)
			}
			p, err := Interpret(t.Context(), tc.interval, tc.zone, gate, t0, seeded())
			if !errors.Is(err, tc.want) {
				t.Errorf("Interpret = %+v, %v; want %v", p, err, tc.want)
			}
			if calls != tc.gateCalls {
				t.Errorf("gate asked %d times, want %d", calls, tc.gateCalls)
			}
		})
	}
}

// Exactly MinGap apart is allowed.
func TestInterpret_hourly(t *testing.T) {
	p, err := Interpret(t.Context(), "every hour", zurich, reads("~ * * * *", nil), t0, seeded())
	if err != nil {
		t.Fatal(err)
	}
	if len(p.NextRuns) != 3 || p.NextRuns[1].Sub(p.NextRuns[0]) != MinGap {
		t.Errorf("next runs = %v", p.NextRuns)
	}
}

func TestCheckDrawn(t *testing.T) {
	for _, tc := range []struct {
		name           string
		template, cron string
		zone           string
		want           error // nil: taken
	}{
		{"a draw", "~ 7~22 * * *", "37 14 * * *", zurich, nil},
		{"range ends", "~ 7~22 * * *", "0 7 * * *", zurich, nil},
		{"range ends, upper", "~ 7~22 * * *", "59 22 * * *", zurich, nil},
		{"spaces", " ~  7~22 * * * ", "37  14 * * *", zurich, nil},
		{"nothing drawn", "0 18 * * 5", "0 18 * * 5", zurich, nil},
		{"two slots in a field", "~ 7~10,19~22 * * *", "5 8,20 * * *", zurich, nil},
		{"drawn day of the month", "~ 7~22 ~ * *", "5 8 28 * *", zurich, nil},
		{"drawn weekday", "~ 7~22 * * ~", "5 8 * * 6", zurich, nil},
		{"an hour apart", "0 9,10 * * *", "0 9,10 * * *", zurich, nil},
		{"utc", "~ 7~22 * * *", "37 14 * * *", "", nil},

		{"hour below the range", "~ 7~22 * * *", "37 6 * * *", zurich, ErrSlot},
		{"hour above the range", "~ 7~22 * * *", "37 23 * * *", zurich, ErrSlot},
		{"fixed field changed", "~ 7~22 * * *", "37 14 * * 1", zurich, ErrSlot},
		{"fixed field widened", "~ 7~22 * * 1-5", "37 14 * * *", zurich, ErrSlot},
		{"slot left open", "~ 7~22 * * *", "* 14 * * *", zurich, ErrSlot},
		{"slot not drawn", "~ 7~22 * * *", "~ 14 * * *", zurich, ErrSlot},
		{"slot as a range", "~ 7~22 * * *", "37 7-22 * * *", zurich, ErrSlot},
		{"slot as a list", "~ 7~22 * * *", "0,30 14 * * *", zurich, ErrSlot},
		{"a slot missing", "~ 7~10,19~22 * * *", "5 8 * * *", zurich, ErrSlot},
		{"slots swapped", "~ 7~10,19~22 * * *", "5 20,8 * * *", zurich, ErrSlot},
		{"leading zero", "~ 7~22 * * *", "07 14 * * *", zurich, ErrSlot},
		{"signed", "~ 7~22 * * *", "+7 14 * * *", zurich, ErrSlot},
		{"day no month has", "~ 7~22 ~ * *", "5 8 29 * *", zurich, ErrSlot},
		{"second Sunday", "~ 7~22 * * ~", "5 8 * * 7", zurich, ErrSlot},
		{"minute out of the field", "~ 7~22 * * *", "60 14 * * *", zurich, ErrSlot},
		{"four fields", "~ 7~22 * * *", "37 14 * *", zurich, ErrSlot},
		{"no template", "garbage", "0 9 * * *", zurich, ErrSlot},
		{"template with a stepped slot", "~/2 9 * * *", "4 9 * * *", zurich, ErrSlot},
		{"no cron", "0 9 * * x", "0 9 * * x", zurich, ErrSlot},

		{"every 5 minutes", "*/5 * * * *", "*/5 * * * *", zurich, cron.ErrTooOften},
		{"a minute short of the hour", "0,59 9 * * *", "0,59 9 * * *", zurich, cron.ErrTooOften},
		{"two slots drawn close", "~ 7~10,7~10 * * *", "5 8,8 * * *", zurich, nil},
		{"two minutes drawn close", "~,~ 9 * * *", "5,35 9 * * *", zurich, cron.ErrTooOften},
		{"never", "0 9 30 2 *", "0 9 30 2 *", zurich, cron.ErrNeverRuns},
		{"unknown zone", "~ 7~22 * * *", "37 14 * * *", "Mars/Olympus", ErrZone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec, err := CheckDrawn(tc.template, tc.cron, tc.zone, t0)
			if !errors.Is(err, tc.want) {
				t.Fatalf("CheckDrawn(%q, %q) = %v, want %v", tc.template, tc.cron, err, tc.want)
			}
			if tc.want == nil && (err != nil || spec.String() != strings.Join(strings.Fields(tc.cron), " ")) {
				t.Errorf("CheckDrawn(%q, %q) = %q, %v", tc.template, tc.cron, spec.String(), err)
			}
		})
	}
}

// Whatever Interpret draws, CheckDrawn takes back.
func TestCheckDrawn_takesEveryDraw(t *testing.T) {
	rng := seeded()
	for _, template := range []string{"~ 7~22 * * ~", "~ 7~22 * * *", "~ 6~10 * * 1-5", "~ 7~10,19~22 * * *",
		"~ 7~22 1~14,15~28 * *", "~ 7~22 ~ ~ *", "~ * * * *"} {
		for range 50 {
			p, err := Interpret(t.Context(), "x", zurich, reads(template, nil), t0, rng)
			if err != nil {
				t.Fatalf("Interpret(%q): %v", template, err)
			}
			if _, err := CheckDrawn(p.Template, p.Cron, zurich, t0); err != nil {
				t.Fatalf("CheckDrawn(%q, %q): %v", p.Template, p.Cron, err)
			}
		}
	}
}
