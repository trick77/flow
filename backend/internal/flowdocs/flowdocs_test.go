package flowdocs

import (
	"io/fs"
	"testing"
)

// The set is readable in a build without docs too: only the image build and `make build` copy them in.
func TestFiles_readable(t *testing.T) {
	if _, err := fs.ReadDir(Files(), "."); err != nil {
		t.Fatal(err)
	}
}
