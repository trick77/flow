package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/webpush"
)

// heldSender holds every send of the note titled hold until release closes, telling entered at the first.
type heldSender struct {
	hold    string
	entered chan struct{}
	release chan struct{}
	once    sync.Once

	mu     sync.Mutex
	titles []string
}

func (h *heldSender) PublicKey() string { return serverKey }

func (h *heldSender) Send(_ context.Context, _ webpush.Subscription, msg webpush.Message) error {
	var p payload
	_ = json.Unmarshal(msg.Payload, &p)
	if p.Title == h.hold {
		h.once.Do(func() { close(h.entered) })
		<-h.release
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.titles = append(h.titles, p.Title)
	return nil
}

// With the worker busy and maxQueue notes waiting, a new note pushes out the oldest waiting one; the notes that
// stay reach the push service in the order Notify took them.
func TestNotify_queue(t *testing.T) {
	f := newFixture(t)
	h := &heldSender{hold: "busy", entered: make(chan struct{}), release: make(chan struct{})}
	f.svc.Sender = h
	f.svc.Notify(Note{Kind: KindTurnDone, Title: "busy"})
	<-h.entered // the worker holds "busy": nothing of it waits
	for i := range maxQueue + 1 {
		f.svc.Notify(Note{Kind: KindTurnDone, Title: fmt.Sprint(i)})
	}
	close(h.release)
	if !f.svc.Wait(waittest.HangGuard) {
		t.Fatal("the sends did not end")
	}
	want := []string{"busy", "busy"}
	for i := 1; i <= maxQueue; i++ {
		want = append(want, fmt.Sprint(i), fmt.Sprint(i))
	}
	if !slices.Equal(h.titles, want) {
		t.Errorf("sent %v", h.titles)
	}
}
