package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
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
// the credential modes the stored keys allow and the efforts it takes; OpenCode with the models of the providers a
// provider key is stored for only, none and unavailable without one, and no efforts (the adapter runs a fixed level);
// and the modes from least to most permissive.
func TestListAgents(t *testing.T) {
	deepseek := apitypes.ModelInfo{ID: "deepseek/deepseek-flash", Label: "DeepSeek Flash", Via: "deepseek"}
	opencodeKey := func(provider string) storedKey {
		return storedKey{kind: apitypes.ApiKeyKindOpencodeProvider, provider: provider}
	}
	for _, tc := range []struct {
		name      string
		keys      Keys
		auths     []apitypes.ClaudeAuth
		available bool
		login     bool
		ocModels  []apitypes.ModelInfo
	}{
		{"nothing stored", keyList{}, nil, false, false, nil},
		{"no key store", nil, nil, false, false, nil},
		{"an OpenCode key only", keyList{opencodeKey("deepseek")}, nil, false, false,
			[]apitypes.ModelInfo{deepseek}},
		{"a key of a provider the table does not know", keyList{opencodeKey("openrouter")}, nil, false, false, nil},
		{"token and a deepseek key", keyList{storedKey{kind: apitypes.ApiKeyKindClaudeToken}, opencodeKey("deepseek")},
			[]apitypes.ClaudeAuth{apitypes.ClaudeAuthSubscriptionToken}, true, false, []apitypes.ModelInfo{deepseek}},
		{"token", keyList{storedKey{kind: apitypes.ApiKeyKindClaudeToken}}, []apitypes.ClaudeAuth{apitypes.ClaudeAuthSubscriptionToken}, true, false, nil},
		{"token and API key", keyList{storedKey{kind: apitypes.ApiKeyKindAnthropic}, storedKey{kind: apitypes.ApiKeyKindClaudeToken}},
			[]apitypes.ClaudeAuth{apitypes.ClaudeAuthSubscriptionToken, apitypes.ClaudeAuthAPIKey}, true, false, nil},
		{"only a login on the home volume", keyList{}, []apitypes.ClaudeAuth{apitypes.ClaudeAuthSubscriptionLogin}, true, true, nil},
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
		if !slices.Equal(got.Modes, []apitypes.PermissionMode{"plan", "ask", "accept_edits", "auto", "full_access"}) {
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
		oc := got.Providers[1]
		if oc.Provider != apitypes.ProviderOpencode || oc.Available != (len(tc.ocModels) > 0) ||
			len(oc.ClaudeAuths) != 0 {
			t.Errorf("%s: opencode %+v", tc.name, oc)
		}
		if len(oc.Models) != len(tc.ocModels) {
			t.Errorf("%s: opencode models %+v, want %+v", tc.name, oc.Models, tc.ocModels)
		}
		for i, m := range oc.Models {
			if i < len(tc.ocModels) && m != tc.ocModels[i] {
				t.Errorf("%s: opencode model %d %+v, want %+v", tc.name, i, m, tc.ocModels[i])
			}
		}
		var wantDefault string
		if len(tc.ocModels) > 0 {
			wantDefault = tc.ocModels[0].ID
		}
		if oc.DefaultModel != wantDefault {
			t.Errorf("%s: opencode default model %q, want %q", tc.name, oc.DefaultModel, wantDefault)
		}
		if len(oc.Efforts) != 0 || oc.DefaultEffort != "" {
			t.Errorf("%s: opencode efforts %v, default %q, want none", tc.name, oc.Efforts, oc.DefaultEffort)
		}
	}
	w := httptest.NewRecorder()
	(&API{Keys: failingKeys{}}).ListAgents(w, httptest.NewRequest("GET", "/api/agents", nil))
	if w.Code < 500 {
		t.Errorf("a key store failure answered %d", w.Code)
	}
}
