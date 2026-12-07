package events

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFullChannelDropsInsteadOfBlocking(t *testing.T) {
	h := NewHub()
	ch, cancel := h.Subscribe()
	defer cancel()
	for i := 0; i < 300; i++ {
		h.Publish("log", map[string]int{"i": i})
	}
	if len(ch) != 256 {
		t.Errorf("buffered %d, want 256", len(ch))
	}
}

func TestSampling(t *testing.T) {
	h := NewHub()
	now := time.Unix(0, 0)
	h.Now = func() time.Time { return now }
	ch, cancel := h.Subscribe()
	defer cancel()
	for i := 0; i < 10; i++ {
		h.PublishSampled("routed", i)
		now = now.Add(10 * time.Millisecond) // 100 ms in total
	}
	h.PublishSampled("exposure", 1) // separate budget per type
	// routed passes at 0, 40 and 80 ms; exposure has its own budget.
	if len(ch) != 4 {
		t.Errorf("got %d events, want 4", len(ch))
	}
}

func TestUnsubscribe(t *testing.T) {
	h := NewHub()
	_, cancel := h.Subscribe()
	cancel()
	h.Publish("log", 1) // must not panic on a closed subscriber
}

func TestServeSSE(t *testing.T) {
	h := NewHub()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeSSE(w, r, Event{Type: "metrics", Data: []byte(`{"a":1}`)})
	}))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/event-stream" || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("headers %v", resp.Header)
	}
	sc := bufio.NewScanner(resp.Body)
	var lines []string
	for len(lines) < 2 && sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if strings.Join(lines, "|") != `event: metrics|data: {"a":1}` {
		t.Errorf("first frame %v", lines)
	}
	time.Sleep(20 * time.Millisecond) // subscriber registered
	h.Publish("log", map[string]string{"message": "hi"})
	for sc.Scan() {
		if sc.Text() == "event: log" {
			sc.Scan()
			if sc.Text() != `data: {"message":"hi"}` {
				t.Errorf("data %q", sc.Text())
			}
			return
		}
	}
	t.Error("log event not received")
}
