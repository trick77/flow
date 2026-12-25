package flowdproto

import (
	"testing"

	"github.com/trick77/flow/internal/contractfixture"
)

// The attachment limits are those of contract/fixtures/attachments.jsonl, which the sidecar's and the UI's suites read
// too.
func TestAttachmentLimitsFixture(t *testing.T) {
	limits := map[string]int{"maxBytes": MaxAttachment, "maxPdfBytes": MaxAttachmentPDF, "maxCount": MaxAttachments,
		"maxTotalBytes": MaxAttachmentsTotal}
	type limit struct {
		In  string
		Out int
	}
	for _, c := range contractfixture.Lines[limit](t, "attachments.jsonl") {
		if got, ok := limits[c.In]; !ok || got != c.Out {
			t.Errorf("%s = %d, known %t; want %d", c.In, got, ok, c.Out)
		}
		delete(limits, c.In)
	}
	for name := range limits {
		t.Errorf("fixture carries no limit %s", name)
	}
}

// A PDF by its bytes is one, text that only claims to be one is not; each type is bounded by its own limit.
func TestAttachmentTypeAndLimits(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{string(append([]byte("%PDF-1.4\n"), make([]byte, 64)...)), "application/pdf"},
		{"hello %PDF-1.4", ""},
	} {
		got, ok := AttachmentType([]byte(c.in))
		if got != c.want || ok != (c.want != "") {
			t.Errorf("AttachmentType(%q) = %q, %v; want %q", c.in[:min(len(c.in), 12)], got, ok, c.want)
		}
	}
	for _, c := range []struct {
		mediaType string
		want      int
	}{
		{"application/pdf", MaxAttachmentPDF},
		{"image/png", MaxAttachment},
		{"", MaxAttachment},
	} {
		if got := AttachmentLimit(c.mediaType); got != c.want {
			t.Errorf("AttachmentLimit(%q) = %d, want %d", c.mediaType, got, c.want)
		}
	}
}

func TestCompatible(t *testing.T) {
	for _, c := range []struct {
		min, max int
		want     bool
	}{{2, 2, true}, {1, 1, false}, {2, 3, true}, {3, 4, false}} {
		if got := Compatible(Hello{MinProtocol: c.min, Protocol: c.max}); got != c.want {
			t.Errorf("Compatible(%d..%d) = %v", c.min, c.max, got)
		}
	}
}
