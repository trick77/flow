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

// A spec is read by an OpenCode model, never its writer: a Claude model's by OpenCode's keyed default, DeepSeek Flash's
// by MiMo, MiMo's by DeepSeek Flash; none while that model's key is missing.
func TestSpecReviewer(t *testing.T) {
	const deepseek, mimo = opencodeDefaultModel, opencodeMimoModel
	both := map[string]bool{"deepseek": true, "xiaomi": true}
	for _, tc := range []struct {
		provider apitypes.Provider
		model    string
		keyed    map[string]bool
		want     string // "": none can read it
	}{
		{apitypes.ProviderClaude, apitypes.ModelOpus, both, deepseek},
		{apitypes.ProviderClaude, apitypes.ModelFable, map[string]bool{"xiaomi": true}, mimo},
		{apitypes.ProviderClaude, apitypes.ModelOpus, map[string]bool{}, ""},
		{apitypes.ProviderOpencode, deepseek, both, mimo},
		{apitypes.ProviderOpencode, deepseek, map[string]bool{"deepseek": true}, ""},
		{apitypes.ProviderOpencode, mimo, both, deepseek},
		{apitypes.ProviderOpencode, mimo, map[string]bool{"xiaomi": true}, ""},
		{"nope", "m", both, ""},
	} {
		r, ok := providerSpecs.specReviewer(tc.provider, tc.model, tc.keyed)
		if r.ID != tc.want || ok != (tc.want != "") {
			t.Errorf("%s %s with %v: %q %v, want %q", tc.provider, tc.model, tc.keyed, r.ID, ok, tc.want)
		}
	}
	if providerSpecs.writesSpec(apitypes.ProviderClaude, apitypes.ModelHaiku) {
		t.Error("Haiku writes specs")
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
		opencodeMimoModel: "DeepSeek Flash"}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s: reviewer %q, want %q", id, got[id], w)
		}
	}
	if m, _ := providerSpecs[apitypes.ProviderOpencode].model(opencodeDefaultModel); !m.Spec {
		t.Error("the catalog wrote into the table")
	}
}

// Every effort an OpenCode model offers, and its default, has a variant the adapter runs it at.
func TestOpencodeEffortsHaveVariants(t *testing.T) {
	for _, m := range providerSpecs[apitypes.ProviderOpencode].Models {
		if len(m.Efforts) == 0 {
			continue
		}
		for _, e := range append([]apitypes.Effort{m.DefaultEffort}, m.Efforts...) {
			if opencode.Variant(m.ID, event.Effort(e)) == "" {
				t.Errorf("%s offers %q, the adapter has no variant for it", m.ID, e)
			}
		}
	}
}
