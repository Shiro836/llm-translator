package server

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/forsen/llm_translator/internal/auth"
	"github.com/forsen/llm_translator/internal/events"
)

type SSEHandler struct {
	bus    *events.Bus
	logger *slog.Logger
}

func NewSSEHandler(bus *events.Bus, logger *slog.Logger) *SSEHandler {
	return &SSEHandler{bus: bus, logger: logger}
}

func (h *SSEHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	topic := r.URL.Query().Get("topic")
	if topic == "" {
		http.Error(w, "topic is required", http.StatusBadRequest)
		return
	}

	// Build scope filter from remaining query params.
	scope := make(map[string]string)
	for k, v := range r.URL.Query() {
		if k != "topic" && len(v) > 0 && v[0] != "" {
			scope[k] = v[0]
		}
	}

	// Current user for private event filtering.
	var currentUserID string
	if uid, ok := auth.UserIDFromContext(r.Context()); ok {
		currentUserID = uid.String()
	}

	ch, err := h.bus.Subscribe(r.Context(), topic)
	if err != nil {
		h.logger.Error("sse subscribe", "topic", topic, "error", err)
		http.Error(w, "subscribe failed", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // nginx
	flusher.Flush()

	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return

		case <-keepalive.C:
			fmt.Fprintf(w, ": keepalive\n\n")
			flusher.Flush()

		case msg, ok := <-ch:
			if !ok {
				return
			}
			msg.Ack()

			var evt events.Event
			if err := json.Unmarshal(msg.Payload, &evt); err != nil {
				continue
			}

			// Private event — only deliver to the target user.
			if evt.UserID != "" && evt.UserID != currentUserID {
				continue
			}

			// Scope filter — all requested scope keys must match.
			if !matchScope(scope, evt.Scope) {
				continue
			}

			data, err := json.Marshal(evt.Data)
			if err != nil {
				continue
			}

			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", evt.Type, data)
			flusher.Flush()
		}
	}
}

func matchScope(filter, eventScope map[string]string) bool {
	for k, v := range filter {
		if eventScope[k] != v {
			return false
		}
	}
	return true
}
