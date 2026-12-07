// Package events is the server-sent-events hub.
package events

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"
)

// Event is one SSE frame: the event name and its JSON data.
type Event struct {
	Type string
	Data []byte
}

// Hub fans events out to subscribers. A slow subscriber loses events; it never blocks a publisher.
type Hub struct {
	// Now, SampleEvery and KeepAlive are fields so tests can change them; New sets the defaults.
	Now         func() time.Time
	SampleEvery time.Duration
	KeepAlive   time.Duration

	mu   sync.Mutex
	subs map[chan Event]struct{}
	last map[string]time.Time
}

// NewHub returns a Hub that samples at 40 ms per type and sends a keepalive every 25 s.
func NewHub() *Hub {
	return &Hub{Now: time.Now, SampleEvery: 40 * time.Millisecond, KeepAlive: 25 * time.Second,
		subs: map[chan Event]struct{}{}, last: map[string]time.Time{}}
}

// Subscribe returns a buffered channel (256) and a function that unsubscribes.
func (h *Hub) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 256)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

// Subscribers is the number of open subscriptions.
func (h *Hub) Subscribers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// Publish sends an event to every subscriber whose buffer has room.
func (h *Hub) Publish(typ string, data any) {
	if h.Subscribers() == 0 {
		return
	}
	h.send(typ, data)
}

// PublishSampled is Publish, but at most one event per type every SampleEvery.
func (h *Hub) PublishSampled(typ string, data any) {
	h.mu.Lock()
	now := h.Now()
	last, seen := h.last[typ]
	skip := len(h.subs) == 0 || (seen && now.Sub(last) < h.SampleEvery)
	if !skip {
		h.last[typ] = now
	}
	h.mu.Unlock()
	if !skip {
		h.send(typ, data)
	}
}

// send marshals outside the lock, then fans out under it.
func (h *Hub) send(typ string, data any) {
	b, err := json.Marshal(data)
	if err != nil {
		log.Printf("events: cannot marshal %s event: %v", typ, err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- Event{typ, b}:
		default: // full: drop for this subscriber
		}
	}
}

// ServeSSE streams events to one client. It subscribes first and then calls first for the opening
// frame, so no event published in between is missed.
func (h *Hub) ServeSSE(w http.ResponseWriter, r *http.Request, first func() Event) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	ch, cancel := h.Subscribe()
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	write := func(e Event) { fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.Type, e.Data); fl.Flush() }
	write(first())
	keep := time.NewTicker(h.KeepAlive)
	defer keep.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case e := <-ch:
			write(e)
		case <-keep.C:
			fmt.Fprint(w, ": keepalive\n\n")
			fl.Flush()
		}
	}
}
