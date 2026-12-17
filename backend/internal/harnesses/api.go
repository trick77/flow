// Package harnesses is the harnesses area: the agent CLIs this release pins, the newest upstream versions and whether
// the one sandbox still runs older ones.
package harnesses

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/harness"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/sandboxes"
)

// names are the harnesses' display names.
var names = map[string]string{harness.Claude: "Claude Code", harness.OpenCode: "OpenCode"}

// Sandboxes reads the sandbox row, sandboxes.ErrNotFound when there is none; sandboxes.SQL satisfies it.
type Sandboxes interface {
	Get(ctx context.Context) (sandboxes.Sandbox, error)
}

// API implements httpapi.Harnesses.
type API struct {
	Upstream   *Upstream
	Sandboxes  Sandboxes
	SDKVersion string // read once at start
}

var _ httpapi.Harnesses = (*API)(nil)

// ListHarnesses implements httpapi.Harnesses.
func (a *API) ListHarnesses(w http.ResponseWriter, r *http.Request) {
	out, err := a.List(r.Context())
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// List is the harnesses this release pins in harness.IDs order, each with the newest upstream version and whether
// the sandbox still runs an older one.
func (a *API) List(ctx context.Context) ([]apitypes.Harness, error) {
	// No row: nothing reported, nothing outdated.
	sb, err := a.Sandboxes.Get(ctx)
	if errors.Is(err, sandboxes.ErrNotFound) {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	latest := a.Upstream.Latest(ctx)
	out := make([]apitypes.Harness, 0, len(harness.IDs))
	for _, id := range harness.IDs {
		h := apitypes.Harness{ID: id, Name: names[id], Pinned: harness.Pins[id]}
		if v, ok := latest[id]; ok {
			h.Latest, h.CheckedAt, h.UpdateAvailable = v.Version, &v.CheckedAt, harness.Older(h.Pinned, v.Version)
		}
		// A failed sandbox counts too: its instance may still run, and a Rebuild is what brings it up to date.
		if harness.Older(sb.Harnesses[id], h.Pinned) {
			h.Outdated = true
		}
		if id == harness.Claude {
			h.SdkVersion = a.SDKVersion
		}
		out = append(out, h)
	}
	return out, nil
}

// SDKVersion reads the Claude Agent SDK's version from the sidecar bundle dir
// (node_modules/@anthropic-ai/claude-agent-sdk/package.json, field version); "" when unreadable.
func SDKVersion(sidecarDir string) string {
	p := filepath.Join(sidecarDir, "node_modules", "@anthropic-ai", "claude-agent-sdk", "package.json")
	b, err := os.ReadFile(p) //nolint:gosec // a file of the configured sidecar directory
	if err != nil {
		return ""
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(b, &pkg) != nil {
		return ""
	}
	return pkg.Version
}
