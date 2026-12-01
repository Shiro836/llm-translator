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

// fakeJobActivity answers with a fixed set of ordinals that already have an
// active chapter-scoped job — whatever the job type (B-23).
type fakeJobActivity struct {
	active map[int]bool
	books  []uuid.UUID
	err    error
}

func (f *fakeJobActivity) ActiveOrdinalsForBook(_ context.Context, bookID uuid.UUID) (map[int]bool, error) {
	f.books = append(f.books, bookID)
	if f.err != nil {
		return nil, f.err
	}
	return f.active, nil
}

// modeHarness drives the enqueue handlers of a book that already has an agent
// endpoint, a flow and a few translated chapters.
type modeHarness struct {
	router  *chi.Mux
	book    *domain.TranslatedBook
	jobs    *fakeJobsSvc
	jobRepo *fakeJobActivity
}

func newModeHarness(t *testing.T, originalOrdinals, translatedOrdinals []int, active map[int]bool) *modeHarness {
	t.Helper()

	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}

	epID := uuid.New()
	book := &domain.TranslatedBook{
		ID: uuid.New(), OriginalID: uuid.New(), Title: "Книга", TargetLang: "ru",
		Flow: domain.FlowAgent, AgentEndpointID: &epID,
	}

	origs := make([]*domain.OriginalChapter, 0, len(originalOrdinals))
	for _, o := range originalOrdinals {
		origs = append(origs, &domain.OriginalChapter{ID: uuid.New(), OriginalID: book.OriginalID, Ordinal: o})
	}
	trans := make([]*domain.TranslatedChapter, 0, len(translatedOrdinals))
	for _, o := range translatedOrdinals {
		trans = append(trans, &domain.TranslatedChapter{ID: uuid.New(), TranslatedBookID: book.ID, Ordinal: o})
	}

	jobsSvc := &fakeJobsSvc{}
	jobRepo := &fakeJobActivity{active: active}
	h := &PageHandler{
		render: renderer,
		// §3.21: the chapter lists resolve endpoint names for the provenance
		// tooltip, so every page harness has the endpoint table wired.
		endpoints:        &fakeEndpointList{},
		books:            &fakeBookSvc{book: book},
		chapters:         &fakeChapterSvc{existing: trans},
		originalChapters: &fakeOriginalChapterSvc{chapters: origs},
		jobRepo:          jobRepo,
		jobsSvc:          jobsSvc,
		ac: rbac.NewChecker(&fakePermStore{perms: []rbac.Permission{
			{Action: rbac.ActionWrite, ResourceType: rbac.ResTranslatedBook},
		}}, 0),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	router := chi.NewRouter()
	router.Post("/books/{id}/translate", h.bookStartTranslation)
	router.Post("/books/{id}/populate-glossary", h.bookPopulateGlossary)
	router.Post("/books/{id}/refactor", h.bookRefactor)
	router.Get("/books/{id}/chapters-partial", h.bookChaptersPartial)

	return &modeHarness{router: router, book: book, jobs: jobsSvc, jobRepo: jobRepo}
}

func (h *modeHarness) post(t *testing.T, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(auth.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

// enqueuedOrdinals reads the ordinals of the single batch the fake recorded.
// The chained check_quality siblings (§3.14) are not work ON a chapter — they
// only judge what landed — so they are not counted here; their DAG position is
// asserted in quality_test.go.
func (h *modeHarness) enqueuedOrdinals(t *testing.T) []int {
	t.Helper()
	if len(h.jobs.batches) != 1 {
		t.Fatalf("batches enqueued = %d, want 1", len(h.jobs.batches))
	}
	var out []int
	for _, j := range h.jobs.batches[0].Jobs {
		if j.JobType == "check_quality" {
			continue
		}
		payload, ok := j.Payload.(map[string]any)
		if !ok {
			t.Fatalf("payload = %T, want map", j.Payload)
		}
		ord, ok := payload["ordinal"].(int)
		if !ok {
			t.Fatalf("ordinal = %T, want int", payload["ordinal"])
		}
		out = append(out, ord)
	}
	return out
}

func sameInts(got, want []int) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// B-23: a chapter that a refactor or a glossary population is working on must
// not get a translate job on top of it — both would Upsert the same chapter.
func TestStartTranslationSkipsOrdinalsWithAnyActiveJob(t *testing.T) {
	h := newModeHarness(t, []int{1, 2, 3, 4}, nil, map[int]bool{2: true, 3: true})

	rec := h.post(t, "/books/"+h.book.ID.String()+"/translate", url.Values{
		"from": {"1"}, "to": {"4"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := h.enqueuedOrdinals(t); !sameInts(got, []int{1, 4}) {
		t.Fatalf("enqueued %v, want [1 4]", got)
	}
	if len(h.jobRepo.books) != 1 || h.jobRepo.books[0] != h.book.ID {
		t.Fatalf("active ordinals asked for %v, want one lookup of %s", h.jobRepo.books, h.book.ID)
	}
}

// B-23, mirror image: a running translate (or import) blocks the refactor of
// the same ordinal.
func TestRefactorSkipsOrdinalsWithAnyActiveJob(t *testing.T) {
	h := newModeHarness(t, []int{1, 2, 3}, []int{1, 2, 3}, map[int]bool{2: true})

	rec := h.post(t, "/books/"+h.book.ID.String()+"/refactor", url.Values{
		"from": {"1"}, "to": {"3"}, "instructions": {"убрать ё"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := h.enqueuedOrdinals(t); !sameInts(got, []int{1, 3}) {
		t.Fatalf("enqueued %v, want [1 3]", got)
	}
}

// B-23: one job per ordinal is the rule — a glossary population is skipped
// while any other chapter-scoped job holds the same ordinal.
func TestPopulateGlossarySkipsOrdinalsWithAnyActiveJob(t *testing.T) {
	h := newModeHarness(t, []int{1, 2}, []int{1, 2}, map[int]bool{1: true, 2: true})

	rec := h.post(t, "/books/"+h.book.ID.String()+"/populate-glossary", url.Values{
		"from": {"1"}, "to": {"2"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(h.jobs.batches) != 0 {
		t.Fatalf("enqueued %d batches although every ordinal was busy", len(h.jobs.batches))
	}
}

// B-22: the badge counts every chapter-scoped job of the book, not only the
// translate ones — a refactor or import batch used to be invisible here.
func TestBookChaptersPartialCountsAllChapterJobTypes(t *testing.T) {
	h := newModeHarness(t, []int{1, 2, 3}, []int{1}, map[int]bool{2: true, 3: true})

	req := httptest.NewRequest(http.MethodGet, "/books/"+h.book.ID.String()+"/chapters-partial", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Translating (2)") {
		t.Fatalf("chapters partial does not show the active jobs:\n%s", rec.Body.String())
	}
	// B-26/B-36: the partial must also refresh when an import announces itself
	// and when a refactor turns out to be a no-op.
	for _, evt := range []string{"sse:import.done", "sse:refactor.noop"} {
		if !strings.Contains(rec.Body.String(), evt) {
			t.Fatalf("chapters partial does not listen for %s:\n%s", evt, rec.Body.String())
		}
	}
}

// B-60: the translate dialog has a "retranslate" checkbox; ticking it makes
// the handler re-enqueue chapters that already have a translation, while the
// ordinals with an active chapter-scoped job stay skipped (B-23).
func TestStartTranslationRetranslateIncludesTranslated(t *testing.T) {
	h := newModeHarness(t, []int{1, 2, 3, 4}, []int{1, 2, 3}, map[int]bool{3: true})

	rec := h.post(t, "/books/"+h.book.ID.String()+"/translate", url.Values{
		"from": {"1"}, "to": {"4"}, "retranslate": {"1"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := h.enqueuedOrdinals(t); !sameInts(got, []int{1, 2, 4}) {
		t.Fatalf("enqueued %v, want [1 2 4]", got)
	}
}

// …and without the box the translated chapters are still skipped.
func TestStartTranslationWithoutRetranslateSkipsTranslated(t *testing.T) {
	h := newModeHarness(t, []int{1, 2, 3, 4}, []int{1, 2, 3}, nil)

	rec := h.post(t, "/books/"+h.book.ID.String()+"/translate", url.Values{
		"from": {"1"}, "to": {"4"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := h.enqueuedOrdinals(t); !sameInts(got, []int{4}) {
		t.Fatalf("enqueued %v, want [4]", got)
	}
}

// B-60: the dialog must actually offer the checkbox, and must not claim that
// translated chapters are always skipped.
func TestTranslateDialogHasRetranslateCheckbox(t *testing.T) {
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}
	bookID := uuid.New().String()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/books/b", nil)
	renderer.RenderPage(rec, req, "book", map[string]any{
		"NavPath":                "/",
		"BackLink":               BackLink{URL: "/library", Label: "Library"},
		"Book":                   BookDetail{ID: bookID, Title: "Книга", TargetLang: "ru"},
		"BookID":                 bookID,
		"Chapters":               []ChapterLink{},
		"ChapterCount":           0,
		"OriginalChapterCount":   3,
		"HasEndpoint":            true,
		"HasFlow":                true,
		"CanWriteTranslatedBook": true,
	})

	body := rec.Body.String()
	if !strings.Contains(body, `name="retranslate"`) {
		t.Errorf("translate dialog has no retranslate checkbox:\n%s", body)
	}
	if !strings.Contains(body, "Retranslate already translated chapters") {
		t.Errorf("translate dialog has no retranslate label:\n%s", body)
	}
	if strings.Contains(body, "Already translated chapters will be skipped.") {
		t.Errorf("translate dialog still claims translated chapters are always skipped:\n%s", body)
	}
}
