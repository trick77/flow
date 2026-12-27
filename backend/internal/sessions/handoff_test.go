package sessions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/contractfixture"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/projects"
)

// handoffKeys gives the catalog Claude a subscription token and OpenCode a key that can read a spec.
func handoffKeys(s *Service) {
	s.Keys = keyList{
		{kind: apitypes.ApiKeyKindClaudeToken},
		{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"},
	}
}

func TestHandoffSpecModelFixture(t *testing.T) {
	type fixtureCase struct {
		Case  string                `json:"case"`
		Now   string                `json:"now"`
		Auths []apitypes.ClaudeAuth `json:"auths"`
		Limit *apitypes.UsageLimit  `json:"limit"`
		Want  string                `json:"want"`
	}
	for _, c := range contractfixture.Lines[fixtureCase](t, "spec-model.jsonl") {
		t.Run(c.Case, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, c.Now)
			if err != nil {
				t.Fatal(err)
			}
			if got := specFamily(c.Auths, c.Limit, now); got != c.Want {
				t.Errorf("specFamily(%v, %+v, %s) = %q, want %q", c.Auths, c.Limit, c.Now, got, c.Want)
			}
		})
	}
}

// A spec handoff in an owner turn makes the owner's own spec session in plan with its cap, on Fable, or on Opus once
// Fable's week is at the threshold; its first message is the handoff, and the source's log gets the card.
func TestHandoffSpec(t *testing.T) {
	for _, tc := range []struct {
		name  string
		model string
		limit *float64
	}{
		{"fable", apitypes.ModelFable, nil},
		{"opus", apitypes.ModelOpus, func() *float64 { u := 0.9; return &u }()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limit := tc.limit
			r, par := childRig(t, parentAuto, func(s *Service) {
				handoffKeys(s)
				if limit != nil {
					util := *limit
					now := time.Now()
					reset := now.Add(24 * time.Hour)
					s.UsageLimits = func(context.Context) (apitypes.UsageLimits, error) {
						return apitypes.UsageLimits{Limits: []apitypes.UsageLimit{{
							Provider: "claude", LimitType: "seven_day_overage_included", Status: "allowed",
							Utilization: &util, ResetsAt: &reset, ChangedAt: now,
						}}}, nil
					}
				}
			})
			r.sb.api.Script = holdScript(t)
			ownerTurn(t, r, par, "hold")
			reqID := "req-spec-" + tc.name
			got := info(t, ask(t, r, reqID, par, flowdproto.ControlChildCreate,
				flowdproto.ChildCreate{Title: "Plan it", Prompt: "Write a plan", Kind: "spec"}))
			se := row(t, r, got.Session)
			if se.ParentID != nil || se.Kind != "spec" || se.Mode != "plan" || se.ModeCap != "plan" ||
				se.Provider != "claude" || se.Model != tc.model || se.TitleSource != "owner" ||
				se.ClaudeAuth != string(apitypes.ClaudeAuthSubscriptionToken) {
				t.Errorf("row %+v", se)
			}
			var first *event.UserMessage
			for _, e := range logOf(t, r, se.ID) {
				if e.Kind == event.KindMessageUser && first == nil {
					first = new(event.UserMessage)
					if err := json.Unmarshal(e.Data, first); err != nil {
						t.Fatal(err)
					}
				}
			}
			if first == nil || first.Origin != event.MessageOriginHandoff || first.FromSession != par ||
				first.MessageID != reqID || first.Text != "Write a plan" {
				t.Errorf("first message %+v", first)
			}
			cards := 0
			for _, e := range logOf(t, r, par) {
				if e.Kind == event.KindChildStarted && e.Cmd == "child-"+se.ID {
					var cs event.ChildStarted
					if err := json.Unmarshal(e.Data, &cs); err != nil {
						t.Fatal(err)
					}
					if cs.Kind != event.SessionKindSpec || cs.Mode != event.PermissionModePlan || cs.Session != se.ID {
						t.Errorf("card %+v", cs)
					}
					cards++
				}
			}
			if cards != 1 {
				t.Errorf("%d child.started cards", cards)
			}
		})
	}
}

// A build handoff picks the project's default model, then the owner's, then the catalog's; a composition or a model
// no available provider offers is skipped, the mode is the catalog's default (plan), and the source gets the card.
func TestHandoffBuild(t *testing.T) {
	for _, tc := range []struct {
		name           string
		projectDefault string
		ownerDefault   string
		sourceBody     string
		wantProvider   apitypes.Provider
		wantModel      string
	}{
		{"project default", "sonnet", "", parentAuto, apitypes.ProviderClaude, "sonnet"},
		{"owner default", "", "sonnet", parentAuto, apitypes.ProviderClaude, "sonnet"},
		{"catalog default", "", "", parentAuto, apitypes.ProviderClaude, apitypes.ModelOpus},
		{"project composition", apitypes.Orchestrated, "", parentAuto, apitypes.ProviderClaude, apitypes.ModelOpus},
		{"unoffered then next", "no/such-model", "sonnet", parentAuto, apitypes.ProviderClaude,
			"sonnet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ownerDefault := tc.ownerDefault
			r, par := childRig(t, tc.sourceBody, func(s *Service) {
				handoffKeys(s)
				if ownerDefault != "" {
					s.OwnerDefaultModel = func(context.Context) (string, error) { return ownerDefault, nil }
				}
			})
			if tc.projectDefault != "" {
				v := tc.projectDefault
				if err := r.svc.Projects.Update(t.Context(), "p1", projects.Patch{DefaultModel: &v}); err != nil {
					t.Fatal(err)
				}
			}
			r.sb.api.Script = holdScript(t)
			ownerTurn(t, r, par, "hold")
			got := info(t, ask(t, r, "req-build-"+tc.name, par, flowdproto.ControlChildCreate,
				flowdproto.ChildCreate{Title: "Build it", Prompt: "Do it", Kind: "build"}))
			se := row(t, r, got.Session)
			if se.ParentID != nil || se.Kind != "build" || se.Provider != string(tc.wantProvider) ||
				se.Model != tc.wantModel || se.Mode != "plan" || se.ModeCap != "" || se.TitleSource != "owner" {
				t.Errorf("row %+v", se)
			}
			if tc.wantProvider == apitypes.ProviderClaude &&
				se.ClaudeAuth != string(apitypes.ClaudeAuthSubscriptionToken) {
				t.Errorf("claude auth %q", se.ClaudeAuth)
			}
			cards := 0
			for _, e := range logOf(t, r, par) {
				if e.Kind == event.KindChildStarted && e.Cmd == "child-"+se.ID {
					var cs event.ChildStarted
					if err := json.Unmarshal(e.Data, &cs); err != nil {
						t.Fatal(err)
					}
					if cs.Kind != event.SessionKindBuild || cs.Session != se.ID {
						t.Errorf("card %+v", cs)
					}
					cards++
				}
			}
			if cards != 1 {
				t.Errorf("%d child.started cards", cards)
			}
		})
	}
}

// kind refuses role and mode; an unknown kind, blank title or prompt; a turn no owner message
// started, a handed-over session's first turn and a started session are forbidden.
func TestHandoffRefused(t *testing.T) {
	t.Run("fields with kind", func(t *testing.T) {
		r, par := childRig(t, parentAuto, handoffKeys)
		for _, tc := range []struct {
			name string
			in   flowdproto.ChildCreate
		}{
			{"role", flowdproto.ChildCreate{Title: "t", Prompt: "p", Kind: "spec", Role: "plan-reviewer"}},
			{"mode", flowdproto.ChildCreate{Title: "t", Prompt: "p", Kind: "spec", Mode: event.PermissionModePlan}},
			{"unknown kind", flowdproto.ChildCreate{Title: "t", Prompt: "p", Kind: "other"}},
			{"blank title", flowdproto.ChildCreate{Title: " ", Prompt: "p", Kind: "build"}},
			{"blank prompt", flowdproto.ChildCreate{Title: "t", Prompt: " ", Kind: "build"}},
		} {
			refused(t, ask(t, r, "req-"+tc.name, par, flowdproto.ControlChildCreate, tc.in),
				apitypes.ErrorCodeInvalidRequest)
		}
	})
	t.Run("not owner turn", func(t *testing.T) {
		r, par := childRig(t, parentAuto, handoffKeys)
		in := flowdproto.ChildCreate{Title: "t", Prompt: "p", Kind: "build"}
		refused(t, ask(t, r, "req-none", par, flowdproto.ControlChildCreate, in), apitypes.ErrorCodeForbidden)
		r.sb.api.Script = holdScript(t)
		for _, origin := range []event.MessageOrigin{event.MessageOriginPeerSession, event.MessageOriginParentSession} {
			text := "hold " + string(origin)
			say(t, r, par, text, origin)
			refused(t, ask(t, r, "req-"+string(origin), par, flowdproto.ControlChildCreate, in),
				apitypes.ErrorCodeForbidden)
			release(t, r, par, text)
		}
	})
	t.Run("handed-over first turn", func(t *testing.T) {
		r, par := childRig(t, parentAuto, handoffKeys)
		r.sb.api.Script = holdScript(t)
		ownerTurn(t, r, par, "hold src")
		h := info(t, ask(t, r, "req-h", par, flowdproto.ControlChildCreate,
			flowdproto.ChildCreate{Title: "H", Prompt: "hold first", Kind: "build"}))
		refused(t, ask(t, r, "req-h2", h.Session, flowdproto.ControlChildCreate,
			flowdproto.ChildCreate{Title: "t", Prompt: "p", Kind: "spec"}), apitypes.ErrorCodeForbidden)
	})
	t.Run("started session", func(t *testing.T) {
		r, par := childRig(t, parentAuto)
		child := startChild(t, r, "req-c", par, flowdproto.ChildCreate{Title: "c", Prompt: "p"})
		refused(t, ask(t, r, "req-s", child.ID, flowdproto.ControlChildCreate,
			flowdproto.ChildCreate{Title: "t", Prompt: "p", Kind: "spec"}), apitypes.ErrorCodeForbidden)
	})
}

// The agent of a schedule's run starts a spec session with no turn of the owner's, when the schedules say yes, its brief
// headed as nobody's word. Never a build, and not a signal's session. A session that cannot be made gives the
// reservation back.
func TestHandoffScheduledRun(t *testing.T) {
	var asked, released []string
	var refusal error
	r, _ := childRig(t, parentAuto, handoffKeys, func(s *Service) {
		s.ReserveScheduleSpec = func(_ context.Context, target, reqID, title string) (func(), error) {
			asked = append(asked, target+" "+reqID+" "+title)
			return func() { released = append(released, reqID) }, refusal
		}
	})
	id, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	spec := flowdproto.ChildCreate{Title: "Port to 13", Prompt: "The bump is blocked", Kind: "spec"}
	se := row(t, r, info(t, ask(t, r, "req-1", id, flowdproto.ControlChildCreate, spec)).Session)
	if se.Kind != "spec" || se.Mode != "plan" || se.ParentID != nil || se.ScheduleTargetID != nil || se.ClientID != "req-1" {
		t.Errorf("row %+v", se)
	}
	brief := ""
	for _, e := range logOf(t, r, se.ID) {
		if e.Kind == event.KindMessageUser && brief == "" {
			var m event.UserMessage
			if err := json.Unmarshal(e.Data, &m); err != nil {
				t.Fatal(err)
			}
			brief = m.Text
		}
	}
	if brief != unattendedBrief+"The bump is blocked" {
		t.Errorf("brief %q", brief)
	}
	if len(asked) != 1 || asked[0] != "t1 req-1 Port to 13" || len(released) != 0 {
		t.Fatalf("asked %q, released %q", asked, released)
	}
	build := spec
	build.Kind = "build"
	refused(t, ask(t, r, "req-build", id, flowdproto.ControlChildCreate, build), apitypes.ErrorCodeForbidden)
	sig := "t2"
	if err := r.svc.Store.Create(t.Context(), Session{ID: "sig", ProjectID: "p1", Name: "sig", Provider: "claude",
		Model: "m", Mode: "auto", SignalTargetID: &sig}, nil); err != nil {
		t.Fatal(err)
	}
	refused(t, ask(t, r, "req-sig", "sig", flowdproto.ControlChildCreate, spec), apitypes.ErrorCodeForbidden)
	if len(asked) != 1 {
		t.Errorf("asked for a build or a signal: %q", asked)
	}
	unclean := spec
	unclean.Title = "Port\x01"
	refused(t, ask(t, r, "req-bad", id, flowdproto.ControlChildCreate, unclean), apitypes.ErrorCodeInvalidRequest)
	if len(released) != 1 || released[0] != "req-bad" {
		t.Errorf("released %q", released)
	}
	refusal = apitypes.Fail(apitypes.ErrorCodeConflict, "as many as it may")
	refused(t, ask(t, r, "req-2", id, flowdproto.ControlChildCreate, spec), apitypes.ErrorCodeConflict)
	// A create that failed and left its row keeps the reservation: the session is there.
	refusal = nil
	breakAPI(r, nil, "EnsureSession")
	breakStore(r, "Delete")
	if rep := ask(t, r, "req-row", id, flowdproto.ControlChildCreate, spec); rep.Error == "" {
		t.Error("a create whose host does not start succeeded")
	}
	if _, err := r.svc.Store.ByClientID(t.Context(), "req-row"); err != nil || len(released) != 1 {
		t.Errorf("row %v, released %q", err, released)
	}
}

// The same request id after the owner turn ended answers the same session, with one session of that client id and
// one card; a request id of a child of some session is taken.
func TestHandoffIdempotent(t *testing.T) {
	r, par := childRig(t, parentAuto, handoffKeys)
	r.sb.api.Script = holdScript(t)
	ownerTurn(t, r, par, "hold")
	in := flowdproto.ChildCreate{Title: "Handed", Prompt: "do it", Kind: "build"}
	first := info(t, ask(t, r, "req-1", par, flowdproto.ControlChildCreate, in))
	release(t, r, par, "hold")
	waitRow(t, r, par, func(se Session) bool { return se.TurnStartedAt == nil && se.Status == "done" })
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	again, after := decide(t, r.svc, flowdproto.ControlRequest{ID: "req-1", Session: par,
		Kind: flowdproto.ControlChildCreate, Data: raw})
	if after != nil {
		t.Error("a handoff returned an after")
	}
	if info(t, again).Session != first.Session {
		t.Errorf("again: %s", again.Data)
	}
	list, err := r.svc.Store.List(t.Context(), ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	same := 0
	for _, se := range list {
		if se.ClientID == "req-1" {
			same++
		}
	}
	if same != 1 {
		t.Errorf("%d sessions of client id req-1", same)
	}
	cards := 0
	for _, e := range logOf(t, r, par) {
		if e.Kind == event.KindChildStarted && e.Cmd == "child-"+first.Session {
			cards++
		}
	}
	if cards != 1 {
		t.Errorf("%d child.started cards", cards)
	}
	startChild(t, r, "req-child", par, flowdproto.ChildCreate{Title: "Child", Prompt: "p"})
	raw, err = json.Marshal(flowdproto.ChildCreate{Title: "t", Prompt: "p", Kind: "build"})
	if err != nil {
		t.Fatal(err)
	}
	rep, after := decide(t, r.svc, flowdproto.ControlRequest{ID: "req-child", Session: par,
		Kind: flowdproto.ControlChildCreate, Data: raw})
	if after != nil {
		t.Error("a taken handoff returned an after")
	}
	refused(t, rep, apitypes.ErrorCodeInvalidRequest)
	var detail string
	if json.Unmarshal(rep.Data, &detail) != nil || !strings.Contains(detail, "is taken") {
		t.Errorf("detail %q", detail)
	}
}
