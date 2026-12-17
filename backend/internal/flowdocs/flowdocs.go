// Package flowdocs carries Flow's own docs (docs/*.md) inside the flowd binary, so the chat can answer questions
// about Flow from them in the sandbox. go:embed cannot reach outside the module, hence the copy in docs/
// (TestDocsCopyIsTheRepoOne keeps it equal to the repo's, top-level *.md only); flowd writes the set to
// layout.FlowDocs at every start.
package flowdocs

import (
	"embed"
	"io/fs"
)

// docs is the copy of the repo's docs/*.md. Only the top level: no docs/ideas, no docs/images.
//
//go:embed docs/*.md
var docs embed.FS

// files is docs at the copy's root: the embedded paths carry their docs/ prefix.
var files = func() fs.FS {
	sub, err := fs.Sub(docs, "docs")
	if err != nil {
		panic(err) // the embed above holds the directory
	}
	return sub
}()

// Files is the embedded set, one markdown file per name.
func Files() fs.FS { return files }
