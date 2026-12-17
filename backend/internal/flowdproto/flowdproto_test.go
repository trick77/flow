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
	limits := map[string]int{"maxBytes": MaxAttachment, "maxCount": MaxAttachments, "maxTotalBytes": MaxAttachmentsTotal}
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
