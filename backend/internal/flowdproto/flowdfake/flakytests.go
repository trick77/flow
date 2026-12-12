package flowdfake

import (
	"context"
	"fmt"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// PutFlakyTests implements flowdproto.API: the text is kept in memory per project directory (FlakyTests), refused as
// the real flowd refuses it, but for the directory's existence, which the fake does not know.
func (f *Fake) PutFlakyTests(_ context.Context, projectDir string, text []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !layout.ValidProjectDir(projectDir) {
		return fmt.Errorf("%w: project dir %q", flowdproto.ErrInvalid, projectDir)
	}
	if len(text) > flowdproto.MaxFlakyTests {
		return fmt.Errorf("%w: flaky tests of %s: %d bytes", flowdproto.ErrInvalid, projectDir, len(text))
	}
	if f.flakyTests == nil {
		f.flakyTests = map[string]string{}
	}
	f.flakyTests[projectDir] = string(text)
	return nil
}

// FlakyTests returns the project's file as PutFlakyTests last wrote it.
func (f *Fake) FlakyTests(projectDir string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.flakyTests[projectDir]
	return t, ok
}
