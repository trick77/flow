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

// filesRoute serves flowdproto.RouteFiles: a file of one of the session's worktrees, read-only, for previews of
// static pages. The first segment of the path names the worktree by its directory name, the rest is the file in it.
// flowd runs as root while the agent owns the session directory and can rewrite the spec, so nothing here trusts
// either: the worktree is the layout's path for the session's (validated) project and name, never the spec's path;
// it must be a real directory, no link, and the agent's (agentUID); every open goes through an os.Root of it (no way
// out by .. or a link); and a file is served only when the agent owns it, checked on the opened file. Whatever else
// is reachable, a root-only file included, answers 404, as do a .git segment, a FIFO or device. Nothing is created.
func (s *Supervisor) filesRoute(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sp, err := s.readSpec(id)
	if err != nil {
		reply(w, nil, err)
		return
	}
	notFound := func() { writeErr(w, http.StatusNotFound, flowdproto.CodeNotFound, "no such file") }
	segs := strings.Split(r.PathValue("path"), "/")
	if !layout.ValidName(segs[0]) || slices.Contains(segs, ".git") ||
		!slices.ContainsFunc(sp.Worktrees, func(wt flowdproto.WorktreeState) bool { return path.Base(wt.Path) == segs[0] }) {
		notFound()
		return
	}
	uid := agentUID()
	root, err := openWorktree(s.p(layout.Worktree(sp.Session.ProjectDir, sp.Session.Name, segs[0])), uid)
	if err != nil {
		notFound()
		return
	}
	defer func() { _ = root.Close() }()
	name := path.Clean(strings.Join(segs[1:], "/"))
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	f, fi, err := openServable(root, name, uid)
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

// openWorktree opens dir as an os.Root when it is a real directory (a link at dir itself is refused, never followed)
// that uid owns, checked again on the opened root: a swap between the two checks still lands on a directory uid owns.
func openWorktree(dir string, uid int) (*os.Root, error) {
	fi, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() || !ownedBy(fi, uid) {
		return nil, fmt.Errorf("%s: not a directory of uid %d", dir, uid)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	if fi, err = root.Stat("."); err != nil || !fi.IsDir() || !ownedBy(fi, uid) {
		_ = root.Close()
		return nil, fmt.Errorf("%s: changed while opened", dir)
	}
	return root, nil
}

var errIsDir = errors.New("a directory")

// openServable opens name in root for reading: a regular file uid owns, else errIsDir for a directory, else an
// error. Non-blocking, so a FIFO planted in the worktree cannot hold the request.
func openServable(root *os.Root, name string, uid int) (*os.File, fs.FileInfo, error) {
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
	case !ownedBy(fi, uid):
		err = fmt.Errorf("%s: not owned by uid %d", name, uid)
	default:
		return f, fi, nil
	}
	_ = f.Close()
	return nil, nil, err
}

// ownedBy: fi's owner is uid; false when the platform does not say.
func ownedBy(fi fs.FileInfo, uid int) bool { return owner(fi) == uid }
