// Package flowdocs carries Flow's own docs (docs/*.md) inside the flowd binary, so the chat can answer questions
// about Flow from them in the sandbox; flowd writes the set to layout.FlowDocs at every start. go:embed cannot reach
// outside the module: the image build (backend/Containerfile) and `make build` copy the repo's top-level docs/*.md
// into docs/ here, which git ignores. A plain `go build` or `go test` embeds no docs.
package flowdocs

import (
	"embed"
	"io/fs"
)

// docs holds the copied files. all: takes in .gitkeep, without which a fresh clone's directory would match nothing
// and not compile.
//
//go:embed all:docs
var docs embed.FS

// files is docs at the directory's root: the embedded paths carry their docs/ prefix.
var files = func() fs.FS {
	sub, err := fs.Sub(docs, "docs")
	if err != nil {
		panic(err) // the embed above holds the directory
	}
	return sub
}()

// Files is the embedded set: one markdown file per name, beside .gitkeep; no *.md in a build without docs.
func Files() fs.FS { return files }
