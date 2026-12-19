package profile

import (
	"context"
	"encoding/json"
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
	if err := json.Unmarshal(w.Body.Bytes(), &p); w.Code != 200 || err != nil || p.TimeZone != "Europe/Zurich" ||
		p.ConfigSync.State != apitypes.ConfigSyncStateNever || !p.SandboxAutoUpdate {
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
		`{"sidebarGrouping":"project","timeZone":"America/Argentina/Buenos_Aires","agentLanguage":"de-CH","configRepo":"https://github.com/a/config.git","agentInstructions":"  a\r\nb "}`)
	if err := json.Unmarshal(w.Body.Bytes(), &p); w.Code != 200 || err != nil || p.ConfigRepo != "a/config" ||
		p.GitName != "Jan Muster" || p.AgentInstructions != "a\nb" || changed != 1 {
		t.Errorf("other fields: %d %s, changed %d", w.Code, w.Body, changed)
	}

	// The sandbox auto-update switch is on by default and turns off through a PATCH.
	w = call(t, a.UpdateProfile, "PATCH", `{"sandboxAutoUpdate":false}`)
	if err := json.Unmarshal(w.Body.Bytes(), &p); w.Code != 200 || err != nil || p.SandboxAutoUpdate {
		t.Errorf("sandboxAutoUpdate off: %d %s", w.Code, w.Body)
	}
	if got, _ := s.Get(t.Context()); got.SandboxAutoUpdate {
		t.Error("a PATCH of sandboxAutoUpdate did not reach the row")
	}

	for body, field := range map[string]string{
		`{"gitName":"a\nGIT_AUTHOR_NAME=x"}`: "gitName",
		`{"gitEmail":"no-at"}`:               "gitEmail",
		`{"timeZone":"../etc/passwd"}`:       "timeZone",
		`{"configRepo":"not a repo"}`:        "configRepo",
		// 2001 two-byte characters: under 4000 characters, over 4000 bytes.
		`{"agentInstructions":"` + strings.Repeat("ä", MaxInstructions/2+1) + `"}`: "agentInstructions",
		`{"agentInstructions":"a\u001b[31mb"}`:                                     "agentInstructions",
	} {
		w := call(t, a.UpdateProfile, "PATCH", body)
		var e apitypes.Error
		if err := json.Unmarshal(w.Body.Bytes(), &e); w.Code != 400 || err != nil || e.Field != field ||
			e.Code != apitypes.ErrorCodeInvalidRequest {
			t.Errorf("%.60s: %d %s, want field %s", body, w.Code, w.Body, field)
		}
	}
	if p, _ := s.Get(t.Context()); p.GitName != "Jan Muster" {
		t.Errorf("a refused update changed the profile: %+v", p)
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

// A PATCH that changes the repository starts a sync; the sync route answers the state Sync starts with (202).
func TestAPI_syncConfigRepo(t *testing.T) {
	s := openSQL(t)
	syncs := make(chan struct{}, 10)
	a := &API{Store: s, Sync: func(context.Context) (ConfigSync, bool, error) {
		syncs <- struct{}{}
		return ConfigSync{State: "syncing", Commit: "abc", Files: 3}, true, nil
	}}
	if w := call(t, a.UpdateProfile, "PATCH", `{"configRepo":"dev/agent-config"}`); w.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", w.Code, w.Body)
	}
	select {
	case <-syncs:
	case <-time.After(waittest.HangGuard):
		t.Fatal("setting a repository started no sync")
	}
	w := call(t, a.SyncConfigRepo, "POST", "")
	var cs apitypes.ConfigSync
	if err := json.Unmarshal(w.Body.Bytes(), &cs); err != nil || w.Code != http.StatusAccepted ||
		cs.State != apitypes.ConfigSyncStateSyncing || cs.Commit != "abc" || cs.Files != 3 {
		t.Errorf("sync: %d %s", w.Code, w.Body)
	}
}
