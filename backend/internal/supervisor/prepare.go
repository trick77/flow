package supervisor

import (
	"archive/tar"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/flowdocs"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/layout"
)

// SettingsLayer is the shared part of the Flow settings layer for Claude Code (layout.Settings), claude.BaseSettings:
// nothing that changes per session. A session's start sends claude.SettingsLayer, this plus its preferences, inline.
// docs/transport.md, "Sandbox layout".
const SettingsLayer = claude.BaseSettings + "\n"

// OpenCodeConfig is Flow's OpenCode config (openCodeConfigPath), which OpenCode merges over the owner's global config
// (OPENCODE_CONFIG): no public share links, since those publish a session's code on OpenCode's service, outside the
// owner's view; no self-update, since the release pins the CLI; the load admission's plugin (openCodePlugin), with
// flowd's socket as its option; `skills` naming layout.ClaudeSkills, the place the config sync manages for Claude
// Code, so both agents see the same skills: the sync's link to the checkout's layout.AgentConfigSkills, or the
// owner's own directory there. When the sync removes its link (no config repository any more, or no `skills/` in
// it), OpenCode loses them too, although the checkout itself stays on the home volume. Measured with OpenCode 2.5.1
// (the `opencode serve` of a Flow sandbox, Flow's config plus this entry): a path absent at the server's start is
// tolerated, and a link written or removed later is picked up by the running server without a restart (the path is
// watched). Per OpenCode's docs the `skills` arrays of every config document are combined, so the owner's own entries
// stay, and the config sync does not run before an OpenCode session, so OpenCode sees the state of the last sync (a
// Claude session's start or Sync now). OpenCode 2.4.5 collects `plugins` from every config document rather than
// letting the later layer replace the list (ConfigPluginSource.scan flatMaps each document's plugins; measured on
// flow-dev: a plugin in the global config and one in OPENCODE_CONFIG both load, each with its own options), so the
// owner's plugins stay. `skills` names layout.ImageSkills too, last: of two skills of one name OpenCode takes the
// later directory's (measured, 2.6.7), so the image's wins as it does in Claude Code. `providers` sets apiPrices (below).
// `permissions` denies serve's own API for the subagent sessions created before Flow's session rules did: reused through
// `sessionID`, they keep the rules of their creation. New sessions carry the deny as a session rule (apiDeny in
// opencode/modes.go), which also wins over a project config that allows it. Measured, opencode serve 2.7.0: an old child
// session with no rules of its own got 200 from GET /api/session, with this entry "Permission denied: opencode_api".
// docs/transport.md, "Sandbox layout".
var OpenCodeConfig = openCodeConfig()

func openCodeConfig() string {
	type cache struct {
		Read float64 `json:"read"`
	}
	type cost struct {
		Input  float64 `json:"input"`
		Output float64 `json:"output"`
		Cache  cache   `json:"cache"`
	}
	type model struct {
		Cost cost `json:"cost"`
	}
	type provider struct {
		Models map[string]model `json:"models"`
	}
	type plugin struct {
		Package string            `json:"package"`
		Options map[string]string `json:"options"`
	}
	type permission struct {
		Action   string `json:"action"`
		Resource string `json:"resource"`
		Effect   string `json:"effect"`
	}
	providers := map[string]provider{}
	for _, p := range apiPrices {
		models := map[string]model{}
		for id, c := range p.models {
			models[id] = model{Cost: cost{Input: c[0], Output: c[1], Cache: cache{Read: c[2]}}}
		}
		for _, id := range p.providers {
			providers[id] = provider{Models: models}
		}
	}
	b, err := json.Marshal(struct {
		Share       string              `json:"share"`
		Autoupdate  bool                `json:"autoupdate"`
		Plugins     []plugin            `json:"plugins"`
		Skills      []string            `json:"skills"`
		Providers   map[string]provider `json:"providers"`
		Permissions []permission        `json:"permissions"`
	}{"disabled", false, []plugin{{openCodePluginDir, map[string]string{"socket": layout.FlowdSocket}}},
		[]string{layout.ClaudeSkills, layout.ImageSkills}, providers, []permission{{"opencode_api", "*", "deny"}}})
	if err != nil {
		panic(err)
	}
	return string(b) + "\n"
}

// apiPrices make OpenCode report a model's API cost, whatever plan the key is on: Flow always shows what a turn would
// cost on the pay-as-you-go API. models.dev prices the Xiaomi token plan's models at 0 (a flat fee), in every region,
// and an XIAOMI_API_KEY enables all three regions; their price is the pay-as-you-go `xiaomi` provider's. Prices are
// models.dev's, USD per 1M tokens: input, output, cache read.
var apiPrices = []struct {
	providers []string
	models    map[string][3]float64
}{
	{
		providers: []string{"xiaomi-token-plan-sgp", "xiaomi-token-plan-ams", "xiaomi-token-plan-cn"},
		models: map[string][3]float64{
			"mimo-v2.6-pro":            {0.435, 0.87, 0.0036},
			"mimo-v2.6-pro-ultraspeed": {4.35, 8.7, 0.036},
			"mimo-v2.6-flash":          {0.14, 0.28, 0.0028},
		},
	},
}

// openCodeConfigPath is where flowd writes OpenCodeConfig, next to the Claude settings layer.
const openCodeConfigPath = "/etc/flow/opencode.json"

// openCodePlugin is OpenCode's side of the load admission: a plugin directory holding server.js, written to
// openCodePluginDir (OpenCode 2.4.5 refuses a plugin path that is a file). It runs in serve's Bun, as the agent.
//
//go:embed opencode-admit/server.js
var openCodePlugin string

// openCodePluginDir is where flowd writes openCodePlugin, beside openCodeConfigPath.
const openCodePluginDir = "/etc/flow/opencode-admit"

// Bounds on an unpacked sidecar bundle: the real one is about 66 MB in a few thousand files.
const (
	maxBundleBytes   = 1 << 30
	maxBundleEntries = 100_000
)

// prepare makes the sandbox ready for sessions before flowd answers: the config holding the token root-only, the
// settings layer and the OpenCode config readable by the agent, the release's sidecar bundle unpacked, the home
// and work volumes' directories. Only the config's mode is fatal: the rest is logged, and a session that needs it fails visibly
// at its start.
func (s *Supervisor) prepare(configPath string) error {
	if err := rootOnly(configPath); err != nil {
		return fmt.Errorf("%s: %w", configPath, err)
	}
	if err := s.writeSettings(); err != nil {
		s.o.Log.Error("writing the Claude settings layer", "path", layout.Settings, logging.Err(err))
	}
	// opencode serve reads its config and plugin only at its start, and the unit outlives flowd: a release that
	// changes either owes it a restart, which the worker carries out once no turn runs. The marker comes before the
	// files (syncOpenCode): once they are written, no later start sees the change. One that cannot be written leaves
	// the files there as they are, for the next start to owe; a missing file is written all the same.
	plugin := filepath.Join(openCodePluginDir, "server.js")
	owed := true
	if s.differs(plugin, openCodePlugin) || s.differs(openCodeConfigPath, OpenCodeConfig) {
		s.ocMu.Lock()
		_, err := s.oweRestart()
		s.ocMu.Unlock()
		if err != nil {
			s.o.Log.Error("owing opencode serve a restart for its changed config", logging.Err(err))
			owed = false
		}
	}
	if owed || s.missing(plugin) {
		if err := s.writeOpenCodePlugin(); err != nil {
			s.o.Log.Error("writing the OpenCode admission plugin", "path", openCodePluginDir, logging.Err(err))
		}
	}
	if owed || s.missing(openCodeConfigPath) {
		if err := writeRootFile(s.p(openCodeConfigPath), OpenCodeConfig, 0o644); err != nil {
			s.o.Log.Error("writing the OpenCode config", "path", openCodeConfigPath, logging.Err(err))
		}
	}
	if err := s.unpackSidecar(); err != nil {
		s.o.Log.Error("unpacking the sidecar bundle", "release", filepath.Dir(s.o.Exe), logging.Err(err))
	}
	if err := s.writeDocs(flowdocs.Files()); err != nil {
		s.o.Log.Error("writing Flow's docs", "path", layout.FlowDocs, logging.Err(err))
	}
	s.homeDirs()
	s.workDirs()
	return nil
}

// writeDocs writes Flow's own docs, the top-level *.md of files (flowdocs), into layout.FlowDocs, root-owned and
// readable by the agent (the directory 0755, the files 0644, as the settings layer and the OpenCode plugin): the chat
// answers questions about Flow from them. The set replaces the directory's content entirely: a file the docs no longer
// have goes, and a write interrupted mid-way is repaired at the next start, which writes the whole set again. A set
// without any *.md (a flowd built without the docs) leaves the directory as it is: an earlier flowd's docs beat none.
// The directory's parent is root's (the work volume's root is 0711), so the agent can neither replace it nor write in
// it.
func (s *Supervisor) writeDocs(files fs.FS) error {
	names, err := fs.Glob(files, "*.md")
	if err != nil {
		return err
	}
	if len(names) == 0 {
		s.o.Log.Warn("this flowd was built without Flow's docs, leaving the directory as it is", "path", layout.FlowDocs)
		return nil
	}
	dir := s.p(layout.FlowDocs)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // the agent must read Flow's docs
		return err
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // see above
		return err
	}
	keep := map[string]bool{}
	for _, name := range names {
		b, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		keep[name] = true
		if err := writeRootFile(filepath.Join(dir, name), string(b), 0o644); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if keep[e.Name()] {
			continue
		}
		if err := removeTreeNoFollow(s.o.Root, path.Join(layout.FlowDocs, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// differs reports whether the file at p (in the sandbox) does not hold content, a missing one included.
func (s *Supervisor) differs(p, content string) bool {
	b, err := os.ReadFile(s.p(p))
	return err != nil || string(b) != content
}

// missing reports whether nothing is at p (in the sandbox).
func (s *Supervisor) missing(p string) bool {
	_, err := os.Lstat(s.p(p))
	return errors.Is(err, os.ErrNotExist)
}

// rootOnly makes the config 0600 (and root's, when flowd is root): it holds the token Flow authenticates with.
func rootOnly(p string) error {
	if asRoot() {
		if err := os.Lchown(p, 0, 0); err != nil {
			return err
		}
	}
	return os.Chmod(p, 0o600)
}

// writeSettings writes SettingsLayer root-owned 0644 and keeps its directory 0755: the CLI runs as the agent user
// and must read it (a minimal image ships /etc/flow 0700; the token file in it stays 0600).
func (s *Supervisor) writeSettings() error {
	p := s.p(layout.Settings)
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // the agent must read the settings layer
		return err
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // see above
		return err
	}
	return writeRootFile(p, SettingsLayer, 0o644)
}

// writeOpenCodePlugin writes openCodePlugin root-owned 0644 in a 0755 directory: serve runs as the agent and must
// read it, and only root may change it, as with the settings layer. Before the config that names it.
func (s *Supervisor) writeOpenCodePlugin() error {
	dir := s.p(openCodePluginDir)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // the agent must read the plugin
		return err
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // see above
		return err
	}
	return writeRootFile(filepath.Join(dir, "server.js"), openCodePlugin, 0o644)
}

// homeDirs makes layout.HomeDirs agent-owned, idempotently: a missing one is created, one owned by someone else is
// handed to the agent (never recursively), anything that is not a plain directory is left alone and logged.
func (s *Supervisor) homeDirs() {
	if err := os.MkdirAll(s.p(layout.HomeVolume), 0o755); err != nil { //nolint:gosec // traversed by the agent
		s.o.Log.Error("home volume", "path", layout.HomeVolume, logging.Err(err))
		return
	}
	for _, d := range layout.HomeDirs {
		if err := s.homeDir(s.p(d.Path), fs.FileMode(d.Mode)); err != nil {
			s.o.Log.Error("home volume directory", "path", d.Path, logging.Err(err))
		}
	}
}

// workDirs makes layout.WorkDirs, each with its owner, like homeDirs: a new work volume's root is root 0711, so
// without them the agent's first clone fails.
func (s *Supervisor) workDirs() {
	if err := os.MkdirAll(s.p(layout.WorkVolume), 0o755); err != nil { //nolint:gosec // traversed by the agent
		s.o.Log.Error("work volume", "path", layout.WorkVolume, logging.Err(err))
		return
	}
	for _, d := range layout.WorkDirs {
		uid, gid := layout.AgentUID, layout.AgentGID
		if d.Root {
			uid, gid = 0, 0
		}
		if err := s.ownedDir(s.p(d.Path), fs.FileMode(d.Mode), uid, gid); err != nil {
			s.o.Log.Error("work volume directory", "path", d.Path, logging.Err(err))
		}
	}
}

func (s *Supervisor) homeDir(p string, mode fs.FileMode) error {
	return s.ownedDir(p, mode, layout.AgentUID, layout.AgentGID)
}

// ownedDir makes p, a directory below the work or home volume, owned by uid:gid (when flowd is root), never
// recursively; a missing one gets mode. p's parent may be the agent's (cache, the parent of cache/<x>, is in
// layout.HomeDirs): p's directory is opened through anchor (no link followed in any component below the volume), the
// mkdir and the Lstat act on the last name through it, and the chmod and the chown go through a descriptor of p
// opened without following a link (fixDir), so a link swapped in after the mkdir is refused, never followed.
func (s *Supervisor) ownedDir(p string, mode fs.FileMode, uid, gid int) error {
	root, name, err := s.mustAnchor(p)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	fi, err := root.Lstat(name)
	made := false
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := root.Mkdir(name, mode); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		made = true
	case err != nil:
		return err
	case !fi.IsDir():
		return fmt.Errorf("not a directory (%s), left as it is", fi.Mode().Type())
	}
	return fixDir(root, name, mode, made, uid, gid)
}

// fixDir opens the directory name in parent without following a link and, through that descriptor, sets mode (when
// chmod: a directory just made, umask-proof) and, when flowd is root, the owner uid:gid unless it already has it. A
// link or anything but a directory at name is refused.
func fixDir(parent *os.Root, name string, mode fs.FileMode, chmod bool, uid, gid int) error {
	f, err := openLeafNoFollow(parent, name, os.O_RDONLY|syscall.O_DIRECTORY)
	if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return fmt.Errorf("not a directory (a link or another file), left as it is: %w", err)
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if chmod {
		if err := f.Chmod(mode); err != nil {
			return err
		}
	}
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("not a directory (%s), left as it is", fi.Mode().Type())
	}
	if !asRoot() || owner(fi) == uid {
		return nil
	}
	return f.Chown(uid, gid)
}

// owner is a file's uid, -1 when the platform does not say.
func owner(fi fs.FileInfo) int {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid)
	}
	return -1
}

// unpackSidecar unpacks the release's sidecar bundle (layout.SidecarArchive, pushed by Flow beside flowd) into
// layout.SidecarDir, once: into a temporary directory renamed into place when complete, so a release never holds a
// half bundle and an existing one is never overwritten. The archive is removed afterwards.
func (s *Supervisor) unpackSidecar() error {
	if s.o.Exe == "" {
		return nil
	}
	release := filepath.Dir(s.o.Exe)
	archive := filepath.Join(release, layout.SidecarArchive)
	dst := filepath.Join(release, layout.SidecarDir)
	if _, err := os.Stat(archive); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		return os.Remove(archive)
	}
	tmp := filepath.Join(release, "."+layout.SidecarDir+".tmp")
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := untar(archive, tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	s.o.Log.Info("sidecar bundle unpacked", "dir", dst)
	return os.Remove(archive)
}

// untar extracts a gzip'd tar of regular files, directories and relative symlinks with a clean target that stay inside dst
// (node_modules/.bin); anything else, a path leaving dst or a bundle past the bounds is refused. Symlinks are made
// last, so no file is ever written through one.
func untar(archive, dst string) error {
	links, err := extract(archive, dst)
	if err != nil {
		return err
	}
	root, err := filepath.EvalSymlinks(dst)
	if err != nil {
		return err
	}
	for _, l := range links {
		parent, err := filepath.EvalSymlinks(filepath.Join(dst, filepath.FromSlash(path.Dir(l[0]))))
		if err != nil {
			return err
		}
		if !inside(root, parent) || !inside(root, filepath.Join(parent, filepath.FromSlash(l[1]))) {
			return fmt.Errorf("bundle symlink %q -> %q leaves the bundle", l[0], l[1])
		}
		if err := os.Symlink(l[1], filepath.Join(parent, path.Base(l[0]))); err != nil {
			return err
		}
	}
	return nil
}

func inside(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// extract writes the directories and regular files and returns the symlinks (name, target) for untar.
func extract(archive, dst string) ([][2]string, error) {
	f, err := os.Open(archive) //nolint:gosec // the release's own file, named by layout
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	if err := os.Mkdir(dst, 0o755); err != nil { //nolint:gosec // the bundle is read by the agent user
		return nil, err
	}
	tr := tar.NewReader(zr)
	var total int64
	var links [][2]string
	for n := 0; ; n++ {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return links, nil
		}
		if err != nil {
			return nil, err
		}
		if n >= maxBundleEntries {
			return nil, errors.New("bundle has too many entries")
		}
		name := path.Clean(strings.TrimPrefix(h.Name, "./"))
		if name == "." {
			continue
		}
		if !fs.ValidPath(name) {
			return nil, fmt.Errorf("bundle entry %q leaves the bundle", h.Name)
		}
		target := filepath.Join(dst, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil { //nolint:gosec // see Mkdir above
				return nil, err
			}
		case tar.TypeReg:
			if total += h.Size; total > maxBundleBytes {
				return nil, errors.New("bundle too large")
			}
			if err := writeEntry(target, tr, h); err != nil {
				return nil, err
			}
		case tar.TypeSymlink:
			// Only a clean target: its ".." form a leading run, applied to untar's resolved parent, so the lexical
			// check there matches what the filesystem resolves. A ".." after a link (a/s1/../x with a/s1 -> ..)
			// would step out of where the lexical path stays.
			if path.IsAbs(h.Linkname) || h.Linkname == "" || path.Clean(h.Linkname) != h.Linkname {
				return nil, fmt.Errorf("bundle symlink %q -> %q leaves the bundle", h.Name, h.Linkname)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil { //nolint:gosec // see Mkdir above
				return nil, err
			}
			links = append(links, [2]string{name, h.Linkname})
		default:
			return nil, fmt.Errorf("bundle entry %q: type %c not allowed", h.Name, h.Typeflag)
		}
	}
}

// writeEntry writes one regular file: executable bits kept, everything else 0644 (root's, readable by the agent).
func writeEntry(target string, r io.Reader, h *tar.Header) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil { //nolint:gosec // see untar
		return err
	}
	mode := fs.FileMode(0o644)
	if h.Mode&0o111 != 0 {
		mode = 0o755
	}
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode) //nolint:gosec // inside dst, checked
	if err != nil {
		return err
	}
	if _, err := io.CopyN(out, r, h.Size); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
