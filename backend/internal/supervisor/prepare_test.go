package supervisor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
)

// The token file ends root-only whatever mode it arrived with; the settings layer is exactly the documented one and
// readable by the agent, also inside a directory a minimal image ships 0700, and so are the OpenCode config and the
// admission plugin it names; the home volume's directories exist.
func TestPrepare_settingsAndToken(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	etc := filepath.Join(root, "etc", "flow")
	if err := os.MkdirAll(etc, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(etc, "flowd.json")
	if err := os.WriteFile(cfg, []byte(`{"token":"tok"}`), 0o644); err != nil { //nolint:gosec // the test's point
		t.Fatal(err)
	}
	logged := &lockedBuffer{}
	s := New(Options{Root: root, Log: slog.New(slog.NewTextHandler(logged, nil))})
	for range 2 { // idempotent
		if err := s.prepare(cfg); err != nil {
			t.Fatal(err)
		}
	}
	mode := func(p string) os.FileMode {
		t.Helper()
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Mode().Perm()
	}
	if m := mode(cfg); m != 0o600 {
		t.Errorf("token file %v, want 0600", m)
	}
	settings := root + layout.Settings
	if m := mode(settings); m != 0o644 {
		t.Errorf("settings %v, want 0644", m)
	}
	if m := mode(etc); m != 0o755 {
		t.Errorf("/etc/flow %v, want 0755", m)
	}
	if b, _ := os.ReadFile(settings); string(b) != claude.BaseSettings+"\n" { //nolint:gosec // test path
		t.Errorf("settings %q", b)
	}
	oc := root + "/etc/flow/opencode.json"
	if m := mode(oc); m != 0o644 {
		t.Errorf("opencode config %v, want 0644", m)
	}
	if b, _ := os.ReadFile(oc); string(b) != OpenCodeConfig { //nolint:gosec // test path
		t.Errorf("opencode config %q", b)
	}
	plugin := root + "/etc/flow/opencode-admit/server.js"
	if m := mode(plugin); m != 0o644 {
		t.Errorf("opencode plugin %v, want 0644", m)
	}
	for _, d := range layout.HomeDirs {
		if m := mode(root + d.Path); m != os.FileMode(d.Mode) {
			t.Errorf("%s: %v, want %v", d.Path, m, os.FileMode(d.Mode))
		}
	}
}

// writeDocs writes the set's top-level *.md into layout.FlowDocs, readable by the agent, and replaces the directory's
// content: a file an earlier version left there goes, and one missing (a write interrupted mid-way) is written again
// at the next start.
func TestPrepare_writesFlowDocs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	docs := fstest.MapFS{
		".gitkeep":        {},
		"architecture.md": {Data: []byte("# Architecture\n")},
		"events.md":       {Data: []byte("# Events\n")},
		"ideas/later.md":  {Data: []byte("# Later\n")},
	}
	stale := filepath.Join(root, layout.FlowDocs, "gone.md")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("an earlier version"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Root: root, Log: slog.New(slog.NewTextHandler(&lockedBuffer{}, nil))})
	if err := s.writeDocs(docs); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"architecture.md", "events.md"} {
		p := filepath.Join(root, layout.FlowDocs, name)
		fi, err := os.Stat(p)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if fi.Mode().Perm() != 0o644 {
			t.Errorf("%s: %v, want 0644", name, fi.Mode().Perm())
		}
		if b, _ := os.ReadFile(p); string(b) != string(docs[name].Data) { //nolint:gosec // test path
			t.Errorf("%s: %q, want %q", name, b, docs[name].Data)
		}
	}
	for _, name := range []string{".gitkeep", "ideas"} {
		if _, err := os.Lstat(filepath.Join(root, layout.FlowDocs, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was written, want only the top-level *.md: %v", name, err)
		}
	}
	if fi, err := os.Stat(root + layout.FlowDocs); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("docs directory %v, %v; want 0755", fi, err)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a stale file was kept: %v", err)
	}
	missing := filepath.Join(root, layout.FlowDocs, "architecture.md")
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	if err := s.writeDocs(docs); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(missing); err != nil {
		t.Errorf("a missing file was not written again: %v", err)
	}
}

// A flowd built without the docs leaves what an earlier one wrote and says so once.
func TestPrepare_keepsFlowDocsWithoutASet(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	earlier := filepath.Join(root, layout.FlowDocs, "architecture.md")
	if err := os.MkdirAll(filepath.Dir(earlier), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(earlier, []byte("an earlier version"), 0o644); err != nil {
		t.Fatal(err)
	}
	logged := &lockedBuffer{}
	s := New(Options{Root: root, Log: slog.New(slog.NewTextHandler(logged, nil))})
	if err := s.writeDocs(fstest.MapFS{".gitkeep": {}}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(earlier); err != nil || string(b) != "an earlier version" { //nolint:gosec // test path
		t.Errorf("the earlier docs are %q, %v; want them untouched", b, err)
	}
	if out := logged.String(); strings.Count(out, "level=WARN") != 1 || !strings.Contains(out, layout.FlowDocs) {
		t.Errorf("logged %q, want one warning naming %s", out, layout.FlowDocs)
	}
}

// A flowd start whose OpenCode config or plugin differs from the files there owes opencode serve a restart: the unit
// outlives flowd and reads both only at its start. An unchanged start owes none.
func TestPrepare_openCodeRestartOnChange(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	etc := filepath.Join(root, "etc", "flow")
	if err := os.MkdirAll(etc, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(etc, "flowd.json")
	if err := os.WriteFile(cfg, []byte(`{"token":"tok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(Options{Root: root, Log: slog.New(slog.NewTextHandler(&lockedBuffer{}, nil))})
	marker := root + layout.OpenCodeRestart
	prepare := func() bool {
		t.Helper()
		if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := s.prepare(cfg); err != nil {
			t.Fatal(err)
		}
		_, err := os.Lstat(marker)
		return err == nil
	}
	if !prepare() {
		t.Error("first start: no restart owed, want one (no config there)")
	}
	if prepare() {
		t.Error("unchanged start: restart owed, want none")
	}
	if err := os.WriteFile(root+openCodeConfigPath, []byte(`{"share": "disabled"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !prepare() {
		t.Error("changed config: no restart owed")
	}
	if err := os.WriteFile(root+openCodePluginDir+"/server.js", []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !prepare() {
		t.Error("changed plugin: no restart owed")
	}
	// A start that cannot note the restart leaves the files as they are: the next one finds the change and owes it.
	if err := os.WriteFile(root+openCodePluginDir+"/server.js", []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	cred := root + layout.Credentials
	if err := os.RemoveAll(cred); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cred, nil, 0o600); err != nil { // a file in the directory's place
		t.Fatal(err)
	}
	if err := s.prepare(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(cred); err != nil {
		t.Fatal(err)
	}
	if !prepare() {
		t.Error("changed plugin, its restart not noted by the start before: no restart owed")
	}
	if s.differs(openCodePluginDir+"/server.js", openCodePlugin) {
		t.Error("the plugin is still the old one")
	}
}

// The OpenCode config keeps share links and self-update off, loads the admission plugin, names the skills
// directories Claude Code reads (the config sync's and the image's, which wins), and prices the Xiaomi token plan at the API price in every
// region: a flat-fee plan still shows what the turn would cost on the API.
func TestOpenCodeConfig(t *testing.T) {
	want := `{"share":"disabled","autoupdate":false,"plugins":[{"package":"/etc/flow/opencode-admit",` +
		`"options":{"socket":"/run/flow/flowd.sock"}}],"skills":["/srv/flow-home/claude/skills",` +
		`"/etc/claude-code/.claude/skills"],"providers":{`
	if !strings.HasPrefix(OpenCodeConfig, want) {
		t.Fatalf("OpenCodeConfig %s, want prefix %s", OpenCodeConfig, want)
	}
	var c struct {
		Providers map[string]struct {
			Models map[string]struct {
				Cost struct {
					Input, Output float64
					Cache         struct{ Read float64 }
				}
			}
		}
		Permissions []map[string]string
	}
	if err := json.Unmarshal([]byte(OpenCodeConfig), &c); err != nil {
		t.Fatal(err)
	}
	deny := []map[string]string{{"action": "opencode_api", "resource": "*", "effect": "deny"}}
	if !reflect.DeepEqual(c.Permissions, deny) {
		t.Errorf("permissions %v, want %v", c.Permissions, deny)
	}
	for _, p := range []string{"xiaomi-token-plan-sgp", "xiaomi-token-plan-ams", "xiaomi-token-plan-cn"} {
		cost := c.Providers[p].Models["mimo-v2.6-pro"].Cost
		if cost.Input != 0.435 || cost.Output != 0.87 || cost.Cache.Read != 0.0036 {
			t.Errorf("%s/mimo-v2.6-pro cost %+v, want the API price 0.435/0.87/0.0036", p, cost)
		}
	}
}

// Something that is not a plain directory where a home directory belongs is left alone, never followed.
func TestHomeDirs_leaveForeignEntries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	target := filepath.Join(root, "elsewhere")
	if err := os.MkdirAll(filepath.Dir(root+layout.XDGData), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, root+layout.XDGData); err != nil {
		t.Fatal(err)
	}
	logged := &lockedBuffer{}
	s := New(Options{Root: root, Run: ExecRunner{}, Log: slog.New(slog.NewTextHandler(logged, nil))})
	if err := s.PutEnv(context.Background(), flowdproto.Env{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(root + layout.XDGData); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the symlink was replaced: %v", err)
	}
	if fi, _ := os.Stat(target); fi.Mode().Perm() != 0o700 {
		t.Errorf("the symlink's target was changed: %v", fi.Mode())
	}
	if _, err := os.Stat(root + layout.NPMCache); err != nil {
		t.Errorf("the other directories were not made: %v", err)
	}
	if !bytes.Contains([]byte(logged.String()), []byte("not a directory")) {
		t.Errorf("not logged: %s", logged)
	}
}

type entry struct {
	name, body, link string
	typ              byte
	mode             int64
}

func archive(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: e.mode, Linkname: e.link, Size: int64(len(e.body))}
		if e.typ != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			_, _ = tw.Write([]byte(e.body))
		}
	}
	_ = tw.Close()
	_ = zw.Close()
	return buf.Bytes()
}

// release makes a release directory with a flowd and the archive, and a supervisor running from it.
func release(t *testing.T, bundle []byte) (*Supervisor, string) {
	t.Helper()
	root := t.TempDir()
	dir := root + layout.Release("1.0-abc")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "flowd"), []byte("bin"), 0o755) //nolint:gosec // an executable
	if bundle != nil {
		_ = os.WriteFile(filepath.Join(dir, layout.SidecarArchive), bundle, 0o600)
	}
	return New(Options{Root: root, Exe: filepath.Join(dir, "flowd"), Log: slog.New(slog.DiscardHandler)}), dir
}

// The bundle Flow pushes is unpacked once into the release, beside flowd, and its archive removed; a bundle
// pushed into a release that has one never replaces it.
func TestUnpackSidecar(t *testing.T) {
	t.Parallel()
	s, dir := release(t, archive(t,
		entry{name: "package.json", body: `{"type":"module"}`, typ: tar.TypeReg, mode: 0o644},
		entry{name: "dist/", typ: tar.TypeDir, mode: 0o755},
		entry{name: "dist/main.js", body: "main", typ: tar.TypeReg, mode: 0o644},
		entry{name: "node_modules/pkg/cli.js", body: "cli", typ: tar.TypeReg, mode: 0o755},
		entry{name: "node_modules/.bin/cli", link: "../pkg/cli.js", typ: tar.TypeSymlink}))
	if err := s.unpackSidecar(); err != nil {
		t.Fatal(err)
	}
	side := filepath.Join(dir, layout.SidecarDir)
	if b, _ := os.ReadFile(filepath.Join(side, "dist", "main.js")); string(b) != "main" { //nolint:gosec // test path
		t.Errorf("main.js %q", b)
	}
	if fi, err := os.Stat(filepath.Join(side, "node_modules", "pkg", "cli.js")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("executable: %v %v", fi, err)
	}
	if b, err := os.ReadFile(filepath.Join(side, "node_modules", ".bin", "cli")); err != nil || string(b) != "cli" { //nolint:gosec // test path
		t.Errorf("symlink: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, layout.SidecarArchive)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("archive left: %v", err)
	}
}

// An archive that would write outside its bundle, or holds what a bundle never has, leaves no bundle behind.
func TestUnpackSidecar_refusals(t *testing.T) {
	t.Parallel()
	for name, entries := range map[string][]entry{
		"parent path":      {{name: "../evil", body: "x", typ: tar.TypeReg, mode: 0o644}},
		"absolute symlink": {{name: "l", link: "/etc/passwd", typ: tar.TypeSymlink}},
		// d -> . makes d/l's ../x point beside the bundle, which a lexical check of d/l alone misses.
		"through a symlink": {{name: "d", link: ".", typ: tar.TypeSymlink}, {name: "d/l", link: "../x", typ: tar.TypeSymlink}},
		"hard link":         {{name: "f", body: "x", typ: tar.TypeReg, mode: 0o644}, {name: "h", link: "f", typ: tar.TypeLink}},
	} {
		s, dir := release(t, archive(t, entries...))
		if err := s.unpackSidecar(); err == nil {
			t.Errorf("%s: unpacked", name)
		}
		for _, p := range []string{layout.SidecarDir, "." + layout.SidecarDir + ".tmp"} {
			if _, err := os.Lstat(filepath.Join(dir, p)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: %s left (%v)", name, p, err)
			}
		}
		if _, err := os.Lstat(filepath.Join(filepath.Dir(dir), "x")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: wrote beside the release", name)
		}
	}
}
