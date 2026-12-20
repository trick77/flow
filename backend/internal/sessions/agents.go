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

// SubagentModels names the model an orchestrator's subagent of a type runs on, in a turn on sessionModel: its
// composition's role in its own process, else what the host's policy gives a type Flow did not define. nil for a
// standard session, whose subagents' models Flow does not choose.
func (s *Service) SubagentModels(se Session) func(agentType, sessionModel string) string {
	c, ok := s.providers().rowComposition(se)
	if !ok {
		return nil
	}
	return func(agentType, sessionModel string) string {
		for _, r := range c.Subagents {
			if !r.Session && r.Model != "" && r.Name == agentType {
				return r.Model
			}
		}
		if agentType == apitypes.InheritingSubagent {
			return sessionModel
		}
		return apitypes.ModelOpus
	}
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

// specReviewers are the models that read the plan of a spec session, each in a review session of its own, all at
// once: every OpenCode model whose key is stored, in table order (review sessions are OpenCode sessions). A spec session
// runs on Claude, so the spec is never read by the model that wrote it. ok false when none can run.
func (t providerTable) specReviewers(keyed map[string]bool) (rs []apitypes.ModelInfo, ok bool) {
	for _, m := range t[apitypes.ProviderOpencode].Models {
		if t.missingKey(apitypes.ProviderOpencode, m.ID, keyed) == "" {
			rs = append(rs, m)
		}
	}
	return rs, len(rs) > 0
}

// planReviewers are what the review sessions an orchestrator starts run on, one session per role: the models of
// specReviewers, the same for every composition (orchestrated's Claude subagent plan-reviewer is no session and stays
// its own). No effort ("") is the model's default. ok false when none can run.
func (t providerTable) planReviewers(keyed map[string]bool) (rs []apitypes.CompositionRole, ok bool) {
	ms, ok := t.specReviewers(keyed)
	for _, m := range ms {
		rs = append(rs, apitypes.CompositionRole{Name: planReviewerName, Provider: apitypes.ProviderOpencode,
			Session: true, Model: m.ID})
	}
	return rs, ok
}

// reviewerRole reports whether the role is a review session whose model the stored keys decide (planReviewers): a
// session role that names no model.
func reviewerRole(r apitypes.CompositionRole) bool { return r.Session && r.Model == "" }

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
// model is listed and can run, the key of every role's model that runs as a session is stored, and, for a reviewer role
// the keys decide (reviewerRole), a reviewer can run. A model offers spec when its entry writes specs and a
// specReviewers model can run.
func (t providerTable) catalog(ctx context.Context, keys Keys, signedIn func(context.Context) bool) (
	apitypes.AgentCatalog, error) {
	list, keyed, err := storedKeys(ctx, keys)
	if err != nil {
		return apitypes.AgentCatalog{}, err
	}
	out := apitypes.AgentCatalog{Modes: catalogModes}
	available := map[apitypes.Provider]bool{}
	reviewers, reviewed := t.specReviewers(keyed)
	var labels []string
	for _, r := range reviewers {
		labels = append(labels, r.Label)
	}
	// A served role always names its model: with no reviewer that can run, the plan reviewer is listed on every OpenCode
	// model (the composition is unavailable then).
	shown, _ := t.planReviewers(keyed)
	if !reviewed {
		for _, m := range t[apitypes.ProviderOpencode].Models {
			shown = append(shown, apitypes.CompositionRole{Name: planReviewerName, Provider: apitypes.ProviderOpencode,
				Session: true, Model: m.ID})
		}
	}
	for _, p := range apitypes.ProviderValues {
		spec, ok := t[p]
		if !ok {
			continue
		}
		info := apitypes.ProviderInfo{Provider: p, Models: slices.Clone(spec.Models), DefaultModel: t.keyedDefault(p, keyed),
			Capabilities: spec.Capabilities}
		if info.Models == nil {
			info.Models = []apitypes.ModelInfo{} // required by the contract: never null
		}
		// A clone: the table is never written. The entry's Spec says the model writes specs; offered only while a
		// reviewer can run.
		for i := range info.Models {
			m := &info.Models[i]
			m.Spec = m.Spec && reviewed
			if m.Spec {
				m.SpecReviewers = slices.Clone(labels)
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
				}) && (reviewed || !slices.ContainsFunc(c.Subagents, reviewerRole))
			// A new slice: the table's is shared. A reviewer role comes once per model it runs on.
			roles := make([]apitypes.CompositionRole, 0, len(c.Subagents)+len(shown))
			for _, r := range c.Subagents {
				if reviewerRole(r) {
					roles = append(roles, shown...)
					continue
				}
				roles = append(roles, r)
			}
			c.Subagents = roles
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

// DefaultClaudeAuth is the credential mode a Flow chat, which names none, runs on: the first ClaudeAuths gives (also
// the composer's default), false where the stored keys and the login give none. A session created with none runs on
// subscription_token whatever is stored (createFor).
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
