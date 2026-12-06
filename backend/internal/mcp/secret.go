package mcp

import (
	"context"
	"encoding/json"
	"os"

	"github.com/trick77/flow/internal/layout"
)

const requestSecretDescription = "Ask the owner for a secret only they know (a password, token, key or PIN); " +
	"they type it into a field in Flow. Returns the path of a file holding the value: use it by reference, never " +
	"print the value."

const (
	secretBadName    = "The name must be lowercase letters, digits, `.`, `_` or `-`, at most 63 characters."
	secretNoSession  = "This session cannot receive secrets."
	secretNotGranted = "No secret was provided. Continue without it or stop; do not ask for it in chat." //nolint:gosec // a message, not a credential
)

// secretGranted is the answer on success: where the value lies and how to handle it, paid for only by a session
// that calls the tool.
func secretGranted(path string) string {
	return "The secret is in " + path + ".\n\n" +
		"Use the value by reference only, e.g. `\"$(cat " + path + ")\"` in a command or the path as a file " +
		"argument. Never print, echo, log or copy it or any part of it, never write it into a repository file, " +
		"never read the file just to look at it. White space around the value was dropped; a value of several " +
		"lines ends in one newline. The file lasts until this session stops. If it is gone or the value does not " +
		"work, call request_secret again; never ask for a secret in chat."
}

// requestSecretTool reports where the owner's value for a secret landed. The tool itself asks nobody: the agent's
// permission step asks the owner before the call is let through. Flow has flowd stage the value for the request
// (layout.SecretPendingFile), and the session's host moves it to layout.SecretFile when it accepts the reply, before
// the agent hears the allow. The handler only checks that the file is there and never opens it; a call let through
// without the owner's value finds no file and yields no path (fail closed).
func (s *server) requestSecretTool() tool {
	return tool{
		name:        "request_secret",
		description: requestSecretDescription,
		inputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name": map[string]any{"type": "string", "description": "File name for the secret: " +
					"lowercase letters, digits, `.`, `_`, `-`, e.g. `npm-token`."},
				"purpose": map[string]any{"type": "string", "description": "One sentence the owner reads: what " +
					"the secret is and why you need it."},
			},
			"required": []string{"name", "purpose"},
		},
		// Measured on Claude Code 2.1.336 / SDK 0.3.336: with this the permission callback fires for the call in
		// every mode Flow maps, bypassPermissions (full access) included, although the SDK warns there that
		// canUseTool is not invoked for ordinary calls; without it the call would be let through unasked. OpenCode
		// asks through a permission rule its adapter sets. No readOnlyHint: that would let the call pass without
		// the owner.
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
			return secretGranted(path), false
		},
	}
}
