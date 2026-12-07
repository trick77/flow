package timeline

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
)

// taskOutputGet reads the task output route of the rig's session through its own server.
func taskOutputGet(t *testing.T, r *rig, task, query string) (int, []byte) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /s/{sessionId}/tasks/{taskId}/output", r.api.ReadTaskOutput)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/s/" + r.id + "/tasks/" + task + "/output" + query)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func errorCode(t *testing.T, b []byte) apitypes.ErrorCode {
	t.Helper()
	var e struct {
		Code apitypes.ErrorCode `json:"code"`
	}
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatalf("error body %s: %v", b, err)
	}
	return e.Code
}

// The bytes come base64 encoded; without an offset the last page, truncated when more came before it.
func TestReadTaskOutput(t *testing.T) {
	r := newRig(t)
	data := bytes.Repeat([]byte("0123456789"), 7000) // 70000 bytes
	data[len(data)-1] = 0xff                         // not UTF-8: bytes, not text
	r.fake.SetTaskOutput(r.id, "b30guf4k9", data)

	code, b := taskOutputGet(t, r, "b30guf4k9", "")
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, b)
	}
	var out apitypes.TaskOutput
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	got, err := base64.StdEncoding.DecodeString(out.Data)
	if err != nil {
		t.Fatal(err)
	}
	start := int64(len(data) - flowdproto.TaskOutputPage)
	if out.Offset != start || out.Size != int64(len(data)) || !out.Truncated || !bytes.Equal(got, data[start:]) {
		t.Fatalf("tail: offset %d size %d truncated %v, %d bytes", out.Offset, out.Size, out.Truncated, len(got))
	}

	code, b = taskOutputGet(t, r, "b30guf4k9", "?offset=69990")
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, b)
	}
	out = apitypes.TaskOutput{}
	_ = json.Unmarshal(b, &out)
	got, _ = base64.StdEncoding.DecodeString(out.Data)
	if out.Offset != 69990 || out.Truncated || !bytes.Equal(got, data[69990:]) {
		t.Fatalf("offset read: %+v", out)
	}
}

func TestReadTaskOutputErrors(t *testing.T) {
	r := newRig(t)
	for _, c := range []struct {
		name, task, query string
		err               error
		stopped           bool
		status            int
		code              apitypes.ErrorCode
	}{
		{name: "malformed task id", task: "a.b", status: http.StatusBadRequest, code: apitypes.ErrorCodeInvalidRequest},
		{name: "negative offset", task: "b1", query: "?offset=-1", status: http.StatusBadRequest,
			code: apitypes.ErrorCodeInvalidRequest},
		{name: "unknown task", task: "b1", status: http.StatusNotFound, code: apitypes.ErrorCodeNotFound},
		{name: "refused by flowd", task: "b1", err: fmt.Errorf("%w: task id", flowdproto.ErrInvalid),
			status: http.StatusBadRequest, code: apitypes.ErrorCodeInvalidRequest},
		{name: "flowd without the route", task: "b1", err: fmt.Errorf("%w: flowd has no route", flowdclient.ErrUnsupported),
			status: http.StatusNotImplemented, code: apitypes.ErrorCodeNotImplemented},
		{name: "host without the read", task: "b1", err: flowdproto.ErrNotImplemented,
			status: http.StatusNotImplemented, code: apitypes.ErrorCodeNotImplemented},
		{name: "stopped sandbox", task: "b1", stopped: true, status: http.StatusServiceUnavailable,
			code: apitypes.ErrorCodeSandboxUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			r.fake.TaskOutputErr = c.err
			ensures, _ := r.sb.set(c.stopped)
			code, b := taskOutputGet(t, r, c.task, c.query)
			if code != c.status || errorCode(t, b) != c.code {
				t.Fatalf("got %d %s, want %d %s", code, b, c.status, c.code)
			}
			if after, _ := r.sb.counts(); after != ensures {
				t.Fatal("the read started the sandbox")
			}
		})
	}
}
