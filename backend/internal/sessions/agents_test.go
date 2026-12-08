package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http/httptest"
	"os"
	"reflect"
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

type failingKeys struct{}

func (failingKeys) Keys(context.Context) ([]apitypes.ApiKey, error) {
	return nil, errors.New("store down")
}

// GET /api/agents: Claude and OpenCode always, in that order. Claude with its hand-kept models (opus as the default),
// the credential modes the stored keys allow and the efforts it takes; OpenCode with the table's models always, a
// default model, and available only when a stored key names one of their providers (an unavailable one still lists
// them, so the picker can say a key is missing), no efforts of its own (its model names them), and the offered
// modes, plan then auto.
func TestListAgents(t *testing.T) {
	deepseek := apitypes.ModelInfo{ID: "deepseek/deepseek-flash", Label: "DeepSeek Flash", Via: "deepseek",
		Efforts: []apitypes.Effort{"low", "high", "max"}, DefaultEffort: "default"}
	opencodeKey := func(provider string) storedKey {
		return storedKey{kind: apitypes.ApiKeyKindOpencodeProvider, provider: provider}
	}
	for _, tc := range []struct {
		name      string
		keys      Keys
		auths     []apitypes.ClaudeAuth
		available bool
		login     bool
		// ocAvailable: a stored key names the provider of a model in the table.
		ocAvailable bool
	}{
		{"nothing stored", keyList{}, nil, false, false, false},
		{"no key store", nil, nil, false, false, false},
		{"an OpenCode key only", keyList{opencodeKey("deepseek")}, nil, false, false, true},
		{"a key of a provider the table does not know", keyList{opencodeKey("openrouter")}, nil, false, false, false},
		{"token and a deepseek key", keyList{storedKey{kind: apitypes.ApiKeyKindClaudeToken}, opencodeKey("deepseek")},
			[]apitypes.ClaudeAuth{apitypes.ClaudeAuthSubscriptionToken}, true, false, true},
		{"token", keyList{storedKey{kind: apitypes.ApiKeyKindClaudeToken}}, []apitypes.ClaudeAuth{apitypes.ClaudeAuthSubscriptionToken}, true, false, false},
		{"token and API key", keyList{storedKey{kind: apitypes.ApiKeyKindAnthropic}, storedKey{kind: apitypes.ApiKeyKindClaudeToken}},
			[]apitypes.ClaudeAuth{apitypes.ClaudeAuthSubscriptionToken, apitypes.ClaudeAuthAPIKey}, true, false, false},
		{"only a login on the home volume", keyList{}, []apitypes.ClaudeAuth{apitypes.ClaudeAuthSubscriptionLogin}, true, true, false},
	} {
		w := httptest.NewRecorder()
		login := tc.login
		(&API{Keys: tc.keys, ClaudeSignedIn: func(context.Context) bool { return login }}).ListAgents(w, httptest.NewRequest("GET", "/api/agents", nil))
		if w.Code != 200 {
			t.Fatalf("%s: status %d %s", tc.name, w.Code, w.Body)
		}
		var got apitypes.AgentCatalog
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.Modes, []apitypes.PermissionMode{"plan", "auto"}) {
			t.Errorf("%s: modes %v", tc.name, got.Modes)
		}
		if len(got.Providers) != 2 {
			t.Fatalf("%s: providers %+v, want claude and opencode", tc.name, got.Providers)
		}
		p := got.Providers[0]
		if p.Provider != apitypes.ProviderClaude || p.Available != tc.available || !slices.Equal(p.ClaudeAuths, tc.auths) {
			t.Errorf("%s: %+v", tc.name, p)
		}
		var ids []string
		for _, m := range p.Models {
			if m.Label == "" {
				t.Errorf("%s: model %s without a label", tc.name, m.ID)
			}
			ids = append(ids, m.ID)
		}
		if !slices.Equal(ids, []string{"claude-fable-5-2", "claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"}) ||
			p.DefaultModel != "claude-opus-5-5" {
			t.Errorf("%s: models %v, default %q", tc.name, ids, p.DefaultModel)
		}
		if !slices.Equal(p.Efforts, []apitypes.Effort{"low", "medium", "high", "xhigh", "max"}) ||
			p.DefaultEffort != apitypes.EffortDefault {
			t.Errorf("%s: efforts %v, default %q", tc.name, p.Efforts, p.DefaultEffort)
		}
		// The compositions, fixed: orchestrated available as Claude is, orchestrated-opencode when OpenCode is too.
		if len(p.Compositions) != 2 {
			t.Fatalf("%s: compositions %+v, want two", tc.name, p.Compositions)
		}
		c := p.Compositions[0]
		wantOrch := apitypes.CompositionRole{Name: "orchestrator", Model: "claude-opus-5-5", Effort: apitypes.EffortHigh}
		wantSubs := []apitypes.CompositionRole{{Name: "Explore", Model: "claude-sonnet-5-5", Effort: apitypes.EffortMedium},
			{Name: "implementer", Model: "claude-opus-5-5", Effort: apitypes.EffortMedium},
			{Name: "planner", Model: "claude-fable-5-2", Effort: apitypes.EffortHigh},
			{Name: "plan-reviewer", Model: "claude-opus-5-5", Effort: apitypes.EffortHigh},
			{Name: "reviewer", Model: "claude-fable-5-2", Effort: apitypes.EffortHigh},
			{Name: "review-judge", Model: "claude-fable-5-2", Effort: apitypes.EffortHigh}}
		if c.ID != "orchestrated" || c.Available != tc.available || c.Orchestrator != wantOrch ||
			!slices.Equal(c.Subagents, wantSubs) {
			t.Errorf("%s: composition %+v", tc.name, c)
		}
		c = p.Compositions[1]
		wantSubs = []apitypes.CompositionRole{wantSubs[0],
			{Name: "implementer", Provider: apitypes.ProviderOpencode, Session: true, Model: deepseek.ID},
			{Name: "planner", Model: "claude-fable-5-2", Effort: apitypes.EffortHigh},
			{Name: "plan-reviewer", Model: "claude-opus-5-5", Effort: apitypes.EffortHigh},
			{Name: "reviewer", Model: "claude-fable-5-2", Effort: apitypes.EffortHigh},
			{Name: "review-judge", Model: "claude-fable-5-2", Effort: apitypes.EffortHigh}}
		if c.ID != "orchestrated-opencode" || c.Available != (tc.available && tc.ocAvailable) ||
			c.Orchestrator != wantOrch || !slices.Equal(c.Subagents, wantSubs) {
			t.Errorf("%s: composition %+v", tc.name, c)
		}
		oc := got.Providers[1]
		if oc.Provider != apitypes.ProviderOpencode || oc.Available != tc.ocAvailable ||
			len(oc.ClaudeAuths) != 0 || len(oc.Compositions) != 0 {
			t.Errorf("%s: opencode %+v", tc.name, oc)
		}
		// The models are listed whether or not a key runs them: the picker shows them disabled until one is stored.
		if want := []apitypes.ModelInfo{deepseek}; !reflect.DeepEqual(oc.Models, want) {
			t.Errorf("%s: opencode models %+v, want %+v", tc.name, oc.Models, want)
		}
		if oc.DefaultModel != deepseek.ID {
			t.Errorf("%s: opencode default model %q, want %q", tc.name, oc.DefaultModel, deepseek.ID)
		}
		if len(oc.Efforts) != 0 || oc.DefaultEffort != "" {
			t.Errorf("%s: opencode efforts %v, default %q, want none", tc.name, oc.Efforts, oc.DefaultEffort)
		}
		// Capabilities belong to the harness, not to a stored key: the same whether or not a provider is available.
		if want := (apitypes.ProviderCapabilities{TaskStop: true, TaskStopInTurn: true, AutoAsks: true,
			PlanApproval: true, Steer: true}); p.Capabilities != want {
			t.Errorf("%s: claude capabilities %+v, want %+v", tc.name, p.Capabilities, want)
		}
		if want := (apitypes.ProviderCapabilities{TaskStop: true, PlanApproval: true}); oc.Capabilities != want {
			t.Errorf("%s: opencode capabilities %+v, want %+v", tc.name, oc.Capabilities, want)
		}
	}
	w := httptest.NewRecorder()
	(&API{Keys: failingKeys{}}).ListAgents(w, httptest.NewRequest("GET", "/api/agents", nil))
	if w.Code < 500 {
		t.Errorf("a key store failure answered %d", w.Code)
	}
}

// The catalog's answer byte for byte, per set of stored credentials (testdata/agents.golden: one line each). After an
// intended change: AGENTS_UPDATE=1 go test ./internal/sessions/ -run TestListAgents_golden
func TestListAgents_golden(t *testing.T) {
	deepseek := storedKey{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}
	token := storedKey{kind: apitypes.ApiKeyKindClaudeToken}
	var got strings.Builder
	for _, tc := range []struct {
		keys  Keys
		login bool
	}{
		{nil, false},
		{keyList{token}, false},
		{keyList{deepseek}, false},
		{keyList{token, deepseek, {kind: apitypes.ApiKeyKindAnthropic}}, true},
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

// orchestrated-opencode is available by the key of its implementer's model, not by another OpenCode provider's.
func TestListAgents_implementerKey(t *testing.T) {
	table := withOpencodeModels(append(slices.Clone(providerSpecs[apitypes.ProviderOpencode].Models),
		apitypes.ModelInfo{ID: "other/m", Label: "M", Via: "other"})...)
	for provider, want := range map[string]bool{"other": false, "deepseek": true} {
		got, err := table.catalog(t.Context(), keyList{{kind: apitypes.ApiKeyKindAnthropic},
			{kind: apitypes.ApiKeyKindOpencodeProvider, provider: provider}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if c := got.Providers[0].Compositions[1]; !got.Providers[1].Available || c.Available != want {
			t.Errorf("key of %s: opencode %v, %s %v, want %v", provider, got.Providers[1].Available, c.ID, c.Available, want)
		}
	}
}

// A composition whose implementer's model its provider does not list is not available, whatever keys are stored.
func TestListAgents_implementerModelUnlisted(t *testing.T) {
	svc := &Service{providerTable: withOpencodeModels(apitypes.ModelInfo{ID: "other/m", Label: "M", Via: "other"})}
	w := httptest.NewRecorder()
	(&API{Service: svc, Keys: keyList{{kind: apitypes.ApiKeyKindAnthropic},
		{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "other"},
		{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}}}).
		ListAgents(w, httptest.NewRequest("GET", "/api/agents", nil))
	var got apitypes.AgentCatalog
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	comps := got.Providers[0].Compositions
	if !got.Providers[1].Available || !comps[0].Available || comps[1].Available {
		t.Errorf("opencode %v, compositions %+v", got.Providers[1].Available, comps)
	}
}

// withOpencodeModels is a copy of the provider table with these as the OpenCode models.
func withOpencodeModels(models ...apitypes.ModelInfo) providerTable {
	table := maps.Clone(providerSpecs)
	spec := table[apitypes.ProviderOpencode]
	spec.Models = models
	table[apitypes.ProviderOpencode] = spec
	return table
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
	svc.providerTable = providerTable{apitypes.ProviderOpencode: {SyncsConfig: true}}
	if svc.SyncsConfig("claude") || !svc.SyncsConfig("opencode") {
		t.Error("the service's own table does not count")
	}
}

func TestSteers(t *testing.T) {
	svc := &Service{}
	for provider, want := range map[string]bool{"claude": true, "opencode": false, "nope": false} {
		if got := svc.Steers(provider); got != want {
			t.Errorf("%s steers %v, want %v", provider, got, want)
		}
	}
}

// A provider without models lists none, as an empty list: the contract's models is never null.
func TestListAgents_noModels(t *testing.T) {
	w := httptest.NewRecorder()
	(&API{Service: &Service{providerTable: providerTable{apitypes.ProviderOpencode: {}}}}).
		ListAgents(w, httptest.NewRequest("GET", "/api/agents", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"models":[]`) {
		t.Errorf("%d %s", w.Code, w.Body)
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
