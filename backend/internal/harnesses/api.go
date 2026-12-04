// Package harnesses is the harnesses area: the agent CLIs this release pins, the newest upstream versions and whether
// the one sandbox still runs older ones.
package harnesses

import (
	"context"
	"encoding/json"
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

// Sandboxes lists the sandbox rows; sandboxes.SQL satisfies it.
type Sandboxes interface {
	List(ctx context.Context) ([]sandboxes.Sandbox, error)
}

// API implements httpapi.Harnesses.
type API struct {
	Upstream   *Upstream
	Sandboxes  Sandboxes
	SDKVersion string // read once at start
}

var _ httpapi.Harnesses = (*API)(nil)

// ListHarnesses implements httpapi.Harnesses, in harness.IDs order.
func (a *API) ListHarnesses(w http.ResponseWriter, r *http.Request) {
	rows, err := a.Sandboxes.List(r.Context())
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	latest := a.Upstream.Latest(r.Context())
	out := make([]apitypes.Harness, 0, len(harness.IDs))
	for _, id := range harness.IDs {
		h := apitypes.Harness{ID: id, Name: names[id], Pinned: harness.Pins[id]}
		if v, ok := latest[id]; ok {
			h.Latest, h.CheckedAt, h.UpdateAvailable = v.Version, &v.CheckedAt, harness.Older(h.Pinned, v.Version)
		}
		for _, sb := range rows {
			// A deleting row's instance is on its way out. A failed one stays in: its instance may still run, and
			// a Rebuild is what brings it up to date.
			if sb.State != sandboxes.StateDeleting && harness.Older(sb.Harnesses[id], h.Pinned) {
				h.Outdated = true
				break
			}
		}
		if id == harness.Claude {
			h.SdkVersion = a.SDKVersion
		}
		out = append(out, h)
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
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
