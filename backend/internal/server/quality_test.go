package server

import (
	"fmt"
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

// ---- harness ----

// qualityHarness drives the §3.14 endpoints on a book whose chapters carry
// quality flags.
type qualityHarness struct {
	router   *chi.Mux
	book     *domain.TranslatedBook
	jobs     *fakeJobsSvc
	jobRepo  *fakeJobActivity
	chapters []*domain.TranslatedChapter
	origs    []*domain.OriginalChapter
}

// newQualityHarness builds a book with originals 1..n and translations for
// translatedOrdinals; flagged ordinals get one `summarised` flag.
func newQualityHarness(t *testing.T, originalOrdinals, translatedOrdinals []int, flagged map[int]bool, active map[int]bool) *qualityHarness {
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
	byOrdinal := map[int]*domain.OriginalChapter{}
	for _, o := range originalOrdinals {
		oc := &domain.OriginalChapter{ID: uuid.New(), OriginalID: book.OriginalID, Ordinal: o}
		origs = append(origs, oc)
		byOrdinal[o] = oc
	}
	trans := make([]*domain.TranslatedChapter, 0, len(translatedOrdinals))
	for _, o := range translatedOrdinals {
		tc := &domain.TranslatedChapter{
			ID: uuid.New(), TranslatedBookID: book.ID, Ordinal: o,
			Source: domain.ChapterSourceAgent,
		}
		if oc := byOrdinal[o]; oc != nil {
			tc.ChapterID = oc.ID
		}
		if flagged[o] {
			tc.QualityFlags = []domain.QualityFlag{{
				Flag:   domain.QualityFlagSummarised,
				Detail: fmt.Sprintf("the original has 84 paragraphs, you published %d", o),
			}}
		}
		trans = append(trans, tc)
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
	router.Post("/books/{id}/check-quality", h.bookCheckQuality)
	router.Post("/books/{id}/retranslate-flagged", h.bookRetranslateFlagged)
	router.Get("/books/{id}/chapters-partial", h.bookChaptersPartial)

	return &qualityHarness{router: router, book: book, jobs: jobsSvc, jobRepo: jobRepo, chapters: trans, origs: origs}
}

func (h *qualityHarness) post(t *testing.T, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(auth.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

// jobShape is one batch entry reduced to what the DAG test cares about.
type jobShape struct {
	Type      string
	Ordinal   int
	DependsOn []int
}

func batchShape(t *testing.T, p *domain.CreateBatchParams) []jobShape {
	t.Helper()
	out := make([]jobShape, 0, len(p.Jobs))
	for _, j := range p.Jobs {
		s := jobShape{Type: j.JobType, DependsOn: j.DependsOn}
		switch payload := j.Payload.(type) {
		case map[string]any:
			ord, ok := payload["ordinal"].(int)
			if !ok {
				t.Fatalf("ordinal = %T in %s payload", payload["ordinal"], j.JobType)
			}
			s.Ordinal = ord
		default:
			t.Fatalf("payload = %T for %s, want map", j.Payload, j.JobType)
		}
		out = append(out, s)
	}
	return out
}

func (h *qualityHarness) shape(t *testing.T) []jobShape {
	t.Helper()
	if len(h.jobs.batches) != 1 {
		t.Fatalf("batches enqueued = %d, want 1", len(h.jobs.batches))
	}
	return batchShape(t, h.jobs.batches[0])
}

func sameDeps(got, want []int) bool {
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

// ---- DAG shape ----

// §3.14: every translate gets a check_quality sibling that depends on it, and
// the NEXT translate keeps depending only on the previous translate — the
// checks run off the critical path.
func TestStartTranslationChainsQualityCheck(t *testing.T) {
	h := newQualityHarness(t, []int{1, 2, 3}, nil, nil, nil)

	rec := h.post(t, "/books/"+h.book.ID.String()+"/translate", url.Values{"from": {"1"}, "to": {"3"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}

	got := h.shape(t)
	want := []jobShape{
		{Type: "translate_chapter", Ordinal: 1, DependsOn: nil},
		{Type: "check_quality", Ordinal: 1, DependsOn: []int{0}},
		{Type: "translate_chapter", Ordinal: 2, DependsOn: []int{0}},
		{Type: "check_quality", Ordinal: 2, DependsOn: []int{2}},
		{Type: "translate_chapter", Ordinal: 3, DependsOn: []int{2}},
		{Type: "check_quality", Ordinal: 3, DependsOn: []int{4}},
	}
	if len(got) != len(want) {
		t.Fatalf("batch = %+v, want %d jobs", got, len(want))
	}
	for i := range want {
		if got[i].Type != want[i].Type || got[i].Ordinal != want[i].Ordinal || !sameDeps(got[i].DependsOn, want[i].DependsOn) {
			t.Fatalf("job %d = %+v, want %+v (full batch %+v)", i, got[i], want[i], got)
		}
	}
}

// A refactor replaces the translation, so it gets the same sibling.
func TestRefactorChainsQualityCheck(t *testing.T) {
	h := newQualityHarness(t, []int{1, 2}, []int{1, 2}, nil, nil)

	rec := h.post(t, "/books/"+h.book.ID.String()+"/refactor", url.Values{
		"from": {"1"}, "to": {"2"}, "instructions": {"убрать ё"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}

	got := h.shape(t)
	want := []jobShape{
		{Type: "refactor_chapter", Ordinal: 1, DependsOn: nil},
		{Type: "check_quality", Ordinal: 1, DependsOn: []int{0}},
		{Type: "refactor_chapter", Ordinal: 2, DependsOn: []int{0}},
		{Type: "check_quality", Ordinal: 2, DependsOn: []int{2}},
	}
	if len(got) != len(want) {
		t.Fatalf("batch = %+v, want %d jobs", got, len(want))
	}
	for i := range want {
		if got[i].Type != want[i].Type || got[i].Ordinal != want[i].Ordinal || !sameDeps(got[i].DependsOn, want[i].DependsOn) {
			t.Fatalf("job %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// populate_glossary does not touch the translation — there is nothing new to
// check, and an LLM call per chapter would be paid for nothing.
func TestPopulateGlossaryHasNoQualityCheck(t *testing.T) {
	h := newQualityHarness(t, []int{1, 2}, []int{1, 2}, nil, nil)

	rec := h.post(t, "/books/"+h.book.ID.String()+"/populate-glossary", url.Values{"from": {"1"}, "to": {"2"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	for _, j := range h.shape(t) {
		if j.Type == "check_quality" {
			t.Fatalf("populate batch contains a quality check: %+v", h.shape(t))
		}
	}
}

// ---- Check quality / Retranslate flagged ----

// "Check quality" is a maintenance batch: one read-only job per translated
// chapter, no dependencies at all so they run in parallel.
func TestBookCheckQualityEnqueuesEveryTranslatedChapter(t *testing.T) {
	h := newQualityHarness(t, []int{1, 2, 3}, []int{1, 3}, nil, nil)

	rec := h.post(t, "/books/"+h.book.ID.String()+"/check-quality", url.Values{"from": {"1"}, "to": {"3"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("HX-Trigger") != "translation-started" {
		t.Fatalf("HX-Trigger = %q", rec.Header().Get("HX-Trigger"))
	}

	got := h.shape(t)
	if len(got) != 2 {
		t.Fatalf("batch = %+v, want 2 jobs", got)
	}
	for i, j := range got {
		if j.Type != "check_quality" {
			t.Fatalf("job %d = %s, want check_quality", i, j.Type)
		}
		if len(j.DependsOn) != 0 {
			t.Fatalf("job %d depends on %v — the checks are off the critical path", i, j.DependsOn)
		}
	}
	if got[0].Ordinal != 1 || got[1].Ordinal != 3 {
		t.Fatalf("ordinals = %d,%d, want 1,3", got[0].Ordinal, got[1].Ordinal)
	}
}

// A chapter that a translate/refactor/import is working on gets its own
// chained check — queueing a second one now would judge the old text.
func TestBookCheckQualitySkipsBusyOrdinals(t *testing.T) {
	h := newQualityHarness(t, []int{1, 2}, []int{1, 2}, nil, map[int]bool{2: true})

	rec := h.post(t, "/books/"+h.book.ID.String()+"/check-quality", url.Values{"from": {"1"}, "to": {"2"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	got := h.shape(t)
	if len(got) != 1 || got[0].Ordinal != 1 {
		t.Fatalf("batch = %+v, want only ch.1", got)
	}
}

// "Retranslate flagged" queues translate→check pairs for exactly the flagged
// ordinals, with the same busy-ordinal guard as the normal translate start.
func TestRetranslateFlaggedEnqueuesTranslateCheckPairs(t *testing.T) {
	h := newQualityHarness(t, []int{1, 2, 3, 4}, []int{1, 2, 3, 4}, map[int]bool{2: true, 4: true}, map[int]bool{4: true})

	rec := h.post(t, "/books/"+h.book.ID.String()+"/retranslate-flagged", url.Values{})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}

	got := h.shape(t)
	want := []jobShape{
		{Type: "translate_chapter", Ordinal: 2, DependsOn: nil},
		{Type: "check_quality", Ordinal: 2, DependsOn: []int{0}},
	}
	if len(got) != len(want) {
		t.Fatalf("batch = %+v, want %d jobs (ch.4 is busy)", got, len(want))
	}
	for i := range want {
		if got[i].Type != want[i].Type || got[i].Ordinal != want[i].Ordinal || !sameDeps(got[i].DependsOn, want[i].DependsOn) {
			t.Fatalf("job %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// Nothing flagged → nothing to do, and no empty batch.
func TestRetranslateFlaggedWithNothingFlaggedEnqueuesNothing(t *testing.T) {
	h := newQualityHarness(t, []int{1, 2}, []int{1, 2}, nil, nil)

	rec := h.post(t, "/books/"+h.book.ID.String()+"/retranslate-flagged", url.Values{})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(h.jobs.batches) != 0 {
		t.Fatalf("enqueued %d batches with nothing flagged", len(h.jobs.batches))
	}
}

// ---- chapter list ----

// The flags are visible where the chapters are, with the evidence in the title
// attribute, and the list refreshes when a check finishes.
func TestBookChaptersPartialShowsQualityFlags(t *testing.T) {
	h := newQualityHarness(t, []int{1, 2}, []int{1, 2}, map[int]bool{2: true}, nil)

	req := httptest.NewRequest(http.MethodGet, "/books/"+h.book.ID.String()+"/chapters-partial", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, domain.QualityFlagSummarised) {
		t.Fatalf("chapter list does not show the flag:\n%s", body)
	}
	if !strings.Contains(body, "you published 2") {
		t.Fatalf("chapter list does not carry the flag detail:\n%s", body)
	}
	if !strings.Contains(body, "sse:quality.checked") {
		t.Fatalf("chapter list does not listen for sse:quality.checked:\n%s", body)
	}
}

// The "flagged only" filter is server-side: with ?flagged=1 the list asks the
// store for the flagged rows only.
func TestBookChaptersPartialFlaggedFilter(t *testing.T) {
	h := newQualityHarness(t, []int{1, 2, 3}, []int{1, 2, 3}, map[int]bool{3: true}, nil)

	req := httptest.NewRequest(http.MethodGet, "/books/"+h.book.ID.String()+"/chapters-partial?flagged=1", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Count(body, `class="chapter-item"`) != 1 {
		t.Fatalf("flagged filter listed %d chapters, want 1:\n%s", strings.Count(body, `class="chapter-item"`), body)
	}
	if !strings.Contains(body, "chapters-partial?flagged=1") {
		t.Fatalf("the filtered list must keep refreshing itself filtered:\n%s", body)
	}
}

// "Check quality" takes a chapter range like every other batch action: only
// translated chapters with ordinal in [from, to] are enqueued.
func TestBookCheckQualityHonoursRange(t *testing.T) {
	h := newQualityHarness(t, []int{1, 2, 3, 4}, []int{1, 2, 3, 4}, nil, nil)

	rec := h.post(t, "/books/"+h.book.ID.String()+"/check-quality", url.Values{"from": {"2"}, "to": {"3"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	got := h.shape(t)
	if len(got) != 2 || got[0].Ordinal != 2 || got[1].Ordinal != 3 {
		t.Fatalf("batch = %+v, want ch.2 and ch.3 only", got)
	}
}

// An inverted or missing range is refused, as the translate start does —
// no silent "whole book" fallback.
func TestBookCheckQualityRejectsBadRange(t *testing.T) {
	h := newQualityHarness(t, []int{1, 2}, []int{1, 2}, nil, nil)
	for _, v := range []url.Values{{"from": {"3"}, "to": {"2"}}, {}} {
		rec := h.post(t, "/books/"+h.book.ID.String()+"/check-quality", v)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("values %v: status = %d, want 400", v, rec.Code)
		}
	}
}
