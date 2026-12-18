package sessions

import (
	"context"
	"net/http/httptest"
	"os"
	"slices"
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

// A plan is read by every OpenCode model whose key is stored, in table order, the same for a spec session and every
// composition; none while no key of its models is stored. Haiku and the OpenCode models write no spec.
func TestSpecReviewers(t *testing.T) {
	const deepseek, mimo = opencodeDefaultModel, opencodeMimoModel
	for _, tc := range []struct {
		keyed map[string]bool
		want  []string // none: nobody can read it
	}{
		{map[string]bool{"deepseek": true, "xiaomi": true}, []string{deepseek, mimo}},
		{map[string]bool{"xiaomi": true}, []string{mimo}},
		{map[string]bool{"deepseek": true}, []string{deepseek}},
		{map[string]bool{}, nil},
	} {
		rs, ok := providerSpecs.specReviewers(tc.keyed)
		var got []string
		for _, r := range rs {
			got = append(got, r.ID)
		}
		if !slices.Equal(got, tc.want) || ok != (len(tc.want) > 0) {
			t.Errorf("with %v: %q %v, want %q", tc.keyed, got, ok, tc.want)
		}
		roles, ok := providerSpecs.planReviewers(tc.keyed)
		got = nil
		for _, r := range roles {
			if r.Name != planReviewerName || r.Provider != apitypes.ProviderOpencode || !r.Session || r.Effort != "" {
				t.Errorf("with %v: role %+v", tc.keyed, r)
			}
			got = append(got, r.Model)
		}
		if !slices.Equal(got, tc.want) || ok != (len(tc.want) > 0) {
			t.Errorf("plan reviewers with %v: %q %v, want %q", tc.keyed, got, ok, tc.want)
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

// The catalog offers spec on a model that writes specs while a reviewer can run, and names every one that does.
func TestCatalog_spec(t *testing.T) {
	deepseek := storedKey{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}
	xiaomi := storedKey{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "xiaomi"}
	for _, tc := range []struct {
		keys keyList
		want string // the labels a spec model names, joined by ","
	}{
		{keyList{deepseek}, "DeepSeek Flash"},
		{keyList{xiaomi}, "MiMo-V2.6-Pro"},
		{keyList{deepseek, xiaomi}, "DeepSeek Flash,MiMo-V2.6-Pro"},
	} {
		cat, err := providerSpecs.catalog(t.Context(), tc.keys, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, p := range cat.Providers {
			for _, m := range p.Models {
				if m.Spec != (len(m.SpecReviewers) > 0) {
					t.Errorf("%s: spec %v, reviewers %q", m.ID, m.Spec, m.SpecReviewers)
				}
				got[m.ID] = strings.Join(m.SpecReviewers, ",")
			}
		}
		want := map[string]string{apitypes.ModelFable: tc.want, apitypes.ModelOpus: tc.want,
			apitypes.ModelSonnet: tc.want, apitypes.ModelHaiku: "", opencodeDefaultModel: "", opencodeMimoModel: ""}
		for id, w := range want {
			if got[id] != w {
				t.Errorf("%v %s: reviewers %q, want %q", tc.keys, id, got[id], w)
			}
		}
	}
	cat, err := providerSpecs.catalog(t.Context(), keyList{deepseek}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// No key: nobody reads a spec, so no model offers it, and the table keeps its flag.
	cat, err = providerSpecs.catalog(t.Context(), keyList{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range cat.Providers {
		for _, m := range p.Models {
			if m.Spec || len(m.SpecReviewers) > 0 {
				t.Errorf("%s without a key: spec %v, reviewers %q", m.ID, m.Spec, m.SpecReviewers)
			}
		}
	}
	if m, _ := providerSpecs[apitypes.ProviderClaude].model(apitypes.ModelOpus); !m.Spec {
		t.Error("the catalog wrote into the table")
	}
}

// The plan-reviewer session role of orchestrated-opencode and orchestrated-mimo comes once per model that can read
// the plan (every OpenCode model when none can); orchestrated keeps its subagent. A composition is available with its
// implementer's key and a reviewer that can run.
func TestCatalog_planReviewers(t *testing.T) {
	deepseek := storedKey{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}
	xiaomi := storedKey{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "xiaomi"}
	token := storedKey{kind: apitypes.ApiKeyKindClaudeToken}
	const ds, mimo = opencodeDefaultModel, opencodeMimoModel
	type comp struct {
		reviewers string // the plan-reviewer roles' models, joined by ","
		available bool
	}
	for _, tc := range []struct {
		keys keyList
		want map[string]comp
	}{
		{keyList{token, deepseek, xiaomi}, map[string]comp{
			apitypes.Orchestrated:         {apitypes.ModelOpus, true},
			apitypes.OrchestratedOpencode: {ds + "," + mimo, true},
			apitypes.OrchestratedMimo:     {ds + "," + mimo, true}}},
		{keyList{token, deepseek}, map[string]comp{
			apitypes.Orchestrated:         {apitypes.ModelOpus, true},
			apitypes.OrchestratedOpencode: {ds, true},
			apitypes.OrchestratedMimo:     {ds, false}}},
		{keyList{token, xiaomi}, map[string]comp{
			apitypes.Orchestrated:         {apitypes.ModelOpus, true},
			apitypes.OrchestratedOpencode: {mimo, false},
			apitypes.OrchestratedMimo:     {mimo, true}}},
		{keyList{token}, map[string]comp{
			apitypes.Orchestrated:         {apitypes.ModelOpus, true},
			apitypes.OrchestratedOpencode: {ds + "," + mimo, false},
			apitypes.OrchestratedMimo:     {ds + "," + mimo, false}}},
	} {
		cat, err := providerSpecs.catalog(t.Context(), tc.keys, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range cat.Providers {
			for _, c := range p.Compositions {
				var models []string
				for _, r := range c.Subagents {
					if r.Name == planReviewerName {
						models = append(models, r.Model)
					}
				}
				got := comp{strings.Join(models, ","), c.Available}
				if w, ok := tc.want[c.ID]; !ok || got != w {
					t.Errorf("%v %s: %+v, want %+v", tc.keys, c.ID, got, w)
				}
			}
		}
	}
	for _, c := range providerSpecs[apitypes.ProviderClaude].Compositions {
		for _, r := range c.Subagents {
			if r.Name == planReviewerName && r.Session && r.Model != "" {
				t.Errorf("the catalog wrote into the table: %s %+v", c.ID, r)
			}
		}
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
