// Package apphub fans the server's app events out to their readers in the process: the browsers' app streams, and the
// waits that a change wakes. It is Flow's own because kit/sse's hub cannot close one subscriber: a browser that missed
// an event has to reconnect to reload, while a wait that lets its buffer run full must stay subscribed.
package apphub

import "sync"

// DefaultBuffer is a subscriber's channel depth where Options names none, kit/sse's default.
const DefaultBuffer = 32

// Options shapes New. The zero value is a DefaultBuffer deep channel per subscriber.
type Options struct {
	// Buffer is each subscriber's channel depth; 0 means DefaultBuffer.
	Buffer int
}

// Hub fans each published value out to every subscriber; a slow one never stalls the publisher or the others. Safe
// for concurrent use.
type Hub[T any] struct {
	buffer int
	mu     sync.Mutex // also orders every send against every close: none sends on a closed channel
	subs   map[*subscriber[T]]struct{}
	closed bool
}

type subscriber[T any] struct {
	ch              chan T
	closeOnOverflow bool
}

// New returns a hub shaped by o.
func New[T any](o Options) *Hub[T] {
	if o.Buffer <= 0 {
		o.Buffer = DefaultBuffer
	}
	return &Hub[T]{buffer: o.Buffer, subs: map[*subscriber[T]]struct{}{}}
}

// Subscribe opens a lossy subscription: a value published while its buffer is full is dropped for it. It returns the
// channel the values arrive on, and cancel, which ends the subscription and closes the channel (safe to call twice,
// and after the hub closed it). ok is false once the hub is closed. The key is kit/sse's client identity; it only
// feeds caps there, and this hub has none.
func (h *Hub[T]) Subscribe(_ string) (ch <-chan T, cancel func(), ok bool) {
	return h.subscribe(false)
}

// SubscribeOrClose is Subscribe for a reader that must not miss a value unnoticed: a publish that finds its buffer
// full ends the subscription. What was queued can still be read, then the channel is closed.
func (h *Hub[T]) SubscribeOrClose(_ string) (ch <-chan T, cancel func(), ok bool) {
	return h.subscribe(true)
}

func (h *Hub[T]) subscribe(closeOnOverflow bool) (<-chan T, func(), bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, func() {}, false
	}
	s := &subscriber[T]{ch: make(chan T, h.buffer), closeOnOverflow: closeOnOverflow}
	h.subs[s] = struct{}{}
	return s.ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.remove(s)
	}, true
}

// remove ends s unless it has ended already; h.mu is held.
func (h *Hub[T]) remove(s *subscriber[T]) {
	if _, ok := h.subs[s]; !ok {
		return
	}
	delete(h.subs, s)
	close(s.ch)
}

// Publish sends v to every subscriber and never blocks. One whose buffer is full loses v (Subscribe) or its
// subscription (SubscribeOrClose).
func (h *Hub[T]) Publish(v T) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs {
		select {
		case s.ch <- v:
		default:
			if s.closeOnOverflow {
				h.remove(s)
			}
		}
	}
}

// Len is the number of open subscriptions.
func (h *Hub[T]) Len() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// Close ends every subscription, closing its channel; later Subscribe calls are refused and later publishes do
// nothing. Safe to call more than once.
func (h *Hub[T]) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for s := range h.subs {
		h.remove(s)
	}
}
