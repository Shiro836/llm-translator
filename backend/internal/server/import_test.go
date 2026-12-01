package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/auth"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// ---- fakes (hand-written, no mock framework) ----

type fakeBookSvc struct {
	book *domain.TranslatedBook
}

func (f *fakeBookSvc) Create(context.Context, *domain.CreateTranslatedBookParams) (*domain.TranslatedBook, error) {
	panic("not used")
}
func (f *fakeBookSvc) GetByID(_ context.Context, id uuid.UUID) (*domain.TranslatedBook, error) {
	if f.book != nil && f.book.ID == id {
		return f.book, nil
	}
	return nil, nil
}
func (f *fakeBookSvc) ListByOriginal(context.Context, uuid.UUID) ([]*domain.TranslatedBook, error) {
	return nil, nil
}
func (f *fakeBookSvc) List(context.Context) ([]*domain.TranslatedBook, error) { return nil, nil }
func (f *fakeBookSvc) ListPaged(context.Context, string, int, int) ([]*domain.TranslatedBook, error) {
	return nil, nil
}
func (f *fakeBookSvc) Count(context.Context, string) (int, error) { return 0, nil }
func (f *fakeBookSvc) Update(context.Context, uuid.UUID, *domain.UpdateTranslatedBookParams) (*domain.TranslatedBook, error) {
	return nil, nil
}
func (f *fakeBookSvc) Delete(context.Context, uuid.UUID) error { return nil }

type fakeChapterSvc struct {
	existing  []*domain.TranslatedChapter
	imported  []*domain.CreateTranslatedChapterParams
	importErr error
}

func (f *fakeChapterSvc) Create(context.Context, *domain.CreateTranslatedChapterParams) (*domain.TranslatedChapter, error) {
	panic("not used")
}
func (f *fakeChapterSvc) ImportChapters(_ context.Context, params []*domain.CreateTranslatedChapterParams) ([]*domain.TranslatedChapter, error) {
	if f.importErr != nil {
		return nil, f.importErr
	}
	f.imported = append(f.imported, params...)
	out := make([]*domain.TranslatedChapter, 0, len(params))
	for _, p := range params {
		out = append(out, &domain.TranslatedChapter{ID: uuid.New(), Ordinal: p.Ordinal, Source: p.Source})
	}
	return out, nil
}
func (f *fakeChapterSvc) GetByID(context.Context, uuid.UUID) (*domain.TranslatedChapter, error) {
	return nil, nil
}
func (f *fakeChapterSvc) GetByOrdinal(context.Context, uuid.UUID, int) (*domain.TranslatedChapter, error) {
	return nil, nil
}
func (f *fakeChapterSvc) ListByBook(context.Context, uuid.UUID, domain.SortOrder, int, int) ([]*domain.TranslatedChapter, error) {
	return f.existing, nil
}
func (f *fakeChapterSvc) CountByBook(context.Context, uuid.UUID) (int, error) {
	return len(f.existing), nil
}
func (f *fakeChapterSvc) ListFlaggedByBook(_ context.Context, _ uuid.UUID, _ domain.SortOrder, limit, offset int) ([]*domain.TranslatedChapter, error) {
	var out []*domain.TranslatedChapter
	for _, c := range f.existing {
		if len(c.QualityFlags) > 0 {
			out = append(out, c)
		}
	}
	if offset > 0 {
		if offset >= len(out) {
			return nil, nil
		}
		out = out[offset:]
	}
	if limit > 0 && limit < len(out) {
		out = out[:limit]
	}
	return out, nil
}
func (f *fakeChapterSvc) CountFlaggedByBook(ctx context.Context, bookID uuid.UUID) (int, error) {
	all, err := f.ListFlaggedByBook(ctx, bookID, domain.SortAsc, 0, 0)
	return len(all), err
}
func (f *fakeChapterSvc) Delete(context.Context, uuid.UUID) error { return nil }

type fakeOriginalChapterSvc struct {
	chapters []*domain.OriginalChapter
}

func (f *fakeOriginalChapterSvc) Upsert(context.Context, *domain.CreateOriginalChapterParams) (*domain.OriginalChapter, error) {
	panic("not used")
}
func (f *fakeOriginalChapterSvc) GetByID(context.Context, uuid.UUID) (*domain.OriginalChapter, error) {
	return nil, nil
}
func (f *fakeOriginalChapterSvc) GetByOrdinal(context.Context, uuid.UUID, int) (*domain.OriginalChapter, error) {
	return nil, nil
}
func (f *fakeOriginalChapterSvc) ListByOriginal(context.Context, uuid.UUID, domain.SortOrder, int, int) ([]*domain.OriginalChapter, error) {
	return f.chapters, nil
}
func (f *fakeOriginalChapterSvc) CountByOriginal(context.Context, uuid.UUID) (int, error) {
	return len(f.chapters), nil
}

// fakePermStore grants the permissions it is built with to every user.
type fakePermStore struct {
	perms []rbac.Permission
}

func (f *fakePermStore) RunTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return fn(ctx)
}
func (f *fakePermStore) LoadUserPermissions(context.Context, uuid.UUID) ([]rbac.Permission, error) {
	return f.perms, nil
}
func (f *fakePermStore) Revoke(context.Context, uuid.UUID, string, string, *uuid.UUID) error {
	return nil
}
func (f *fakePermStore) Grant(context.Context, uuid.UUID, string, string, *uuid.UUID) error {
	return nil
}
func (f *fakePermStore) GetPersonalGroupID(context.Context, uuid.UUID) (uuid.UUID, error) {
	return uuid.New(), nil
}

// ---- harness ----

type importHarness struct {
	handler  *PageHandler
	router   *chi.Mux
	book     *domain.TranslatedBook
	chapters *fakeChapterSvc
	bus      *fakeBus
}

// fakeBus records what the handler announces on the event bus.
type fakeBus struct {
	topics []string
	events []events.Event
	err    error
}

func (f *fakeBus) Publish(topic string, evt events.Event) error {
	f.topics = append(f.topics, topic)
	f.events = append(f.events, evt)
	return f.err
}

func newImportHarness(t *testing.T, originalOrdinals []int, translatedOrdinals []int, canWrite bool) *importHarness {
	t.Helper()

	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}

	book := &domain.TranslatedBook{ID: uuid.New(), OriginalID: uuid.New(), Title: "Книга", TargetLang: "ru"}

	origs := make([]*domain.OriginalChapter, 0, len(originalOrdinals))
	for _, o := range originalOrdinals {
		title := "原章"
		origs = append(origs, &domain.OriginalChapter{ID: uuid.New(), OriginalID: book.OriginalID, Ordinal: o, Title: &title})
	}
	trans := make([]*domain.TranslatedChapter, 0, len(translatedOrdinals))
	for _, o := range translatedOrdinals {
		trans = append(trans, &domain.TranslatedChapter{ID: uuid.New(), TranslatedBookID: book.ID, Ordinal: o, Source: domain.ChapterSourceAgent})
	}

	var perms []rbac.Permission
	if canWrite {
		perms = []rbac.Permission{{Action: rbac.ActionWrite, ResourceType: rbac.ResTranslatedBook}}
	}

	chapters := &fakeChapterSvc{existing: trans}
	bus := &fakeBus{}
	h := &PageHandler{
		render: renderer,
		// §3.21: the chapter lists resolve endpoint names for the provenance
		// tooltip, so every page harness has the endpoint table wired.
		endpoints:        &fakeEndpointList{},
		books:            &fakeBookSvc{book: book},
		chapters:         chapters,
		originalChapters: &fakeOriginalChapterSvc{chapters: origs},
		bus:              bus,
		ac:               rbac.NewChecker(&fakePermStore{perms: perms}, 0),
		logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	router := chi.NewRouter()
	router.Post("/books/{id}/import/preview", h.bookImportPreview)
	router.Post("/books/{id}/import", h.bookImport)

	return &importHarness{handler: h, router: router, book: book, chapters: chapters, bus: bus}
}

// importZip builds a multipart body with a zip upload and the form fields.
func importZip(t *testing.T, entries [][2]string, fields map[string]string) (io.Reader, string) {
	t.Helper()

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	for _, e := range entries {
		w, err := zw.Create(e[0])
		if err != nil {
			t.Fatalf("zip create: %v", err)
		}
		if _, err := w.Write([]byte(e[1])); err != nil {
			t.Fatalf("zip write: %v", err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("write field %s: %v", k, err)
		}
	}
	fw, err := mw.CreateFormFile("file", "book.zip")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := fw.Write(zipBuf.Bytes()); err != nil {
		t.Fatalf("write form file: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	return &body, mw.FormDataContentType()
}

func (h *importHarness) post(t *testing.T, path string, body io.Reader, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, body)
	req.Header.Set("Content-Type", contentType)
	req = req.WithContext(auth.WithUserID(req.Context(), uuid.New()))
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

// ---- tests ----

// The preview writes nothing and renders the alignment table.
func TestImportPreviewRendersPlan(t *testing.T) {
	h := newImportHarness(t, []int{1, 2, 3}, nil, true)
	body, ct := importZip(t,
		[][2]string{{"ch1.txt", "Глава 1\nПервый текст."}, {"ch2.txt", "Глава 2\nВторой текст."}},
		map[string]string{"mode": "zip", "offset": "1", "first_line_is_title": "1"})

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/preview", body, ct)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	out := rec.Body.String()
	for _, want := range []string{"Глава 1", "Глава 2", "2 to import", "Commit import", "/import\"", "原章"} {
		if !strings.Contains(out, want) {
			t.Errorf("preview missing %q:\n%s", want, out)
		}
	}
	if len(h.chapters.imported) != 0 {
		t.Errorf("preview stored %d chapters", len(h.chapters.imported))
	}
}

// Commit stores one plain-text chunk per chapter, marked as imported, and
// tells the page to refresh its chapter list.
func TestImportCommitStoresChapters(t *testing.T) {
	h := newImportHarness(t, []int{1, 2, 3}, nil, true)
	body, ct := importZip(t,
		[][2]string{{"ch1.txt", "Глава 1\n\nПервый текст."}, {"ch2.txt", "Глава 2\n\nВторой текст."}},
		map[string]string{"mode": "zip", "offset": "1", "first_line_is_title": "1"})

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import", body, ct)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("HX-Trigger"); got != "translation-started" {
		t.Errorf("HX-Trigger = %q", got)
	}
	if !strings.Contains(rec.Body.String(), "Populate Glossary") {
		t.Errorf("the summary must point at the next step:\n%s", rec.Body.String())
	}

	if len(h.chapters.imported) != 2 {
		t.Fatalf("stored %d chapters, want 2", len(h.chapters.imported))
	}
	first := h.chapters.imported[0]
	if first.Ordinal != 2 {
		t.Errorf("ordinal = %d, want 2 (offset 1)", first.Ordinal)
	}
	if first.Source != domain.ChapterSourceImport {
		t.Errorf("source = %q, want %q", first.Source, domain.ChapterSourceImport)
	}
	// §3.21: an import records the flow that wrote the row and NO model —
	// there is none behind a human translation.
	if first.TranslatedByFlow == nil || *first.TranslatedByFlow != domain.ChapterFlowImport {
		t.Errorf("translated_by_flow = %v, want %q", first.TranslatedByFlow, domain.ChapterFlowImport)
	}
	if first.TranslatedByEndpointID != nil || first.TranslatedByModel != nil {
		t.Errorf("import recorded an endpoint/model: %v / %v", first.TranslatedByEndpointID, first.TranslatedByModel)
	}
	if first.TranslatedTitle == nil || *first.TranslatedTitle != "Глава 1" {
		t.Errorf("title = %v", first.TranslatedTitle)
	}
	var cs []domain.Chunk
	if err := json.Unmarshal(first.TranslatedChunks, &cs); err != nil {
		t.Fatalf("chunks %s: %v", first.TranslatedChunks, err)
	}
	if len(cs) != 1 || cs[0].Text != "Первый текст." || cs[0].GlossaryEntryID != nil {
		t.Errorf("chunks = %+v, want one plain-text chunk", cs)
	}
}

// A chapter with no original cannot be stored (FK): the whole import is
// refused with 400 until the user fixes the offset or ticks skip_missing.
func TestImportRefusesChaptersWithoutOriginal(t *testing.T) {
	h := newImportHarness(t, []int{1}, nil, true)
	entries := [][2]string{{"ch1.txt", "Первый."}, {"ch2.txt", "Второй."}}

	body, ct := importZip(t, entries, map[string]string{"mode": "zip", "offset": "0"})
	rec := h.post(t, "/books/"+h.book.ID.String()+"/import", body, ct)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if len(h.chapters.imported) != 0 {
		t.Fatalf("refused import still stored %d chapters", len(h.chapters.imported))
	}
	if !strings.Contains(rec.Body.String(), "no original chapter") {
		t.Errorf("refusal does not explain itself:\n%s", rec.Body.String())
	}

	// Same upload with skip_missing: chapter 1 lands, chapter 2 is skipped.
	body, ct = importZip(t, entries, map[string]string{"mode": "zip", "offset": "0", "skip_missing": "1"})
	rec = h.post(t, "/books/"+h.book.ID.String()+"/import", body, ct)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(h.chapters.imported) != 1 || h.chapters.imported[0].Ordinal != 1 {
		t.Fatalf("stored %+v, want only ordinal 1", h.chapters.imported)
	}
}

// An ordinal that already has a translation is only replaced when the user
// asked for it.
func TestImportSkipsExistingUnlessOverwrite(t *testing.T) {
	entries := [][2]string{{"ch1.txt", "Первый."}, {"ch2.txt", "Второй."}}

	h := newImportHarness(t, []int{1, 2}, []int{1}, true)
	body, ct := importZip(t, entries, map[string]string{"mode": "zip", "offset": "0"})
	rec := h.post(t, "/books/"+h.book.ID.String()+"/import", body, ct)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(h.chapters.imported) != 1 || h.chapters.imported[0].Ordinal != 2 {
		t.Fatalf("stored %+v, want only ordinal 2", h.chapters.imported)
	}

	h = newImportHarness(t, []int{1, 2}, []int{1}, true)
	body, ct = importZip(t, entries, map[string]string{"mode": "zip", "offset": "0", "overwrite": "1"})
	rec = h.post(t, "/books/"+h.book.ID.String()+"/import", body, ct)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(h.chapters.imported) != 2 {
		t.Fatalf("stored %+v, want both ordinals", h.chapters.imported)
	}
}

// Bad uploads answer 400 with the partial explaining what is wrong; nothing is
// stored and no fallback guessing happens.
func TestImportRejectsBadInput(t *testing.T) {
	cases := []struct {
		name    string
		entries [][2]string
		fields  map[string]string
		wantSub string
	}{
		{
			name:    "unknown mode",
			entries: [][2]string{{"ch1.txt", "Первый."}},
			fields:  map[string]string{"mode": "", "offset": "0"},
			wantSub: "unknown import mode",
		},
		{
			name:    "text mode without a regex",
			entries: [][2]string{{"ch1.txt", "Первый."}},
			fields:  map[string]string{"mode": "text", "offset": "0"},
			wantSub: "regex is required",
		},
		{
			name:    "text mode with a broken regex",
			entries: [][2]string{{"ch1.txt", "Первый."}},
			fields:  map[string]string{"mode": "text", "split_regex": "^Глава(", "offset": "0"},
			wantSub: "invalid chapter-heading regex",
		},
		{
			name:    "non-numeric offset",
			entries: [][2]string{{"ch1.txt", "Первый."}},
			fields:  map[string]string{"mode": "zip", "offset": "abc"},
			wantSub: "offset must be a whole number",
		},
		{
			name:    "file name without a chapter number",
			entries: [][2]string{{"prologue.txt", "Пролог."}},
			fields:  map[string]string{"mode": "zip", "offset": "0"},
			wantSub: "no chapter number",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newImportHarness(t, []int{1, 2}, nil, true)
			body, ct := importZip(t, c.entries, c.fields)
			rec := h.post(t, "/books/"+h.book.ID.String()+"/import", body, ct)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), c.wantSub) {
				t.Errorf("body does not mention %q:\n%s", c.wantSub, rec.Body.String())
			}
			if len(h.chapters.imported) != 0 {
				t.Errorf("stored %d chapters despite the error", len(h.chapters.imported))
			}
		})
	}
}

// Import is a write on the translated book: without the permission both
// endpoints answer 403 before touching the upload.
func TestImportRequiresWritePermission(t *testing.T) {
	for _, path := range []string{"/import/preview", "/import"} {
		h := newImportHarness(t, []int{1}, nil, false)
		body, ct := importZip(t, [][2]string{{"ch1.txt", "Первый."}}, map[string]string{"mode": "zip", "offset": "0"})
		rec := h.post(t, "/books/"+h.book.ID.String()+path, body, ct)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403", path, rec.Code)
		}
		if len(h.chapters.imported) != 0 {
			t.Fatalf("%s stored chapters without permission", path)
		}
	}
}

// Imported chapters are visibly marked in the book's chapter list (§3.6).
func TestChapterListShowsImportedBadge(t *testing.T) {
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}
	out := renderPartialString(t, renderer, "book_chapters", map[string]any{
		"BookID":       uuid.New().String(),
		"ChapterCount": 2,
		"Chapters": []ChapterLink{
			{URL: "/reader/a", Ordinal: 1, Title: "Глава 1", Imported: true},
			{URL: "/reader/b", Ordinal: 2, Title: "Глава 2"},
		},
	})
	if got := strings.Count(out, "badge--imported"); got != 1 {
		t.Fatalf("imported badge rendered %d times, want 1:\n%s", got, out)
	}
	// B-25: the section must react to the HX-Trigger the import (and every
	// batch start) sends, otherwise the new chapters only show up on the next
	// 30s poll.
	if !strings.Contains(out, "translation-started from:body") {
		t.Errorf("chapter list does not refresh on translation-started:\n%s", out)
	}
}

// The book page must render the whole import dialog (a template error would
// truncate the page silently, cf. B-21).
func TestBookPageRendersImportDialog(t *testing.T) {
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/books/b", nil)
	bookID := uuid.New().String()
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
	for _, want := range []string{
		`id="import-dialog"`,
		`id="import-form"`,
		`name="mode"`,
		`name="file"`,
		`name="split_regex"`,
		`name="offset"`,
		`name="skip_missing"`,
		`name="overwrite"`,
		`name="first_line_is_title"`,
		"/books/" + bookID + "/import/preview",
		`id="import-preview"`,
		"Populate Glossary",
		`id="book-chapters"`, // the page did not stop early
	} {
		if !strings.Contains(body, want) {
			t.Errorf("book page missing %q", want)
		}
	}

	// Without the write permission neither the button nor the dialog exist.
	rec = httptest.NewRecorder()
	renderer.RenderPage(rec, req, "book", map[string]any{
		"NavPath":      "/",
		"BackLink":     BackLink{URL: "/library", Label: "Library"},
		"Book":         BookDetail{ID: bookID, Title: "Книга", TargetLang: "ru"},
		"BookID":       bookID,
		"Chapters":     []ChapterLink{},
		"ChapterCount": 0,
	})
	if strings.Contains(rec.Body.String(), "import-dialog") {
		t.Error("import dialog rendered without write permission")
	}
}

// B-26: a file import announces itself on the jobs topic so every open book
// page refreshes its chapter list instead of waiting for the 30s poll.
func TestImportCommitPublishesImportDone(t *testing.T) {
	h := newImportHarness(t, []int{1, 2, 3}, nil, true)
	body, ct := importZip(t,
		[][2]string{{"ch1.txt", "Глава 1\n\nПервый текст."}, {"ch2.txt", "Глава 2\n\nВторой текст."}},
		map[string]string{"mode": "zip", "offset": "1", "first_line_is_title": "1"})

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import", body, ct)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(h.bus.events) != 1 {
		t.Fatalf("published %d events, want 1", len(h.bus.events))
	}
	if h.bus.topics[0] != events.TopicJobs {
		t.Errorf("topic = %q, want %q", h.bus.topics[0], events.TopicJobs)
	}
	evt := h.bus.events[0]
	if evt.Type != "import.done" {
		t.Errorf("event type = %q, want import.done", evt.Type)
	}
	if evt.Scope["translated_book_id"] != h.book.ID.String() {
		t.Errorf("scope = %v, want the book", evt.Scope)
	}
	data, ok := evt.Data.(map[string]any)
	if !ok {
		t.Fatalf("event data = %T, want a map", evt.Data)
	}
	ordinals, ok := data["ordinals"].([]int)
	if !ok {
		t.Fatalf("data ordinals = %T (%v)", data["ordinals"], data)
	}
	if len(ordinals) != 2 || ordinals[0] != 2 || ordinals[1] != 3 {
		t.Errorf("ordinals = %v, want [2 3] (offset 1)", ordinals)
	}
}

// A refused import must not announce anything — nothing was stored.
func TestImportRefusedPublishesNothing(t *testing.T) {
	h := newImportHarness(t, []int{1}, nil, true)
	body, ct := importZip(t,
		[][2]string{{"ch1.txt", "Первый."}, {"ch2.txt", "Второй."}},
		map[string]string{"mode": "zip", "offset": "0"})

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import", body, ct)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if len(h.bus.events) != 0 {
		t.Fatalf("published %d events although nothing was imported", len(h.bus.events))
	}
}
