package turnfacts

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
)

const riskShip = `go: { dir: backend, floor: 80 }
ui: { floor: 70 }
steps:
  - { name: vet, run: go vet ./... }
  - { name: docs, run: go test ./docs }
allow:
  - { rule: makefile, path: Makefile, why: x }
`

func TestRisk(t *testing.T) {
	const (
		goMod   = "module m\n\ngo 1.26\n\nrequire a.io/x v1.0.0\n\nrequire (\n\tb.io/y v1.0.0 // indirect\n)\n"
		pkg     = `{"dependencies": {"react": "19.0.0"}, "devDependencies": {"vite": "7.0.0"}}`
		goTests = "package a\n\nfunc TestMain(m *testing.M) {}\n\nfunc TestA(t *testing.T) {\n}\n\nfunc TestB(t *testing.T) {\n}\n"
		uiTests = "it(\"one\", () => {});\n  test.each([1])(\"two\", () => {});\n"
	)
	base := map[string]string{"ship.yaml": riskShip, "go.mod": goMod, "ui/package.json": pkg, "a_test.go": goTests,
		"ui/b.test.tsx": uiTests, "AGENTS.md": "x\n"}
	ship := func(kind event.CourseRiskKind, name string) event.CourseRiskItem {
		return event.CourseRiskItem{Kind: kind, Where: "ship.yaml", Name: name}
	}
	floor := func(name, from, to string) event.CourseRiskItem {
		it := ship(event.CourseRiskKindFloorLowered, name)
		it.From, it.To = from, to
		return it
	}
	dep := func(where, name, version string) event.CourseRiskItem {
		return event.CourseRiskItem{Kind: event.CourseRiskKindDependencyAdded, Where: where, Name: name, To: version}
	}
	var many []event.CourseRiskItem // what is told of the 25 dependencies in manyJSON
	manyJSON := ""
	for i := range 25 {
		name := fmt.Sprintf("d%02d", i)
		manyJSON += fmt.Sprintf("%q: \"1.0.0\", ", name)
		if i < 20 {
			many = append(many, dep("ui/package.json", name, "1.0.0"))
		}
	}
	many[19].More = 5
	const (
		none, look, serious = event.CourseRiskLevelNone, event.CourseRiskLevelLook, event.CourseRiskLevelSerious
		changed             = event.CourseRiskKindChecksChanged
	)
	for name, c := range map[string]struct {
		was   map[string]string // what the fork point holds in base's place
		files map[string]string // what the branch writes; "" removes the file
		level event.CourseRiskLevel
		items []event.CourseRiskItem
	}{
		"floors lowered, one to an explicit 0, one from the default": {
			files: map[string]string{"ship.yaml": "patch: 60\n" + replace(t, riskShip, "floor: 80", "floor: 0")},
			level: serious, items: []event.CourseRiskItem{floor("go.floor", "80", "0"), floor("patch", "75", "60")}},
		"step removed": {
			files: map[string]string{"ship.yaml": replace(t, riskShip, "  - { name: vet, run: go vet ./... }\n", "")},
			level: serious, items: []event.CourseRiskItem{ship(event.CourseRiskKindStepRemoved, "vet")}},
		"race and lint off": {
			files: map[string]string{"ship.yaml": replace(t, replace(t, riskShip, "floor: 80", "floor: 80, race: false"),
				"floor: 70", `floor: 70, lint: ""`)},
			level: serious, items: []event.CourseRiskItem{ship(event.CourseRiskKindCheckOff, "go.race"),
				ship(event.CourseRiskKindCheckOff, "ui.lint")}},
		"waiver added": {
			files: map[string]string{"ship.yaml": riskShip + "  - { rule: makefile, path: ./sub/Makefile, why: y }\n"},
			level: serious, items: []event.CourseRiskItem{{Kind: event.CourseRiskKindWaiverAdded, Where: "ship.yaml",
				Name: "makefile", Files: []string{"sub/Makefile"}}}},
		"gate removed": {
			files: map[string]string{"ship.yaml": ""},
			level: serious, items: []event.CourseRiskItem{ship(event.CourseRiskKindGateRemoved, "")}},
		"checks changed": {
			files: map[string]string{"ship.yaml": replace(t, replace(t, riskShip, "go vet ./...", "true"), "floor: 80",
				"floor: 80, exclude: [x/]") + "postgres: \"17\"\n"},
			level: look, items: []event.CourseRiskItem{ship(changed, "go.exclude"), ship(changed, "postgres"), ship(changed, "vet")}},
		"the ui checks dropped": {
			files: map[string]string{"ship.yaml": replace(t, riskShip, "ui: { floor: 70 }\n", "")},
			level: serious, items: []event.CourseRiskItem{ship(event.CourseRiskKindCheckOff, "ui")}},
		"the ui checks added, below the default floor": {
			was:   map[string]string{"ship.yaml": replace(t, riskShip, "ui: { floor: 70 }\n", "")},
			files: map[string]string{"ship.yaml": replace(t, riskShip, "floor: 70", "floor: 60")},
			level: none, items: []event.CourseRiskItem{}},
		"step renamed": {
			files: map[string]string{"ship.yaml": replace(t, riskShip, "name: vet", "name: go vet")},
			level: none, items: []event.CourseRiskItem{}},
		"typed table test removed": {
			was:   map[string]string{"ui/b.test.tsx": uiTests + "it.each<[string, number]>([])(\"three\", () => {});\n"},
			files: map[string]string{"ui/b.test.tsx": uiTests},
			level: look, items: []event.CourseRiskItem{{Kind: event.CourseRiskKindTestsRemoved, Where: "ui/b.test.tsx",
				Removed: 1, Files: []string{"ui/b.test.tsx"}}}},
		"tests removed": {
			files: map[string]string{"a_test.go": "package a\n\nfunc TestC(t *testing.T) {\n}\n", "ui/b.test.tsx": ""},
			level: look, items: []event.CourseRiskItem{{Kind: event.CourseRiskKindTestsRemoved, Where: "a_test.go",
				Removed: 4, Added: 1, Files: []string{"a_test.go", "ui/b.test.tsx"}}}},
		"dependencies added, one in a new manifest": {
			files: map[string]string{
				"go.mod":                      replace(t, goMod, "\tb.io/y v1.0.0 // indirect\n", "\tb.io/y v1.0.0\n\tc.io/z v0.1.0\n"),
				"ui/package.json":             replace(t, pkg, `"vite"`, `"zod": "4.0.0", "vite"`),
				"sidecar/go.mod":              "module n\n\nrequire d.io/w v1.0.0\n",
				"node_modules/x/package.json": pkg},
			level: look, items: []event.CourseRiskItem{dep("go.mod", "c.io/z", "v0.1.0"),
				dep("sidecar/go.mod", "d.io/w", "v1.0.0"), dep("ui/package.json", "zod", "4.0.0")}},
		"next majors": {
			was: map[string]string{"go.mod": goMod + "require gopkg.in/w.v2 v2.0.0\n"},
			files: map[string]string{"go.mod": replace(t, goMod, "a.io/x v1.0.0", "a.io/x/v2 v2.0.0") +
				"require gopkg.in/w.v3 v3.0.0\n"},
			level: none, items: []event.CourseRiskItem{}},
		"manifest moved": {
			files: map[string]string{"ui/package.json": "", "web/package.json": pkg},
			level: none, items: []event.CourseRiskItem{}},
		"dependencies added as a replacement and as optional": {
			files: map[string]string{
				"go.mod":          goMod + "replace a.io/x => e.io/fork v1.0.1\n\nreplace b.io/y => ./y\n",
				"ui/package.json": replace(t, pkg, `"devDependencies"`, `"optionalDependencies": {"fsevents": "2.3.3"}, "devDependencies"`)},
			level: look, items: []event.CourseRiskItem{dep("go.mod", "e.io/fork", "v1.0.1"),
				dep("ui/package.json", "fsevents", "2.3.3")}},
		"npm source swapped, another one kept": {
			was: map[string]string{"ui/package.json": replace(t, pkg, `"vite"`, `"own": "file:../own", "vite"`)},
			files: map[string]string{"ui/package.json": replace(t, replace(t, pkg, `"vite"`, `"own": "file:../own", "vite"`),
				"19.0.0", "npm:evil@19.0.0")},
			level: look, items: []event.CourseRiskItem{dep("ui/package.json", "react", "npm:evil@19.0.0")}},
		"dependencies beyond the cap": {
			files: map[string]string{"ui/package.json": replace(t, pkg, `"vite"`, manyJSON+`"vite"`)},
			level: look, items: many},
		"ship.yaml broken, tests still counted": {
			files: map[string]string{"ship.yaml": "go: [", "a_test.go": replace(t, goTests, "func TestB(t *testing.T) {\n}\n", "")},
			level: look, items: []event.CourseRiskItem{{Kind: event.CourseRiskKindTestsRemoved, Where: "a_test.go", Removed: 1,
				Files: []string{"a_test.go"}}}},
		"nothing delicate": {
			files: map[string]string{
				"migrations/0002.sql":      "select 1;\n",
				"AGENTS.md":                "y\n",
				".github/workflows/x.yaml": "on: push\n",
				"ship.yaml": "# why\n" + replace(t, replace(t, riskShip, "floor: 70", "floor: 90"), "allow:",
					"  - { name: new, run: x }\nallow:"),
				"a_test.go":       replace(t, goTests, "func TestB(t *testing.T) {\n", "func TestB2(t *testing.T) {\n\tif x {\n\t\tt.Skip()\n\t}\n"),
				"go.mod":          replace(t, replace(t, goMod, "a.io/x v1.0.0", "a.io/x v1.1.0"), "\tb.io", "\tc.io/z v1.0.0 // indirect\n\tb.io"),
				"ui/package.json": replace(t, pkg, "19.0.0", "19.1.0")},
			level: none, items: []event.CourseRiskItem{}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := repo(t)
			for f, s := range base {
				write(t, dir, f, []byte(s))
			}
			for f, s := range c.was {
				write(t, dir, f, []byte(s))
			}
			commit(t, dir, "first")
			ref := baseAt(t, dir).Ref
			for f, s := range c.files {
				if s == "" {
					if err := os.Remove(filepath.Join(dir, f)); err != nil {
						t.Fatal(err)
					}
					continue
				}
				write(t, dir, f, []byte(s))
			}
			commit(t, dir, "second")
			got := risk(t, dir, ref)
			if got == nil || got.Level != c.level || !reflect.DeepEqual(got.Items, c.items) {
				t.Fatalf("risk %+v, want %s %+v", got, c.level, c.items)
			}
		})
	}
}

// The commit that switches the patch gate off is named, the first of several; the size is the range's, what the base
// gained since the fork point left out. A branch the base holds has no risk.
func TestRisk_range(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", []byte("a\nb\n"))
	commit(t, dir, "first")
	ref := baseAt(t, dir).Ref
	if got := risk(t, dir, ref); got != nil {
		t.Fatalf("at the fork point: %+v", got)
	}
	write(t, dir, "a.txt", []byte("a\nc\nd\n"))
	commit(t, dir, "work\n\nwhy [skip patch-coverage]")
	sha := head(t, dir)
	write(t, dir, "b.txt", []byte("b\n"))
	commit(t, dir, "more [skip patch-coverage]")
	git(t, dir, "checkout", "-q", "base")
	write(t, dir, "ship.yaml", []byte(riskShip))
	commit(t, dir, "base moved")
	git(t, dir, "checkout", "-q", "main")
	want := &event.CourseRisk{Level: event.CourseRiskLevelSerious, Files: 2, Added: 3, Removed: 1,
		Items: []event.CourseRiskItem{{Kind: event.CourseRiskKindPatchSkipped, Where: sha[:7], Name: "work"}}}
	if got := risk(t, dir, ref); !reflect.DeepEqual(got, want) {
		t.Fatalf("risk %+v, want %+v", got, want)
	}
}

// replace is s with old turned into new; a row whose old is not there would test nothing.
func replace(t *testing.T, s, old, new string) string {
	t.Helper()
	if !strings.Contains(s, old) {
		t.Fatalf("no %q in %q", old, s)
	}
	return strings.Replace(s, old, new, 1)
}

func risk(t *testing.T, dir, base string) *event.CourseRisk {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	r, err := Risk(ctx, dir, base)
	if err != nil {
		t.Fatalf("Risk: %v", err)
	}
	return r
}
