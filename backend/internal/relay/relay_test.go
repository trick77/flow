package relay

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandboxes"
)

// A sandbox that does not run is asked ever more rarely; any other failure in between is asked again at the plain
// retry and starts the waits over.
func TestServe_waits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		busy := errors.New("the store is busy")
		answers := []error{sandboxes.ErrNotWarm, sandboxes.ErrNotWarm, sandboxes.ErrNotWarm, busy, busy,
			sandboxes.ErrNotWarm, sandboxes.ErrNotWarm}
		ctx, cancel := context.WithCancel(t.Context())
		start, n := time.Now(), 0
		var at []time.Duration
		s := Stream{Retry: time.Second, MaxRetry: 30 * time.Second, Heartbeat: time.Hour,
			Warm: func(context.Context) (flowdproto.API, error) {
				at = append(at, time.Since(start))
				if n == len(answers) {
					cancel()
					return nil, busy
				}
				n++
				return nil, answers[n-1]
			}}
		s.Serve(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil), "s1")
		// Waits 1, 2, 4 s; then 1, 1; then 1, 2.
		want := []time.Duration{0, 1, 3, 7, 8, 9, 10, 12}
		for i := range want {
			want[i] *= time.Second
		}
		if !slices.Equal(at, want) {
			t.Errorf("asked at %v, want %v", at, want)
		}
	})
}
