package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

const previewDescription = "Returns the address under which a dev server (`port`) or files you wrote " +
	"(`paths`) open outside this sandbox. Share that one, never localhost."

const (
	previewOff = "Previews are not set up on this Flow installation; nothing here can be opened from outside " +
		"the sandbox."
	previewUnreadable = "The preview settings cannot be read."
	previewNoSession  = "This session has no preview address."
	previewNoArgs     = "Give a `port`, `paths`, or `requests`."
	previewBadArgs    = "The arguments do not fit: `port` is an integer, `paths` an array of strings, " +
		"`requests` an integer, `errors` a boolean."
	previewBadPort     = "The port must be a whole number from 1 to 65535."
	previewBadRequests = "`requests` must be a whole number from 1 to 200."
	previewErrorsAlone = "`errors` only filters `requests`: give `requests` too."
	previewNoLog       = "No preview requests recorded for this session."
	previewLogBad      = "The request log could not be read."
)

// maxPreviewRequests bounds the `requests` argument.
const maxPreviewRequests = 200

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

// origin is the preview origin of the session's sandbox port: scheme://preview-<short>-<port>.<domain>[:dev port],
// the shape preview.URL builds. Port 0 serves the files of the session's directory, worktrees included.
func (c previewConfig) origin(short string, port int) string {
	name := "preview-" + short + "-" + strconv.Itoa(port) + "." + strings.ToLower(c.Domain)
	if c.Port != 0 {
		name = net.JoinHostPort(name, strconv.Itoa(c.Port))
	}
	return c.Scheme + "://" + name
}

// sessionSpec is the part of the session's spec (layout.SessionSpecFile, host.Spec) the preview tool reads.
type sessionSpec struct {
	Dir       string         `json:"dir"`
	Cwd       string         `json:"cwd"`
	Worktrees []specWorktree `json:"worktrees"`
	// Shared are the worktrees of the session this one works in (Session.WorkIn).
	Shared  []specWorktree `json:"shared"`
	Session struct {
		WorkIn string `json:"workIn"`
	} `json:"session"`
}

type specWorktree struct {
	Path string `json:"path"`
}

// workplace is sp with the directory and worktrees the agent works in: another session's for one that works there
// (its own directory is empty), which flowd's files route serves under this session's address too.
func (sp sessionSpec) workplace() sessionSpec {
	if sp.Session.WorkIn == "" || sp.Cwd == "" {
		return sp
	}
	sp.Dir, sp.Worktrees = sp.Cwd, sp.Shared
	if len(sp.Shared) > 0 {
		sp.Dir = filepath.Dir(filepath.Clean(sp.Shared[0].Path)) // worktrees lie directly in the session directory
	}
	return sp
}

// previewTool turns a port the agent's dev server listens on, or files it wrote into the session's directory, into
// the addresses the owner opens. It reaches nothing: Flow's UI builds its card from the call, and the preview proxy serves the
// address. Read fresh on every call: layout.PreviewFile (absent while previews are off), the session's spec, for
// its working directory and worktrees, and, for `requests`, the session's preview request log.
func (s *server) previewTool() tool {
	return tool{
		name:        "preview",
		description: previewDescription,
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"port":  map[string]any{"type": "integer", "minimum": 1, "maximum": 65535},
				"paths": stringsProp("Files inside the session's directory."),
				"requests": map[string]any{"type": "integer", "minimum": 1, "maximum": maxPreviewRequests,
					"description": "The last n requests browsers made to your previews."},
				"errors": map[string]any{"type": "boolean",
					"description": "With `requests`: only status 400 and above."},
			},
			// At least one of them, checked by the handler: the Anthropic API refuses anyOf at the schema's top.
		},
		annotations: map[string]any{"readOnlyHint": true},
		call: func(_ context.Context, args, _ json.RawMessage) (string, bool) {
			var a struct {
				Port     *json.Number `json:"port"`
				Paths    []string     `json:"paths"`
				Requests *json.Number `json:"requests"`
				Errors   *bool        `json:"errors"`
			}
			if !decodeArgs(args, &a) {
				return previewBadArgs, true
			}
			if a.Port == nil && len(a.Paths) == 0 && a.Requests == nil {
				if a.Errors != nil {
					return previewErrorsAlone, true
				}
				return previewNoArgs, true
			}
			if a.Errors != nil && a.Requests == nil {
				return previewErrorsAlone, true
			}
			port := 0
			if a.Port != nil {
				n, err := strconv.Atoi(a.Port.String())
				if err != nil || n < 1 || n > 65535 {
					return previewBadPort, true
				}
				port = n
			}
			requests := 0
			if a.Requests != nil {
				n, err := strconv.Atoi(a.Requests.String())
				if err != nil || n < 1 || n > maxPreviewRequests {
					return previewBadRequests, true
				}
				requests = n
			}
			var lines []string
			if port != 0 || len(a.Paths) > 0 {
				var msg string
				if lines, msg = s.previewAddresses(port, a.Paths); msg != "" {
					return msg, true
				}
			}
			if requests > 0 {
				section, msg := s.previewRequests(requests, a.Errors != nil && *a.Errors)
				if msg != "" {
					return msg, true
				}
				if len(lines) > 0 {
					lines = append(lines, "")
				}
				lines = append(lines, section)
			}
			return strings.Join(lines, "\n"), false
		},
	}
}

// previewAddresses is one "<port or path>: <address>" line for the port (0 for none) and each path; msg is the
// error the call answers, "" on success.
func (s *server) previewAddresses(port int, paths []string) (lines []string, msg string) {
	cfg, msg := s.readPreviewConfig()
	if msg != "" {
		return nil, msg
	}
	short := shortID(s.sessionID)
	if short == "" {
		return nil, previewNoSession
	}
	if port != 0 {
		lines = append(lines, strconv.Itoa(port)+": "+cfg.origin(short, port))
	}
	if len(paths) > 0 {
		spec, ok := s.readSessionSpec()
		if !ok {
			return nil, previewNoSession
		}
		for _, p := range paths {
			rel, msg := spec.locate(p)
			if msg != "" {
				return nil, msg
			}
			lines = append(lines, p+": "+cfg.origin(short, 0)+"/"+rel)
		}
	}
	return lines, ""
}

// previewLogFile is where the session's preview request log lies (layout.PreviewLogFile). A variable so tests can
// name another.
var previewLogFile = layout.PreviewLogFile

// now is the clock the log's age is measured with. A variable so tests can set it.
var now = time.Now

// age is d rounded to seconds under a minute, minutes under an hour, else hours; a negative d (clock skew) is
// "0 s".
func age(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if s := int(math.Round(d.Seconds())); s < 60 {
		return strconv.Itoa(s) + " s"
	}
	if m := int(math.Round(d.Minutes())); m < 60 {
		return strconv.Itoa(m) + " min"
	}
	return strconv.Itoa(int(math.Round(d.Hours()))) + " h"
}

// previewRequests is the log section: a header, then the last n requests (only those answered 400 or above with
// onlyErrors), newest last. The log is read fresh; the header gives its age, as a file Flow stopped replacing (a
// restart, an unreachable sandbox) stays behind. msg is the error the call answers, "" on success; a missing log is
// no error.
func (s *server) previewRequests(n int, onlyErrors bool) (section, msg string) {
	if shortID(s.sessionID) == "" {
		return "", previewNoSession
	}
	data, err := os.ReadFile(previewLogFile(s.sessionID))
	if errors.Is(err, fs.ErrNotExist) {
		return previewNoLog, ""
	}
	if err != nil {
		return "", previewLogBad
	}
	var log flowdproto.PreviewLog
	if json.Unmarshal(data, &log) != nil {
		return "", previewLogBad
	}
	items := log.Items
	if onlyErrors {
		items = log.Errors
	}
	if len(items) > n {
		items = items[len(items)-n:]
	}
	lines := []string{"Requests as of " + log.AsOf.Local().Format(time.TimeOnly) + ", " + age(now().Sub(log.AsOf)) +
		" ago (log " + log.Log + "):"}
	if len(items) == 0 {
		lines = append(lines, "none")
	}
	for _, it := range items {
		where := "files"
		if it.Port != 0 {
			where = "port " + strconv.Itoa(it.Port)
		}
		ms := "<1 ms"
		if it.Ms >= 0.5 {
			ms = strconv.FormatFloat(math.Round(it.Ms), 'f', 0, 64) + " ms"
		}
		lines = append(lines, it.At.Local().Format(time.TimeOnly)+" "+it.Method+" "+it.Path+" → "+
			strconv.Itoa(it.Status)+" · "+where+" · "+ms)
	}
	return strings.Join(lines, "\n"), ""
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

// readSessionSpec reads the session's spec, its directories those it works in (workplace); ok is false without a
// readable one.
func (s *server) readSessionSpec() (sessionSpec, bool) {
	data, err := os.ReadFile(s.specFile(s.sessionID))
	if err != nil {
		return sessionSpec{}, false
	}
	var sp sessionSpec
	if json.Unmarshal(data, &sp) != nil {
		return sessionSpec{}, false
	}
	return sp.workplace(), true
}

// agentUID is the uid flowd serves files of, the same rule as flowd's files route (the supervisor's agentFileUID,
// which follows layout.AgentFileUID). A variable so tests can name another.
var agentUID = layout.AgentFileUID

// locate resolves p (relative to the agent's working directory) to the URL path of what flowd's files route serves
// in the session's directory, worktrees included: <worktree dir name>/<path in the worktree> for a file in a
// worktree, else its path in the session's directory, every segment escaped; a directory with an index.html ends in
// a slash, except the session's directory itself, whose index.html is named: flowd answers / with 404. msg is the
// error the call answers, "" on success.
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
		inside, ok := relInside(wt, p)
		if !ok {
			continue
		}
		if fi, err := os.Lstat(wt); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			return "", "`" + wt + "` is a link, not the worktree; give the file's real path."
		}
		dir, msg := checkServed(wt, p, inside, outsideWorktree)
		if msg != "" {
			return "", msg
		}
		addr := url.PathEscape(filepath.Base(wt)) + "/"
		if inside != "." {
			addr += escapePath(inside, dir)
		}
		return addr, ""
	}
	if sp.Dir != "" {
		root := filepath.Clean(sp.Dir)
		if inside, ok := relInside(root, p); ok {
			// The preview proxy answers /__flow/ticket itself, before any file.
			if first, _, _ := strings.Cut(filepath.ToSlash(inside), "/"); first == "__flow" {
				return "", "`" + p + "`: the name __flow is taken by the preview itself; put the file elsewhere."
			}
			if fi, err := os.Lstat(root); err == nil && (!fi.IsDir() || !layout.OwnedBy(fi, agentUID())) {
				return "", "`" + root + "` is not a directory of the agent; files in it are not served."
			}
			dir, msg := checkServed(root, p, inside, outsideSession)
			if msg != "" {
				return "", msg
			}
			if inside == "." {
				return "index.html", ""
			}
			return escapePath(inside, dir), ""
		}
	}
	return "", outsideSession(p)
}

// outsideWorktree is the refusal of a path in a worktree that a link leads out of it.
func outsideWorktree(p string) string {
	return "`" + p + "` is a link out of its worktree; give the file it points to."
}

// outsideSession is the refusal of a path flowd does not serve because of where it lies.
func outsideSession(p string) string {
	return "`" + p + "` is outside the session's directory."
}

// relInside is p relative to root; ok is false when p lies outside it. It resolves no symlinks.
func relInside(root, p string) (rel string, ok bool) {
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return rel, true
}

// checkServed refuses what flowd would answer 404 to for p, whose path in root is inside: a .git segment, a file the
// agent does not own, a directory without an index.html. The path, and a directory's index.html, are checked after
// symlinks are resolved too: a link out of root is refused with outside's message. dir says p is a directory; msg is
// the error the call answers, "" on success.
func checkServed(root, p, inside string, outside func(string) string) (dir bool, msg string) {
	if gitSegment(inside) {
		return false, "`" + p + "`: files under .git are not served."
	}
	fi, err := os.Stat(p)
	if err != nil || (!fi.Mode().IsRegular() && !fi.IsDir()) {
		return false, "`" + p + "` is not a file."
	}
	if msg := checkResolved(root, p, outside); msg != "" {
		return false, msg
	}
	file := p
	if fi.IsDir() {
		dir = true
		file, inside = filepath.Join(p, "index.html"), filepath.Join(inside, "index.html")
		if fi, err = os.Stat(file); err != nil || !fi.Mode().IsRegular() {
			return false, "`" + p + "` is a directory without an index.html; give the file to open."
		}
		if msg := checkResolved(root, file, outside); msg != "" {
			return false, msg
		}
	}
	// flowd opens through an os.Root, which also refuses an absolute link, or one out and back in, to a file in root.
	if !opensInRoot(root, inside) {
		return false, "`" + file + "` is reached through a link that is not served; give the file it points to."
	}
	if !layout.OwnedBy(fi, agentUID()) {
		return false, "`" + file + "` belongs to another user (written by a container as root, say); it must be " +
			"owned by the agent to be previewed: copy it, or change its owner."
	}
	return dir, ""
}

// checkResolved refuses p when, its symlinks resolved, it lies outside root (outside's message) or under .git; msg is
// "" otherwise.
func checkResolved(root, p string, outside func(string) string) (msg string) {
	real, err1 := filepath.EvalSymlinks(p)
	realRoot, err2 := filepath.EvalSymlinks(root)
	realIn, ok := relInside(realRoot, real)
	if err1 != nil || err2 != nil || !ok {
		return outside(p)
	}
	if gitSegment(realIn) {
		return "`" + p + "`: files under .git are not served."
	}
	return ""
}

// opensInRoot reports whether an os.Root of root reaches its file rel.
func opensInRoot(root, rel string) bool {
	r, err := os.OpenRoot(root)
	if err != nil {
		return false
	}
	defer func() { _ = r.Close() }()
	_, err = r.Stat(rel)
	return err == nil
}

// escapePath is the relative path rel as a URL path, every segment escaped, a directory's ending in a slash.
func escapePath(rel string, dir bool) string {
	segs := strings.Split(filepath.ToSlash(rel), "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	addr := strings.Join(segs, "/")
	if dir {
		addr += "/"
	}
	return addr
}

// gitSegment reports whether a relative path has a .git segment.
func gitSegment(rel string) bool {
	return slices.Contains(strings.Split(filepath.ToSlash(rel), "/"), ".git")
}
