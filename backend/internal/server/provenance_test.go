package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/auth"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// fakeEndpointList serves a whole endpoint table — the translate dialog needs
// the list, and the enqueue needs to resolve one by id.
type fakeEndpointList struct {
	eps     []*domain.LLMEndpoint
	listErr error
}

func (f *fakeEndpointList) Create(context.Context, *domain.CreateEndpointParams) (*domain.LLMEndpoint, error) {
	panic("not used")
}
func (f *fakeEndpointList) GetByID(_ context.Context, id uuid.UUID) (*domain.LLMEndpoint, error) {
	for _, ep := range f.eps {
		if ep.ID == id {
			return ep, nil
		}
	}
	return nil, nil
}
func (f *fakeEndpointList) List(context.Context) ([]*domain.LLMEndpoint, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.eps, nil
}
func (f *fakeEndpointList) Update(context.Context, uuid.UUID, *domain.UpdateEndpointParams) (*domain.LLMEndpoint, error) {
	return nil, nil
}
func (f *fakeEndpointList) Delete(context.Context, uuid.UUID) error { return nil }

// provenanceHarness is a book with three original chapters, two endpoints and
// nothing translated yet — enough to drive the translate dialog and its enqueue.
type provenanceHarness struct {
	router    *chi.Mux
	handler   *PageHandler
	book      *domain.TranslatedBook
	bookEP    *domain.LLMEndpoint
	otherEP   *domain.LLMEndpoint
	mtEP      *domain.LLMEndpoint
	jobs      *fakeJobsSvc
	endpoints *fakeEndpointList
}

func newProvenanceHarness(t *testing.T) *provenanceHarness {
	t.Helper()
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}

	bookEP := &domain.LLMEndpoint{ID: uuid.New(), Name: "DeepSeek", APIType: "openai", ModelName: "deepseek-v4-flash", MaxOutputTokens: 8192}
	otherEP := &domain.LLMEndpoint{ID: uuid.New(), Name: "GLM", APIType: "openai-chat", ModelName: "glm-5.3-flash", MaxOutputTokens: 8192}
	mtEP := &domain.LLMEndpoint{ID: uuid.New(), Name: "Qwen-MT", APIType: "qwen-mt", ModelName: "qwen-mt-flash", MaxOutputTokens: 4096}

	book := &domain.TranslatedBook{
		ID: uuid.New(), OriginalID: uuid.New(), Title: "Книга", TargetLang: "ru",
		Flow: domain.FlowHybrid, AgentEndpointID: &bookEP.ID, TranslationEndpointID: &mtEP.ID,
	}
	origs := make([]*domain.OriginalChapter, 0, 3)
	for i := 1; i <= 3; i++ {
		origs = append(origs, &domain.OriginalChapter{ID: uuid.New(), OriginalID: book.OriginalID, Ordinal: i})
	}

	jobs := &fakeJobsSvc{}
	endpoints := &fakeEndpointList{eps: []*domain.LLMEndpoint{bookEP, otherEP, mtEP}}
	h := &PageHandler{
		render:           renderer,
		originals:        &fakeOriginalSvc{},
		books:            &fakeBookSvc{book: book},
		chapters:         &fakeChapterSvc{},
		originalChapters: &fakeOriginalChapterSvc{chapters: origs},
		endpoints:        endpoints,
		jobRepo:          &fakeJobActivity{},
		jobsSvc:          jobs,
		ac: rbac.NewChecker(&fakePermStore{perms: []rbac.Permission{
			{Action: rbac.ActionWrite, ResourceType: rbac.ResTranslatedBook},
		}}, 0),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	router := chi.NewRouter()
	router.Get("/books/{id}", h.book)
	router.Post("/books/{id}/translate", h.bookStartTranslation)

	return &provenanceHarness{
		router: router, handler: h, book: book,
		bookEP: bookEP, otherEP: otherEP, mtEP: mtEP,
		jobs: jobs, endpoints: endpoints,
	}
}

func (h *provenanceHarness) post(t *testing.T, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(auth.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func (h *provenanceHarness) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req = req.WithContext(auth.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func jobPayloadMap(t *testing.T, payload any) map[string]any {
	t.Helper()
	m, ok := payload.(map[string]any)
	if !ok {
		t.Fatalf("payload = %T, want map[string]any", payload)
	}
	return m
}

// §3.21: the endpoint and flow picked in the translate dialog ride in the job
// payload of THAT batch — the book's own configuration is not touched.
func TestTranslatePlanUsesSelectedEndpoint(t *testing.T) {
	h := newProvenanceHarness(t)

	rec := h.post(t, "/books/"+h.book.ID.String()+"/translate", url.Values{
		"from":        {"1"},
		"to":          {"2"},
		"endpoint_id": {h.otherEP.ID.String()},
		"flow":        {domain.FlowAgent},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(h.jobs.batches) != 1 {
		t.Fatalf("batches = %d, want 1", len(h.jobs.batches))
	}
	translates := 0
	for _, j := range h.jobs.batches[0].Jobs {
		if j.JobType != "translate_chapter" {
			continue
		}
		translates++
		payload := jobPayloadMap(t, j.Payload)
		if got := payload["endpoint_id"]; got != h.otherEP.ID {
			t.Errorf("payload endpoint_id = %v, want %v", got, h.otherEP.ID)
		}
		if got := payload["flow"]; got != domain.FlowAgent {
			t.Errorf("payload flow = %v, want %q", got, domain.FlowAgent)
		}
	}
	if translates != 2 {
		t.Errorf("translate jobs = %d, want 2", translates)
	}
	if h.book.AgentEndpointID == nil || *h.book.AgentEndpointID != h.bookEP.ID {
		t.Errorf("book endpoint = %v, want it untouched", h.book.AgentEndpointID)
	}
	if h.book.Flow != domain.FlowHybrid {
		t.Errorf("book flow = %q, want it untouched", h.book.Flow)
	}
}

// Nothing selected means the book's own endpoint and flow: the payload stays
// as it always was, so the job resolves them from the book.
func TestTranslatePlanWithoutSelectionKeepsBookDefaults(t *testing.T) {
	h := newProvenanceHarness(t)

	rec := h.post(t, "/books/"+h.book.ID.String()+"/translate", url.Values{"from": {"1"}, "to": {"1"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(h.jobs.batches) != 1 {
		t.Fatalf("batches = %d, want 1", len(h.jobs.batches))
	}
	for _, j := range h.jobs.batches[0].Jobs {
		if j.JobType != "translate_chapter" {
			continue
		}
		payload := jobPayloadMap(t, j.Payload)
		if v, ok := payload["endpoint_id"]; ok {
			t.Errorf("payload carries endpoint_id %v without a selection", v)
		}
		if v, ok := payload["flow"]; ok {
			t.Errorf("payload carries flow %v without a selection", v)
		}
	}
}

// An endpoint that does not exist is refused at enqueue time — no job is
// created that would fail hours later inside the worker.
func TestTranslatePlanRejectsUnknownEndpoint(t *testing.T) {
	h := newProvenanceHarness(t)

	rec := h.post(t, "/books/"+h.book.ID.String()+"/translate", url.Values{
		"from": {"1"}, "to": {"2"}, "endpoint_id": {uuid.New().String()},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if len(h.jobs.batches) != 0 {
		t.Errorf("jobs enqueued for an unknown endpoint: %+v", h.jobs.batches)
	}
}

// An unknown flow is refused the same way (B-14/B-16: no guessing).
func TestTranslatePlanRejectsUnknownFlow(t *testing.T) {
	h := newProvenanceHarness(t)

	rec := h.post(t, "/books/"+h.book.ID.String()+"/translate", url.Values{
		"from": {"1"}, "to": {"2"}, "flow": {"telepathy"},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if len(h.jobs.batches) != 0 {
		t.Errorf("jobs enqueued for an unknown flow: %+v", h.jobs.batches)
	}
}

// The translate dialog offers both selectors, defaulted to what the book is
// configured with. The MT endpoint is not an agent endpoint (§3.12), so it is
// not on the list.
func TestTranslateFormHasEndpointAndFlowSelectors(t *testing.T) {
	h := newProvenanceHarness(t)

	rec := h.get(t, "/books/"+h.book.ID.String())
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()

	for _, want := range []string{
		`name="endpoint_id"`,
		`name="flow"`,
		h.bookEP.ID.String(),
		h.otherEP.ID.String(),
		"deepseek-v4-flash",
		"glm-5.3-flash",
		`id="book-chapters"`, // the page did not stop early on a template error
	} {
		if !strings.Contains(body, want) {
			t.Errorf("translate dialog missing %q", want)
		}
	}
	if strings.Contains(body, h.mtEP.ID.String()) {
		t.Error("the qwen-mt endpoint is offered as an agent endpoint")
	}

	// The book's own endpoint and flow are preselected.
	if !strings.Contains(body, `value="`+h.bookEP.ID.String()+`" selected`) {
		t.Errorf("the book's endpoint is not preselected:\n%s", body)
	}
	if !strings.Contains(body, `value="`+domain.FlowHybrid+`" selected`) {
		t.Errorf("the book's flow is not preselected:\n%s", body)
	}
}

// §3.21: the chapter list says what produced each chapter, and says nothing
// for the rows written before provenance was recorded.
func TestBookChaptersShowProvenance(t *testing.T) {
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}
	out := renderPartialString(t, renderer, "book_chapters", map[string]any{
		"BookID":       uuid.New().String(),
		"ChapterCount": 3,
		"Chapters": []ChapterLink{
			{URL: "/reader/a", Ordinal: 1, Title: "Глава 1",
				Model: "deepseek-v4-flash + qwen-mt-flash", Flow: "hybrid", Endpoint: "DeepSeek"},
			{URL: "/reader/b", Ordinal: 2, Title: "Глава 2",
				Model: "glm-5.3-flash", Flow: "refactor", Endpoint: "GLM"},
			{URL: "/reader/c", Ordinal: 3, Title: "Глава 3"},
		},
	})
	for _, want := range []string{
		// html/template escapes the "+" of the hybrid pair as &#43;.
		"deepseek-v4-flash &#43; qwen-mt-flash",
		"glm-5.3-flash",
		"hybrid",
		"refactor",
		"DeepSeek",
		"GLM",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("chapter list missing %q:\n%s", want, out)
		}
	}
	if got := strings.Count(out, "badge--model"); got != 2 {
		t.Errorf("model badge rendered %d times, want 2 (the third chapter has no provenance):\n%s", got, out)
	}
}

// translatedChapterLinks resolves the endpoint NAME for the tooltip, and
// survives an endpoint row that was deleted (ON DELETE SET NULL) or renamed —
// the model snapshot is what it always shows.
func TestTranslatedChapterLinksCarryProvenance(t *testing.T) {
	epID := uuid.New()
	model := "deepseek-v4-flash"
	flow := domain.ChapterFlowAgent
	orphanModel := "glm-5.3-flash"
	links := translatedChapterLinks([]*domain.TranslatedChapter{
		{ID: uuid.New(), Ordinal: 1, TranslatedByEndpointID: &epID, TranslatedByModel: &model, TranslatedByFlow: &flow},
		{ID: uuid.New(), Ordinal: 2, TranslatedByModel: &orphanModel, TranslatedByFlow: &flow},
		{ID: uuid.New(), Ordinal: 3},
	}, map[uuid.UUID]string{epID: "DeepSeek"})

	if len(links) != 3 {
		t.Fatalf("links = %d, want 3", len(links))
	}
	if links[0].Model != model || links[0].Flow != flow || links[0].Endpoint != "DeepSeek" {
		t.Errorf("link 1 = %+v", links[0])
	}
	if links[1].Model != orphanModel || links[1].Endpoint != "" {
		t.Errorf("link 2 = %+v, want the model snapshot without an endpoint name", links[1])
	}
	if links[2].Model != "" || links[2].Flow != "" || links[2].Endpoint != "" {
		t.Errorf("link 3 = %+v, want nothing for a row without provenance", links[2])
	}
}
