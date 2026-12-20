package flowdproto

import (
	"net/http"
	"strings"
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

// A PDF by its bytes is one, text that only claims to be one is not; each type is bounded by its own limit, and
// MaxAttachmentAny bounds a body or a read before its type is known.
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
		{"image/webp", MaxAttachment},
		{"", MaxAttachment},
	} {
		if got := AttachmentLimit(c.mediaType); got != c.want {
			t.Errorf("AttachmentLimit(%q) = %d, want %d", c.mediaType, got, c.want)
		}
	}
	if MaxAttachmentAny != max(MaxAttachment, MaxAttachmentPDF) {
		t.Errorf("MaxAttachmentAny = %d, want %d", MaxAttachmentAny, max(MaxAttachment, MaxAttachmentPDF))
	}
}

func TestCompatible(t *testing.T) {
	for _, c := range []struct {
		min, max int
		want     bool
	}{{2, 2, true}, {1, 1, false}, {2, 3, true}, {3, 4, false}, {0, 0, false}, {1, 5, true}} {
		if got := Compatible(Hello{MinProtocol: c.min, Protocol: c.max}); got != c.want {
			t.Errorf("Compatible(%d..%d) = %v", c.min, c.max, got)
		}
	}
}

// The route constants are net/http patterns: a mux takes them all without a conflict.
func TestRoutesAreServeMuxPatterns(t *testing.T) {
	mux := http.NewServeMux()
	for _, r := range []string{RouteHello, RouteEnv, RouteRepos, RouteSessionPut, RouteSessionGet,
		RouteSessionDelete, RouteSessionEnd, RouteCommands, RouteEvents, RouteDiff, RouteControl, RouteControlReply,
		RouteTerminalPut, RouteTerminalAttach, RouteTerminalDelete, RoutePort, RoutePorts, RouteStats, RouteJobPut, RouteJobGet,
		RouteJobLog, RouteJournal, RouteSecretPut, RouteSecretDelete,
		RoutePreviewLogPut, RoutePreviewLogDrop, RouteFlakyTestsPut} {
		if !strings.Contains(r, "/v1/") {
			t.Errorf("%q is outside /v1", r)
		}
		mux.HandleFunc(r, func(http.ResponseWriter, *http.Request) {})
	}
}
