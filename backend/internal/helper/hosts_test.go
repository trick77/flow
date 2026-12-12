package helper

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/metering"
)

func TestDescribeHosts_answered(t *testing.T) {
	chat := &fakeChat{content: "```json\n{\"registry.npmjs.org\": \"npm package registry.\", \"x.example.com\": \"\"}\n```"}
	m := &fakeMeter{}
	hosts := []string{"registry.npmjs.org", "x.example.com", "*.cdn.example.net"}
	notes, ok := service(chat, m).DescribeHosts(t.Context(), hosts)
	want := map[string]string{"registry.npmjs.org": "npm package registry", "x.example.com": ""}
	if !ok || !maps.Equal(notes, want) {
		t.Fatalf("notes %q, %v; want %q", notes, ok, want)
	}
	row := m.only(t)
	if row.Task != TaskHosts || row.SessionID != nil || row.ProjectID != "" || row.Outcome != metering.HelperOK {
		t.Errorf("row %+v", row)
	}
	req := chat.reqs[0]
	if len(req.Messages) != 2 {
		t.Fatalf("request %+v", req)
	}
	for _, h := range hosts {
		if !strings.Contains(req.Messages[1].Text, h+"\n") {
			t.Errorf("user message %q lacks %s", req.Messages[1].Text, h)
		}
	}
}

func TestDescribeHosts_keys(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string
		want   map[string]string
	}{
		"other case":  {`{" Registry.NPMJS.org ": "npm package registry"}`, map[string]string{"registry.npmjs.org": "npm package registry"}},
		"unasked key": {`{"registry.npmjs.org": "npm", "evil.example": "x"}`, map[string]string{"registry.npmjs.org": "npm"}},
		"number":      {`{"registry.npmjs.org": 42}`, map[string]string{}},
		"object":      {`{"registry.npmjs.org": {"a": "b"}}`, map[string]string{}},
		"array":       {`{"registry.npmjs.org": ["npm"]}`, map[string]string{}},
		"bool":        {`{"registry.npmjs.org": false}`, map[string]string{}},
		"null":        {`{"registry.npmjs.org": null}`, map[string]string{"registry.npmjs.org": ""}},
		"empty":       {`{"registry.npmjs.org": ""}`, map[string]string{"registry.npmjs.org": ""}},
	} {
		t.Run(name, func(t *testing.T) {
			notes, ok := service(&fakeChat{content: tc.answer}, &fakeMeter{}).
				DescribeHosts(t.Context(), []string{"registry.npmjs.org"})
			if !ok || !maps.Equal(notes, tc.want) {
				t.Errorf("notes %q, %v; want %q", notes, ok, tc.want)
			}
		})
	}
}

func TestCleanHostNote(t *testing.T) {
	for in, want := range map[string]string{
		"GitHub release\n  downloads.":  "GitHub release downloads",
		`"npm package registry"`:        "npm package registry",
		"`Go module proxy`":             "Go module proxy",
		"Unknown":                       "",
		" n/A ":                         "",
		"?":                             "",
		strings.Repeat("ü", 90) + ".":   strings.Repeat("ü", 80),
		strings.Repeat("a ", 50) + "\n": strings.TrimSpace(strings.Repeat("a ", 40)),
	} {
		if got := cleanHostNote(in); got != want {
			t.Errorf("cleanHostNote(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestDescribeHosts_unusable(t *testing.T) {
	for name, tc := range map[string]struct {
		chat  *fakeChat
		class string
	}{
		"error":    {&fakeChat{err: errors.New("dial: refused")}, "error"},
		"not json": {&fakeChat{content: "npm package registry"}, "unusable_answer"},
		"cut":      {&fakeChat{content: `{"registry.npmjs.org": "npm"}`, finish: finishLength}, "unusable_answer"},
	} {
		t.Run(name, func(t *testing.T) {
			m := &fakeMeter{}
			if notes, ok := service(tc.chat, m).DescribeHosts(t.Context(), []string{"registry.npmjs.org"}); ok ||
				notes != nil {
				t.Fatalf("notes %q, %v", notes, ok)
			}
			if row := m.only(t); row.Outcome != metering.HelperError || row.ErrorClass != tc.class {
				t.Errorf("row %+v, want class %s", row, tc.class)
			}
		})
	}
}

func TestDescribeHosts_empty(t *testing.T) {
	chat, m := &fakeChat{content: "{}"}, &fakeMeter{}
	if notes, ok := service(chat, m).DescribeHosts(t.Context(), nil); !ok || notes != nil {
		t.Fatalf("notes %q, %v", notes, ok)
	}
	if len(chat.reqs) != 0 || len(m.rows) != 0 {
		t.Errorf("requests %d, rows %d; want none", len(chat.reqs), len(m.rows))
	}
}

// A host longer than HostMaxLen is not sent, nor answered; one of exactly HostMaxLen is. Only long hosts: no call.
func TestDescribeHosts_longHost(t *testing.T) {
	long := strings.Repeat("a", HostMaxLen-len(".example")+1) + ".example"
	fits := long[1:]
	chat := &fakeChat{content: fmt.Sprintf(`{%q: "bucket", %q: "fits"}`, long, fits)}
	notes, ok := service(chat, &fakeMeter{}).DescribeHosts(t.Context(), []string{long, fits})
	if want := map[string]string{fits: "fits"}; !ok || !maps.Equal(notes, want) {
		t.Errorf("notes %q, %v; want %q", notes, ok, want)
	}
	if text := chat.reqs[0].Messages[1].Text; strings.Contains(text, long) || !strings.Contains(text, fits+"\n") {
		t.Errorf("user message %q", text)
	}
	if notes, ok := service(chat, &fakeMeter{}).DescribeHosts(t.Context(), []string{long}); !ok || notes != nil ||
		len(chat.reqs) != 1 {
		t.Errorf("only a long host: notes %q, %v, %d requests", notes, ok, len(chat.reqs))
	}
}

func TestDescribeHosts_batchCap(t *testing.T) {
	var hosts []string
	for i := range 25 {
		hosts = append(hosts, fmt.Sprintf("h%02d.example.com", i))
	}
	chat := &fakeChat{content: `{"h24.example.com": "late"}`}
	notes, ok := service(chat, &fakeMeter{}).DescribeHosts(t.Context(), hosts)
	if !ok || len(notes) != 0 {
		t.Errorf("notes %q, %v; an unsent host answered", notes, ok)
	}
	text := chat.reqs[0].Messages[1].Text
	for i, h := range hosts {
		if strings.Contains(text, h) != (i < HostsPerCall) {
			t.Errorf("host %s sent %v", h, i < HostsPerCall)
		}
	}
}
