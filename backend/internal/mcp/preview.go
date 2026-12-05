package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/trick77/flow/internal/layout"
)

const previewDescription = "The owner cannot open localhost or 127.0.0.1 of this sandbox. Call this to get the " +
	"address under which they can open a dev server you started (`port`) or HTML files you wrote (`paths`, " +
	"absolute or relative to the working directory, inside one of the session's worktrees). Give the owner the " +
	"returned address, never a localhost one."

const (
	previewOff        = "Previews are not set up on this Flow installation; the owner cannot open it from here."
	previewUnreadable = "The preview settings cannot be read."
	previewNoSession  = "This session has no preview address."
	previewNoArgs     = "Give a `port`, `paths`, or both."
	previewBadArgs    = "The arguments do not fit: `port` is an integer, `paths` an array of strings."
	previewBadPort    = "The port must be a whole number from 1 to 65535."
)

// previewConfig is the content of layout.PreviewFile: the scheme, domain and dev-mode port of every preview address.
type previewConfig struct {
	Scheme string `json:"scheme"`
	Domain string `json:"domain"`
	Port   int    `json:"port"` // Flow's listen port in dev mode, 0 behind the proxy's default port
}

// shortLen is the length of a session's short id: the last group of its UUIDv7, all random bits.
const shortLen = 12

// shortID is the session's short id, the last 12 hex digits of its id; "" for an id that does not end in them. The
// same as preview.ShortID, which this package cannot import: that package pulls the server into flowd.
func shortID(sessionID string) string {
	id := strings.ToLower(sessionID)
	if len(id) < shortLen || strings.Trim(id[len(id)-shortLen:], "0123456789abcdef") != "" {
		return ""
	}
	return id[len(id)-shortLen:]
}

// origin is the preview origin of the session's sandbox port: scheme://flow-<short>-<port>.<domain>[:dev port], the
// shape preview.URL builds. Port 0 serves the session's worktree files.
func (c previewConfig) origin(short string, port int) string {
	name := "flow-" + short + "-" + strconv.Itoa(port) + "." + strings.ToLower(c.Domain)
	if c.Port != 0 {
		name = net.JoinHostPort(name, strconv.Itoa(c.Port))
	}
	return c.Scheme + "://" + name
}

// sessionSpec is the part of the session's spec (layout.SessionSpecFile, host.Spec) the preview tool reads.
type sessionSpec struct {
	Dir       string `json:"dir"`
	Cwd       string `json:"cwd"`
	Worktrees []struct {
		Path string `json:"path"`
	} `json:"worktrees"`
}

// previewTool turns a port the agent's dev server listens on, or files it wrote into a worktree, into the addresses
// the owner opens. It reaches nothing: Flow's UI builds its card from the call, and the preview proxy serves the
// address. Read fresh on every call: layout.PreviewFile (absent while previews are off) and the session's spec, for
// its working directory and worktrees.
func (s *server) previewTool() tool {
	return tool{
		name:        "preview",
		description: previewDescription,
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"port": map[string]any{"type": "integer", "minimum": 1, "maximum": 65535,
					"description": "The port a dev server you started listens on in this sandbox."},
				"paths": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
					"description": "HTML files (or other files) to open, absolute or relative to the working " +
						"directory, inside one of the session's worktrees."},
			},
			// At least one of them, checked by the handler: the Anthropic API refuses anyOf at the schema's top.
		},
		annotations: map[string]any{"readOnlyHint": true},
		call: func(_ context.Context, args, _ json.RawMessage) (string, bool) {
			var a struct {
				Port  *json.Number `json:"port"`
				Paths []string     `json:"paths"`
			}
			d := json.NewDecoder(strings.NewReader(string(args)))
			d.UseNumber()
			if len(args) > 0 && d.Decode(&a) != nil {
				return previewBadArgs, true
			}
			if a.Port == nil && len(a.Paths) == 0 {
				return previewNoArgs, true
			}
			port := 0
			if a.Port != nil {
				n, err := strconv.Atoi(a.Port.String())
				if err != nil || n < 1 || n > 65535 {
					return previewBadPort, true
				}
				port = n
			}
			cfg, msg := s.readPreviewConfig()
			if msg != "" {
				return msg, true
			}
			short := shortID(s.sessionID)
			if short == "" {
				return previewNoSession, true
			}
			var lines []string
			if port != 0 {
				lines = append(lines, strconv.Itoa(port)+": "+cfg.origin(short, port))
			}
			if len(a.Paths) > 0 {
				spec, ok := s.readSessionSpec()
				if !ok {
					return previewNoSession, true
				}
				for _, p := range a.Paths {
					rel, msg := spec.locate(p)
					if msg != "" {
						return msg, true
					}
					lines = append(lines, p+": "+cfg.origin(short, 0)+"/"+rel)
				}
			}
			return strings.Join(lines, "\n"), false
		},
	}
}

// readPreviewConfig reads layout.PreviewFile; msg is the error the call answers, "" on success.
func (s *server) readPreviewConfig() (previewConfig, string) {
	data, err := os.ReadFile(s.previewFile)
	if errors.Is(err, fs.ErrNotExist) {
		return previewConfig{}, previewOff
	}
	if err != nil {
		return previewConfig{}, previewUnreadable
	}
	var c previewConfig
	if json.Unmarshal(data, &c) != nil || c.Scheme == "" || c.Domain == "" || c.Port < 0 || c.Port > 65535 {
		return previewConfig{}, previewUnreadable
	}
	return c, ""
}

// readSessionSpec reads the session's spec; ok is false without a readable one.
func (s *server) readSessionSpec() (sessionSpec, bool) {
	data, err := os.ReadFile(s.specFile(s.sessionID))
	if err != nil {
		return sessionSpec{}, false
	}
	var sp sessionSpec
	if json.Unmarshal(data, &sp) != nil {
		return sessionSpec{}, false
	}
	return sp, true
}

// agentUID is the uid flowd serves files of, the same rule flowd's files route checks (layout.AgentFileUID). A
// variable so tests can name another.
var agentUID = layout.AgentFileUID

// locate resolves p (relative to the agent's working directory) to the URL path of what flowd's files route serves
// in one of the session's worktrees: <worktree dir name>/<path in the worktree>, every segment escaped; a directory
// with an index.html ends in a slash. It refuses what flowd would answer 404 to: a .git segment, a file the agent
// does not own, a directory without an index.html. msg is the error the call answers, "" on success. The file is
// checked after symlinks are resolved, so a link out of the worktree is refused.
func (sp sessionSpec) locate(p string) (rel, msg string) {
	cwd := sp.Cwd
	if cwd == "" {
		cwd = sp.Dir
	}
	if !filepath.IsAbs(p) {
		if cwd == "" {
			return "", "Give `" + p + "` as an absolute path."
		}
		p = filepath.Join(cwd, p)
	}
	p = filepath.Clean(p)
	for _, w := range sp.Worktrees {
		if w.Path == "" {
			continue
		}
		wt := filepath.Clean(w.Path)
		inside, err := filepath.Rel(wt, p)
		if err != nil || inside == ".." || strings.HasPrefix(inside, "../") {
			continue
		}
		if gitSegment(inside) {
			return "", "`" + p + "`: files under .git are not served."
		}
		fi, err := os.Stat(p)
		if err != nil || (!fi.Mode().IsRegular() && !fi.IsDir()) {
			return "", "`" + p + "` is not a file."
		}
		real, err1 := filepath.EvalSymlinks(p)
		realWt, err2 := filepath.EvalSymlinks(wt)
		realIn, err3 := filepath.Rel(realWt, real)
		if err1 != nil || err2 != nil || err3 != nil || realIn == ".." || strings.HasPrefix(realIn, "../") {
			return "", "`" + p + "` is outside the session's worktrees."
		}
		if gitSegment(realIn) {
			return "", "`" + p + "`: files under .git are not served."
		}
		file := p
		if fi.IsDir() {
			file = filepath.Join(p, "index.html")
			if fi, err = os.Stat(file); err != nil || !fi.Mode().IsRegular() {
				return "", "`" + p + "` is a directory without an index.html; give the file to open."
			}
		}
		if !layout.OwnedBy(fi, agentUID()) {
			return "", "`" + file + "` belongs to another user (written by a container as root, say); it must be " +
				"owned by the agent to be previewed: copy it, or change its owner."
		}
		addr := url.PathEscape(filepath.Base(wt)) + "/"
		if inside != "." {
			segs := strings.Split(filepath.ToSlash(inside), "/")
			for i, seg := range segs {
				segs[i] = url.PathEscape(seg)
			}
			addr += strings.Join(segs, "/")
			if file != p {
				addr += "/"
			}
		}
		return addr, ""
	}
	return "", "`" + p + "` is outside the session's worktrees."
}

// gitSegment reports whether a relative path has a .git segment.
func gitSegment(rel string) bool {
	return slices.Contains(strings.Split(filepath.ToSlash(rel), "/"), ".git")
}
