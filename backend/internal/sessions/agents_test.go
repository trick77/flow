package sessions

import (
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/opencode"
)

// storedKey is one key in the fake store: its kind, and for an OpenCode provider key the provider it belongs to.
type storedKey struct {
	kind     apitypes.ApiKeyKind
	provider string
}

type keyList []storedKey

func (k keyList) Keys(context.Context) ([]apitypes.ApiKey, error) {
	var out []apitypes.ApiKey
	for _, s := range k {
		out = append(out, apitypes.ApiKey{ID: string(s.kind) + ":" + s.provider, Kind: s.kind, Provider: s.provider})
	}
	return out, nil
}

// The credential mode a session that names none runs on: the subscription token first, else the first usable,
// none where the stored keys and the login give none. The chats area takes the same rule for its agents (injected
// from cmd/flow), never a copy of it.
func TestDefaultClaudeAuth(t *testing.T) {
	token := storedKey{kind: apitypes.ApiKeyKindClaudeToken}
	key := storedKey{kind: apitypes.ApiKeyKindAnthropic}
	for _, tc := range []struct {
		name  string
		keys  keyList
		login bool
		want  apitypes.ClaudeAuth
		ok    bool
	}{
		{"a stored token", keyList{token}, false, apitypes.ClaudeAuthSubscriptionToken, true},
		{"a token and an API key", keyList{token, key}, false, apitypes.ClaudeAuthSubscriptionToken, true},
		{"an API key only", keyList{key}, false, apitypes.ClaudeAuthAPIKey, true},
		{"a login only", keyList{}, true, apitypes.ClaudeAuthSubscriptionLogin, true},
		{"none", keyList{}, false, "", false},
	} {
		list, err := tc.keys.Keys(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		got, ok := DefaultClaudeAuth(list, tc.login)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: %q, %v; want %q, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

// The catalog's answer byte for byte, per set of stored credentials (testdata/agents.golden: one line each). After an
// intended change: AGENTS_UPDATE=1 go test ./internal/sessions/ -run TestListAgents_golden
func TestListAgents_golden(t *testing.T) {
	deepseek := storedKey{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}
	xiaomi := storedKey{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "xiaomi"}
	token := storedKey{kind: apitypes.ApiKeyKindClaudeToken}
	var got strings.Builder
	for _, tc := range []struct {
		keys  Keys
		login bool
	}{
		{nil, false},
		{keyList{token}, false},
		{keyList{deepseek}, false},
		{keyList{xiaomi}, false},
		{keyList{token, xiaomi}, false},
		{keyList{token, deepseek, xiaomi, {kind: apitypes.ApiKeyKindAnthropic}}, true},
	} {
		w := httptest.NewRecorder()
		(&API{Keys: tc.keys, ClaudeSignedIn: func(context.Context) bool { return tc.login }}).
			ListAgents(w, httptest.NewRequest("GET", "/api/agents", nil))
		got.WriteString(strings.TrimSuffix(w.Body.String(), "\n") + "\n")
	}
	const golden = "testdata/agents.golden"
	if os.Getenv("AGENTS_UPDATE") != "" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, []byte(got.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Errorf("catalog:\n%s\nwant:\n%s", got.String(), want)
	}
}

// Every provider of the contract is described, its default model among its models; every OpenCode model names the
// provider whose key runs it.
func TestProviderSpecs(t *testing.T) {
	for _, p := range apitypes.ProviderValues {
		spec, ok := providerSpecs[p]
		if _, listed := spec.model(spec.DefaultModel); !ok || !listed {
			t.Errorf("%s: described %v, default model %q listed %v", p, ok, spec.DefaultModel, listed)
		}
	}
	if len(providerSpecs) != len(apitypes.ProviderValues) {
		t.Errorf("%d providers described, the contract has %d", len(providerSpecs), len(apitypes.ProviderValues))
	}
	for _, m := range providerSpecs[apitypes.ProviderOpencode].Models {
		if m.Via == "" {
			t.Errorf("%s names no provider", m.ID)
		}
	}
	svc := &Service{}
	if !svc.SyncsConfig("claude") || svc.SyncsConfig("opencode") || svc.SyncsConfig("nope") {
		t.Error("the config syncs before a Claude host, and no other")
	}
}

// A spec is read by OpenCode's keyed default, none while no key of its models is stored; Haiku and the OpenCode models
// write none.
func TestSpecReviewer(t *testing.T) {
	const deepseek, mimo = opencodeDefaultModel, opencodeMimoModel
	for _, tc := range []struct {
		keyed map[string]bool
		want  string // "": none can read it
	}{
		{map[string]bool{"deepseek": true, "xiaomi": true}, deepseek},
		{map[string]bool{"xiaomi": true}, mimo},
		{map[string]bool{}, ""},
	} {
		r, ok := providerSpecs.specReviewer(tc.keyed)
		if r.ID != tc.want || ok != (tc.want != "") {
			t.Errorf("with %v: %q %v, want %q", tc.keyed, r.ID, ok, tc.want)
		}
	}
	for p, models := range map[apitypes.Provider][]string{apitypes.ProviderClaude: {apitypes.ModelHaiku},
		apitypes.ProviderOpencode: {deepseek, mimo}} {
		for _, m := range models {
			if providerSpecs.writesSpec(p, m) {
				t.Errorf("%s writes specs", m)
			}
		}
	}
}

// The catalog offers spec on a model that writes specs while its reviewer can run, and names that reviewer.
func TestCatalog_spec(t *testing.T) {
	cat, err := providerSpecs.catalog(t.Context(), keyList{{kind: apitypes.ApiKeyKindOpencodeProvider,
		provider: "deepseek"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, p := range cat.Providers {
		for _, m := range p.Models {
			if m.Spec != (m.SpecReviewer != "") {
				t.Errorf("%s: spec %v, reviewer %q", m.ID, m.Spec, m.SpecReviewer)
			}
			got[m.ID] = m.SpecReviewer
		}
	}
	want := map[string]string{apitypes.ModelFable: "DeepSeek Flash", apitypes.ModelOpus: "DeepSeek Flash",
		apitypes.ModelSonnet: "DeepSeek Flash", apitypes.ModelHaiku: "", opencodeDefaultModel: "",
		opencodeMimoModel: ""}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s: reviewer %q, want %q", id, got[id], w)
		}
	}
	// No key: nobody reads a spec, so no model offers it, and the table keeps its flag.
	cat, err = providerSpecs.catalog(t.Context(), keyList{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range cat.Providers {
		for _, m := range p.Models {
			if m.Spec || m.SpecReviewer != "" {
				t.Errorf("%s without a key: spec %v, reviewer %q", m.ID, m.Spec, m.SpecReviewer)
			}
		}
	}
	if m, _ := providerSpecs[apitypes.ProviderClaude].model(apitypes.ModelOpus); !m.Spec {
		t.Error("the catalog wrote into the table")
	}
}

// Every effort an OpenCode model offers has a variant the adapter runs it at; its default is default, which sends none.
func TestOpencodeEffortsHaveVariants(t *testing.T) {
	for _, m := range providerSpecs[apitypes.ProviderOpencode].Models {
		if len(m.Efforts) == 0 {
			continue
		}
		if m.DefaultEffort != apitypes.EffortDefault {
			t.Errorf("%s starts at %q, want default", m.ID, m.DefaultEffort)
		}
		for _, e := range m.Efforts {
			if opencode.Variant(m.ID, event.Effort(e)) == "" {
				t.Errorf("%s offers %q, the adapter has no variant for it", m.ID, e)
			}
		}
	}
}
