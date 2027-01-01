// Command flow is the server: the JSON API and the embedded UI.
package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // the image ships no zoneinfo; TZ from .env must load anyway

	"github.com/trick77/ship/kit/httpx"
	"github.com/trick77/ship/kit/logging"
	"github.com/trick77/ship/kit/run"
	"github.com/trick77/ship/kit/version"

	"github.com/trick77/flow/internal/apitokens"
	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/apphub"
	"github.com/trick77/flow/internal/archivesearch"
	"github.com/trick77/flow/internal/auth"
	"github.com/trick77/flow/internal/chats"
	"github.com/trick77/flow/internal/chattools"
	"github.com/trick77/flow/internal/checks"
	"github.com/trick77/flow/internal/config"
	"github.com/trick77/flow/internal/configsync"
	"github.com/trick77/flow/internal/control"
	"github.com/trick77/flow/internal/credentials"
	"github.com/trick77/flow/internal/dbbackup"
	"github.com/trick77/flow/internal/decide"
	"github.com/trick77/flow/internal/decisions"
	"github.com/trick77/flow/internal/deploy"
	"github.com/trick77/flow/internal/egress"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/github"
	"github.com/trick77/flow/internal/harnesses"
	"github.com/trick77/flow/internal/helper"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/ideas"
	"github.com/trick77/flow/internal/logstore"
	"github.com/trick77/flow/internal/mcpservers"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/notify"
	"github.com/trick77/flow/internal/preview"
	"github.com/trick77/flow/internal/profile"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/redact"
	"github.com/trick77/flow/internal/review"
	"github.com/trick77/flow/internal/sandbox"
	"github.com/trick77/flow/internal/sandbox/incus"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/schedules"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/signals"
	"github.com/trick77/flow/internal/store"
	"github.com/trick77/flow/internal/system"
	"github.com/trick77/flow/internal/terminals"
	"github.com/trick77/flow/internal/timeline"
	"github.com/trick77/flow/internal/usage"
	"github.com/trick77/flow/internal/webpush"
	"github.com/trick77/flow/web"
)

// shutdownTimeout lets in-flight requests finish on SIGTERM.
const shutdownTimeout = 15 * time.Second

// titleFlushTimeout bounds the wait for background title calls after the drain: they end with the base context, so
// this is only their way out (a metering write under way ends with it too).
const titleFlushTimeout = 5 * time.Second

// sandboxWaitTimeout bounds the shutdown's wait for the sandbox manager's background work: a bring-up runs for
// minutes past a cancel, and compose's stop gives the whole shutdown 45 s (stop_grace_period).
const sandboxWaitTimeout = 3 * time.Second

// workerWaitTimeout bounds the shutdown's wait for all the workers together, sandboxWaitTimeout included: with the
// drain, the titles and the push deliveries it stays below compose's 45 s, after which the last log batch would be
// lost.
const workerWaitTimeout = 10 * time.Second

// pushWaitTimeout bounds the wait for push deliveries under way at shutdown, before the database closes.
const pushWaitTimeout = 5 * time.Second

// configSyncWait bounds how long a Claude session's start waits for the config sync.
const configSyncWait = 30 * time.Second

// hostFreshFor is how long a clean fetch of a project's checkouts spares a session's resume another one (a first
// start always fetches: flowd cuts its worktrees from a fresh fetch), and a synced config spares a Claude host start
// its sync: a resume asked GitHub twice on every host start (measured ~0.7 s, plus the config sync). The price: a
// change pushed within the window reaches a resumed session's host up to this much later.
const hostFreshFor = 5 * time.Minute

// discoveryTimeout bounds reading the OIDC provider's discovery document at start.
const discoveryTimeout = 15 * time.Second

func main() {
	// The container probe (compose healthcheck) runs before any setup: it must answer even when the rest of the
	// environment is broken.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(httpx.Healthcheck(httpx.LocalURL(config.Addr(os.Getenv), "/healthz")))
	}
	// The egress gate is a process of its own, without the server's settings.
	if len(os.Args) > 1 && os.Args[1] == "egress-gate" {
		if err := egressGate(); err != nil {
			slog.Error("fatal", logging.Err(err))
			os.Exit(1)
		}
		return
	}
	// The server's own log: stderr, and the records from info up in the database once it is open.
	logs := logstore.New(logstore.Options{Keep: 14 * 24 * time.Hour, MaxRows: 50000})
	if err := setupLog("flow"); err != nil {
		slog.Error("fatal", logging.Err(err))
		os.Exit(1)
	}
	slog.SetDefault(slog.New(logs.Handler(slog.Default().Handler())))
	if err := serve(logs); err != nil {
		if !errors.As(err, new(fatalLogged)) {
			slog.Error("fatal", logging.Err(err))
		}
		os.Exit(1)
	}
	slog.Info("stopped")
}

// setupLog makes slog's default the ECS log of service on stderr. First at the default level: the error of a bad
// BACKEND_LOG_LEVEL, which fails boot instead of logging at info, is a line of that log too.
func setupLog(service string) error {
	o := logging.Options{LevelVar: "BACKEND_LOG_LEVEL", Writer: os.Stderr, Format: logging.ECS, Service: service,
		Redact: redact.String}
	if _, err := logging.Setup(o); err != nil {
		return err
	}
	o.Level = os.Getenv("BACKEND_LOG_LEVEL")
	_, err := logging.Setup(o)
	return err
}

// egressGate runs `flow egress-gate` until SIGTERM (egress.RunGate).
func egressGate() error {
	if err := setupLog("flow-egress-gate"); err != nil {
		return err
	}
	slog.Info("starting", "version", version.String())
	cfg, err := config.LoadGate(os.Getenv)
	if err != nil {
		return err
	}
	ctx, stop := run.Context(context.Background())
	defer stop()
	egress.RunGate(ctx, cfg.Listen, cfg.Sandbox, []netip.Prefix{cfg.Subnet}, cfg.Dir, slog.Default())
	slog.Info("stopped")
	return nil
}

// fatalLogged is a fatal error serve has logged already: main must not log it twice.
type fatalLogged struct{ error }

func (e fatalLogged) Unwrap() error { return e.error }

func serve(logs *logstore.Store) (err error) {
	// First, so the running build is identifiable even when startup fails later.
	slog.Info("starting", "version", version.String())
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	if cfg.Helper.Model == "" {
		logHelperOff(slog.Default())
	}
	if cfg.DecisionModel == "" {
		logDecisionsOff(slog.Default())
	}
	if cfg.EmbeddingModel == "" {
		logEmbeddingOff(slog.Default())
	}
	// Streams (SSE) end with this context when the server shuts down, instead of holding the drain.
	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := httpapi.Options{Version: version.String(), Static: web.SPAHandler()}
	switch cfg.AuthMode {
	case config.AuthDev:
		slog.Warn("dev auth mode: every request is the owner's", "addr", cfg.Addr)
		opts.Guard, opts.Areas.Auth = auth.Dev{Log: areaLog("auth")}, auth.Dev{}
	case config.AuthOIDC:
		// One discovery round trip at start, bounded: a provider that does not answer fails the boot.
		ctx, stop := context.WithTimeout(base, discoveryTimeout)
		oidc, err := auth.NewOIDC(ctx, cfg.OIDC)
		stop()
		if err != nil {
			return err
		}
		oidc.SetLog(slog.Default().With("area", "auth"))
		slog.Info("OIDC sign-in", "issuer", cfg.OIDC.Issuer, "public_url", cfg.OIDC.PublicURL)
		opts.Guard, opts.Areas.Auth = oidc, oidc
	}
	hub := apphub.New[apitypes.AppEvent](apphub.Options{})
	defer hub.Close()
	// Without a database the ring still answers; the stored log stays empty.
	opts.Areas.Logs = &logstore.API{Store: logs}
	// One frame per stored batch, not per record: a burst must not overflow the subscribers' buffers.
	logs.SetOnStored(func(maxID int64, maxLevel slog.Level) { hub.Publish(logstore.RecordedEvent(maxID, maxLevel)) })
	// API tokens live in the database: without one tokens stays nil and the guard refuses every bearer request.
	var tokens auth.Tokens
	if cfg.IncusURL != "" {
		// Assigned, not declared: the deferred fatal line below reads serve's own err, which every return sets.
		var db *sql.DB
		if db, err = store.Open(base, cfg.DBPath, dbbackup.BeforeMigration(dbbackup.Dir(cfg.DBPath), 3)); err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
		tokenSvc := &apitokens.Service{Store: apitokens.SQL{DB: db}, Log: areaLog("auth")}
		tokens = tokenSvc
		opts.Areas.Tokens = &apitokens.API{Service: tokenSvc}
		opts.Areas.Ideas = &ideas.API{Service: &ideas.Service{Store: ideas.SQL{DB: db}}}
		opts.Areas.Checks = &checks.API{Service: &checks.Service{Store: checks.SQL{DB: db}}}
		// Before db.Close (defers run last first): the final flush still has the database.
		logs.Attach(base, db)
		defer logs.Close()
		// A fatal error from here on is logged before logs.Close (defers run last first), so it reaches the stored
		// log too; logged in main it would come after the final flush and reach stderr only.
		defer func() {
			if err != nil {
				slog.Error("fatal", logging.Err(err))
				err = fatalLogged{err}
			}
		}()
		eg, err := newEgress(base, cfg, db, func(e apitypes.AppEvent) { hub.Publish(e) })
		if err != nil {
			return err
		}
		opts.Areas.Egress = eg.api
		var p *preview.Service
		obs, err := decisionObserver(db, cfg.DecisionModel, os.LookupEnv)
		if err != nil {
			return err
		}
		opts.Areas.Decisions = &decisions.API{Store: decisions.SQL{DB: db}}
		// Before db.Close (defers run last first), also when wire fails after starting them: base ends first.
		var bg sync.WaitGroup
		defer func() {
			cancel()
			bg.Wait()
		}()
		runtime, err := incus.New(incus.Config{URL: cfg.IncusURL, Project: cfg.IncusProject, Pool: cfg.IncusPool,
			CertFile: cfg.IncusCert, KeyFile: cfg.IncusKey, ServerCertFile: cfg.IncusServerCert,
			ReservedCPUs: cfg.SandboxReservedCPUs})
		if err != nil {
			return err
		}
		svc, ctl, manager, notes, sched, sig, chatSvc, err := wire(base, cfg, db, runtime, flowdclient.NewDialer(), hub, eg,
			obs, &opts.Areas, &bg, func(svc *sessions.Service, manager *sandboxes.Manager) (*preview.Service, error) {
				var err error
				p, err = wirePreviews(cfg, sessions.SQL{DB: db}, manager, svc, &opts)
				return p, err
			})
		if err != nil {
			return err
		}
		previewPushed := make(chan struct{})
		if p != nil {
			go func() {
				defer close(previewPushed)
				p.RunPush(base)
			}()
		} else {
			close(previewPushed)
		}
		backedUp := make(chan struct{})
		if cfg.BackupHours > 0 {
			go func() {
				defer close(backedUp)
				dbbackup.Run(base, db, dbbackup.Dir(cfg.DBPath), time.Duration(cfg.BackupHours)*time.Hour,
					areaLog("backup"))
			}()
		} else {
			close(backedUp)
		}
		sampled := make(chan struct{})
		go func() {
			defer close(sampled)
			(&system.Sampler{Sandbox: manager, States: manager.Runtime, Store: system.SQL{DB: db},
				Log: areaLog("system")}).Run(base)
		}()
		egressDone := eg.run(base, cfg)
		obs.Start(base)
		// Runs before db.Close (defers run last first): background title calls, the idle rule, the recap pass, the
		// schedules' and the signals' worker, the janitor, the auto-update loop, the preview log push, the resource
		// sampler and the database copy end with base and are waited for, so none touches the database after it
		// closed. A recap call cut off by base stores nothing and is redone after the restart, so it needs no flush
		// like the titles. Push deliveries have their own timeouts and are waited for too. The workers go first:
		// their pass starts sessions (title calls) and sends notes, which the waits after them cover. The followers
		// and what they started beside the mirror, and the GitHub renewal (bg), are waited for too. One that waits for
		// a bring-up does not end with base: workerWaitTimeout bounds them all, so the waits after them still run.
		defer func() {
			cancel()
			if !waitWorkers(workerWaitTimeout, func() {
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
				if !manager.WaitBackground(sandboxWaitTimeout) {
					slog.Warn("sandbox bring-up or cleanup still running at shutdown")
				}
				<-previewPushed
				<-backedUp
				<-sampled
				<-egressDone
				obs.Wait()
			}) {
				slog.Warn("background work still running at shutdown")
			}
			if !svc.FlushTitles(titleFlushTimeout) {
				slog.Warn("helper title calls still running at shutdown")
			}
			if !notes.Wait(pushWaitTimeout) {
				slog.Warn("push deliveries still running at shutdown")
			}
		}()
	} else {
		slog.Warn("BACKEND_INCUS_URL unset: projects, sandboxes, sessions and timeline answer not_implemented")
		if cfg.Helper.Model != "" {
			slog.Info("helper model not used: BACKEND_INCUS_URL unset, no sessions to title", "model", cfg.Helper.Model)
		}
	}
	switch g := opts.Guard.(type) {
	case *auth.OIDC:
		g.Tokens = tokens
	case auth.Dev:
		g.Tokens = tokens
		opts.Guard = g
	}
	// The requests' own context ends after the drain, not with base.
	requests, endRequests := context.WithCancel(context.Background())
	defer endRequests()
	srv := newServer(requests, base, cfg.Addr, handler(cfg, opts))
	srv.RegisterOnShutdown(cancel)
	srv.RegisterOnShutdown(hub.Close)
	slog.Info("started", "addr", cfg.Addr)
	// Serve stops on SIGINT/SIGTERM (kit's run.Context) and drains.
	err = httpx.Serve(context.Background(), srv, shutdownTimeout)
	if errors.Is(err, context.DeadlineExceeded) {
		slog.Warn("requests still running at shutdown, cut off", "after", shutdownTimeout)
		return nil
	}
	return err
}

// newServer is the HTTP server on h: requests is every request's parent context, except that a stream's also ends
// with streams, as the shutdown begins. The other requests under way finish in the drain.
func newServer(requests, streams context.Context, addr string, h http.Handler) *http.Server {
	srv := httpx.NewServer(addr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isStream(r) {
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			defer context.AfterFunc(streams, cancel)()
			r = r.WithContext(ctx)
		}
		h.ServeHTTP(w, r)
	}))
	srv.BaseContext = func(net.Listener) context.Context { return requests }
	return srv
}

// isStream reports whether r opens a stream that lasts until somebody ends it: a browser's EventSource, which always
// names the type, or a WebSocket (a terminal, a preview's).
func isStream(r *http.Request) bool {
	return r.Method == http.MethodGet && (strings.Contains(r.Header.Get("Accept"), "text/event-stream") ||
		strings.EqualFold(r.Header.Get("Upgrade"), "websocket"))
}

// waitWorkers runs wait, which returns once the workers have ended, for at most d; false: it still waits, and is left
// to the process's end.
func waitWorkers(d time.Duration, wait func()) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		wait()
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// egressParts is the sandbox's way out as Flow holds it: rules, mode and open questions, the target log, the proxy
// and the gate's end (both nil without BACKEND_EGRESS_LISTEN) and the lock's state.
type egressParts struct {
	svc   *egress.Service
	rec   *egress.Recorder
	proxy *egress.Proxy
	gate  *egress.GateServer
	watch *egress.Watch
	own   *egress.Own
	hosts *egress.Describer
	api   *egress.API
}

// newEgress loads the rules and the mode and builds the proxy whenever BACKEND_EGRESS_LISTEN is set, the switch on or
// off: hosts started while it was on keep the proxy in their environment.
func newEgress(ctx context.Context, cfg config.Config, db *sql.DB, publish func(apitypes.AppEvent)) (*egressParts,
	error) {
	log := areaLog("egress")
	sessionStore, projectStore := sessions.SQL{DB: db}, projects.SQL{DB: db}
	eg := &egressParts{
		svc: &egress.Service{Store: egress.SQL{DB: db}, Publish: publish, Log: log,
			Names: func(ctx context.Context, projectID, sessionID string) (string, string) {
				var project, session string
				if p, err := projectStore.Get(ctx, projectID); err == nil {
					project = p.Name
				}
				if s, err := sessionStore.Get(ctx, sessionID); err == nil {
					session = s.Title
				}
				return project, session
			}},
		rec: &egress.Recorder{Store: egress.SQL{DB: db}, Log: log},
		watch: &egress.Watch{On: cfg.Egress.On, Log: log,
			Direct: egress.ResolveDirect(net.DefaultResolver, egress.DirectHost)},
		own: &egress.Own{Names: cfg.OwnNames(), Required: cfg.PublicHost(), Resolver: net.DefaultResolver,
			Log: log},
	}
	// The API counts the unseen unapproved targets anew whenever the questions, the rules, the mode or the log changed.
	eg.api = &egress.API{Service: eg.svc, Watch: eg.watch, Own: eg.own, Pending: eg.rec.Pending, Publish: publish}
	eg.svc.Changed, eg.rec.Flushed = eg.api.Changed, eg.api.Changed
	if err := eg.svc.Load(ctx); err != nil {
		return nil, err
	}
	eg.hosts = &egress.Describer{Store: egress.SQL{DB: db}, Publish: publish, Log: log, Batch: helper.HostsPerCall,
		MaxLen: helper.HostMaxLen}
	if err := eg.hosts.Load(ctx); err != nil {
		return nil, err
	}
	eg.svc.Hosts = eg.hosts
	if err := eg.svc.GroupStored(ctx); err != nil {
		log.Warn("stored rules not grouped, left to the overview's merge", logging.Err(err))
	}
	eg.svc.Forget = func(ctx context.Context, match func(string, int) bool, at time.Time) {
		if err := eg.rec.Forget(ctx, match, at); err != nil {
			log.Warn("a removed rule's hosts not forgotten in the egress log yet, again at the next write", logging.Err(err))
		}
	}
	if cfg.Egress.Listen.IsValid() {
		eg.proxy = &egress.Proxy{Sandbox: cfg.SandboxAddress,
			Targets: egress.Targets{Resolver: net.DefaultResolver, Deny: []netip.Prefix{cfg.SandboxNetwork.Subnet},
				Own: eg.own.Refuses, Refused: []func(netip.Addr) bool{eg.svc.Refuses}},
			Recorder: eg.rec, Policy: eg.svc.Policy, Asker: eg.svc, Log: log,
			Project: func(ctx context.Context, id string) (string, bool) {
				s, err := sessionStore.Get(ctx, id)
				return s.ProjectID, err == nil
			}}
		if d := cfg.PreviewDomain; d != "" {
			eg.proxy.Preview = func(host string) bool { _, ok := preview.ParseHost(host, d); return ok }
		}
		eg.api.Preview = eg.proxy.Preview
		// Both ways in are served whichever one the sandbox is sent to: the hosts started before a switch keep theirs.
		// The state is the one's it is sent to.
		eg.gate = &egress.GateServer{Dir: cfg.Egress.GateDir, Decider: eg.proxy, Log: log,
			Optional: !cfg.Egress.Gate.IsValid()}
		if cfg.Egress.Gate.IsValid() {
			eg.watch.Listening = eg.gate.Status
			eg.gate.Changed = eg.watch.Changed
		} else {
			eg.watch.Listening = eg.proxy.Status
			eg.proxy.Changed = eg.watch.Changed
		}
		eg.watch.OwnKnown = eg.own.Known
		// Before the proxy listens: a sandbox's first connection must not reach Flow's own address unrefused. The
		// watch hears of later lookups only: this one, before the alarm is wired and the proxy listens, would
		// take the alarm for a proxy_down nobody was told about.
		first, cancel := context.WithTimeout(ctx, ownFirstLookup)
		eg.own.Refresh(first)
		cancel()
		eg.own.Changed = eg.watch.Changed
	}
	return eg, nil
}

// attach hands the questions and the lock's alarms to the notes, follows a project's delete (its rules went with
// it) and the sandbox's state.
func (eg *egressParts) attach(ctx context.Context, notes *notify.Service, manager *sandboxes.Manager) {
	eg.svc.Asked = func(a egress.Ask) {
		notes.Notify(notify.EgressAskNote(a.Host, a.Port, a.ProjectName, a.SessionTitle))
	}
	eg.watch.Alarm = func(state apitypes.EgressState, _ string) {
		notes.Notify(notify.EgressAlarmNote(state == apitypes.EgressStateNotLocked))
	}
	eg.watch.Running = func() bool {
		sb, err := manager.Lookup(ctx)
		return err == nil && sb.State == apitypes.SandboxStateWarm
	}
	eg.watch.Life = ctx.Done()
	eg.watch.NotWarm = func(err error) bool { return errors.Is(err, sandboxes.ErrNotWarm) }
	eg.watch.Warm = func(ctx context.Context) (egress.StatusAPI, error) {
		return manager.Warm(ctx)
	}
}

// run starts the proxy and the target log (with a listen address) and, with the switch on, flowd's check every
// egressCheckEvery while the sandbox is warm (and at each bring-up: the manager's Warmed). The channel closes once
// all ended with ctx (the log's last write done).
func (eg *egressParts) run(ctx context.Context, cfg config.Config) <-chan struct{} {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() { eg.hosts.Run(ctx) })
	wg.Go(func() { eg.api.Run(ctx) })
	if eg.proxy != nil {
		wg.Go(func() { eg.own.Run(ctx, egress.OwnEvery, egress.OwnRetry) })
		wg.Go(func() { eg.rec.Run(ctx) })
		wg.Go(func() { eg.proxy.Run(ctx, cfg.Egress.Listen.String()) })
	}
	if eg.gate != nil {
		wg.Go(func() { eg.gate.Run(ctx) })
	}
	if cfg.Egress.On {
		wg.Go(func() { eg.watch.Run(ctx, egressCheckEvery) }) // through Warm, set by attach
	}
	go func() {
		wg.Wait()
		eg.svc.Close()
		close(done)
	}()
	return done
}

// ownFirstLookup bounds the lookup of Flow's own addresses at start (Own's names, 15 s each at most otherwise).
const ownFirstLookup = 10 * time.Second

// egressCheckEvery is the interval of flowd's egress status check while the switch is on.
const egressCheckEvery = 10 * time.Minute

// logHelperOff says at start that no helper model is configured; logged with or without Incus.
func logHelperOff(log *slog.Logger) {
	log.Info("helper model off: BACKEND_HELPER_MODEL unset, session titles are the first message's first line")
}

// logDecisionsOff says at start that no decision model is configured; logged with or without Incus.
func logDecisionsOff(log *slog.Logger) {
	log.Info("decision model off: BACKEND_DECISION_MODEL unset, no session shows \"asks you\"")
}

// logEmbeddingOff says at start that no embedding model is configured; logged with or without Incus.
func logEmbeddingOff(log *slog.Logger) {
	log.Info("embedding model off: BACKEND_EMBEDDING_MODEL unset, archived sessions are not searched by meaning")
}

// attachHelper builds the helper service for h and hands it the session titles and recaps, and to sched (when not
// nil) the reading of interval text and the naming of a schedule from its prompt, and to hosts (when not nil) the
// egress host descriptions; without a model it does nothing.
// llmwire reads its variables through lookup: nil is the process environment, tests pass a map. The "on" line comes
// once the helper is attached, so it never shows for one that failed to build or is not used.
func attachHelper(svc *sessions.Service, sched *schedules.Service, hosts *egress.Describer, h config.Helper,
	lookup func(string) (string, bool), meter helper.Meter, log *slog.Logger) error {
	titles, err := helper.New(h.Model, lookup, meter, log)
	if err != nil {
		return fmt.Errorf("BACKEND_HELPER_MODEL: %w", err)
	}
	if titles == nil { // a nil *helper.Service would be a Titler that is not nil
		return nil
	}
	svc.Titles = titles
	svc.Recaps = titles
	svc.Doings = titles
	if sched != nil {
		sched.Gate = titles.ParseSchedule
		sched.Namer = titles.ScheduleName
	}
	if hosts != nil {
		hosts.SetDescribe(titles.DescribeHosts)
	}
	logModelOn(log, "helper model on", titles.Model, titles.Provider, titles.KeyEnv)
	return nil
}

// scheduleService is the schedules area's service on svc's sessions: the worker that starts them and the owner's
// operations, with its API, which turns the service's changes into app events through publish. Its interval gate
// and its namer come with the helper model (attachHelper); base ends the namer's calls at shutdown.
//
// The service comes back with every hook set: the sessions call into it (a session's end, an agent's report) as soon
// as their own hooks name it, long before its worker starts, and a hook set after that would be written under a
// running reader and miss what those calls changed.
func scheduleService(base context.Context, cfg config.Config, db *sql.DB, svc *sessions.Service, ps projects.Store,
	notes *notify.Service, publish func(apitypes.AppEvent)) (*schedules.Service, *schedules.API) {
	sched := &schedules.Service{Base: base, Store: schedules.SQL{DB: db}, Sessions: svc, Projects: ps,
		Zone: profileZone{store: profile.SQL{DB: db}}.TimeZone, Cost: usage.SQL{DB: db}.SessionCost,
		Notify: notes.Notify, Log: areaLog("schedules"), Parallel: cfg.ScheduleParallel, RunMax: cfg.ScheduleRunMax,
		MaxSpecs: cfg.ScheduleSpecs}
	api := &schedules.API{Service: sched, Publish: publish}
	sched.Publish, sched.Removed = api.PublishUpdated, api.PublishRemoved
	return sched, api
}

// reportRun is the sessions' ReportRun on sched: a run.report stored on the session's open target.
func reportRun(sched *schedules.Service) func(ctx context.Context, sessionID, outcome, summary string) error {
	return func(ctx context.Context, sessionID, outcome, summary string) error {
		err := sched.Report(ctx, sessionID, outcome, summary)
		if errors.Is(err, schedules.ErrNotFound) {
			return sessions.ErrNoScheduleRun
		}
		return err
	}
}

// signalService is the signals area's service on svc's sessions: the worker that starts them and the owner's
// operations, with its API, which turns the service's changes into app events through publish. Which MCP server
// its sessions load is checked against the MCP servers area.
//
// The service comes back with every hook set: the sessions call into it (a deploy, an agent's report) as soon as
// their own hooks name it, long before its worker starts, and a hook set after that would be written under a
// running reader and miss what those calls changed.
func signalService(db *sql.DB, svc *sessions.Service, ps projects.Store, notes *notify.Service,
	mcp *mcpservers.Service, publish func(apitypes.AppEvent)) (*signals.Service, *signals.API) {
	sig := &signals.Service{Store: signals.SQL{DB: db}, Sessions: svc, Projects: ps,
		Cost: usage.SQL{DB: db}.SessionCost, Notify: notes.Notify, Log: areaLog("signals"),
		MCPKnown: func(ctx context.Context, id string) (bool, error) {
			_, err := mcp.Get(ctx, id)
			if errors.Is(err, mcpservers.ErrNotFound) {
				return false, nil
			}
			return err == nil, err
		}}
	api := &signals.API{Service: sig, Publish: publish}
	sig.Publish, sig.Removed = api.PublishUpdated, api.PublishRemoved
	return sig, api
}

// signalReport is the sessions' SignalReport on sig: a run.report stored on the session's open signal.
func signalReport(sig *signals.Service) func(ctx context.Context, sessionID, outcome, summary string) error {
	return func(ctx context.Context, sessionID, outcome, summary string) error {
		err := sig.Report(ctx, sessionID, outcome, summary)
		if errors.Is(err, signals.ErrNotFound) {
			return sessions.ErrNoScheduleRun
		}
		return err
	}
}

// logModelOn names a model in use, its provider and the variable llmwire read the key from (none for a provider that
// takes no key); never the key.
func logModelOn(log *slog.Logger, msg, model, provider, keyEnv string) {
	attrs := []any{"model", model, "provider", provider}
	if keyEnv != "" {
		attrs = append(attrs, "key_env", keyEnv)
	}
	log.Info(msg, attrs...)
}

// sealKey is BACKEND_SEAL_KEY, or in dev mode without one a key made for this run only: every secret stored
// meanwhile is unreadable after a restart (flowd tokens are then made again; credentials must be stored again).
// The config refuses oidc mode without a key.
func sealKey(cfg config.Config) ([]byte, error) {
	if cfg.SealKey != nil {
		return cfg.SealKey, nil
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	slog.Warn("BACKEND_SEAL_KEY unset: dev mode seals with a key made for this run only; stored credentials are " +
		"LOST at the next restart. Set BACKEND_SEAL_KEY (32 bytes, base64) to keep them.")
	return key, nil
}

// notifyService builds the push notifications. Push is on only with a configured seal key: dev mode's per-run key
// would orphan every subscription at each restart (the VAPID key is derived from it). The VAPID subject is the
// public URL when it is https, a mailto: address otherwise (Apple's push service refuses a plain http one).
func notifyService(cfg config.Config, db *sql.DB, log *slog.Logger) *notify.Service {
	svc := &notify.Service{Store: notify.SQL{DB: db}, Profile: profile.SQL{DB: db}.Get, Presence: &notify.Presence{},
		Log: log}
	// The last tab leaving has the notes presence held back looked at now.
	svc.Presence.Ended = svc.PresenceEnded
	if cfg.SealKey == nil {
		log.Info("push notifications off: BACKEND_SEAL_KEY unset")
		return svc
	}
	subject := "mailto:flow@example.com" // dev only; Apple's push service answers BadJwtToken for a localhost or .invalid subject (measured 2026-12)
	if strings.HasPrefix(cfg.OIDC.PublicURL, "https://") {
		subject = cfg.OIDC.PublicURL
	}
	v, err := webpush.DeriveVAPID(cfg.SealKey, subject)
	if err != nil {
		log.Error("push notifications off: deriving the VAPID key", logging.Err(err))
		return svc
	}
	svc.Sender = webpush.NewSender(v)
	return svc
}

// wire builds the areas of the walking skeleton: projects, sandboxes on runtime with their flowd reached through
// dialer, sessions, timeline, credentials, notifications. previews builds the preview service (nil while previews are
// off) once the sessions and the sandbox manager exist, before any of their hooks is set or can run. bg holds the
// loops wire starts that end with ctx but may write the database after it (the GitHub renewal): the caller waits for
// it before db.Close.
func wire(ctx context.Context, cfg config.Config, db *sql.DB, runtime sandbox.Runtime, dialer flowdproto.Dialer,
	hub *apphub.Hub[apitypes.AppEvent], eg *egressParts, obs *decisions.Observer, areas *httpapi.Areas,
	bg *sync.WaitGroup, previews func(*sessions.Service, *sandboxes.Manager) (*preview.Service, error),
) (*sessions.Service, *control.Service, *sandboxes.Manager, *notify.Service, *schedules.Service, *signals.Service,
	*chats.Service, error) {
	key, err := sealKey(cfg)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, nil, err
	}
	sealer, err := credentials.NewAESSealer(key)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, nil, err
	}
	projectStore := projects.SQL{DB: db}
	creds := &credentials.Service{Store: credentials.SQL{DB: db}, Sealer: sealer, Log: areaLog("credentials"),
		Profile: profile.SQL{DB: db}}
	manager := sandboxManager(cfg, db, projectStore, runtime, dialer, sealer, hub)
	manager.Base = ctx
	manager.Env = creds.Env
	manager.Preview = previewEnv(cfg)
	// A changed credential reaches the running sandbox at once, new session hosts get it at their start.
	creds.Changed = func() { go manager.PushEnv(context.WithoutCancel(ctx)) }
	// Saving an MCP server allows its host:port in egress for every project before it is stored. Its headers travel
	// in the pushed set, so a saved, changed or deleted server pushes it again; built before the first push and the
	// first spec, both of which read it.
	mcpSvc := &mcpservers.Service{Store: mcpservers.SQL{DB: db}, Sealer: sealer, Egress: eg.svc, Log: areaLog("mcp"),
		Changed: func() { creds.Changed() }}
	creds.MCPHeaders = mcpSvc.Headers
	gh := githubService(cfg, creds, hub)
	creds.GitHub = gh
	meter := &metering.Recorder{Store: metering.SQL{DB: db}}
	if err := meter.RecordCounter(ctx, metering.Counter{Counter: metering.CounterFlowRestart}); err != nil {
		slog.Warn("metering the start", logging.Err(err))
	}
	gh.RenewalFailed = func(class string) {
		if err := meter.RecordCounter(context.WithoutCancel(ctx), metering.Counter{
			Counter: metering.CounterRenewalFailure, Class: class, At: time.Now()}); err != nil {
			slog.Warn("metering a GitHub renewal failure", logging.Err(err))
		}
	}
	svc := sessionService(db, projectStore, manager, hub, obs)
	obs.AsksOwner = svc.AsksOwner
	svc.PullState, svc.RunPast = gh.PullState, gh.RunPast
	// Before anything that may call a hook starts (the janitor, Reconcile, the followers, gh.Run).
	p, err := previews(svc, manager)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, nil, err
	}
	notes := notifyService(cfg, db, areaLog("notifications"))
	eg.attach(ctx, notes, manager)
	publish := func(e apitypes.AppEvent) { hub.Publish(e) }
	sched, schedulesAPI := scheduleService(ctx, cfg, db, svc, projectStore, notes, publish)
	if obs.Asker != nil {
		sched.LeftOpen = func(ctx context.Context, sessionID, projectID, summary string) (bool, float64, error) {
			return decisions.RunLeftOpen(ctx, obs.Asker, sessionID, projectID, summary)
		}
	}
	sig, signalsAPI := signalService(db, svc, projectStore, notes, mcpSvc, publish)
	// A schedule's or a signal's session that ends is told by the run it was started for, with what the agent
	// reported, not as a turn that is done: the schedules are asked first, then the signals.
	attachNotes(ctx, notes, svc, manager, gh, projectStore, func(ctx context.Context, sessionID string,
		failed bool, code string) bool {
		return sched.SessionEnded(ctx, sessionID, failed, code) || sig.SessionEnded(ctx, sessionID, failed, code)
	})
	svc.ReportRun = reportRun(sched)
	svc.ReserveScheduleSpec = sched.ReserveSpec
	svc.SignalReport = signalReport(sig)
	svc.SignalDeployed = sig.Deployed
	svc.SignalMCPServer = sig.MCPServerID
	// Before the control loop and the first spec: the deploy tool's requests and its switch at each host start.
	deploySvc := &deploy.Service{Store: deploy.SQL{DB: db}, Sealer: sealer, Repos: deploy.ProjectRepos{Store: projectStore},
		Releases: gh, Log: areaLog("deploy")}
	svc.Deploy = deploySvc
	svc.MCP = mcpSvc
	svc.MCPSeen = mcpSvc.Seen // before the followers start, like every hook of the Service
	// The areas a chat's read-only tool calls read, on the same instances the HTTP routes use, built before the
	// control loop opens: its first request can ask for a tool the moment the stream is up, and the Service's fields
	// are set before any reader runs, as every other hook of its is.
	sandboxesAPI := &sandboxes.API{Manager: manager}
	harnessesAPI := &harnesses.API{Sandboxes: sandboxes.SQL{DB: db},
		SDKVersion: harnesses.SDKVersion(cfg.SidecarDir),
		Upstream: &harnesses.Upstream{Client: &http.Client{Timeout: 10 * time.Second}, NPM: "https://registry.npmjs.org",
			GitHub: "https://api.github.com", TTL: 6 * time.Hour, ErrorTTL: 15 * time.Minute, Log: areaLog("harnesses")}}
	sessionsAPI := &sessions.API{Service: svc, Keys: creds, ClaudeSignedIn: manager.ClaudeSignedIn}
	usageAPI := &usage.API{Sessions: svc, Ledger: usage.SQL{DB: db}, Zone: profileZone{store: profile.SQL{DB: db}}}
	svc.UsageLimits = usageAPI.Limits
	svc.OwnerDefaultModel = func(ctx context.Context) (string, error) {
		p, err := profile.SQL{DB: db}.Get(ctx)
		return p.DefaultModel, err
	}
	svc.ClaudeSignedIn = manager.ClaudeSignedIn
	systemAPI := &system.API{Version: version.String(), Started: time.Now(), DBPath: cfg.DBPath, Sandbox: manager,
		States: manager.Runtime, Host: manager.Runtime, Projects: projectStore, Sessions: svc.Store,
		Store: system.SQL{DB: db}, Ops: system.SQL{DB: db}, Log: areaLog("system")}
	// checks and egress are built before wire and assigned on the areas: their instances are read back, never built
	// twice (the checks service and the egress watch keep state).
	checksAPI, ok := areas.Checks.(*checks.API)
	if !ok {
		return nil, nil, nil, nil, nil, nil, nil, errors.New("the checks area is not the wired instance")
	}
	egressAPI, ok := areas.Egress.(*egress.API)
	if !ok {
		return nil, nil, nil, nil, nil, nil, nil, errors.New("the egress area is not the wired instance")
	}
	// The ideas a proposal resolves and the owner's apply creates or closes; the service keeps no state.
	ideaSvc := &ideas.Service{Store: ideas.SQL{DB: db}}
	tools := &chattools.Service{Chats: chats.SQL{DB: db}, System: systemAPI,
		Sandbox: manager, Journal: sandboxesAPI, Harnesses: harnessesAPI, Usage: usageAPI, Sessions: sessionsAPI,
		Schedules: schedulesAPI, Checks: checksAPI.Service, Egress: egressAPI, Projects: projectStore, Ideas: ideaSvc,
		Proposals: chats.SQL{DB: db}, Log: areaLog("chats")}
	// A nil *archivesearch.Service would be a search that is not nil. Its worker needs no sandbox, only the database.
	if search := archiveSearch(db, cfg.EmbeddingModel, os.LookupEnv, meter, areaLog("archivesearch")); search != nil {
		svc.Search, tools.Archive = search, search
		bg.Go(func() { search.Run(ctx) })
	}
	ctl, err := controlService(manager.WarmEnv, hub, svc, tools)
	if err != nil {
		return nil, nil, nil, nil, nil, nil, nil, err
	}
	svc.ProjectReady = manager.ProjectReady
	svc.Limits = manager.SessionLimits
	svc.Replay = cfg.SessionReplay
	svc.SettleAfter = time.Duration(cfg.SessionSettleDays) * 24 * time.Hour
	svc.MaxChildren = cfg.MaxChildSessions
	svc.MaxPeerMessages = cfg.MaxPeerMessages
	svc.IdleStopAfter = cfg.SessionIdleStop
	svc.Keys = creds
	if err := attachHelper(svc, sched, eg.hosts, cfg.Helper, os.LookupEnv, meter, areaLog("helper")); err != nil {
		return nil, nil, nil, nil, nil, nil, nil, err
	}
	svc.Preferences = func(ctx context.Context) (flowdproto.Preferences, error) {
		p, err := profile.SQL{DB: db}.Get(ctx)
		return profile.Agent(p), err
	}
	if cfg.SessionReplay {
		slog.Warn("BACKEND_SESSION_REPLAY: sessions play the recorded demo turn, no agent runs")
	}
	svc.CloseTerminals = func(ctx context.Context, api flowdproto.API, id string) error {
		return api.CloseTerminal(ctx, terminals.SessionTerminalID(id, 1))
	}
	cs := &configsync.Service{Profile: profile.SQL{DB: db}, Jobs: manager, Publish: publish, Log: areaLog("configsync")}
	// A sync the last process left running never ends: recorded failed before anything serves.
	if err := cs.Recover(ctx); err != nil {
		return nil, nil, nil, nil, nil, nil, nil, err
	}
	// A host of a provider that syncs the config starts with the owner's synced within hostFreshFor: older (or failed,
	// or of another repository) it syncs first in a bounded wait; a sync that takes longer finishes on its own, a failed
	// one leaves the last good checkout. Nothing syncs the config at a bring-up: the mark goes with the manager's, so a
	// new instance's first host start syncs.
	svc.BeforeHost = func(ctx context.Context, api flowdproto.API, provider string) {
		if !svc.SyncsConfig(provider) {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, configSyncWait)
		defer cancel()
		_, _ = cs.SyncStale(ctx, api, hostFreshFor)
	}
	manager.HostFreshFor = hostFreshFor
	manager.FreshDropped = cs.ForgetFresh
	// The sandbox rebuilds itself when a new base image is published and the moment is good (the auto-update
	// passes): the owner's switch, nothing at work (no session, no chat answer, no schedule run). Any read that
	// fails says no.
	manager.AutoUpdateOn = func(ctx context.Context) bool {
		p, err := profile.SQL{DB: db}.Get(ctx)
		return err == nil && p.SandboxAutoUpdate
	}
	manager.Quiet = func(ctx context.Context) bool {
		quiet, err := svc.Quiet(ctx)
		if err != nil || !quiet {
			return false
		}
		running, err := chats.SQL{DB: db}.Running(ctx)
		if err != nil || len(running) > 0 {
			return false
		}
		// A schedule's run or a signal's counts as work, whether it waits for its session or holds its slot.
		active, err := sched.Active(ctx)
		if err != nil || active {
			return false
		}
		active, err = sig.Active(ctx)
		return err == nil && !active
	}
	manager.GoAutoUpdate(ctx)
	// The janitor starts before any bring-up can call its hook; its first pass waits minutes anyway.
	janitorAfterStart := manager.GoJanitor(ctx)
	manager.Warmed = func(api flowdproto.API) {
		// The sandbox keeps a copy of each preview request log; a bring-up's /run is fresh, so all go again.
		if p != nil {
			p.RepushAll()
		}
		if cfg.Egress.On {
			// flowd engages after the push, once its probe through the proxy got through: ask a little later.
			go eg.watch.CheckLater(ctx, api, 20*time.Second)
		}
		// Archives made while the sandbox was stopped are finished now that it is up again, and turns its stop cut off
		// are closed.
		svc.Sweep(context.WithoutCancel(ctx), api)
		svc.CloseLostTurns(context.WithoutCancel(ctx), api)
		// Releases left by earlier deliveries go at every bring-up (janitor on only); Docker waits for the daily pass.
		janitorAfterStart(api)
		// Last: a deleted project's removal may take minutes, and nothing above waits for it. Shutdown ends the wait;
		// the record stays for the next start.
		manager.Cleanup(ctx, api)
	}
	// A project's rows go only when no session of it is in use (archived ones go with them).
	active := func(ctx context.Context, projectID string) (int, error) {
		list, err := svc.Store.List(ctx, sessions.ListFilter{ProjectID: projectID})
		return len(list), err
	}
	// Before the followers start: nothing runs yet, so a setup, stop or delete still recorded was cut off. It also
	// reports the instances without a sandbox row, once per start, whether the janitor runs or not.
	if err := manager.Reconcile(ctx); err != nil {
		return nil, nil, nil, nil, nil, nil, nil, err
	}
	ctl.Go(ctx)
	if err := svc.Start(ctx); err != nil {
		return nil, nil, nil, nil, nil, nil, nil, err
	}
	// After the control loop: its first pass waits a tick, so the waits flowd sends again hold their reports first.
	svc.GoReports(ctx)
	// After Reconcile: a renewal due at start pushes to sandbox rows that are settled. Waited for at shutdown: a renewal
	// under way stores the rotated refresh token past ctx's end, and a lost one means signing in to GitHub again.
	bg.Go(func() { gh.Run(ctx) })
	svc.GoPulls(ctx)
	svc.GoSettle(ctx)
	svc.GoIdle(ctx)
	svc.GoRecap(ctx)
	areas.Schedules = schedulesAPI
	areas.Signals = signalsAPI
	// After Start: a pass reads what the followers mirrored, and starts sessions as the owner would.
	sched.GoSchedules(ctx)
	sig.Go(ctx)
	areas.Profile = &profile.API{Store: profile.SQL{DB: db}, Changed: creds.Changed, Publish: publish,
		Sync: func(ctx context.Context) (profile.ConfigSync, bool, error) { return cs.Start(ctx, nil) }}
	areas.Connections = &credentials.API{Service: creds, GitHub: gh}
	areas.Deploy = &deploy.API{Service: deploySvc}
	projectsAPI := &projects.API{Store: projectStore, Sandboxes: manager, DefaultBranch: gh.DefaultBranch,
		ActiveSessions: active, Retry: manager.RetrySetup, MCP: mcpSvc, Publish: func(e apitypes.AppEvent) {
			publish(e)
			// The pushed set carries the project list: the warm sandbox gets a change of it at once.
			if e.Kind == apitypes.AppEventKindProjectUpdated || e.Kind == apitypes.AppEventKindProjectRemoved {
				go manager.PushProjects(context.WithoutCancel(ctx))
			}
			// The delete took the rules the project asked first: the proxy decides without them from now on.
			if e.Kind == apitypes.AppEventKindProjectRemoved {
				if err := eg.svc.Reload(context.WithoutCancel(ctx)); err != nil {
					slog.Error("egress rules not read after a project's delete", logging.Err(err))
				}
			}
		}}
	areas.Projects = projectsAPI
	// A repository's setup state reaches the owner as project.updated (Project.setup).
	manager.ProjectChanged = func(projectID string) {
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeLookupTimeout)
		defer cancel()
		projectsAPI.PublishProject(pctx, projectID)
	}
	// An activation changes Project.mcpServerIds: the owner's other tabs see it through project.updated.
	areas.MCPServers = &mcpservers.API{Service: mcpSvc, SignalServer: sig.MCPServerID,
		ProjectChanged: func(ctx context.Context, projectID string) {
			pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeLookupTimeout)
			defer cancel()
			projectsAPI.PublishProject(pctx, projectID)
		}}
	areas.Sandboxes = sandboxesAPI
	areas.Harnesses = harnessesAPI
	areas.Sessions = sessionsAPI
	areas.Timeline = &timeline.API{Sessions: svc, Hub: hub}
	// The Flow chat: its followers run with the sandbox's flowd, its usage is metered under its reserved project
	// id (chats.UsageProject) and the app stream says when its list changed. Its agent's credential is a new
	// session's default (the catalog's rule, never a second copy of it here).
	chatSvc := &chats.Service{Store: chats.SQL{DB: db}, Sandboxes: manager, Meter: meter, Hub: hub, Publish: publish,
		Log: areaLog("chats"), Limits: manager.SessionLimits, Preferences: svc.Preferences,
		Sessions: svc, Schedules: sched, Ideas: ideaSvc}
	chatSvc.Auth = func(ctx context.Context) (event.ClaudeAuth, bool) {
		keys, err := creds.Keys(ctx)
		if err != nil {
			return "", false
		}
		auth, ok := sessions.DefaultClaudeAuth(keys, manager.ClaudeSignedIn(ctx))
		return event.ClaudeAuth(auth), ok
	}
	if err := chatSvc.Start(ctx); err != nil {
		return nil, nil, nil, nil, nil, nil, nil, err
	}
	areas.Chats = &chats.API{Service: chatSvc, Hub: hub}
	areas.Usage = usageAPI
	areas.System = systemAPI
	areas.Review = &review.API{Sessions: svc}
	areas.Terminals = &terminals.API{Sessions: svc.Store, Projects: projectStore, Sandboxes: manager, Lock: svc.Lock,
		Touch: svc.Touch}
	areas.Notifications = &notify.API{Service: notes}
	return svc, ctl, manager, notes, sched, sig, chatSvc, nil
}

// profileZone reads the owner's time zone for the usage report.
type profileZone struct{ store profile.Store }

// TimeZone implements usage.Zone.
func (z profileZone) TimeZone(ctx context.Context) (string, error) {
	p, err := z.store.Get(ctx)
	return p.TimeZone, err
}

// notifier takes the notes of the hooks (*notify.Service: Notify never blocks and sends nothing while push is off;
// Go runs a hook's work in the background, tracked by its Wait).
type notifier interface {
	Notify(note notify.Note)
	Go(f func())
}

// waitsWith is the session status each waiting note announces: its Still holds while the session has it.
var waitsWith = map[string]event.SessionStatus{sessions.NoteApproval: event.SessionStatusApproval,
	sessions.NoteSecret: event.SessionStatusApproval, sessions.NoteQuestion: event.SessionStatusQuestion,
	sessions.NotePlan: event.SessionStatusPlan}

// attachNotes has the sessions, the sandbox and GitHub tell n what the owner should hear of. What each hook runs
// under, and reads:
//   - sessions' Notify: the session's follower goroutine or its quiet timer, no lock (the note lock is released
//     first). It reads the session (its title as stored now, not as the follower first read it), a child's parent and
//     the project's name, by primary key, bounded by changeLookupTimeout; the follower is the only one waiting.
//   - the manager's SetupFailed: the sandbox's or the project's lock. The project's name is read in n.Go, never
//     under that lock; n's Wait waits for it, so nothing reads after shutdown closed the database.
//   - the manager's Failed and StoppedUnexpectedly: the sandbox's lock; they read nothing.
//   - GitHub's Lost: no lock (fired after the service's mu is released); reads nothing.
//
// Order is n's: one worker delivers the notes in the order they were made. A session that cannot be read sends
// nothing; a project that cannot be read, the note without its name. A waiting note is deferrable: Still holds
// while the stored session is not archived and still has the status the note announced; an asks note's, while the
// session still rests on that reply.
//
// A child (a session another one started) sends only its waiting notes, which name and open its parent (itself when
// the parent cannot be read). Tag and Still stay the child's: the parent's own notes must not replace them.
//
// ended (a schedule's or a signal's SessionEnded; nil: neither) is asked first about a done, asking or failed session: true
// means the run it was started for tells its end itself, so no note is sent here. It runs in the hook, bounded like
// the reads: it also ends the run's target at once instead of at the worker's next pass.
func attachNotes(ctx context.Context, n notifier, svc *sessions.Service, m *sandboxes.Manager, gh *github.Service,
	ps projects.Store, ended func(ctx context.Context, sessionID string, failed bool, code string) bool) {
	project := func(id string) string {
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeLookupTimeout)
		defer cancel()
		p, err := ps.Get(pctx, id)
		if err != nil {
			return ""
		}
		return p.Name
	}
	svc.Notify = func(id, what string, d sessions.NoteDetail) {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeLookupTimeout)
		defer cancel()
		if ended != nil && (what == sessions.NoteDone || what == sessions.NoteAsks || what == sessions.NoteFailed) &&
			ended(sctx, id, what == sessions.NoteFailed, d.ErrorCode) {
			return
		}
		se, err := svc.Store.Get(sctx, id)
		if err != nil {
			return
		}
		detail := notify.SessionDetail{ID: se.ID, Title: se.Title, Provider: se.Provider, DurationMs: d.DurationMs,
			ErrorCode: d.ErrorCode, Excerpt: d.Excerpt}
		if se.ParentID != nil {
			if what == sessions.NoteDone || what == sessions.NoteFailed {
				return
			}
			if parent, err := svc.Store.Get(sctx, *se.ParentID); err == nil {
				detail.OpenID, detail.Title = parent.ID, parent.Title
			}
		}
		detail.Project = project(se.ProjectID)
		note, ok := notify.SessionNote(what, detail)
		if !ok {
			return
		}
		if status, waits := waitsWith[what]; waits {
			note.Still = func(ctx context.Context) bool {
				se, err := svc.Store.Get(ctx, id)
				return err == nil && se.ArchivedAt == nil && se.Status == string(status)
			}
		}
		if what == sessions.NoteAsks {
			asked := se.OwnerAskSeq
			note.Still = func(ctx context.Context) bool {
				se, err := svc.Store.Get(ctx, id)
				return err == nil && se.OwnerAskSeq == asked && sessions.AsksNow(se)
			}
		}
		n.Notify(note)
	}
	m.Failed = func() { n.Notify(notify.SandboxFailedNote()) }
	m.StoppedUnexpectedly = func() { n.Notify(notify.SandboxStoppedNote()) }
	m.SetupFailed = func(projectID string, repo projects.Repo) {
		n.Go(func() { n.Notify(notify.SetupFailedNote(projectID, repo.FullName, project(projectID))) })
	}
	gh.Lost = func() { n.Notify(notify.GitHubLostNote()) }
}

// githubService is the GitHub App area: the device flow and the user token, renewed by its Run loop and pushed to
// the warm sandbox on every change (creds.Changed); unavailable without BACKEND_GITHUB_CLIENT_ID.
func githubService(cfg config.Config, creds *credentials.Service, hub *apphub.Hub[apitypes.AppEvent]) *github.Service {
	gh := &github.Service{Store: creds.Store, Sealer: creds.Sealer, Log: areaLog("github"),
		Changed:   func() { creds.Changed() },
		Publish:   func() { hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindConnectionsUpdated}) },
		Anonymous: projects.RemoteDefaultBranch(github.WebURL+"/", &http.Client{Timeout: 30 * time.Second})}
	if cfg.GitHubClientID != "" {
		gh.Client = github.NewClient(cfg.GitHubClientID)
	} else {
		slog.Warn("BACKEND_GITHUB_CLIENT_ID unset: GitHub cannot be connected, only public repositories work")
	}
	return gh
}

// wirePreviews serves the preview hosts and the previews area when there is a preview domain; without one both stay
// off (no host is a preview host, the area answers not_implemented). Dev mode serves them over http on Flow's own
// port (*.localhost resolves to loopback). An archive of svc's drops the session's preview state at once. The
// service is returned for its push loop; nil while previews are off.
func wirePreviews(cfg config.Config, store preview.SessionStore, sandbox preview.Sandbox, svc *sessions.Service,
	opts *httpapi.Options) (*preview.Service, error) {
	if cfg.PreviewDomain == "" {
		slog.Info("previews off: set BACKEND_PREVIEW_DOMAIN, e.g. to BACKEND_PUBLIC_FQDN")
		return nil, nil
	}
	o := preview.Options{Domain: cfg.PreviewDomain, Scheme: "https", Secret: cfg.OIDC.SessionSecret,
		FlowOrigins: []string{cfg.OIDC.PublicURL}, DropCookies: cfg.PreviewDropCookies, Sessions: store,
		Sandbox: sandbox, Activity: svc,
		Log: areaLog("preview")}
	if cfg.AuthMode == config.AuthDev {
		// The owner opens dev mode on any loopback name and port: Flow's own, or Vite's dev server.
		o.Scheme, o.Secret, o.FlowOrigins, o.TrustLoopback = "http", "", nil, true
		if _, port, err := net.SplitHostPort(cfg.Addr); err == nil {
			o.Port = port
		}
	}
	p, err := preview.New(o)
	if err != nil {
		return nil, err
	}
	opts.IsPreviewHost, opts.Preview, opts.Areas.Previews = p.IsPreviewHost, p.Handler(), p.API()
	svc.Archived = p.Forget
	slog.Info("previews on", "domain", cfg.PreviewDomain, "drop_cookies", cfg.PreviewDropCookies)
	return p, nil
}

// previewEnv is where the owner reaches previews, for the sandbox's preview tool: the scheme, domain and port
// wirePreviews serves them with (https behind the proxy's default port; dev mode http on Flow's own port). nil while
// previews are off.
func previewEnv(cfg config.Config) *flowdproto.Preview {
	if cfg.PreviewDomain == "" {
		return nil
	}
	p := &flowdproto.Preview{Scheme: "https", Domain: cfg.PreviewDomain}
	if cfg.AuthMode == config.AuthDev {
		p.Scheme = "http"
		if _, port, err := net.SplitHostPort(cfg.Addr); err == nil {
			p.Port, _ = strconv.Atoi(port)
		}
	}
	return p
}

// handler is the server's whole handler: the browser API and the UI, never served to a request that arrives over
// the sandbox network (sandboxes reach Flow's container there at L2), whatever areas are wired.
func handler(cfg config.Config, opts httpapi.Options) http.Handler {
	return sandboxes.OffSandboxNetwork(httpapi.New(opts), cfg.SandboxNetwork.Subnet)
}

// sandboxManager is the sandboxes area: the one sandbox on its fixed address, its memory limit the host's RAM less
// the configured reserve.
func sandboxManager(cfg config.Config, db *sql.DB, projectStore projects.SQL, runtime sandbox.Runtime,
	dialer flowdproto.Dialer, sealer credentials.Sealer, hub *apphub.Hub[apitypes.AppEvent]) *sandboxes.Manager {
	// Packed once per Flow process: the same files give the same bytes, and so the same release. A failed read is not
	// kept: every bring-up needs the bundle, so the next one reads it again.
	var mu sync.Mutex
	var packed []byte
	var done bool
	bundle := func() ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return packed, nil
		}
		t0 := time.Now()
		b, err := sandboxes.Bundle(cfg.SidecarDir)
		switch {
		case err != nil:
			return nil, fmt.Errorf("sidecar bundle %s: %w", cfg.SidecarDir, err)
		case b == nil:
			slog.Warn("no sidecar bundle: Claude sessions cannot start in the sandbox (replay sessions can)",
				"dir", cfg.SidecarDir)
		default:
			slog.Info("sidecar bundle packed", "dir", cfg.SidecarDir, "size_bytes", len(b), "took", time.Since(t0))
		}
		packed, done = b, true
		return b, nil
	}
	m := &sandboxes.Manager{Store: sandboxes.SQL{DB: db}, Projects: projectStore, Runtime: runtime,
		Dialer: dialer, Sealer: sealer, Image: cfg.SandboxImage, Network: cfg.SandboxNetwork,
		Address: cfg.SandboxAddress, MemoryReserveMiB: cfg.SandboxMemoryReserveMiB, CPUs: cfg.SandboxCPUs,
		Processes: cfg.SandboxProcesses, HomeVolume: cfg.HomeVolume, WorkVolume: cfg.WorkVolume, Sidecar: bundle,
		Version: version.String(), Log: areaLog("sandboxes"), JanitorLog: areaLog("janitor"),
		Wait: time.Minute, Poll: 200 * time.Millisecond,
		LockWait: 2 * time.Second, JanitorEvery: time.Duration(cfg.JanitorHours) * time.Hour,
		SetupTimeout: cfg.SetupTimeout, Session: cfg.Session, JanitorCacheLimit: int64(cfg.JanitorCacheGB) << 30,
		Flowd: func(arch string) ([]byte, error) {
			return os.ReadFile(filepath.Join(cfg.FlowdDir, fmt.Sprintf("flowd-linux-%s", arch)))
		}}
	// A setup script runs with a session's limits.
	m.SetupLimits = m.SessionLimits
	if cfg.Egress.On {
		m.Egress = &flowdproto.Egress{Proxy: cfg.Egress.Proxy().String(), Address: cfg.SandboxAddress.String()}
	}
	m.Changed = serialChanges(m.Lookup, hub.Publish)
	return m
}

// changeLookupTimeout bounds the row read of one sandbox change (and a project's read for its project.updated).
const changeLookupTimeout = 10 * time.Second

// serialChanges publishes the sandbox's change as one sandbox.updated. The event carries the state, so the UI shows a
// setup turning warm without asking again; a row that cannot be read publishes nothing (a made-up none would show a
// warm sandbox as not set up); the next change or a reload brings the truth. It reads and publishes as one step, one
// change at a time: changes come from several goroutines (an operation's start in one, another's end in the next),
// and two that read in one order and published in the other would leave the older state (busy or not) shown until
// the next change, maybe a whole bring-up later. A read that hangs gives up after changeLookupTimeout. publish must
// not block (apphub.Hub.Publish never waits for a full subscriber).
func serialChanges(lookup func(context.Context) (apitypes.Sandbox, error), publish func(apitypes.AppEvent)) func() {
	var mu sync.Mutex
	return func() {
		mu.Lock()
		defer mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), changeLookupTimeout)
		defer cancel()
		sb, err := lookup(ctx)
		if err != nil {
			slog.Warn("sandbox change not published: its row could not be read", logging.Err(err))
			return
		}
		publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSandboxUpdated, Sandbox: &sb})
	}
}

// sessionService is the sessions area, its follower and its started sessions' waits feeding the metering ledger and
// the checks area's gate runs on the same database, and obs when it has a decision model to ask.
func sessionService(db *sql.DB, projectStore projects.SQL, sb sessions.Sandboxes,
	hub *apphub.Hub[apitypes.AppEvent], obs *decisions.Observer) *sessions.Service {
	rec := &metering.Recorder{Store: metering.SQL{DB: db}}
	meter := sessions.Meters{rec, &checks.Recorder{Store: checks.SQL{DB: db}, Sandbox: sb, Log: areaLog("checks")}}
	if obs.Asker != nil {
		meter = append(meter, obs)
	}
	return &sessions.Service{Store: sessions.SQL{DB: db}, Projects: projectStore, Sandboxes: sb, Hub: hub,
		Log: areaLog("sessions"), Meter: meter, RecordWait: rec.RecordWait}
}

// controlService decides flowd's control requests with the areas' handlers: the sessions' and the Flow chat's tools.
// Its log lines stay under the sessions area.
func controlService(warm func(context.Context) (flowdproto.API, error), hub *apphub.Hub[apitypes.AppEvent],
	svc *sessions.Service, tools *chattools.Service) (*control.Service, error) {
	ctl := &control.Service{Warm: warm, Hub: hub, Log: areaLog("sessions")}
	for _, handlers := range []map[flowdproto.ControlKind]control.Handler{svc.ControlHandlers(), tools.ControlHandlers()} {
		for kind, h := range handlers {
			if err := ctl.Handle(kind, h); err != nil {
				return nil, err
			}
		}
	}
	return ctl, nil
}

// decisionObserver reads every session's events beside the metering ledger and asks the decision model whether a
// turn's final reply leaves a decision to the owner (internal/decisions); its calls are metered as helper calls.
// Without a model (config.Config.DecisionModel) the observer has no Asker and only looks after the rows an earlier run
// left. llmwire reads its variables through lookup, as in attachHelper.
func decisionObserver(db *sql.DB, model string, lookup func(string) (string, bool)) (*decisions.Observer, error) {
	log := areaLog("decisions")
	rows := sessions.SQL{DB: db}
	obs := &decisions.Observer{Store: decisions.SQL{DB: db}, Log: log,
		Lookup: func(ctx context.Context, id string) (decisions.Info, error) {
			se, err := rows.Get(ctx, id)
			if err != nil {
				return decisions.Info{}, err
			}
			return decisions.Info{Kind: se.Kind, Worker: se.ParentID != nil}, nil
		}}
	client, err := decide.New(model, lookup, &metering.Recorder{Store: metering.SQL{DB: db}}, log)
	if err != nil {
		return nil, fmt.Errorf("BACKEND_DECISION_MODEL: %w", err)
	}
	if client == nil { // a nil *decide.Client would be an Asker that is not nil
		return obs, nil
	}
	obs.Asker = client
	logModelOn(log, "decision model on", client.Model, client.Provider, client.KeyEnv)
	return obs, nil
}

// archiveSearch is the search over archived sessions on model (config.Config.EmbeddingModel), its calls metered as
// helper calls; nil without a model. llmwire refusing the client, for a missing key above all, is a warning and nil:
// unlike the helper and decision models it never fails the start, the agents grep the archived threads meanwhile.
// llmwire reads its variables through lookup, as in attachHelper.
func archiveSearch(db *sql.DB, model string, lookup func(string) (string, bool), meter archivesearch.Meter,
	log *slog.Logger) *archivesearch.Service {
	search, err := archivesearch.New(model, lookup, db, meter, log)
	if err != nil {
		log.Warn("BACKEND_EMBEDDING_MODEL: no search over archived sessions", logging.Err(err))
		return nil
	}
	if search != nil {
		logModelOn(log, "embedding model on", search.Model, search.Provider, search.KeyEnv)
	}
	return search
}

// areaLog is the default logger with the area its records are filed under in the server's log.
func areaLog(area string) *slog.Logger { return slog.Default().With("area", area) }
