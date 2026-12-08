package flowdproto

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
)

// The attachment limits are those of contract/fixtures/attachments.jsonl, which the sidecar's and the UI's suites read
// too.
func TestAttachmentLimitsFixture(t *testing.T) {
	data, err := os.ReadFile("../../../contract/fixtures/attachments.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	limits := map[string]int{"maxBytes": MaxAttachment, "maxCount": MaxAttachments, "maxTotalBytes": MaxAttachmentsTotal}
	for line := range bytes.Lines(data) {
		var c struct {
			Fn, In string
			Out    json.RawMessage
		}
		if err := json.Unmarshal(line, &c); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		if c.Fn != "limit" {
			continue
		}
		var want int
		if err := json.Unmarshal(c.Out, &want); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		if got, ok := limits[c.In]; !ok || got != want {
			t.Errorf("%s = %d, known %t; want %d", c.In, got, ok, want)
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
		RouteSessionDelete, RouteCommands, RouteEvents, RouteDiff, RouteControl, RouteControlReply,
		RouteTerminalPut, RouteTerminalAttach, RouteTerminalDelete, RoutePort, RoutePorts, RouteJobPut, RouteJobGet,
		RouteJobLog, RouteJournal, RouteSecretPut, RouteSecretDelete,
		RoutePreviewLogPut, RoutePreviewLogDrop} {
		if !strings.Contains(r, "/v1/") {
			t.Errorf("%q is outside /v1", r)
		}
		mux.HandleFunc(r, func(http.ResponseWriter, *http.Request) {})
	}
}
