package schedules

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"github.com/trick77/toolkit/cron"
)

// MinGap is the least time between two runs of a schedule.
const MinGap = time.Hour

// MaxIntervalLength is how many characters of interval text are read; longer text is not understood.
const MaxIntervalLength = 200

// previewRuns is how many coming runs a preview lists.
const previewRuns = 3

// ErrNotUnderstood is interval text that names no time a schedule can run at ("when it rains").
var ErrNotUnderstood = errors.New("schedules: not a time that can be scheduled")

// ErrGate wraps the gate's own error: the helper model could not be asked, which says nothing of the text.
var ErrGate = errors.New("schedules: the gate could not be asked")

// ErrSlot is a template and cron handed back that are no preview's: the template is none, or the cron is no draw of
// it.
var ErrSlot = errors.New("schedules: the cron is no draw of the template")

// ErrZone is a time zone name that loads no zone, or names the server's own.
var ErrZone = errors.New("schedules: the time zone cannot be used")

// LoadZone loads the zone a schedule runs on by its name, as the profile stores the owner's: any name of the time
// zone database, the ones without an area too ("CET", "GMT", "Japan"), which the profile accepts like any other;
// "" is UTC. ErrZone for a name that loads none, and for the ones that would name the server's clock instead of the
// owner's: "Local", and the files a host's zoneinfo holds beside the zones ("localtime", "posixrules"), which load
// on the host and not in the image.
func LoadZone(name string) (*time.Location, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return time.UTC, nil
	}
	switch strings.ToLower(name) {
	case "local", "localtime", "posixrules":
		return nil, fmt.Errorf("%w: %q", ErrZone, name)
	}
	loc, err := time.LoadLocation(name)
	if err != nil || loc == time.Local {
		return nil, fmt.Errorf("%w: %q", ErrZone, name)
	}
	return loc, nil
}

// Gate reads interval text as a cron template whose free fields are "~" or "a~b" (helper.Service.ParseSchedule). ok
// false: the text names no recurring time; err: the gate could not be asked.
type Gate func(ctx context.Context, text string) (template string, ok bool, err error)

// Preview is an interval read and drawn, before anything is saved.
type Preview struct {
	// Interval is the text as read: trimmed.
	Interval string
	// Template is the gate's reading, Cron the slot drawn from it.
	Template string
	Cron     string
	TimeZone string
	// Summary is the cron in words ("Daily at 07:52").
	Summary string
	// NextRuns are the next three runs after now.
	NextRuns []time.Time
}

// Interpret reads interval text through gate and draws a slot on the wall clock of zone (an IANA name; "" is UTC).
// Its errors: ErrNotUnderstood (no text, too much of it, the gate's no, or a reading that is no template),
// ErrZone, cron.ErrTooOften (runs closer together than MinGap), cron.ErrNeverRuns, and the gate's own, wrapped.
// A nil rng draws from a fresh one.
func Interpret(ctx context.Context, interval, zone string, gate Gate, now time.Time, rng *rand.Rand) (Preview, error) {
	interval = strings.TrimSpace(interval)
	if interval == "" || len([]rune(interval)) > MaxIntervalLength {
		return Preview{}, ErrNotUnderstood
	}
	loc, err := LoadZone(zone)
	if err != nil {
		return Preview{}, err
	}
	template, ok, err := gate(ctx, interval)
	if err != nil {
		return Preview{}, fmt.Errorf("%w: %w", ErrGate, err)
	}
	if !ok || !cron.ValidTemplate(template) {
		return Preview{}, ErrNotUnderstood
	}
	if rng == nil {
		rng = rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())) //nolint:gosec // a slot draw spreads load, it guards nothing
	}
	spec, err := cron.ResolveTemplate(template, loc, now, rng, MinGap)
	switch {
	case err == nil:
	case errors.Is(err, cron.ErrTooOften), errors.Is(err, cron.ErrNeverRuns):
		return Preview{}, err
	default:
		// A template of known tokens that still cannot be drawn is an interval the owner can rephrase.
		return Preview{}, ErrNotUnderstood
	}
	return Preview{
		Interval: interval,
		Template: strings.Join(strings.Fields(template), " "),
		Cron:     spec.String(),
		TimeZone: loc.String(),
		Summary:  spec.Describe(),
		NextRuns: spec.NextRuns(now, loc, previewRuns),
	}, nil
}

// drawn are the bounds a bare "~" is drawn in, per field: cron's own, with a day every month has and Sunday as 0.
var drawn = [5]struct{ min, max int }{{0, 59}, {0, 23}, {1, 28}, {1, 12}, {0, 6}}

// CheckDrawn verifies a template and a cron a client hands back from a preview, so the saved slot is the one the
// owner saw without the client being trusted with it: the template is one, the cron parses and is a draw of it
// (ErrSlot otherwise), it runs (cron.ErrNeverRuns) and keeps MinGap (cron.ErrTooOften) on the wall clock of zone
// (ErrZone). The spec is the cron's.
func CheckDrawn(template, cronExpr, zone string, now time.Time) (cron.Spec, error) {
	loc, err := LoadZone(zone)
	if err != nil {
		return cron.Spec{}, err
	}
	if !cron.ValidTemplate(template) || !isDraw(template, cronExpr) {
		return cron.Spec{}, ErrSlot
	}
	spec, err := cron.ParseCron(cronExpr)
	if err != nil {
		return cron.Spec{}, ErrSlot
	}
	if spec.Next(now, loc).IsZero() {
		return cron.Spec{}, cron.ErrNeverRuns
	}
	if spec.MinGap(now, loc) < MinGap {
		return cron.Spec{}, cron.ErrTooOften
	}
	return spec, nil
}

// isDraw reports whether cronExpr is template with every slot drawn: field by field and item by item, what the
// template fixes is the same text, a "~" is one number in the field's draw bounds, an "a~b" one in a to b. The
// template is a valid one.
func isDraw(template, cronExpr string) bool {
	tf, cf := strings.Fields(template), strings.Fields(cronExpr)
	if len(tf) != len(drawn) || len(cf) != len(drawn) {
		return false
	}
	for i := range tf {
		ti, ci := strings.Split(tf[i], ","), strings.Split(cf[i], ",")
		if len(ti) != len(ci) {
			return false
		}
		for j, item := range ti {
			if !strings.Contains(item, "~") {
				if ci[j] != item {
					return false
				}
				continue
			}
			lo, hi := drawn[i].min, drawn[i].max
			if item != "~" {
				a, b, _ := strings.Cut(item, "~")
				var errA, errB error
				lo, errA = strconv.Atoi(a)
				hi, errB = strconv.Atoi(b)
				if errA != nil || errB != nil {
					return false
				}
			}
			// The number as a draw writes it: no sign, no leading zero.
			v, err := strconv.Atoi(ci[j])
			if err != nil || strconv.Itoa(v) != ci[j] || v < lo || v > hi {
				return false
			}
		}
	}
	return true
}
