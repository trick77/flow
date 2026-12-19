package claude

import (
	"errors"

	"github.com/trick77/flow/internal/event"
)

// ParseDraft is parseDraft for tests of the real sidecar's output.
func ParseDraft(line []byte) (event.EventDraft, error) {
	d, why := parseDraft(line)
	if why != "" {
		return d, errors.New("draft refused: " + why)
	}
	return d, nil
}
