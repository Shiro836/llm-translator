package server

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/forsen/llm_translator/internal/domain"
)

type peakHarness struct {
	router    *chi.Mux
	deepseek  *domain.LLMEndpoint
	deepinfra *domain.LLMEndpoint
	now       time.Time
}

func newPeakHarness(t *testing.T, now string) *peakHarness {
	t.Helper()
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}
	at, err := time.Parse("2006-01-02 15:04", now)
	if err != nil {
		t.Fatal(err)
	}
	ds := &domain.LLMEndpoint{ID: uuid.New(), Name: "deepseek-flash", BaseURL: "https://api.deepseek.com", APIType: "deepseek", ModelName: "deepseek-flash"}
	di := &domain.LLMEndpoint{ID: uuid.New(), Name: "deepinfra-flash-0731", BaseURL: "https://api.deepinfra.com/v1/openai", APIType: "openai-chat", ModelName: "deepseek-ai/DeepSeek-V4-Flash-0731"}
	h := &PageHandler{
		render:    renderer,
		endpoints: &fakeEndpointList{eps: []*domain.LLMEndpoint{ds, di}},
		now:       func() time.Time { return at },
		logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	router := chi.NewRouter()
	router.Get("/translate-peak", h.translatePeak)
	return &peakHarness{router: router, deepseek: ds, deepinfra: di, now: at}
}

func (h *peakHarness) get(t *testing.T, query string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/translate-peak?"+query, nil))
	return rec
}

func assertContains(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("missing %q in:\n%s", w, body)
		}
	}
}

// The schedule itself is always shown for a DeepSeek endpoint.
var deepSeekScheduleText = []string{"01:00–04:00", "06:00–10:00", "UTC", "Mon–Fri", "2×", "Chinese public holidays"}

// 2026-09-21 is a Monday.
func TestTranslatePeakInPeakWarns(t *testing.T) {
	h := newPeakHarness(t, "2026-09-21 02:40")
	rec := h.get(t, "endpoint_id="+h.deepseek.ID.String())
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	assertContains(t, body, deepSeekScheduleText...)
	assertContains(t, body, "peak-info--warn", "Peak hours now", "04:00 UTC", "in 1 h 20 min")
}

func TestTranslatePeakSoonWarns(t *testing.T) {
	h := newPeakHarness(t, "2026-09-21 05:25")
	body := h.get(t, "endpoint_id="+h.deepseek.ID.String()).Body.String()
	assertContains(t, body, deepSeekScheduleText...)
	assertContains(t, body, "peak-info--warn", "Peak hours start in 35 min", "06:00 UTC")
}

func TestTranslatePeakFarOffPeakDoesNotWarn(t *testing.T) {
	h := newPeakHarness(t, "2026-09-26 12:00") // Saturday
	body := h.get(t, "endpoint_id="+h.deepseek.ID.String()).Body.String()
	assertContains(t, body, deepSeekScheduleText...)
	assertContains(t, body, "Off-peak now", "Mon 01:00 UTC", "in 1 d 13 h")
	if strings.Contains(body, "peak-info--warn") {
		t.Errorf("warned while the next peak is 37 h away:\n%s", body)
	}
}

// Just outside the warning lead: off-peak, no warning.
func TestTranslatePeakJustOutsideLeadDoesNotWarn(t *testing.T) {
	h := newPeakHarness(t, "2026-09-21 04:59")
	body := h.get(t, "endpoint_id="+h.deepseek.ID.String()).Body.String()
	assertContains(t, body, "Off-peak now", "06:00 UTC")
	if strings.Contains(body, "peak-info--warn") {
		t.Errorf("warned 61 min before the peak:\n%s", body)
	}
}

// DeepSeek weights on another host carry no peak pricing: nothing is shown.
func TestTranslatePeakOtherHostIsEmpty(t *testing.T) {
	h := newPeakHarness(t, "2026-09-21 02:40")
	rec := h.get(t, "endpoint_id="+h.deepinfra.ID.String())
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if b := strings.TrimSpace(rec.Body.String()); b != "" {
		t.Errorf("body = %q, want empty", b)
	}
}

func TestTranslatePeakRejectsBadAndUnknownEndpoint(t *testing.T) {
	h := newPeakHarness(t, "2026-09-21 02:40")
	if rec := h.get(t, "endpoint_id=nope"); rec.Code != http.StatusBadRequest {
		t.Errorf("bad id: status = %d, want 400", rec.Code)
	}
	if rec := h.get(t, "endpoint_id="+uuid.New().String()); rec.Code != http.StatusNotFound {
		t.Errorf("unknown id: status = %d, want 404", rec.Code)
	}
}

// The translate dialog loads the block for the selected endpoint, and reloads
// it when the selection changes or the dialog is opened.
func TestTranslateFormLoadsPeakInfo(t *testing.T) {
	h := newProvenanceHarness(t)
	body := h.get(t, "/books/"+h.book.ID.String()).Body.String()
	assertContains(t, body,
		`id="translate-peak"`,
		`hx-get="/translate-peak"`,
		`hx-include="#translate-endpoint"`,
		`change from:#translate-endpoint`,
		`htmx.trigger('#translate-peak', 'peak-refresh')`,
		// A refresh swaps a small block under an open modal; as a view transition
		// (htmx.config.globalViewTransitions) it cross-fades the whole page — a
		// visible flash every time the dialog opens.
		`hx-swap="innerHTML transition:false"`,
	)
	// B-75: the block's GET sits inside the translate form, and htmx:afterRequest
	// bubbles — the form's close-on-success handler must only react to the
	// form's OWN request, or every peak refresh closes the dialog.
	assertContains(t, body, `hx-on::after-request="if(event.detail.elt === this && event.detail.successful){this.closest('dialog').close();}"`)
}
