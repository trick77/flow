package schedules

import (
	"context"
	"errors"
	"math/rand/v2"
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
	p, err := Interpret(t.Context(), " every Friday at 18:00 ", zurich, reads("0 18 * * 5", nil), t0, seeded())
	if err != nil {
		t.Fatal(err)
	}
	// t0 is a Thursday: the next Friday 18:00 in Zurich's winter is 17:00 UTC.
	want := time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)
	if p.Interval != "every Friday at 18:00" || p.Cron != "0 18 * * 5" || p.Summary != "Weekly on Friday at 18:00" ||
		len(p.NextRuns) != 3 || !p.NextRuns[0].Equal(want) {
		t.Errorf("preview = %+v, want the first run at %v", p, want)
	}
}

func TestInterpret_errors(t *testing.T) {
	for name, tc := range map[string]struct {
		interval, zone string
		gate           Gate
		want           error
	}{
		"the gate's no": {"when it rains", zurich,
			func(context.Context, string) (string, bool, error) { return "", false, nil }, ErrNotUnderstood},
		"every 5 minutes": {"every 5 minutes", zurich, reads("*/5 * * * *", nil), cron.ErrTooOften},
		"never":           {"every February 30th", zurich, reads("0 9 30 2 *", nil), cron.ErrNeverRuns},
		"server zone":     {"daily", "Local", reads("0 9 * * *", nil), ErrZone},
	} {
		if _, err := Interpret(t.Context(), tc.interval, tc.zone, tc.gate, t0, seeded()); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}

// The cron a client hands back must be a draw of its template: the slot is Flow's to draw, not the client's to pick.
func TestCheckDrawn(t *testing.T) {
	for _, tc := range []struct {
		name           string
		template, cron string
		want           error // nil: taken
	}{
		{"a draw", "~ 7~22 * * *", "37 14 * * *", nil},
		{"nothing drawn", "0 18 * * 5", "0 18 * * 5", nil},
		{"hour above the range", "~ 7~22 * * *", "37 23 * * *", ErrSlot},
		{"fixed field changed", "~ 7~22 * * *", "37 14 * * 1", ErrSlot},
		{"slot left open", "~ 7~22 * * *", "* 14 * * *", ErrSlot},
		{"every 5 minutes", "*/5 * * * *", "*/5 * * * *", cron.ErrTooOften},
	} {
		if _, err := CheckDrawn(tc.template, tc.cron, zurich, t0); !errors.Is(err, tc.want) {
			t.Errorf("%s: CheckDrawn(%q, %q) = %v, want %v", tc.name, tc.template, tc.cron, err, tc.want)
		}
	}
}

// Whatever Interpret draws, CheckDrawn takes back.
func TestCheckDrawn_takesEveryDraw(t *testing.T) {
	rng := seeded()
	for _, template := range []string{"~ 7~22 * * ~", "~ 7~10,19~22 * * *", "~ 7~22 ~ ~ *"} {
		for range 20 {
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
