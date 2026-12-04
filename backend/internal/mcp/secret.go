package mcp

import (
	"context"
	"encoding/json"
	"os"

	"github.com/trick77/flow/internal/layout"
)

const requestSecretDescription = "Ask the owner for a secret only they know (a password, token, key or PIN). The " +
	"owner types it into a field in Flow; it never appears in the chat. On success you get the path of a file " +
	"holding the value. Use it by reference only, e.g. `\"$(cat <path>)\"` inside a command or the path as a " +
	"tool's file argument. Never print, echo, log or copy the value, never write it into a repository file, and " +
	"never read the file just to look at it. The file lasts until this session stops; if it is gone, ask again. If " +
	"the owner declines, continue without it or stop; do not ask for it in chat."

const (
	secretBadName    = "The name must be lowercase letters, digits, `.`, `_` or `-`, at most 63 characters."
	secretNoSession  = "This session cannot receive secrets."
	secretNotGranted = "No secret was provided." //nolint:gosec // a message, not a credential
)

// requestSecretTool reports where the owner's value for a secret landed. The tool itself asks nobody: the agent's
// permission step asks the owner before the call is let through, and Flow has flowd write the value to
// layout.SecretFile by then. The handler only checks that the file is there and never opens it; a call let through
// without the owner's value finds no file and yields no path (fail closed).
func (s *server) requestSecretTool() tool {
	return tool{
		name:        "request_secret",
		description: requestSecretDescription,
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name": map[string]any{"type": "string", "description": "A short file name for the secret: " +
					"lowercase letters, digits, `.`, `_`, `-`, e.g. `npm-token`."},
				"purpose": map[string]any{"type": "string", "description": "One sentence the owner reads: what " +
					"the secret is and what you need it for."},
			},
			"required": []string{"name", "purpose"},
		},
		// Measured on Claude Code 2.1.336: this makes the permission callback fire for the call in plan and in auto
		// mode too, where it would otherwise be let through unasked. OpenCode asks through a permission rule its
		// adapter sets. No readOnlyHint: that would let the call pass without the owner.
		meta: map[string]any{"anthropic/requiresUserInteraction": true},
		call: func(_ context.Context, args, _ json.RawMessage) (string, bool) {
			// purpose is for the owner: the permission step shows it, the handler has no use for it.
			var a struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(args, &a)
			if !layout.ValidName(a.Name) {
				return secretBadName, true
			}
			if s.sessionID == "" {
				return secretNoSession, true
			}
			path := s.secretFile(s.sessionID, a.Name)
			fi, err := os.Lstat(path)
			if err != nil || !fi.Mode().IsRegular() {
				return secretNotGranted, true
			}
			return "The secret is in " + path + ". Use it by reference; do not print it.", false
		},
	}
}
