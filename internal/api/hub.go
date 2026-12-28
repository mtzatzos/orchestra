package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// hub sends server-sent events to all the connected browsers.
type hub struct {
	mu      sync.Mutex
	clients map[chan []byte]struct{}
}

func (h *hub) send(event string, data any) {
	text, err := json.Marshal(data)
	if err != nil {
		slog.Error("cannot encode an event", "event", event, "error", err)
		return
	}
	msg := fmt.Appendf(nil, "event: %s\ndata: %s\n\n", event, text)
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		select {
		case c <- msg:
		default:
			// The client is too slow. It connects again and reads the lists again.
			delete(h.clients, c)
			close(c)
		}
	}
}

func (h *hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c := make(chan []byte, 256)
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.clients, c)
		h.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	flush := http.NewResponseController(w)
	fmt.Fprint(w, ": connected\n\n")
	if flush.Flush() != nil {
		return
	}
	keepAlive := time.NewTicker(20 * time.Second)
	defer keepAlive.Stop()
	for {
		msg := []byte(": keep-alive\n\n")
		select {
		case <-r.Context().Done():
			return
		case <-keepAlive.C:
		case m, ok := <-c:
			if !ok {
				return
			}
			msg = m
		}
		if _, err := w.Write(msg); err != nil || flush.Flush() != nil {
			return
		}
	}
}
