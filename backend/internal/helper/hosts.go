package helper

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/trick77/toolkit/llmwire"

	"github.com/trick77/flow/internal/metering"
)

// TaskHosts is the metering task name of describing a batch of egress hostnames.
const TaskHosts = "egress_hosts"

// HostsPerCall is the most hostnames one DescribeHosts call sends; the egress area batches by it.
const HostsPerCall = 20

const (
	// hostsAnswerTokens fits HostsPerCall short notes plus their keys in one JSON object; llmwire adds the model's
	// reasoning allowance on top (titleAnswerTokens).
	hostsAnswerTokens = 1024
	// hostNoteRunes caps a note: the prompt asks for at most 8 words, a model that rambles is cut, not refused.
	hostNoteRunes = 80
)

const hostsPrompt = `The user lists hostnames (some are patterns like *.example.com) that a development sandbox connects to. Reply with ONLY a JSON object mapping every listed hostname, spelled exactly as given, to a description of at most 8 words of which service, product or software uses it (e.g. "npm package registry", "GitHub release downloads"). When you do not know the hostname for certain, map it to an empty string. Never guess from the name alone. No sentence, no trailing period, no markdown.`

// DescribeHosts asks the model what runs over each of hosts, at most the first HostsPerCall of them. The map holds
// only hosts the model answered, keyed by the asked spelling: a present empty string is the model's "unknown" (for
// good), an absent host is one it left out (ask again later). ok false: the call failed or the answer is no JSON
// object, cut by the output cap included. Empty hosts: nil, true without a call. Every call is metered but one whose
// ctx ended (shutdown, record).
func (s *Service) DescribeHosts(ctx context.Context, hosts []string) (map[string]string, bool) {
	if len(hosts) == 0 {
		return nil, true
	}
	if len(hosts) > HostsPerCall {
		hosts = hosts[:HostsPerCall]
	}
	n := hostsAnswerTokens
	answer, row, err := s.call(ctx, TaskHosts, "", "", llmwire.ChatRequest{
		Messages: []llmwire.Message{llmwire.System(hostsPrompt),
			llmwire.User("Hostnames:\n" + strings.Join(hosts, "\n") + "\n\nJSON:")},
		Reasoning:       llmwire.ReasoningMinimal(),
		MaxAnswerTokens: &n,
	})
	var notes map[string]string
	ok := false
	if err == nil {
		if answer.finish != finishLength {
			notes, ok = hostsReply(answer.text, hosts)
		}
		if !ok {
			row.Outcome, row.ErrorClass = metering.HelperError, "unusable_answer"
		}
	}
	s.record(ctx, row)
	if !ok {
		s.logger().Debug("helper hosts not used", "hosts", len(hosts), "class", row.ErrorClass)
		return nil, false
	}
	return notes, true
}

// hostsReply reads the model's JSON object, a code fence or prose around it tolerated. Keys match the asked hosts
// case- and space-insensitively (models echo names their own way); unasked keys and non-string values are dropped.
func hostsReply(reply string, hosts []string) (map[string]string, bool) {
	raw, found := llmwire.JSONObject(reply)
	if !found {
		return nil, false
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		return nil, false
	}
	asked := make(map[string]string, len(hosts))
	for _, h := range hosts {
		asked[strings.ToLower(strings.TrimSpace(h))] = h
	}
	notes := make(map[string]string)
	for k, v := range decoded {
		host, isAsked := asked[strings.ToLower(strings.TrimSpace(k))]
		text, isString := v.(string)
		if !isAsked || !isString {
			continue
		}
		notes[host] = cleanHostNote(text)
	}
	return notes, true
}

// cleanHostNote makes a model's note one short line; a note that only says the model does not know is empty, the
// same as the empty string the prompt asks for.
func cleanHostNote(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.TrimSuffix(s, ".")
	for _, q := range []string{`"`, "'", "`"} {
		if len(s) >= 2 && strings.HasPrefix(s, q) && strings.HasSuffix(s, q) {
			s = strings.TrimSpace(s[1 : len(s)-1])
			s = strings.TrimSuffix(s, ".")
			break
		}
	}
	switch strings.ToLower(s) {
	case "unknown", "n/a", "none", "null", "-", "?":
		return ""
	}
	return strings.TrimSpace(firstRunes(s, hostNoteRunes))
}
