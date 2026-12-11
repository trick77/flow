package usage

import (
	"cmp"
	"net/http"
	"slices"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/store"
)

// limitHistory is how far back GetUsageLimits reaches for the utilization history.
const limitHistory = 7 * 24 * time.Hour

// GetUsageLimits implements httpapi.Usage: the subscription limits as last reported, and their recent utilization.
func (a *API) GetUsageLimits(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := time.Now()
	if a.Now != nil {
		now = a.Now()
	}
	latest, err := a.Ledger.LatestLimits(ctx)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	history, err := a.Ledger.LimitHistory(ctx, store.Format(now.Add(-limitHistory).UTC()))
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	out := apitypes.UsageLimits{Limits: []apitypes.UsageLimit{}, History: []apitypes.UsageLimitPoint{}}
	for _, l := range latest {
		// A window that reset since its last report says nothing about the new one.
		if l.ResetsAt != nil && !l.ResetsAt.After(now) {
			continue
		}
		out.Limits = append(out.Limits, apitypes.UsageLimit{Provider: l.Provider, LimitType: l.LimitType,
			Status: l.Status, ChangedAt: l.At, Utilization: l.Utilization, ResetsAt: l.ResetsAt})
	}
	slices.SortFunc(out.Limits, func(x, y apitypes.UsageLimit) int {
		return cmp.Or(cmp.Compare(x.Provider, y.Provider), cmp.Compare(x.LimitType, y.LimitType))
	})
	for _, l := range history {
		if l.Utilization == nil {
			continue
		}
		out.History = append(out.History, apitypes.UsageLimitPoint{Provider: l.Provider, LimitType: l.LimitType,
			At: l.At, Utilization: *l.Utilization, ResetsAt: l.ResetsAt})
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}
