package signals

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/sessions"
)

// isInvalid is whether err refuses the field as invalid_request.
func isInvalid(err error, field string) bool {
	var ae *apitypes.Error
	return errors.As(err, &ae) && ae.Code == apitypes.ErrorCodeInvalidRequest && ae.Field == field
}

// The update writes the fields it names and only those, in one transaction: an update naming one field cannot undo
// a change of another that landed meanwhile. An unknown MCP server or project refuses its field and writes nothing.
func TestUpdateSettings(t *testing.T) {
	r := newWorkerRig(t)
	known := map[string]bool{"m1": true}
	r.svc.MCPKnown = func(_ context.Context, id string) (bool, error) { return known[id], nil }
	// The inbound's switch, then one change of the MCP server and one of a project's switch.
	if _, err := r.svc.UpdateSettings(t.Context(), Update{Enabled: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.UpdateSettings(t.Context(), Update{MCPServerID: ptr("m1")}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.UpdateSettings(t.Context(), Update{
		Projects: []apitypes.SignalProjectShip{{ProjectID: "p1", Ship: true}}}); err != nil {
		t.Fatal(err)
	}
	st, err := r.svc.Settings(t.Context())
	if err != nil || !st.Enabled || st.MCPServerID != "m1" || !st.Projects[0].Ship || st.Projects[1].Ship {
		t.Fatalf("settings %+v, %v; want the switch and the project's kept through the other updates", st, err)
	}
	// The store writes no field that is not named: clearing the MCP server leaves the switch and the switches.
	if err := r.st.SaveSettings(t.Context(), nil, ptr(""), nil); err != nil {
		t.Fatal(err)
	}
	if st, err = r.svc.Settings(t.Context()); err != nil || !st.Enabled || st.MCPServerID != "" || !st.Projects[0].Ship {
		t.Errorf("settings %+v, %v; want the rest kept", st, err)
	}
	// Unknown ones refuse their field before anything is written.
	if _, err := r.svc.UpdateSettings(t.Context(), Update{
		Projects: []apitypes.SignalProjectShip{{ProjectID: "nope", Ship: true}}}); !isInvalid(err, "projects") {
		t.Errorf("unknown project: %v", err)
	}
	if _, err := r.svc.UpdateSettings(t.Context(), Update{MCPServerID: ptr("nope")}); !isInvalid(err, "mcpServerId") {
		t.Errorf("unknown MCP server: %v", err)
	}
	if id := r.svc.MCPServerID(t.Context()); id != "" {
		t.Errorf("a refused update changed it to %q", id)
	}
	// "" clears the choice, whatever is named beside it.
	if _, err := r.svc.UpdateSettings(t.Context(), Update{MCPServerID: ptr("")}); err != nil {
		t.Fatal(err)
	}
	if id := r.svc.MCPServerID(t.Context()); id != "" {
		t.Errorf("MCPServerID = %q after clearing", id)
	}
}

// CreateToken makes a token of the shape the pusher sends, keeps only its hash and its first characters, and
// replaces the one before it at once. While none is set nothing matches.
func TestCreateToken(t *testing.T) {
	r := newWorkerRig(t)
	first, err := r.svc.CreateToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rest := strings.TrimPrefix(first.Token, "flowsig_")
	if rest == first.Token || len(rest) != 52 || len(first.TokenPrefix) != 12 ||
		first.Token[:tokenPrefixLen] != first.TokenPrefix {
		t.Fatalf("token %q, prefix %q", first.Token, first.TokenPrefix)
	}
	for _, c := range rest {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz234567", c) {
			t.Fatalf("token %q is not lower base32 without padding", first.Token)
		}
	}
	st, err := r.st.Settings(t.Context())
	if err != nil || st.TokenHash == "" || st.TokenHash == first.Token || st.TokenPrefix != first.TokenPrefix {
		t.Fatalf("stored %+v, %v; want the hash and the prefix only", st, err)
	}
	if !holds(st, first.Token) || holds(st, "flowsig_other") || holds(st, "") {
		t.Error("the stored hash does not check the token")
	}
	second, err := r.svc.CreateToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if st, err = r.st.Settings(t.Context()); err != nil || !holds(st, second.Token) || holds(st, first.Token) {
		t.Errorf("after the second token: %+v, %v; want the first one refused", st, err)
	}
	if holds(Settings{}, first.Token) {
		t.Error("an empty hash matched a token")
	}
}

// The list separates what runs or needs the owner from what is done: a changed run without release and deploy
// counts until the owner acknowledges it, as an unmatched one does. An unknown filter is refused.
func TestList_filters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		r.push("k2", finding("dev/none", "CVE-2"))
		r.pass()
		counts := func(open, done, all int) {
			t.Helper()
			for _, tc := range []struct {
				filter string
				want   int
			}{{FilterOpen, open}, {FilterDone, done}, {FilterAll, all}, {"", all}} {
				list, err := r.svc.List(t.Context(), tc.filter)
				if err != nil || len(list) != tc.want {
					t.Errorf("List(%q) = %d, %v; want %d", tc.filter, len(list), err, tc.want)
				}
			}
		}
		counts(2, 0, 2) // a running one and an unmatched one both need the owner
		one := r.only("trick77/toolkit")
		r.report(one, OutcomeChanged, "Merged.")
		r.endQuiet(one, "done")
		r.pass()
		counts(2, 0, 2) // changed without release and deploy counts until it is acknowledged
		none := r.only("dev/none")
		if err := r.svc.Acknowledge(t.Context(), none.ID); err != nil {
			t.Fatal(err)
		}
		counts(1, 1, 2)
		if err := r.svc.Acknowledge(t.Context(), one.ID); err != nil {
			t.Fatal(err)
		}
		counts(0, 2, 2)
		if _, err := r.svc.List(t.Context(), "bogus"); !isInvalid(err, "filter") {
			t.Errorf("List(bogus) = %v", err)
		}
	})
}

// The page shows what Flow sees of the session: its facts and deploy step, whether it waits or is archived, and a
// session that is gone without its id. A deploy told twice keeps its first time.
func TestView_session(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		plan, built, gate := time.Now(), time.Now(), time.Now()
		r.fs.facts = sessions.SignalFacts{PlanCheckAt: &plan, BuildingAt: &built, GateAt: &gate}
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		r.pass()
		one := r.only("trick77/toolkit")
		r.svc.Deployed(t.Context(), *one.SessionID)
		first := r.target(one.ID).DeployedAt
		r.advance(time.Second)
		r.svc.Deployed(t.Context(), *one.SessionID) // told twice, the first time counts
		d := r.signal(t, one.ID)
		if d.Signal.Progress.PlanCheckAt == nil || d.Signal.Progress.BuildingAt == nil || d.Signal.Progress.GateAt == nil ||
			d.Signal.Progress.DeployedAt == nil || d.Signal.SessionID != *one.SessionID || d.Signal.Waiting || d.Signal.SessionArchived {
			t.Fatalf("view %+v", d.Signal.Progress)
		}
		if got := r.target(one.ID); got.DeployedAt == nil || first == nil || !got.DeployedAt.Equal(*first) {
			t.Errorf("deployed_at %v, want the first time %v", got.DeployedAt, first)
		}
		r.fs.set(*one.SessionID, func(st *sessions.RunState) { st.Status, st.Waiting = "question", true })
		if d = r.signal(t, one.ID); !d.Signal.Waiting {
			t.Errorf("a session that waits: %+v", d.Signal)
		}
		r.fs.set(*one.SessionID, func(st *sessions.RunState) { st.Archived = true })
		if d = r.signal(t, one.ID); !d.Signal.SessionArchived {
			t.Errorf("an archived session: %+v", d.Signal)
		}
		r.fs.mu.Lock()
		delete(r.fs.states, *one.SessionID)
		r.fs.mu.Unlock()
		if d = r.signal(t, one.ID); d.Signal.SessionID != "" || d.Signal.SessionArchived {
			t.Errorf("a session that is gone: %+v", d.Signal)
		}
	})
}
