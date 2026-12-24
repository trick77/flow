package supervisor

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// filesRoute serves flowdproto.RouteFiles: a file of one of the session's worktrees or of the session directory
// beside them, read-only, for previews of static pages. The path is cleaned first. A first segment that is the
// directory name of one of the spec's worktrees picks that worktree, the rest is the file in it; a worktree the spec
// lists but that is gone answers 404 (an agent that rewrites the spec only reaches files of its own session directory
// under another name). Any other path is a file in the session directory, whose own root ("/") is not served.
// flowd runs as root while the agent owns the session directory and can rewrite the spec, so nothing here trusts
// either: both directories are the layout's path for the session's (validated) project and name, never a path of the
// spec, which could name any directory; the one picked must be a real directory, no link, and the agent's
// (agentFileUID); every open goes through an os.Root of it (no way out by .. or a link); and a file is served only
// when the agent owns it, checked on the opened file. Whatever else is reachable, a root-only file included, answers
// 404, as do a .git segment (also behind a link), a FIFO or device. Nothing is created.
// A session that works in another one (WorkIn) has an empty directory of its own: it serves the directory and the
// worktrees it works in, found and checked as its start does (sharedCwd), 404 once they can no longer be lent.
func (s *Supervisor) filesRoute(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sp, err := s.readSpec(id)
	if err != nil {
		reply(w, nil, err)
		return
	}
	notFound := func() { writeErr(w, http.StatusNotFound, flowdproto.CodeNotFound, "no such file") }
	raw := r.PathValue("path")
	name := path.Clean(raw)
	// The raw segments: cleaning only drops segments, so they hold every .git of the cleaned path.
	if name == "." || slices.Contains(strings.Split(raw, "/"), ".git") {
		notFound()
		return
	}
	if sp.Session.WorkIn != "" {
		if _, sp, _, err = s.sharedCwd(sp.Session); err != nil {
			notFound()
			return
		}
	}
	segs := strings.Split(name, "/")
	dir, ok := specSessionDir(sp) // a chat's own directory (layout.ChatDir), else the session's
	if !ok {
		notFound()
		return
	}
	if layout.ValidName(segs[0]) &&
		slices.ContainsFunc(sp.Worktrees, func(wt flowdproto.WorktreeState) bool { return path.Base(wt.Path) == segs[0] }) {
		dir = layout.Worktree(sp.Session.ProjectDir, sp.Session.Name, segs[0])
		name = path.Clean(strings.Join(segs[1:], "/"))
	}
	uid := agentFileUID()
	root, err := openOwnedRoot(s.p(dir), uid)
	if err != nil {
		notFound()
		return
	}
	defer func() { _ = root.Close() }()
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	f, fi, err := openServable(root, name, uid)
	if err == nil && strings.HasSuffix(raw, "/") {
		// A file is no directory: served under a slash, its relative links would resolve below it.
		_ = f.Close()
		notFound()
		return
	}
	if errors.Is(err, errIsDir) {
		if p := r.URL.EscapedPath(); !strings.HasSuffix(p, "/") {
			// Relative links in the index must resolve inside the directory. The Location stays relative (not
			// http.Redirect, which makes it absolute): the preview reaches this route under a path of its own. "./"
			// keeps a name with a colon from reading as a scheme.
			loc := "./" + path.Base(p) + "/"
			if r.URL.RawQuery != "" {
				loc += "?" + r.URL.RawQuery
			}
			h.Set("Location", loc)
			w.WriteHeader(http.StatusFound)
			return
		}
		f, fi, err = openServable(root, path.Join(name, "index.html"), uid)
	}
	if err != nil {
		notFound()
		return
	}
	defer func() { _ = f.Close() }()
	if ext := strings.ToLower(path.Ext(fi.Name())); ext == ".html" || ext == ".htm" {
		h.Set("Content-Type", "text/html; charset=utf-8")
	}
	http.ServeContent(w, r, fi.Name(), fi.ModTime(), f)
}

// openOwnedRoot opens dir, a worktree or a session directory, as an os.Root when it is a real directory (a link at dir
// itself is refused, never followed) that uid owns, checked again on the opened root: a swap between the two checks
// still lands on a directory uid owns.
func openOwnedRoot(dir string, uid int) (*os.Root, error) {
	fi, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() || !layout.OwnedBy(fi, uid) {
		return nil, fmt.Errorf("%s: not a directory of uid %d", dir, uid)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	if fi, err = root.Stat("."); err != nil || !fi.IsDir() || !layout.OwnedBy(fi, uid) {
		_ = root.Close()
		return nil, fmt.Errorf("%s: changed while opened", dir)
	}
	return root, nil
}

var errIsDir = errors.New("a directory")

// maxLinkHops is how many links refuseGit follows for one name.
const maxLinkHops = 40

// refuseGit fails when name, resolved in root link by link, crosses a .git component, leaves root or does not exist.
// It is hygiene, not a boundary: the agent owns the tree and can swap a link between this check and the open.
func refuseGit(root *os.Root, name string) error {
	todo := strings.Split(name, "/")
	var done []string // resolved components, none a link
	hops := 0
	for len(todo) > 0 {
		c := todo[0]
		todo = todo[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			if len(done) == 0 {
				return fmt.Errorf("%s: leaves the directory", name)
			}
			done = done[:len(done)-1]
			continue
		case ".git":
			return fmt.Errorf("%s: in .git", name)
		}
		p := path.Join(path.Join(done...), c)
		fi, err := root.Lstat(p)
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			done = append(done, c)
			continue
		}
		if hops++; hops > maxLinkHops {
			return fmt.Errorf("%s: too many links", name)
		}
		target, err := root.Readlink(p)
		if err != nil {
			return err
		}
		if path.IsAbs(target) {
			return fmt.Errorf("%s: leaves the directory", name)
		}
		todo = append(strings.Split(target, "/"), todo...)
	}
	return nil
}

// openServable opens name in root for reading: a regular file uid owns and not in a .git (refuseGit), else errIsDir
// for a directory, else an error. Non-blocking, so a FIFO planted there cannot hold the request.
func openServable(root *os.Root, name string, uid int) (*os.File, fs.FileInfo, error) {
	if err := refuseGit(root, name); err != nil {
		return nil, nil, err
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	fi, err := f.Stat()
	switch {
	case err != nil:
	case fi.IsDir():
		err = errIsDir
	case !fi.Mode().IsRegular():
		err = fmt.Errorf("%s: not a regular file", name)
	case !layout.OwnedBy(fi, uid):
		err = fmt.Errorf("%s: not owned by uid %d", name, uid)
	default:
		return f, fi, nil
	}
	_ = f.Close()
	return nil, nil, err
}
