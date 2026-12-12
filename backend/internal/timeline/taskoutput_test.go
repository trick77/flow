package timeline

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
)

// taskOutputGet reads the task output route of the rig's session through its own server.
func taskOutputGet(t *testing.T, r *rig, task string) (int, []byte) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /s/{sessionId}/tasks/{taskId}/output", r.api.ReadTaskOutput)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/s/" + r.id + "/tasks/" + task + "/output")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// The bytes come base64 encoded; without an offset the last page, truncated when more came before it.
func TestReadTaskOutput(t *testing.T) {
	r := newRig(t)
	data := bytes.Repeat([]byte("0123456789"), 7000) // 70000 bytes
	data[len(data)-1] = 0xff                         // not UTF-8: bytes, not text
	r.fake.SetTaskOutput(r.id, "b30guf4k9", data)

	code, b := taskOutputGet(t, r, "b30guf4k9")
	var out apitypes.TaskOutput
	if code != http.StatusOK || json.Unmarshal(b, &out) != nil {
		t.Fatalf("status %d: %s", code, b)
	}
	got, err := base64.StdEncoding.DecodeString(out.Data)
	if err != nil {
		t.Fatal(err)
	}
	start := int64(len(data) - flowdproto.TaskOutputPage)
	if out.Offset != start || out.Size != int64(len(data)) || !out.Truncated || !bytes.Equal(got, data[start:]) {
		t.Fatalf("tail: offset %d size %d truncated %v, %d bytes", out.Offset, out.Size, out.Truncated, len(got))
	}
}

func TestReadTaskOutputErrors(t *testing.T) {
	r := newRig(t)
	for _, c := range []struct {
		name, task string
		err        error
		stopped    bool
		status     int
		code       apitypes.ErrorCode
	}{
		{name: "flowd without the route", task: "b1", err: fmt.Errorf("%w: flowd has no route", flowdclient.ErrUnsupported),
			status: http.StatusNotImplemented, code: apitypes.ErrorCodeNotImplemented},
		{name: "stopped sandbox", task: "b1", stopped: true, status: http.StatusServiceUnavailable,
			code: apitypes.ErrorCodeSandboxUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			r.fake.TaskOutputErr = c.err
			ensures := r.sb.set(c.stopped)
			code, b := taskOutputGet(t, r, c.task)
			if code != c.status || !strings.Contains(string(b), `"`+string(c.code)+`"`) {
				t.Fatalf("got %d %s, want %d %s", code, b, c.status, c.code)
			}
			if r.sb.count() != ensures {
				t.Fatal("the read started the sandbox")
			}
		})
	}
}
