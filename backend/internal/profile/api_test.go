package profile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/store"
)

func openSQL(t *testing.T) SQL {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return SQL{DB: db}
}

func ptr(s string) *string { return &s }

// Update changes only the fields it is given; SetConfigSync records a sync, its time only when it synced.
func TestSQL_UpdateAndConfigSync(t *testing.T) {
	s := openSQL(t)
	ctx := t.Context()
	p, err := s.Update(ctx, Patch{GitName: ptr("Jan"), GitEmail: ptr("jan@example.com")})
	if err != nil || p.GitName != "Jan" || p.GitEmail != "jan@example.com" || p.FormatLocale != "en-CH" {
		t.Fatalf("first update %+v, %v", p, err)
	}
	p, err = s.Update(ctx, Patch{SidebarGrouping: ptr("project"), ConfigRepo: ptr("a/config")})
	if err != nil || p.GitName != "Jan" || p.SidebarGrouping != "project" || p.ConfigRepo != "a/config" {
		t.Fatalf("second update %+v, %v", p, err)
	}
	if p, err = s.Update(ctx, Patch{}); err != nil || p.GitName != "Jan" {
		t.Errorf("empty patch %+v, %v", p, err)
	}
	if err := s.SetConfigSync(ctx, ConfigSync{State: "failed", ErrorCode: "upstream"}); err != nil {
		t.Fatal(err)
	}
	if p, _ = s.Get(ctx); p.ConfigSyncState != "failed" || p.ConfigErrorCode != "upstream" || p.ConfigSyncedAt != nil {
		t.Errorf("failed sync %+v", p)
	}
	if err := s.SetConfigSync(ctx, ConfigSync{State: "synced", Commit: "abc", Files: 3}); err != nil {
		t.Fatal(err)
	}
	if p, _ = s.Get(ctx); p.ConfigSyncState != "synced" || p.ConfigCommit != "abc" || p.ConfigFiles != 3 ||
		p.ConfigSyncedAt == nil || p.ConfigErrorCode != "" {
		t.Errorf("synced %+v", p)
	}
	if _, err := s.Update(ctx, Patch{SidebarGrouping: ptr("nonsense")}); err == nil {
		t.Error("the table's check accepted a grouping it does not know")
	}
}

func call(t *testing.T, h http.HandlerFunc, method, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "/api/profile", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func TestAPI(t *testing.T) {
	s := openSQL(t)
	changed := 0
	var events []apitypes.AppEvent
	a := &API{Store: s, Changed: func() { changed++ },
		Publish: func(e apitypes.AppEvent) { events = append(events, e) }}

	w := call(t, a.GetProfile, "GET", "")
	var p apitypes.Profile
	if err := json.Unmarshal(w.Body.Bytes(), &p); w.Code != 200 || err != nil || p.FormatLocale != "en-CH" ||
		p.ConfigSync.State != apitypes.ConfigSyncStateNever {
		t.Fatalf("get: %d %s", w.Code, w.Body)
	}

	w = call(t, a.UpdateProfile, "PATCH", `{"gitName":"  Jan Muster ","gitEmail":"jan@example.com"}`)
	if err := json.Unmarshal(w.Body.Bytes(), &p); w.Code != 200 || err != nil || p.GitName != "Jan Muster" ||
		p.GitEmail != "jan@example.com" {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	if changed != 1 || len(events) != 1 || events[0].Kind != apitypes.AppEventKindProfileUpdated {
		t.Errorf("after an identity change: changed %d, events %+v", changed, events)
	}
	// No identity change: nothing to push.
	w = call(t, a.UpdateProfile, "PATCH",
		`{"sidebarGrouping":"project","timeZone":"America/Argentina/Buenos_Aires","formatLocale":"de-CH","language":"en","configRepo":"https://github.com/a/config.git"}`)
	if err := json.Unmarshal(w.Body.Bytes(), &p); w.Code != 200 || err != nil || p.ConfigRepo != "a/config" ||
		p.GitName != "Jan Muster" || changed != 1 {
		t.Errorf("other fields: %d %s, changed %d", w.Code, w.Body, changed)
	}
	// The attribution switch: off by default, on and off again, no push (sessions read it at their start).
	if p.ClaudeAttribution {
		t.Errorf("attribution on by default: %s", w.Body)
	}
	for _, v := range []bool{true, false} {
		w = call(t, a.UpdateProfile, "PATCH", fmt.Sprintf(`{"claudeAttribution":%t}`, v))
		p = apitypes.Profile{}
		if err := json.Unmarshal(w.Body.Bytes(), &p); w.Code != 200 || err != nil || p.ClaudeAttribution != v ||
			changed != 1 {
			t.Errorf("attribution %t: %d %s, changed %d", v, w.Code, w.Body, changed)
		}
	}
	// The agent language: no preference by default, each offered one stored as sent, independent of the UI's.
	if p.AgentLanguage != apitypes.AgentLanguageAuto {
		t.Errorf("agent language by default: %q", p.AgentLanguage)
	}
	for _, l := range apitypes.AgentLanguageValues {
		w = call(t, a.UpdateProfile, "PATCH", `{"agentLanguage":"`+string(l)+`"}`)
		p = apitypes.Profile{}
		if err := json.Unmarshal(w.Body.Bytes(), &p); w.Code != 200 || err != nil || p.AgentLanguage != l ||
			p.Language != "en" || changed != 1 {
			t.Errorf("agent language %s: %d %s, changed %d", l, w.Code, w.Body, changed)
		}
	}
	// Standing instructions: line breaks and tabs kept (CRLF as LF), surrounding space trimmed, exactly the limit in
	// bytes taken.
	for _, tc := range [][2]string{
		{`{"agentInstructions":"  Commit in small steps.\r\nRun the tests first.\n\n- never force-push\n "}`,
			"Commit in small steps.\nRun the tests first.\n\n- never force-push"},
		{`{"agentInstructions":"Before a commit:\n\t- run the tests\n\t- run the linter"}`,
			"Before a commit:\n\t- run the tests\n\t- run the linter"},
		// A byte order mark in front (an editor's, a paste's) is not stored.
		{`{"agentInstructions":"` + string(rune(0xFEFF)) + `Commit in small steps."}`, "Commit in small steps."},
		{`{"agentInstructions":"` + strings.Repeat("ä", MaxInstructions/2) + `"}`, strings.Repeat("ä", MaxInstructions/2)},
		{`{"agentInstructions":""}`, ""},
	} {
		body, want := tc[0], tc[1]
		w = call(t, a.UpdateProfile, "PATCH", body)
		p = apitypes.Profile{}
		if err := json.Unmarshal(w.Body.Bytes(), &p); w.Code != 200 || err != nil || p.AgentInstructions != want ||
			changed != 1 {
			t.Errorf("instructions %.40s: %d %.80s, changed %d", body, w.Code, w.Body, changed)
		}
	}
	// The default model: none by default; orchestrated, a model id, cleared again; published, no push.
	if p.DefaultModel != "" {
		t.Errorf("default model by default: %q", p.DefaultModel)
	}
	for _, m := range []string{"orchestrated", "claude-opus-5-5", ""} {
		events = nil
		w = call(t, a.UpdateProfile, "PATCH", `{"defaultModel":"`+m+`"}`)
		p = apitypes.Profile{}
		if err := json.Unmarshal(w.Body.Bytes(), &p); w.Code != 200 || err != nil || p.DefaultModel != m ||
			changed != 1 || len(events) != 1 || events[0].Kind != apitypes.AppEventKindProfileUpdated {
			t.Errorf("default model %q: %d %s, changed %d, events %+v", m, w.Code, w.Body, changed, events)
		}
	}
	// The notification switches: on by default, each turned off by itself and back on, no push.
	if !p.NotifyNeedsYou || !p.NotifyTurnDone || !p.NotifyTurnFailed || !p.NotifySystem {
		t.Errorf("notification switches by default: %+v", p)
	}
	for _, field := range []string{"notifyNeedsYou", "notifyTurnDone", "notifyTurnFailed", "notifySystem"} {
		for _, v := range []bool{false, true} {
			w = call(t, a.UpdateProfile, "PATCH", fmt.Sprintf(`{%q:%t}`, field, v))
			var got map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &got); w.Code != 200 || err != nil || got[field] != v ||
				changed != 1 {
				t.Errorf("%s %t: %d %s, changed %d", field, v, w.Code, w.Body, changed)
			}
			for _, other := range []string{"notifyNeedsYou", "notifyTurnDone", "notifyTurnFailed", "notifySystem"} {
				if other != field && got[other] != true {
					t.Errorf("%s %t changed %s: %s", field, v, other, w.Body)
				}
			}
		}
	}
	// An empty value clears.
	w = call(t, a.UpdateProfile, "PATCH", `{"gitEmail":"","configRepo":""}`)
	p = apitypes.Profile{}
	if err := json.Unmarshal(w.Body.Bytes(), &p); w.Code != 200 || err != nil || p.GitEmail != "" || p.ConfigRepo != "" ||
		changed != 2 {
		t.Errorf("clearing: %d %s, changed %d", w.Code, w.Body, changed)
	}

	for body, field := range map[string]string{
		`{"gitName":"a\nGIT_AUTHOR_NAME=x"}`:             "gitName",
		`{"gitName":"` + strings.Repeat("x", 201) + `"}`: "gitName",
		`{"gitEmail":"no-at"}`:                           "gitEmail",
		`{"gitEmail":"a b@example.com"}`:                 "gitEmail",
		`{"gitEmail":"<a@example.com>"}`:                 "gitEmail",
		`{"language":"english please"}`:                  "language",
		`{"formatLocale":""}`:                            "formatLocale",
		`{"timeZone":"../etc/passwd"}`:                   "timeZone",
		`{"sidebarGrouping":"color"}`:                    "sidebarGrouping",
		`{"configRepo":"not a repo"}`:                    "configRepo",
		`{"agentLanguage":"fr"}`:                         "agentLanguage",
		`{"agentLanguage":""}`:                           "agentLanguage",
		`{"agentLanguage":"de-ch"}`:                      "agentLanguage",
		`{"agentInstructions":"` + strings.Repeat("x", MaxInstructions+1) + `"}`: "agentInstructions",
		// 2001 two-byte characters: under 4000 characters, over 4000 bytes.
		`{"agentInstructions":"` + strings.Repeat("ä", MaxInstructions/2+1) + `"}`: "agentInstructions",
		`{"agentInstructions":"a\u0007b"}`:                                         "agentInstructions",
		`{"agentInstructions":"a\u001b[31mb"}`:                                     "agentInstructions",
		`{"agentInstructions":"a\u0000b"}`:                                         "agentInstructions",
		`{"agentInstructions":"a\u0085b"}`:                                         "agentInstructions",
		`{"defaultModel":"claude opus"}`:                                           "defaultModel",
		`{"defaultModel":"` + strings.Repeat("m", 201) + `"}`:                      "defaultModel",
	} {
		w := call(t, a.UpdateProfile, "PATCH", body)
		var e apitypes.Error
		if err := json.Unmarshal(w.Body.Bytes(), &e); w.Code != 400 || err != nil || e.Field != field ||
			e.Code != apitypes.ErrorCodeInvalidRequest {
			t.Errorf("%s: %d %s, want field %s", body, w.Code, w.Body, field)
		}
	}
	if w := call(t, a.UpdateProfile, "PATCH", `{"claudeAttribution":"yes"}`); w.Code != 400 {
		t.Errorf("attribution as a string: %d", w.Code)
	}
	if w := call(t, a.UpdateProfile, "PATCH", `{"unknown":1}`); w.Code != 400 {
		t.Errorf("unknown field: %d", w.Code)
	}
	if p, _ := s.Get(t.Context()); p.GitName != "Jan Muster" {
		t.Errorf("a refused update changed the profile: %+v", p)
	}

	// Without hooks an update still answers.
	bare := &API{Store: s}
	if w := call(t, bare.UpdateProfile, "PATCH", `{"gitName":"X"}`); w.Code != 200 {
		t.Errorf("without hooks: %d", w.Code)
	}
	_ = s.DB.Close()
	for _, h := range []http.HandlerFunc{a.GetProfile, a.UpdateProfile} {
		if w := call(t, h, "PATCH", `{"gitName":"Y"}`); w.Code != 500 {
			t.Errorf("closed database: %d", w.Code)
		}
	}
}

// The standing instructions as stored: the same table as normaliseInstructions in ui/src/pages/SettingsPage.test.tsx,
// so the page compares and counts what the server keeps. Applying the rule twice changes nothing.
func TestNormaliseInstructions(t *testing.T) {
	bom, nel, nbsp, ideo, ls := string(rune(0xFEFF)), string(rune(0x85)), string(rune(0xA0)), string(rune(0x3000)),
		string(rune(0x2028))
	for _, tc := range [][2]string{
		{bom + "Text", "Text"},
		{" " + bom + "Text", "Text"},
		{bom + " Text", "Text"},
		{"Text" + bom, "Text"},
		{"Te" + bom + "xt", "Te" + bom + "xt"},
		{"a\r\nb\rc", "a\nb\nc"},
		{nel + "Text" + nel, "Text"},
		{nbsp + ideo + "Text" + ls, "Text"},
		{"\tText\n", "Text"},
		{bom, ""},
	} {
		got := normaliseInstructions(tc[0])
		if got != tc[1] || normaliseInstructions(got) != got {
			t.Errorf("%+q: %+q, want %+q", tc[0], got, tc[1])
		}
	}
}

// An update whose write fails after the read answers internal, and nothing is pushed.
func TestAPI_updateFails(t *testing.T) {
	a := &API{Store: failingUpdate{openSQL(t)}, Changed: func() { t.Error("pushed after a failed update") }}
	if w := call(t, a.UpdateProfile, "PATCH", `{"gitName":"Y"}`); w.Code != 500 {
		t.Errorf("failed write: %d", w.Code)
	}
}

type failingUpdate struct{ SQL }

func (failingUpdate) Update(context.Context, Patch) (Profile, error) {
	return Profile{}, errors.New("disk full")
}

// The sync route answers the state Sync starts with (202), conflict without a repository, not_implemented without
// a Sync; a PATCH that changes the repository (clearing it too) starts a sync, one that keeps it does not.
func TestAPI_syncConfigRepo(t *testing.T) {
	s := openSQL(t)
	if w := call(t, (&API{Store: s}).SyncConfigRepo, "POST", ""); w.Code != http.StatusNotImplemented {
		t.Errorf("without Sync: %d", w.Code)
	}
	syncs := make(chan struct{}, 10)
	a := &API{Store: s, Sync: func(ctx context.Context) (ConfigSync, bool, error) {
		syncs <- struct{}{}
		p, err := s.Get(ctx)
		if err != nil || p.ConfigRepo == "" {
			return ConfigSync{}, false, err
		}
		return ConfigSync{State: "syncing", Commit: "abc", Files: 3}, true, nil
	}}
	w := call(t, a.SyncConfigRepo, "POST", "")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"conflict"`) {
		t.Errorf("no repository: %d %s", w.Code, w.Body)
	}
	<-syncs
	if w := call(t, a.UpdateProfile, "PATCH", `{"configRepo":"dev/agent-config"}`); w.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", w.Code, w.Body)
	}
	select {
	case <-syncs:
	case <-time.After(waittest.HangGuard):
		t.Fatal("setting a repository started no sync")
	}
	if w := call(t, a.UpdateProfile, "PATCH", `{"configRepo":"dev/agent-config","gitName":"Jan"}`); w.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", w.Code, w.Body)
	}
	w = call(t, a.SyncConfigRepo, "POST", "")
	var cs apitypes.ConfigSync
	if err := json.Unmarshal(w.Body.Bytes(), &cs); err != nil || w.Code != http.StatusAccepted ||
		cs.State != apitypes.ConfigSyncStateSyncing || cs.Commit != "abc" || cs.Files != 3 {
		t.Errorf("sync: %d %s", w.Code, w.Body)
	}
	<-syncs
	select {
	case <-syncs:
		t.Error("a PATCH that kept the repository started a sync")
	default:
	}
	if w := call(t, a.UpdateProfile, "PATCH", `{"configRepo":""}`); w.Code != http.StatusOK {
		t.Fatalf("clear: %d", w.Code)
	}
	select {
	case <-syncs: // the unlink
	case <-time.After(waittest.HangGuard):
		t.Error("clearing the repository started no sync")
	}
	if w := call(t, a.UpdateProfile, "PATCH", `{"configRepo":""}`); w.Code != http.StatusOK {
		t.Fatalf("clear again: %d", w.Code)
	}
	select {
	case <-syncs:
		t.Error("a PATCH that kept the repository cleared started a sync")
	case <-time.After(50 * time.Millisecond):
	}
}
