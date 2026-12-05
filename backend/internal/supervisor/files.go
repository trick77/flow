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
)

// filesRoute serves flowdproto.RouteFiles: a file of one of the session's worktrees, read-only, for previews of
// static pages. The first segment of the path names the worktree by its directory name, the rest is the file in it.
// flowd runs as root and the worktree belongs to the agent, so every open goes through an os.Root of the worktree (no
// way out by .. or a link), nothing is created, and what is not plainly a file of the worktree answers 404: a .git
// segment, a FIFO or device, a hard link to a file another user owns.
func (s *Supervisor) filesRoute(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sp, err := s.readSpec(id)
	if err != nil {
		reply(w, nil, err)
		return
	}
	notFound := func() { writeErr(w, http.StatusNotFound, flowdproto.CodeNotFound, "no such file") }
	segs := strings.Split(r.PathValue("path"), "/")
	if segs[0] == "" || slices.Contains(segs, ".git") {
		notFound()
		return
	}
	i := slices.IndexFunc(sp.Worktrees, func(wt flowdproto.WorktreeState) bool { return path.Base(wt.Path) == segs[0] })
	if i < 0 {
		notFound()
		return
	}
	root, err := os.OpenRoot(s.p(sp.Worktrees[i].Path))
	if err != nil {
		notFound()
		return
	}
	defer func() { _ = root.Close() }()
	name := path.Clean(strings.Join(segs[1:], "/"))
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	f, fi, err := openServable(root, name)
	if errors.Is(err, errIsDir) {
		if p := r.URL.EscapedPath(); !strings.HasSuffix(p, "/") {
			// Relative links in the index must resolve inside the directory. The Location stays relative (not
			// http.Redirect, which makes it absolute): the preview reaches this route under a path of its own.
			loc := path.Base(p) + "/"
			if r.URL.RawQuery != "" {
				loc += "?" + r.URL.RawQuery
			}
			h.Set("Location", loc)
			w.WriteHeader(http.StatusFound)
			return
		}
		f, fi, err = openServable(root, path.Join(name, "index.html"))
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

var errIsDir = errors.New("a directory")

// openServable opens name in root for reading: a regular file, else errIsDir for a directory, else an error. Non-
// blocking, so a FIFO planted in the worktree cannot hold the request.
func openServable(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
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
	case foreignLink(root, fi):
		err = fmt.Errorf("%s: a hard link to a file the worktree's owner does not own", name)
	default:
		return f, fi, nil
	}
	_ = f.Close()
	return nil, nil, err
}

// foreignLink: fi has more than one name and an owner other than the worktree's, the shape of a root-only file linked
// into the worktree.
func foreignLink(root *os.Root, fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Nlink == 1 {
		return false
	}
	di, err := root.Stat(".")
	if err != nil {
		return true
	}
	dst, ok := di.Sys().(*syscall.Stat_t)
	return !ok || dst.Uid != st.Uid
}
