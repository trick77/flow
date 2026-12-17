package adapterkit

import (
	"encoding/json"
	"strings"

	"github.com/trick77/flow/internal/event"
)

// HandbackTool is the tool a Claude subagent reports through; its call's envelope names the run (parentTool). The
// run's own tool.finished then only points at it: a reader of a report takes this call's message, and the output only
// of a run that handed back nothing (an older agent).
const HandbackTool = "SubagentHandback"

// HandbackMessage is the report a handback call carries, "" for none. An input the writer cut is its JSON's first part
// as a string: the message as far as it goes.
func HandbackMessage(p *event.ToolStarted) string {
	var in struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(p.Input, &in); err == nil && in.Message != "" {
		return strings.TrimSpace(in.Message)
	}
	if !p.InputTruncated {
		return ""
	}
	var cut string
	if err := json.Unmarshal(p.Input, &cut); err != nil {
		return ""
	}
	// `{"message":"…` without its end: closed, it reads as JSON again, unless the cut stands inside an escape.
	for _, end := range []int{0, 1, 2, 3, 4, 5} {
		if end > len(cut) {
			break
		}
		if err := json.Unmarshal([]byte(cut[:len(cut)-end]+`"}`), &in); err == nil && in.Message != "" {
			return strings.TrimSpace(in.Message)
		}
	}
	return strings.TrimSpace(cut)
}
