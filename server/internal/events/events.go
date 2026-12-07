// Package events is the server-sent-events hub.
package events

import (
	"encoding/json"
	"fmt"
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

// Publish sends an event to every subscriber whose buffer has room.
func (h *Hub) Publish(typ string, data any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.publishLocked(typ, data)
}

// PublishSampled is Publish, but at most one event per type every SampleEvery.
func (h *Hub) PublishSampled(typ string, data any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.Now()
	if last, ok := h.last[typ]; ok && now.Sub(last) < h.SampleEvery {
		return
	}
	h.last[typ] = now
	h.publishLocked(typ, data)
}

func (h *Hub) publishLocked(typ string, data any) {
	if len(h.subs) == 0 {
		return
	}
	b, err := json.Marshal(data)
	if err != nil {
		return
	}
	for ch := range h.subs {
		select {
		case ch <- Event{typ, b}:
		default: // full: drop for this subscriber
		}
	}
}

// ServeSSE streams events to one client, starting with first.
func (h *Hub) ServeSSE(w http.ResponseWriter, r *http.Request, first Event) {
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
	write(first)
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
