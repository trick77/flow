package sessions

import (
	"cmp"
	"context"
	"net/http"
	"slices"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
)

// ledComposition is the composition with this catalog id and the provider that leads it; ok false for any other text
// (a model id).
func (t providerTable) ledComposition(id string) (lead apitypes.Provider, c apitypes.Composition, ok bool) {
	for _, p := range apitypes.ProviderValues {
		for _, c := range t[p].Compositions {
			if c.ID == id {
				return p, c, true
			}
		}
	}
	return "", apitypes.Composition{}, false
}

// compositionByID is the composition with this catalog id; ok false for any other text (a model id).
func (t providerTable) compositionByID(id string) (c apitypes.Composition, ok bool) {
	_, c, ok = t.ledComposition(id)
	return c, ok
}

// rowComposition is the composition of an orchestrator's row; ok false for a standard session. An orchestrator's row
// without an id (one an older Flow wrote after the column came) or with one this Flow does not know is the orchestrated
// one's.
func (t providerTable) rowComposition(se Session) (c apitypes.Composition, ok bool) {
	if rowRole(se) != apitypes.SessionRoleOrchestrator {
		return apitypes.Composition{}, false
	}
	if c, ok := t.compositionByID(se.Composition); ok {
		return c, true
	}
	return t.compositionByID(apitypes.Orchestrated)
}

// implementerRole is the composition's implementer role; ok false for a composition without one.
func implementerRole(c apitypes.Composition) (r apitypes.CompositionRole, ok bool) {
	i := slices.IndexFunc(c.Subagents, func(r apitypes.CompositionRole) bool { return r.Name == implementerName })
	if i < 0 {
		return apitypes.CompositionRole{}, false
	}
	return c.Subagents[i], true
}

// implementer is what a session started by an orchestrator of this composition runs on: its implementer role, on the
// leading provider when the role names none (the provider is always set), or the leading provider's default model for a
// composition without one. No effort ("") is the model's default: OpenCode's efforts are per model, and the model here
// is the catalog's to change. ok false for a composition the table does not list.
func (t providerTable) implementer(c apitypes.Composition) (r apitypes.CompositionRole, ok bool) {
	lead, _, ok := t.ledComposition(c.ID)
	if !ok {
		return apitypes.CompositionRole{}, false
	}
	r, ok = implementerRole(c)
	if !ok {
		r = apitypes.CompositionRole{Name: implementerName, Model: t.defaultModel(lead), Effort: apitypes.EffortDefault}
	}
	r.Provider = cmp.Or(r.Provider, lead)
	return r, true
}

// planReviewer is what a review session started by an orchestrator of this composition runs on: its plan-reviewer role
// when that is a session, else (a Claude subagent's, as in orchestrated) OpenCode's default model with these provider
// keys stored (keyedDefault). No effort ("") is the model's default.
func (t providerTable) planReviewer(c apitypes.Composition, keyed map[string]bool) apitypes.CompositionRole {
	i := slices.IndexFunc(c.Subagents, func(r apitypes.CompositionRole) bool { return r.Name == planReviewerName })
	if i >= 0 && c.Subagents[i].Session {
		return c.Subagents[i]
	}
	return apitypes.CompositionRole{Name: planReviewerName, Provider: apitypes.ProviderOpencode,
		Model: t.keyedDefault(apitypes.ProviderOpencode, keyed)}
}

// specReviewer is the model that reads the plan of a spec session: an OpenCode one, as review sessions are OpenCode
// sessions, its default with these keys stored (keyedDefault). A spec session runs on Claude, so the spec is never read
// by the model that wrote it. ok false when that model cannot run: its key is not stored.
func (t providerTable) specReviewer(keyed map[string]bool) (r apitypes.ModelInfo, ok bool) {
	id := t.keyedDefault(apitypes.ProviderOpencode, keyed)
	r, listed := t[apitypes.ProviderOpencode].model(id)
	if !listed || t.missingKey(apitypes.ProviderOpencode, id, keyed) != "" {
		return apitypes.ModelInfo{}, false
	}
	return r, true
}

// writesSpec reports whether the provider lists the model as one that writes specs (its entry's Spec): the table's
// fact alone, whether its reviewer can run or not.
func (t providerTable) writesSpec(p apitypes.Provider, model string) bool {
	m, ok := t[p].model(model)
	return ok && m.Spec
}

// implementsInSessions reports whether the row is an orchestrator whose started sessions are its implementer and
// work in its worktrees.
func (t providerTable) implementsInSessions(se Session) bool {
	c, _ := t.rowComposition(se)
	r, _ := implementerRole(c)
	return r.Session
}

// catalogModes are the permission modes Flow offers, least to most permissive: every mode of the contract's enum.
var catalogModes = []apitypes.PermissionMode{apitypes.PermissionModePlan, apitypes.PermissionModeAuto}

// Keys lists the stored credentials without their values (credentials.Service).
type Keys interface {
	Keys(ctx context.Context) ([]apitypes.ApiKey, error)
}

// catalog is the agent catalog: every provider's description and what the stored credentials make available. Claude comes with the credential modes the stored keys allow, and subscription_login when signedIn says
// the home volume holds a login (flowd's Hello; nil: not known); OpenCode is available only when a stored provider key
// runs one of its models. An unavailable provider still lists its models, so the picker can show them disabled and say
// a key is missing: the contract's available=false means "no key", not "not built". A provider's default model is the
// one the stored keys run (keyedDefault). A composition is available when its leading provider is, its implementer's
// model is listed and can run, and the key of every role's model that runs as a session is stored. A model offers spec
// when its entry writes specs and the specReviewer can run.
func (t providerTable) catalog(ctx context.Context, keys Keys, signedIn func(context.Context) bool) (
	apitypes.AgentCatalog, error) {
	list, keyed, err := storedKeys(ctx, keys)
	if err != nil {
		return apitypes.AgentCatalog{}, err
	}
	out := apitypes.AgentCatalog{Modes: catalogModes}
	available := map[apitypes.Provider]bool{}
	reviewer, reviewed := t.specReviewer(keyed)
	for _, p := range apitypes.ProviderValues {
		spec, ok := t[p]
		if !ok {
			continue
		}
		info := apitypes.ProviderInfo{Provider: p, Models: slices.Clone(spec.Models), DefaultModel: t.keyedDefault(p, keyed),
			Efforts: spec.Efforts, DefaultEffort: spec.DefaultEffort, Capabilities: spec.Capabilities}
		if info.Models == nil {
			info.Models = []apitypes.ModelInfo{} // required by the contract: never null
		}
		// A clone: the table is never written. The entry's Spec says the model writes specs; offered only while the
		// reviewer can run.
		for i := range info.Models {
			m := &info.Models[i]
			m.Spec = m.Spec && reviewed
			if m.Spec {
				m.SpecReviewer = reviewer.Label
			}
		}
		// By name, sign-in: Claude has its own credential modes, OpenCode a key per model's provider.
		switch p {
		case apitypes.ProviderClaude:
			info.ClaudeAuths = ClaudeAuths(list, signedIn != nil && signedIn(ctx))
			info.Available = len(info.ClaudeAuths) > 0
		case apitypes.ProviderOpencode:
			info.Available = slices.ContainsFunc(spec.Models, func(m apitypes.ModelInfo) bool { return keyed[m.Via] })
		}
		available[p] = info.Available
		out.Providers = append(out.Providers, info)
	}
	// Once every provider's availability is known: a composition's implementer may run on another one than its lead.
	for i := range out.Providers {
		info := &out.Providers[i]
		for _, c := range t[info.Provider].Compositions {
			r, known := t.implementer(c)
			m, listed := t[r.Provider].model(r.Model)
			c.Available = known && listed && info.Available && available[r.Provider] && (m.Via == "" || keyed[m.Via]) &&
				!slices.ContainsFunc(c.Subagents, func(r apitypes.CompositionRole) bool {
					return r.Session && t.missingKey(r.Provider, r.Model, keyed) != ""
				})
			info.Compositions = append(info.Compositions, c)
		}
	}
	return out, nil
}

// storedKeys are the stored credentials (none for nil keys) and, by provider id, the OpenCode provider keys among them.
func storedKeys(ctx context.Context, keys Keys) (list []apitypes.ApiKey, keyed map[string]bool, err error) {
	if keys != nil {
		if list, err = keys.Keys(ctx); err != nil {
			return nil, nil, err
		}
	}
	keyed = map[string]bool{}
	for _, k := range list {
		if k.Kind == apitypes.ApiKeyKindOpencodeProvider {
			keyed[k.Provider] = true
		}
	}
	return list, keyed, nil
}

// missingKey is the provider id of the key the model runs on when that key is not stored; "" for a model that runs on
// its provider's own sign-in, or not listed, or whose key is stored.
func (t providerTable) missingKey(p apitypes.Provider, model string, keyed map[string]bool) string {
	if m, _ := t[p].model(model); m.Via != "" && !keyed[m.Via] {
		return m.Via
	}
	return ""
}

// ClaudeAuths are the Claude credential modes the stored keys and a login on the home volume allow, in the order a
// session defaults to them: the subscription token first, else the first usable.
func ClaudeAuths(keys []apitypes.ApiKey, login bool) []apitypes.ClaudeAuth {
	stored := func(kind apitypes.ApiKeyKind) bool {
		return slices.ContainsFunc(keys, func(k apitypes.ApiKey) bool { return k.Kind == kind })
	}
	var out []apitypes.ClaudeAuth
	if stored(apitypes.ApiKeyKindClaudeToken) {
		out = append(out, apitypes.ClaudeAuthSubscriptionToken)
	}
	if stored(apitypes.ApiKeyKindAnthropic) {
		out = append(out, apitypes.ClaudeAuthAPIKey)
	}
	if login {
		out = append(out, apitypes.ClaudeAuthSubscriptionLogin)
	}
	return out
}

// DefaultClaudeAuth is the credential mode a session that names none runs on: the first ClaudeAuths gives (a new
// session's and the composer's default), false where the stored keys and the login give none.
func DefaultClaudeAuth(keys []apitypes.ApiKey, login bool) (apitypes.ClaudeAuth, bool) {
	modes := ClaudeAuths(keys, login)
	if len(modes) == 0 {
		return "", false
	}
	return modes[0], true
}

// ListAgents implements httpapi.Sessions.
func (a *API) ListAgents(w http.ResponseWriter, r *http.Request) {
	out, err := a.Service.providers().catalog(r.Context(), a.Keys, a.ClaudeSignedIn)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}
