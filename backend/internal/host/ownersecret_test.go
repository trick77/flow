package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/layout"
)

// ownerSecret writes the owner's stored secret name as flowd does: a new file renamed into the directory.
func ownerSecret(t *testing.T, root, name, value string) {
	t.Helper()
	dir := filepath.Join(root, layout.OwnerSecretsDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, ".tmp-1")
	if err := os.WriteFile(tmp, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

// An owner secret stored while the host runs is masked from then on, in logged events and in the live text deltas;
// one stored before the start too.
func TestOwnerSecret_maskedWhenStoredWhileRunning(t *testing.T) {
	const before, later = "owner-s3cret-before", "owner-s3cret-later"
	f := newFake()
	root := t.TempDir()
	ownerSecret(t, root, "first", before)
	r := startCfg(t, Config{LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f, Root: root})
	if _, err := r.h.Command(send(t, "m1", "go")); err != nil {
		t.Fatal(err)
	}
	<-f.got
	f.out <- finished("t1", before)
	isMasked(t, last(t, r.waitKind(event.KindToolFinished, 1), event.KindToolFinished), before)

	f.out <- finished("t2", later)
	isPlain(t, last(t, r.waitKind(event.KindToolFinished, 2), event.KindToolFinished), later)
	ownerSecret(t, root, "second", later)
	f.out <- finished("t3", later)
	isMasked(t, last(t, r.waitKind(event.KindToolFinished, 3), event.KindToolFinished), later)

	frames, cancel := r.h.Subscribe()
	defer cancel()
	<-frames
	for _, p := range pieces("the token is "+later+" and "+before+".\n", 5) {
		r.h.Draft(draft(event.KindAssistantTextDelta, event.AssistantTextDelta{BlockID: "b", Text: p}))
	}
	all := strings.Join(deltaTexts(t, frames, "b"), "")
	if leaks(all, later, 7) || leaks(all, before, 7) || strings.Count(all, "[redacted]") != 2 {
		t.Errorf("live deltas: %q", all)
	}
}
