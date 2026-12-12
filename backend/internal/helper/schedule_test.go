package helper

import (
	"errors"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/metering"
)

func TestParseSchedule_readAndMetered(t *testing.T) {
	chat, m := &fakeChat{content: "```json\n{\"template\": \"~  7~22 * * ~\", \"ok\": true}\n```"}, &fakeMeter{}
	template, ok, err := service(chat, m).ParseSchedule(t.Context(), "  once a week "+strings.Repeat("ä", 300))
	if err != nil || !ok || template != "~ 7~22 * * ~" {
		t.Fatalf("template %q, %v, %v", template, ok, err)
	}
	if row := m.only(t); row.Task != TaskSchedule || row.SessionID != nil || row.Outcome != metering.HelperOK {
		t.Errorf("row %+v", row)
	}
	// Only the head of the text leaves the server, framed as a description.
	want := "Description:\n\"\"\"\n" + firstRunes("once a week "+strings.Repeat("ä", 300), scheduleInputRunes) + "\n\"\"\"\n\nJSON:"
	if req := chat.reqs[0]; len(req.Messages) != 2 || req.Messages[0].Text != schedulePrompt || req.Messages[1].Text != want {
		t.Errorf("request %+v", req)
	}
}

func TestParseSchedule_answers(t *testing.T) {
	refused := errors.New("dial: refused")
	for name, tc := range map[string]struct {
		chat     *fakeChat
		template string
		ok       bool
		class    string // "": the row says ok
		err      error
	}{
		"prose around it": {chat: &fakeChat{content: `Here: {"template":"*/5 * * * *","ok":true}.`},
			template: "*/5 * * * *", ok: true},
		"the model's no": {chat: &fakeChat{content: `{"ok":false}`}},
		"no object":      {chat: &fakeChat{content: "~ 7~22 * * ~"}, class: "unusable_answer"},
		"four fields":    {chat: &fakeChat{content: `{"template":"0 9 * *","ok":true}`}, class: "unusable_answer"},
		"error":          {chat: &fakeChat{err: refused}, class: "error", err: refused},
	} {
		t.Run(name, func(t *testing.T) {
			m := &fakeMeter{}
			template, ok, err := service(tc.chat, m).ParseSchedule(t.Context(), "every now and then")
			if !errors.Is(err, tc.err) || ok != tc.ok || template != tc.template {
				t.Fatalf("template %q, %v, %v; want %q, %v", template, ok, err, tc.template, tc.ok)
			}
			wantOutcome := metering.HelperOK
			if tc.class != "" {
				wantOutcome = metering.HelperError
			}
			if row := m.only(t); row.Outcome != wantOutcome || row.ErrorClass != tc.class {
				t.Errorf("row %+v, want %s %q", row, wantOutcome, tc.class)
			}
		})
	}
}
