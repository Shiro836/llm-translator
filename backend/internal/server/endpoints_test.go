package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// newEndpointRouter wires the endpoint handler around one canned endpoint row.
func newEndpointRouter(ep *domain.LLMEndpoint) (*chi.Mux, uuid.UUID) {
	h := NewEndpointHandler(&fakeEndpointSvc{ep: ep}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r := chi.NewRouter()
	r.Route("/api/endpoints", h.Routes)
	return r, ep.ID
}

// B-45: since §3.12 the agent factory refuses api_type "qwen-mt", so the Test
// button on the endpoints page answered "unsupported api_type". The MT row must
// be pinged with the MT client instead — a one-word translation.
func TestEndpointTestQwenMT(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"Привет"}}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)
	}))
	defer srv.Close()

	ep := &domain.LLMEndpoint{
		ID:              uuid.New(),
		Name:            "qwen-mt",
		BaseURL:         srv.URL,
		APIKey:          "k",
		APIType:         "qwen-mt",
		ModelName:       "qwen-mt-turbo",
		MaxOutputTokens: 512,
	}
	router, id := newEndpointRouter(ep)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/endpoints/"+id.String()+"/test", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "endpoint-test-result--ok") {
		t.Fatalf("the Qwen-MT test did not succeed:\n%s", body)
	}
	if !strings.Contains(body, "Привет") {
		t.Errorf("the translation is not shown:\n%s", body)
	}

	// It must go through the MT dialect, not /responses.
	if gotPath != "/chat/completions" {
		t.Errorf("path = %q, want /chat/completions", gotPath)
	}
	if _, ok := gotBody["translation_options"]; !ok {
		t.Errorf("no translation_options in the ping: %v", gotBody)
	}
	// §3.7: the limit is the endpoint's, never a constant.
	if n, _ := gotBody["max_tokens"].(float64); int(n) != 512 {
		t.Errorf("max_tokens = %v, want 512", gotBody["max_tokens"])
	}
}

// Everything that is not qwen-mt still goes through the agent factory, and an
// api_type it does not know is reported as a failure, not a 500.
func TestEndpointTestUnknownAPIType(t *testing.T) {
	ep := &domain.LLMEndpoint{
		ID:              uuid.New(),
		Name:            "weird",
		BaseURL:         "http://127.0.0.1:1",
		APIType:         "gemini",
		ModelName:       "m",
		MaxOutputTokens: 512,
	}
	router, id := newEndpointRouter(ep)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/endpoints/"+id.String()+"/test", nil))

	body := rec.Body.String()
	if !strings.Contains(body, "endpoint-test-result--fail") || !strings.Contains(body, "unsupported api_type") {
		t.Errorf("unknown api_type must be reported as a failed test:\n%s", body)
	}
}
