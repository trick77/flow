package flowdfake

import (
	"bytes"
	"context"
	"fmt"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// SetTaskOutput sets the output a session's background task wrote so far; nil forgets it.
func (f *Fake) SetTaskOutput(sessionID, taskID string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.taskOutputs == nil {
		f.taskOutputs = map[string][]byte{}
	}
	if data == nil {
		delete(f.taskOutputs, sessionID+"/"+taskID)
		return
	}
	f.taskOutputs[sessionID+"/"+taskID] = bytes.Clone(data)
}

// TaskOutput implements flowdproto.API over SetTaskOutput's outputs; TaskOutputErr, when set, fails it instead.
func (f *Fake) TaskOutput(_ context.Context, sessionID, taskID string, offset int64) (flowdproto.TaskOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.TaskOutputErr != nil {
		return flowdproto.TaskOutput{}, f.TaskOutputErr
	}
	if !layout.ValidName(sessionID) || taskID == "" {
		return flowdproto.TaskOutput{}, fmt.Errorf("%w: task id", flowdproto.ErrInvalid)
	}
	data, ok := f.taskOutputs[sessionID+"/"+taskID]
	if !ok {
		return flowdproto.TaskOutput{}, fmt.Errorf("%w: task %s", flowdproto.ErrNotFound, taskID)
	}
	size := int64(len(data))
	start, n, truncated := flowdproto.TaskOutputSpan(size, offset)
	return flowdproto.TaskOutput{Data: bytes.Clone(data[start : start+n]), Offset: start, Size: size,
		Truncated: truncated}, nil
}
