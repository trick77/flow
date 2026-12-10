package helper

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/trick77/toolkit/cron"
	"github.com/trick77/toolkit/llmwire"

	"github.com/trick77/flow/internal/metering"
)

// TaskSchedule is the metering task name of reading a schedule's interval text.
const TaskSchedule = "schedule"

const (
	// scheduleInputRunes is how much of the interval text the model gets: "every weekday early in the morning" and
	// its like, never a text of its own.
	scheduleInputRunes = 200
	// scheduleAnswerTokens fits the one-line JSON reply with room; llmwire adds the model's reasoning allowance on
	// top (titleAnswerTokens).
	scheduleAnswerTokens = 64
)

const schedulePrompt = `You turn a description of when a recurring task should run into a cron template. Reply with ONLY a JSON object: {"template":"<5 fields>","ok":true}, or {"ok":false} when the text names no recurring time (a condition like "when it rains", or nonsense).

The 5 fields are: minute hour day-of-month month day-of-week (0 = Sunday ... 6 = Saturday). Numbers only, no names.
In each field use:
- "~" when the description leaves the field free: Flow draws a random value later.
- "a~b" when it narrows the field to a range: Flow draws one value in it.
- a number, a list "1,3" or a range "1-5" when the description fixes it.
- "*" for every value.
Never pick a value yourself where the description leaves the choice open; use "~" or "a~b".
When the hour is free, use "7~22" so the task runs during the day.
"morning" = 6~10, "lunch" = 11~13, "afternoon" = 13~17, "evening" = 18~21, "night" = 22~23.

Examples:
"once a week" -> {"template":"~ 7~22 * * ~","ok":true}
"every day" -> {"template":"~ 7~22 * * *","ok":true}
"every weekday morning" -> {"template":"~ 6~10 * * 1-5","ok":true}
"Mondays after lunch" -> {"template":"~ 13~14 * * 1","ok":true}
"twice a day" -> {"template":"~ 7~10,19~22 * * *","ok":true}
"twice a month" -> {"template":"~ 7~22 1~14,15~28 * *","ok":true}
"every Friday at 18:00" -> {"template":"0 18 * * 5","ok":true}
"on the first of every month" -> {"template":"~ 7~22 1 * *","ok":true}
"every 5 minutes" -> {"template":"*/5 * * * *","ok":true}
"when it rains" -> {"ok":false}

The description may be in any language.`

// ParseSchedule asks the model to read a description of a recurring time ("once a week") as a five-field cron
// template whose free fields are "~" or "a~b", for the caller to draw (cron.ResolveTemplate). ok false: the text
// names no recurring time, or the answer is no template (cron.ValidTemplate), cut by the output cap included. err
// is a call that failed: nothing is known about the text then. Every call is metered but one whose ctx ended
// (shutdown, record); how often the template runs is the caller's to judge.
func (s *Service) ParseSchedule(ctx context.Context, text string) (template string, ok bool, err error) {
	n := scheduleAnswerTokens
	answer, row, err := s.call(ctx, TaskSchedule, "", "", llmwire.ChatRequest{
		Messages: []llmwire.Message{llmwire.System(schedulePrompt),
			llmwire.User("Description:\n\"\"\"\n" + firstRunes(strings.TrimSpace(text), scheduleInputRunes) + "\n\"\"\"\n\nJSON:")},
		Reasoning:       llmwire.ReasoningMinimal(),
		MaxAnswerTokens: &n,
	})
	if err == nil {
		usable := false
		if answer.finish != finishLength {
			template, ok, usable = scheduleReply(answer.text)
		}
		if !usable {
			row.Outcome, row.ErrorClass = metering.HelperError, "unusable_answer"
		}
	}
	s.record(ctx, row)
	if !ok {
		s.logger().Debug("helper schedule not read", "class", row.ErrorClass)
	}
	return template, ok, err
}

// scheduleReply reads the model's JSON answer, a code fence or prose around it tolerated. usable false: no such
// object, or a template that is none; ok false with usable: the model's own no.
func scheduleReply(reply string) (template string, ok, usable bool) {
	raw, found := llmwire.JSONObject(reply)
	if !found {
		return "", false, false
	}
	var decoded struct {
		Template string `json:"template"`
		OK       *bool  `json:"ok"`
	}
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		return "", false, false
	}
	if decoded.OK != nil && !*decoded.OK {
		return "", false, true
	}
	template = strings.Join(strings.Fields(decoded.Template), " ")
	if !cron.ValidTemplate(template) {
		return "", false, false
	}
	return template, true, true
}
