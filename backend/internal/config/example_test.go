package config

import (
	"bufio"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// exampleFile is the owner's template for a production .env (docs/deploy.md).
const exampleFile = "../../../deploy/flow.env.example"

// notLoaded are settings the example lists that Load does not read: cmd/flow reads the log level itself.
var notLoaded = []string{"BACKEND_LOG_LEVEL"}

// notDefaults are commented lines that show how to turn a feature on, not a default: the helper model, the
// decision model and the embedding model.
var notDefaults = []string{"BACKEND_HELPER_MODEL", "BACKEND_DECISION_MODEL", "BACKEND_EMBEDDING_MODEL"}

// modelsOn turns both models on, so Load has llmwire read the provider keys the example lists too.
var modelsOn = map[string]string{"BACKEND_HELPER_MODEL": "glm-5.3-flash", "LLMWIRE_ZAI_API_KEY": "fixture-key",
	"BACKEND_DECISION_MODEL": "gpt-6-luna", "LLMWIRE_OPENAI_API_KEY": "fixture-key"}

// A setting line: NAME=value, commented or not, or a comment "# NAME: value" for one compose.yaml sets. Flow's
// BACKEND_ names, and llmwire's own LLMWIRE_ ones the two models need: listed lines must be read either way, but
// only BACKEND_ ones must all be listed (llmwire reads more of its own, a gateway's, that are not Flow's to list).
var exampleLine = regexp.MustCompile(`^(#\s*)?((?:BACKEND|LLMWIRE)_[A-Z0-9_]+)(=|: )(.*)$`)

type exampleSetting struct {
	name, value string
	// commented "NAME=value" lines show the default; uncommented ones are placeholders the owner fills in, "NAME:"
	// ones what compose.yaml sets.
	commented, composeSet bool
}

func readExample(t *testing.T) []exampleSetting {
	t.Helper()
	f, err := os.Open(exampleFile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []exampleSetting
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if m := exampleLine.FindStringSubmatch(sc.Text()); m != nil {
			out = append(out, exampleSetting{name: m[2], value: m[4], commented: m[1] != "", composeSet: m[3] != "="})
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// The example lists every setting Load reads, and nothing it does not: a new setting, or a renamed one, must reach
// the owner's template.
func TestExample_listsEverySetting(t *testing.T) {
	read := map[string]bool{}
	for _, vars := range []map[string]string{oidcVars(nil), oidcVars(modelsOn)} {
		if _, err := Load(func(name string) string { read[name] = true; return vars[name] }); err != nil {
			t.Fatal(err)
		}
	}
	listed := map[string]bool{}
	for _, s := range readExample(t) {
		if listed[s.name] {
			t.Errorf("%s: listed twice", s.name)
		}
		listed[s.name] = true
		if !read[s.name] && !slices.Contains(notLoaded, s.name) {
			t.Errorf("%s: listed in %s, but Load does not read it", s.name, exampleFile)
		}
	}
	for name := range read {
		if strings.HasPrefix(name, "BACKEND_") && !listed[name] {
			t.Errorf("%s: Load reads it, %s does not list it", name, exampleFile)
		}
	}
}

// A commented line shows the default: setting it to that value changes nothing.
func TestExample_defaultsAreLoadsDefaults(t *testing.T) {
	want, err := Load(lookup(oidcVars(nil)))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range readExample(t) {
		if !s.commented || s.composeSet || slices.Contains(notLoaded, s.name) || slices.Contains(notDefaults, s.name) {
			continue
		}
		got, err := Load(lookup(oidcVars(map[string]string{s.name: s.value})))
		if err != nil {
			t.Errorf("%s=%s: %v", s.name, s.value, err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s=%s is not the default", s.name, s.value)
		}
	}
}
