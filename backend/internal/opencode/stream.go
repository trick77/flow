package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// MaxFrame is the largest event frame Next accepts: a frame past it is refused instead of growing the buffer
// without bound. A stream takes it when it opens; a test sets its own stream's limit instead.
const MaxFrame = 8 << 20

// ErrBadFrame is a frame whose envelope does not decode. Next returns it and the stream stays usable: one bad frame
// from the server must not end the session's stream. It carries the frame's length, never any of its bytes.
var ErrBadFrame = errors.New("opencode: event frame is not a JSON object")

// Envelope is one /api/event frame, its fields lifted out of the JSON so a caller can route on them without
// decoding the frame twice. Data and Raw are the frame's own bytes.
type Envelope struct {
	ID        string
	Created   int64
	Type      string
	SessionID string
	Data      json.RawMessage
	Raw       json.RawMessage
}

// Stream is the server's event stream. It has no replay: only frames after the connect arrive.
type Stream struct {
	body   io.ReadCloser
	r      *bufio.Reader
	cancel context.CancelFunc
	// maxFrame is the largest frame this stream accepts; 0 means MaxFrame (limit).
	maxFrame int
}

// limit is the largest frame this stream accepts: its own maxFrame, MaxFrame when none was set.
func (s *Stream) limit() int {
	if s.maxFrame == 0 {
		return MaxFrame
	}
	return s.maxFrame
}

// Events opens the event stream. The stream itself has no deadline (it lives until ctx ends); only the wait for
// the response headers is bounded by the client's call timeout.
func (c *Client) Events(ctx context.Context) (*Stream, error) {
	ctx, cancel := context.WithCancel(ctx)
	req, err := c.request(ctx, http.MethodGet, "/api/event", nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	timeout := c.callTimeout()
	stop := time.AfterFunc(timeout, cancel)
	resp, err := c.http.Do(req)
	if !stop.Stop() {
		// The deadline won the race with the headers: the stream's context is done and its body unusable.
		if err == nil {
			_ = resp.Body.Close()
			err = fmt.Errorf("opencode: no event stream headers within %s", timeout)
		}
		cancel()
		return nil, err
	}
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		err := decodeError(resp)
		_ = resp.Body.Close()
		cancel()
		return nil, err
	}
	return &Stream{body: resp.Body, r: bufio.NewReader(resp.Body), cancel: cancel, maxFrame: MaxFrame}, nil
}

// Next returns the next frame with data, skipping the heartbeats and the frames that carry none. It ends with
// io.EOF once the server closed the stream. A frame whose envelope does not decode returns ErrBadFrame; the stream
// stays usable for the frames after it.
func (s *Stream) Next() (Envelope, error) {
	for {
		env, ok, err := s.frame()
		if err != nil {
			return Envelope{}, err
		}
		if ok {
			return env, nil
		}
	}
}

// readLine returns the next line without its line end. The reader's chunks are appended instead of the whole line
// being read into one allocation, and a line past MaxFrame is refused.
func (s *Stream) readLine() (string, error) {
	var b []byte
	for {
		chunk, err := s.r.ReadSlice('\n')
		b = append(b, chunk...)
		if len(b) > s.limit() {
			return "", fmt.Errorf("opencode: event frame line over %d bytes", s.limit())
		}
		if err == nil {
			line := strings.TrimSuffix(string(b), "\n")
			return strings.TrimSuffix(line, "\r"), nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			// A line the server cut off mid-way is not dispatched: an event only ends on a blank line.
			return "", err
		}
	}
}

func (s *Stream) frame() (Envelope, bool, error) {
	var data []byte
	for {
		line, err := s.readLine()
		if err != nil {
			return Envelope{}, false, err
		}
		switch {
		case line == "":
			// A blank line ends the frame; one with no data field carries nothing but a comment did.
			if len(data) == 0 {
				continue
			}
			return s.envelope(data)
		case strings.HasPrefix(line, ":"):
			continue // a heartbeat or another comment
		}
		field, value, _ := strings.Cut(line, ":")
		if field != "data" {
			continue // event, id and retry are not this stream's, its frames name their own type
		}
		if len(data) > 0 {
			data = append(data, '\n')
		}
		data = append(data, strings.TrimPrefix(value, " ")...)
		if len(data) > s.limit() {
			return Envelope{}, false, fmt.Errorf("opencode: event frame over %d bytes", s.limit())
		}
	}
}

func (s *Stream) envelope(data []byte) (Envelope, bool, error) {
	var wire struct {
		ID      string          `json:"id"`
		Created int64           `json:"created"`
		Type    string          `json:"type"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return Envelope{}, false, fmt.Errorf("%w: %d bytes", ErrBadFrame, len(data))
	}
	env := Envelope{
		ID:      wire.ID,
		Created: wire.Created,
		Type:    wire.Type,
		Data:    wire.Data,
		Raw:     data,
	}
	// Many frames bind to no session (mcp.status.changed, provider.updated, ...): the id stays empty here and the
	// caller decides what to do with that.
	var d struct {
		SessionID string `json:"sessionID"`
	}
	if len(wire.Data) > 0 {
		_ = json.Unmarshal(wire.Data, &d)
	}
	env.SessionID = d.SessionID
	return env, true, nil
}

// Close ends the stream and releases its response body.
func (s *Stream) Close() error {
	s.cancel()
	return s.body.Close()
}
