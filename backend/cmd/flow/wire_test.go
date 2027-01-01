package main

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/apphub"
	"github.com/trick77/flow/internal/chats"
	"github.com/trick77/flow/internal/checks"
	"github.com/trick77/flow/internal/config"
	"github.com/trick77/flow/internal/egress"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/preview"
	"github.com/trick77/flow/internal/sandbox/sandboxfake"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/schedules"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/signals"
)

// wireGuard bounds each wait for what wire started: a hang guard only.
const wireGuard = 30 * time.Second

// fakeDialer reaches the same flowd at every endpoint.
type fakeDialer struct{ api flowdproto.API }

func (d fakeDialer) Dial(flowdproto.Endpoint) flowdproto.API { return d.api }

// The running server sets every hook of the services it wires. Most are nil-safe, so one wire forgets fails nowhere:
// its feature is silently off. A hook left unset on purpose is on the optional list with its reason.
func TestWire_setsEveryHook(t *testing.T) {
	clock := map[string]string{"Now": "the tests' clock; nil is time.Now"}
	optional := map[reflect.Type]map[string]string{
		reflect.TypeFor[sessions.Service]():  clock,
		reflect.TypeFor[sandboxes.Manager](): {},
		reflect.TypeFor[schedules.Service](): clock,
		reflect.TypeFor[signals.Service]():   clock,
		reflect.TypeFor[egress.Service]():    clock,
		reflect.TypeFor[egress.Watch]():      clock,
		reflect.TypeFor[egress.API]():        clock,
		reflect.TypeFor[chats.Service]():     clock,
	}
	for _, service := range wired(t) {
		v := reflect.ValueOf(service).Elem()
		typ := v.Type()
		reasons, seen := optional[typ], map[string]bool{}
		for i := range typ.NumField() {
			f := typ.Field(i)
			if !f.IsExported() || f.Type.Kind() != reflect.Func && f.Type.Kind() != reflect.Interface {
				continue
			}
			seen[f.Name] = true
			reason, listed := reasons[f.Name]
			switch set := isSet(v.Field(i)); {
			case !set && !listed:
				t.Errorf("wire leaves %s.%s unset", typ, f.Name)
			case set && listed:
				t.Errorf("wire sets %s.%s, listed as optional (%s)", typ, f.Name, reason)
			}
		}
		for name := range reasons {
			if !seen[name] {
				t.Errorf("optional names %s.%s, no exported func or interface field", typ, name)
			}
		}
	}
}

// isSet reports whether the func or interface v holds something; an interface around a nil pointer does not.
func isSet(v reflect.Value) bool {
	if v.IsNil() {
		return false
	}
	return v.Kind() != reflect.Interface || v.Elem().Kind() != reflect.Pointer || !v.Elem().IsNil()
}

// wired runs wire as serve does, on a fresh database, a fake runtime and a fake flowd, with every feature on that has
// it set more hooks, and returns pointers to the services that have hooks. What it started ends with the test, before
// the database closes.
func wired(t *testing.T) []any {
	t.Helper()
	// The two models' keys: only their presence is read, nothing here calls a model.
	t.Setenv("LLMWIRE_ZAI_API_KEY", "unused")
	t.Setenv("LLMWIRE_OPENAI_API_KEY", "unused")
	dir := t.TempDir()
	cfg := testConfig()
	cfg.Addr, cfg.AuthMode = "127.0.0.1:8080", config.AuthDev
	cfg.DBPath = filepath.Join(dir, "flow.db")
	cfg.FlowdDir, cfg.SidecarDir = filepath.Join(dir, "flowd"), filepath.Join(dir, "sidecar")
	cfg.SealKey = make([]byte, 32)
	// Not served: the proxy listens in egressParts.run only.
	cfg.Egress = config.Egress{On: true, Listen: netip.MustParseAddrPort("127.0.0.1:3128")}
	cfg.PreviewDomain = "localhost" // no name of Flow's own to look up
	cfg.Helper.Model = "glm-5.3-flash"
	cfg.DecisionModel = "gpt-6-luna"
	cfg.EmbeddingModel = "text-embedding-3-small"

	db := testDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	hub := apphub.New[apitypes.AppEvent](apphub.Options{})
	var bg sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		bg.Wait()
		hub.Close()
	})
	eg, err := newEgress(ctx, cfg, db, func(e apitypes.AppEvent) { hub.Publish(e) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eg.svc.Close)
	meter := &metering.Recorder{Store: metering.SQL{DB: db}}
	obs, err := decisionObserver(db, meter, cfg.DecisionModel, os.LookupEnv)
	if err != nil {
		t.Fatal(err)
	}
	var opts httpapi.Options
	opts.Areas.Egress = eg.api
	opts.Areas.Checks = &checks.API{Service: &checks.Service{Store: checks.SQL{DB: db}}}
	svc, ctl, manager, notes, sched, sig, chatSvc, err := wire(ctx, cfg, db, sandboxfake.New(),
		fakeDialer{flowdfake.New()}, hub, eg, meter, obs, &opts.Areas, &bg,
		func(svc *sessions.Service, manager *sandboxes.Manager) (*preview.Service, error) {
			return wirePreviews(cfg, sessions.SQL{DB: db}, manager, svc, &opts)
		})
	if err != nil {
		t.Fatal(err)
	}
	// The order of serve's shutdown.
	t.Cleanup(func() {
		cancel()
		sched.WaitSchedules()
		sig.Wait()
		svc.WaitPulls()
		svc.WaitSettle()
		svc.WaitIdle()
		svc.WaitRecap()
		ctl.Wait()
		svc.WaitReports()
		svc.WaitFollowers()
		chatSvc.Wait()
		manager.WaitAutoUpdate()
		manager.WaitJanitor()
		if !manager.WaitBackground(wireGuard) {
			t.Error("the sandbox manager's background work did not end")
		}
		obs.Wait()
		if !svc.FlushTitles(wireGuard) {
			t.Error("the title calls did not end")
		}
		if !notes.Wait(wireGuard) {
			t.Error("the push deliveries did not end")
		}
	})
	return []any{svc, manager, sched, sig, eg.svc, eg.watch, eg.api, chatSvc}
}
