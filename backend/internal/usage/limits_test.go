package usage

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/store"
)

// limitRow inserts a metering_limits row; nil utilization or resets is NULL.
func (r *rig) limitRow(t *testing.T, id, provider, limitType string, util *float64, resets *time.Time, status string,
	at time.Time) {
	t.Helper()
	r.exec(t, `INSERT INTO metering_limits (id, provider, limit_type, utilization, resets_at, status, at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, id, provider, limitType, util, store.Null(resets), status, store.Format(at))
}

func serveLimits(t *testing.T, api *API) apitypes.UsageLimits {
	t.Helper()
	w := httptest.NewRecorder()
	api.GetUsageLimits(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/usage/limits", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var out apitypes.UsageLimits
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func ptime(t time.Time) *time.Time { return &t }

// The latest row per series whose reset is not past, by provider and limit type; the history holds the last 7 days'
// rows with a utilization, oldest first.
func TestGetUsageLimits(t *testing.T) {
	r := newRig(t)
	now := t0
	r.api.Now = func() time.Time { return now }
	day := 24 * time.Hour
	future := ptime(now.Add(3 * time.Hour))
	// claude seven_day: one row before the history window, one at its start, one without a utilization, the latest.
	r.limitRow(t, "a1", "claude", "seven_day", usd(0.2), ptime(now.Add(2*day)), "allowed", now.Add(-8*day))
	r.limitRow(t, "a2", "claude", "seven_day", usd(0.3), ptime(now.Add(2*day)), "allowed", now.Add(-7*day))
	r.limitRow(t, "a3", "claude", "seven_day", nil, ptime(now.Add(2*day)), "allowed", now.Add(-2*day))
	r.limitRow(t, "a4", "claude", "seven_day", usd(0.5), ptime(now.Add(2*day)), "allowed_warning", now.Add(-time.Hour))
	r.limitRow(t, "b1", "claude", "five_hour", usd(0.9), future, "allowed", now.Add(-4*time.Hour))
	r.limitRow(t, "b2", "claude", "five_hour", usd(0.1), future, "allowed", now.Add(-2*time.Hour))
	// Expired: its window reset at now.
	r.limitRow(t, "c1", "claude", "opus", usd(0.7), ptime(now), "rejected", now.Add(-3*time.Hour))
	// No reset reported: kept.
	r.limitRow(t, "d1", "anthropic", "tokens", nil, nil, "allowed", now.Add(-30*time.Minute))
	// A history point without a reset, the series' latest.
	r.limitRow(t, "d2", "anthropic", "tokens", usd(0.4), nil, "allowed", now.Add(-20*time.Minute))

	got := serveLimits(t, r.api)
	same(t, "limits", got.Limits, []apitypes.UsageLimit{
		{Provider: "anthropic", LimitType: "tokens", Status: "allowed", ChangedAt: now.Add(-20 * time.Minute),
			Utilization: usd(0.4)},
		{Provider: "claude", LimitType: "five_hour", Status: "allowed", ChangedAt: now.Add(-2 * time.Hour),
			Utilization: usd(0.1), ResetsAt: future},
		{Provider: "claude", LimitType: "seven_day", Status: "allowed_warning", ChangedAt: now.Add(-time.Hour),
			Utilization: usd(0.5), ResetsAt: ptime(now.Add(2 * day))},
	})
	// Each point carries its row's reset, the expired one's too: the chart ends a held value there.
	same(t, "history", got.History, []apitypes.UsageLimitPoint{
		{Provider: "claude", LimitType: "seven_day", At: now.Add(-7 * day), Utilization: 0.3,
			ResetsAt: ptime(now.Add(2 * day))},
		{Provider: "claude", LimitType: "five_hour", At: now.Add(-4 * time.Hour), Utilization: 0.9, ResetsAt: future},
		{Provider: "claude", LimitType: "opus", At: now.Add(-3 * time.Hour), Utilization: 0.7, ResetsAt: ptime(now)},
		{Provider: "claude", LimitType: "five_hour", At: now.Add(-2 * time.Hour), Utilization: 0.1, ResetsAt: future},
		{Provider: "claude", LimitType: "seven_day", At: now.Add(-time.Hour), Utilization: 0.5,
			ResetsAt: ptime(now.Add(2 * day))},
		{Provider: "anthropic", LimitType: "tokens", At: now.Add(-20 * time.Minute), Utilization: 0.4},
	})
}

// A Claude limit from before the stored subscription token was set may be another account's; another provider's and a
// later one stay.
func TestGetUsageLimits_newToken(t *testing.T) {
	r := newRig(t)
	now := t0
	r.api.Now = func() time.Time { return now }
	r.limitRow(t, "a1", "claude", "seven_day", usd(0.95), nil, "allowed", now.Add(-2*time.Hour))
	r.limitRow(t, "a2", "claude", "five_hour", usd(0.2), nil, "allowed", now.Add(-time.Minute))
	r.limitRow(t, "b1", "anthropic", "tokens", usd(0.4), nil, "allowed", now.Add(-2*time.Hour))
	if n := len(serveLimits(t, r.api).Limits); n != 3 {
		t.Fatalf("without a token %d limits, want 3", n)
	}
	set := store.Format(now.Add(-time.Hour))
	r.exec(t, `INSERT INTO credentials (id, kind, sealed, created_at, updated_at) VALUES ('c1', 'claude_token', x'00', ?, ?)`,
		set, set)
	var got []string
	for _, l := range serveLimits(t, r.api).Limits {
		got = append(got, l.Provider+"/"+l.LimitType)
	}
	same(t, "limits", got, []string{"anthropic/tokens", "claude/five_hour"})
}
