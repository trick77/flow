package apphub

import (
	"slices"
	"testing"
)

// A full buffer ends a SubscribeOrClose subscription, what was queued still readable and cancel still safe; a
// Subscribe one only loses the value and gets the next.
func TestPublish_overflow(t *testing.T) {
	h := New[int](Options{Buffer: 1})
	lossy, cancelLossy, _ := h.Subscribe("")
	strict, cancelStrict, _ := h.SubscribeOrClose("")
	h.Publish(1)
	h.Publish(2)
	if n := h.Len(); n != 1 {
		t.Fatalf("%d subscriptions after the overflow, want the lossy one", n)
	}
	var got []int
	for v := range strict {
		got = append(got, v)
	}
	if !slices.Equal(got, []int{1}) {
		t.Errorf("the closed subscriber read %v, want what was queued", got)
	}
	cancelStrict()
	if v := <-lossy; v != 1 {
		t.Errorf("the lossy subscriber read %d first", v)
	}
	h.Publish(3)
	if v, ok := <-lossy; !ok || v != 3 {
		t.Errorf("the lossy subscriber read %d, %t after its overflow, want 3", v, ok)
	}
	cancelLossy()
}
