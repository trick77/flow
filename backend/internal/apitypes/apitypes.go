// Package apitypes holds the browser API's request and response types, generated from api/openapi.json
// (apitypes.gen.go), the error value handlers return, and the checks of values several areas take (model ids).
package apitypes

import (
	"errors"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The catalog ids of the fixed compositions; not model ids. Orchestrated implements in a Claude subagent,
// OrchestratedOpencode and OrchestratedMimo in OpenCode sessions the orchestrator starts, on DeepSeek and MiMo.
const (
	Orchestrated         = "orchestrated"
	OrchestratedOpencode = "orchestrated-opencode"
	OrchestratedMimo     = "orchestrated-mimo"
)

// TitleMaxBytes bounds a session title, whether the owner gave it, it was derived from the first message or the
// helper model named it.
const TitleMaxBytes = 80

// CutBytes is s cut to at most n bytes on a rune boundary: a cut string stays valid UTF-8 when s was.
func CutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Clean reports whether text has no control character (it reaches the log, the spec and the agent), C1 included, and
// no bidi control or invisible formatting character: a title or model id that reads other than it is stored.
func Clean(text string) bool {
	return !strings.ContainsFunc(text, func(r rune) bool {
		return r < 0x20 || (r >= 0x7f && r <= 0x9f) || invisible(r)
	})
}

// invisible: the bidi controls (embeddings, overrides, isolates, marks), zero-width space, word joiner and BOM. The
// zero-width (non-)joiners stay: emoji sequences and Persian or Indic script need them.
func invisible(r rune) bool {
	return (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0x200e || r == 0x200f ||
		r == 0x200b || r == 0x2060 || r == 0xfeff
}

// ValidModel reports whether m is a model id as the agent gets it (the spec, every turn.started, setModel): at most
// 200 bytes, no white space, no control or invisible character (Clean). Syntax only: the agent catalog is not a closed
// list. Session creation and update share it.
func ValidModel(m string) bool {
	return m != "" && len(m) <= 200 && !strings.ContainsFunc(m, unicode.IsSpace) && Clean(m)
}

// ValidDefaultModel reports whether m is a default model as the owner's profile and a project store it: empty (none),
// or anything ValidModel accepts, which includes Orchestrated. Syntax only: a stored default is not checked against
// the catalog or a provider.
func ValidDefaultModel(m string) bool {
	return m == "" || ValidModel(m)
}

// Error is a value of the generated Error schema that is also a Go error, so a handler can return it.
func (e *Error) Error() string {
	if e.Detail != "" {
		return string(e.Code) + ": " + e.Detail
	}
	return string(e.Code)
}

// Fail returns an *Error with code and an optional detail for logs.
func Fail(code ErrorCode, detail string) *Error { return &Error{Code: code, Detail: detail} }

// Invalid returns an invalid_request *Error naming the request field at fault.
func Invalid(field string) *Error { return &Error{Code: ErrorCodeInvalidRequest, Field: field} }

// OrSandboxUnavailable passes an *Error through and makes any other error sandbox_unavailable (nil stays nil).
func OrSandboxUnavailable(err error) error {
	var ae *Error
	if err == nil || errors.As(err, &ae) {
		return err
	}
	return Fail(ErrorCodeSandboxUnavailable, err.Error())
}

// Status is the HTTP status that goes with an error code.
func (c ErrorCode) Status() int {
	switch c {
	case ErrorCodeNotImplemented:
		return http.StatusNotImplemented
	case ErrorCodeUnauthenticated:
		return http.StatusUnauthorized
	case ErrorCodeForbidden, ErrorCodePreviewOrigin:
		return http.StatusForbidden
	case ErrorCodeNotFound:
		return http.StatusNotFound
	case ErrorCodeInvalidRequest, ErrorCodeModeAboveCap, ErrorCodeScheduleNotUnderstood, ErrorCodeScheduleTooOften,
		ErrorCodeScheduleNeverRuns:
		return http.StatusBadRequest
	case ErrorCodeUpstream:
		return http.StatusBadGateway
	case ErrorCodeSandboxUnavailable, ErrorCodeSandboxNetworkMissing:
		return http.StatusServiceUnavailable
	case ErrorCodeInternal:
		return http.StatusInternalServerError
	case ErrorCodeTooManySessions:
		return http.StatusTooManyRequests
	default:
		// conflict and the state errors: the request was fine, the target's state refuses it.
		return http.StatusConflict
	}
}
