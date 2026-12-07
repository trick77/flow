package supervisor

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

const (
	taskSession = "0193a8f2-0000-7000-8000-000000000001"
	taskSlug    = "-home-flow-work--sessions-spike"
)

// writeTaskOutput writes a task's output file below root as Claude Code lays it out, under the cwd slug.
func writeTaskOutput(t *testing.T, root, slug, session, task string, data []byte) string {
	t.Helper()
	dir := filepath.Join(root, claudeTasksDir, slug, session, "tasks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, task+".output")
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadClaudeTaskOutputGlob(t *testing.T) {
	root := t.TempDir()
	writeTaskOutput(t, root, taskSlug, taskSession, "b30guf4k9", []byte("hello\n"))
	out, err := readClaudeTaskOutput(root, taskSession, "b30guf4k9", "", -1)
	if err != nil {
		t.Fatal(err)
	}
	if string(out.Data) != "hello\n" || out.Offset != 0 || out.Size != 6 || out.Truncated {
		t.Fatalf("got %+v", out)
	}
	// Another session's task of that id is not this one's.
	if _, err := readClaudeTaskOutput(root, "0193a8f2-0000-7000-8000-000000000002", "b30guf4k9", "", -1); !errors.Is(err,
		flowdproto.ErrNotFound) {
		t.Fatalf("other session: %v", err)
	}
}

// The file the task's end named wins over the glob, which finds two and so none.
func TestReadClaudeTaskOutputFilePreferred(t *testing.T) {
	root := t.TempDir()
	writeTaskOutput(t, root, taskSlug, taskSession, "b1", []byte("named"))
	writeTaskOutput(t, root, "-other-cwd", taskSession, "b1", []byte("other"))
	if _, err := readClaudeTaskOutput(root, taskSession, "b1", "", -1); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Fatalf("two matches: %v", err)
	}
	file := claudeTasksDir + "/" + taskSlug + "/" + taskSession + "/tasks/b1.output"
	out, err := readClaudeTaskOutput(root, taskSession, "b1", file, -1)
	if err != nil || string(out.Data) != "named" {
		t.Fatalf("named file: %q %v", out.Data, err)
	}
}

func TestReadClaudeTaskOutputBadTaskID(t *testing.T) {
	root := t.TempDir()
	for _, id := range []string{"", "B1", "b_1", "../b1", "b1.output", "sh_1"} {
		var ce *codeError
		if _, err := readClaudeTaskOutput(root, taskSession, id, "", -1); !errors.As(err, &ce) ||
			ce.code != flowdproto.CodeInvalid {
			t.Errorf("task id %q: %v", id, err)
		}
	}
	var ce *codeError
	if _, err := readClaudeTaskOutput(root, "../x", "b1", "", -1); !errors.As(err, &ce) ||
		ce.code != flowdproto.CodeInvalid {
		t.Errorf("session id: %v", err)
	}
}

func TestReadClaudeTaskOutputSymlinkRefused(t *testing.T) {
	root := t.TempDir()
	secret := filepath.Join(root, "secret")
	if err := os.WriteFile(secret, []byte("root's"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(writeTaskOutput(t, root, taskSlug, taskSession, "b0", nil))
	if err := os.Symlink(secret, filepath.Join(dir, "b1.output")); err != nil {
		t.Fatal(err)
	}
	if out, err := readClaudeTaskOutput(root, taskSession, "b1", "", -1); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Fatalf("link at the file: %q %v", out.Data, err)
	}
	// A link among the directories: the session's directory of another slug points at a directory holding a file.
	elsewhere := filepath.Join(root, "elsewhere")
	if err := os.MkdirAll(filepath.Join(elsewhere, "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(elsewhere, "tasks", "b2.output"), []byte("root's"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, claudeTasksDir, "-linked"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(root, claudeTasksDir, "-linked", taskSession)); err != nil {
		t.Fatal(err)
	}
	if out, err := readClaudeTaskOutput(root, taskSession, "b2", "", -1); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Fatalf("link among the directories: %q %v", out.Data, err)
	}
	// Not a regular file.
	if err := os.Mkdir(filepath.Join(dir, "b3.output"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := readClaudeTaskOutput(root, taskSession, "b3", "", -1); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Fatalf("directory: %v", err)
	}
}

// A named file that is not this session's task output below the tasks directory is never read; the glob decides.
func TestReadClaudeTaskOutputPathOutsideRefused(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "tmp", taskSession, "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"tmp/b1.output", "tmp/" + taskSession + "/tasks/b1.output"} {
		if err := os.WriteFile(filepath.Join(root, p), []byte("outside"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeTaskOutput(t, root, taskSlug, "0193a8f2-0000-7000-8000-000000000002", "b1", []byte("other session"))
	for _, file := range []string{
		"/tmp/b1.output",
		claudeTasksDir + "/../b1.output",
		claudeTasksDir + "/" + taskSlug + "/0193a8f2-0000-7000-8000-000000000002/tasks/b1.output",
		claudeTasksDir + "/../../tmp/b1.output",
		claudeTasksDir + "/x/../../tmp/" + taskSession + "/tasks/b1.output",
		"relative/" + taskSession + "/tasks/b1.output",
	} {
		if out, err := readClaudeTaskOutput(root, taskSession, "b1", file, -1); !errors.Is(err, flowdproto.ErrNotFound) {
			t.Errorf("file %s: read %q, %v", file, out.Data, err)
		}
	}
}

func TestReadClaudeTaskOutputPages(t *testing.T) {
	root := t.TempDir()
	data := bytes.Repeat([]byte("abcdefghij"), 7000) // 70000 bytes
	writeTaskOutput(t, root, taskSlug, taskSession, "b1", data)
	size := int64(len(data))
	for _, c := range []struct {
		offset, start, n int64
		truncated        bool
	}{
		{offset: -1, start: size - flowdproto.TaskOutputPage, n: flowdproto.TaskOutputPage, truncated: true},
		{offset: 0, start: 0, n: flowdproto.TaskOutputPage},
		{offset: 65536, start: 65536, n: size - 65536},
		{offset: size, start: size, n: 0},
		{offset: size + 100, start: size, n: 0},
	} {
		out, err := readClaudeTaskOutput(root, taskSession, "b1", "", c.offset)
		if err != nil {
			t.Fatal(err)
		}
		if out.Offset != c.start || int64(len(out.Data)) != c.n || out.Size != size || out.Truncated != c.truncated ||
			!bytes.Equal(out.Data, data[c.start:c.start+c.n]) {
			t.Errorf("offset %d: offset %d, %d bytes, size %d, truncated %v", c.offset, out.Offset, len(out.Data),
				out.Size, out.Truncated)
		}
	}
	// A short file read from its end is all of it, not truncated.
	writeTaskOutput(t, root, taskSlug, taskSession, "b2", []byte("short"))
	if out, err := readClaudeTaskOutput(root, taskSession, "b2", "", -1); err != nil || string(out.Data) != "short" ||
		out.Truncated {
		t.Fatalf("short: %+v %v", out, err)
	}
}

func TestReadClaudeTaskOutputMissing(t *testing.T) {
	root := t.TempDir()
	if _, err := readClaudeTaskOutput(root, taskSession, "b1", "", -1); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Fatalf("no tasks directory: %v", err)
	}
	file := claudeTasksDir + "/" + taskSlug + "/" + taskSession + "/tasks/b1.output"
	if _, err := readClaudeTaskOutput(root, taskSession, "b1", file, -1); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Fatalf("named file missing: %v", err)
	}
}
