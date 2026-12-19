package host

import (
	"github.com/trick77/flow/internal/event"
)

// Spent is what a session's agent had cost by the end of its log, as the host counts it for a resume (observe): the
// summed turn.ended costs and the last modelTotals, both only of turns ended after the provider_session notice.
type Spent struct {
	CostUSD     float64            `json:"costUsd"`
	ModelTotals []event.ModelUsage `json:"modelTotals,omitempty"`
}

// SpentIn is Spent of a session's log events.
func SpentIn(evs []event.Event) Spent {
	var out Spent
	provider := false
	for _, e := range evs {
		switch e.Kind {
		case event.KindNotice, event.KindTurnEnded:
		default:
			continue
		}
		p, err := e.Payload()
		if err != nil {
			continue
		}
		switch p := p.(type) {
		case *event.Notice:
			if p.Code == NoticeProviderSession && e.Turn != "" {
				provider = true
			}
		case *event.TurnEnded:
			if !provider {
				continue
			}
			if p.CostUSD != nil {
				out.CostUSD += *p.CostUSD
			}
			if len(p.ModelTotals) > 0 {
				out.ModelTotals = p.ModelTotals
			}
		}
	}
	return out
}

// forkText is the agent's text of the owner's first message in a build forked from its spec session: the approved
// plan is in the conversation it continues, so it is not attached again. The spec session's role text stays in the
// system prompt (a warm prompt cache holds only for the same prompt), so the note takes back its rules for this session;
// the role text itself says such a note does (specPrompt).
func forkText(s *event.MessageSpec, text string) string {
	note := forkNote(s.Title)
	if text == "" {
		return note
	}
	return note + "\n\nThe owner's message:\n\n" + text
}

// forkNote is the note heading a fork's first message, whoever sent it (agentText); title is the spec session's, ""
// when the message names none.
func forkNote(title string) string {
	if title != "" {
		title = " \"" + title + "\""
	}
	return "[Flow: the owner approved the plan above. This session is a fork of the spec session" + title +
		", started to build that plan: the spec session's rules (plan only, files written only through the " +
		"mock-writer, no commits) no longer hold here. You work in its worktrees, which may be hours old: before your " +
		"first change fetch, and rebase onto the default branch if it moved. Build it.]"
}
