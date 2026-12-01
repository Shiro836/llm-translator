package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// ---- fakes ----

type lnFakeBooks struct {
	books []*domain.TranslatedBook
	// captured args of the last ListPaged call
	search string
	limit  int
	offset int
}

func (f *lnFakeBooks) ListPaged(_ context.Context, search string, limit, offset int) ([]*domain.TranslatedBook, error) {
	f.search, f.limit, f.offset = search, limit, offset
	var out []*domain.TranslatedBook
	for _, b := range f.books {
		if search != "" && !strings.Contains(strings.ToLower(b.Title), strings.ToLower(search)) {
			continue
		}
		out = append(out, b)
	}
	if offset >= len(out) {
		return nil, nil
	}
	out = out[offset:]
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *lnFakeBooks) GetByID(_ context.Context, id uuid.UUID) (*domain.TranslatedBook, error) {
	for _, b := range f.books {
		if b.ID == id {
			return b, nil
		}
	}
	return nil, nil
}

type lnFakeChapters struct {
	byBook map[uuid.UUID][]*domain.TranslatedChapter
}

func (f *lnFakeChapters) ListByBook(_ context.Context, bookID uuid.UUID, sortOrder domain.SortOrder, limit, offset int) ([]*domain.TranslatedChapter, error) {
	src := append([]*domain.TranslatedChapter(nil), f.byBook[bookID]...)
	sort.Slice(src, func(i, j int) bool {
		if sortOrder == domain.SortAsc {
			return src[i].Ordinal < src[j].Ordinal
		}
		return src[i].Ordinal > src[j].Ordinal
	})
	if offset >= len(src) {
		return nil, nil
	}
	src = src[offset:]
	if len(src) > limit {
		src = src[:limit]
	}
	return src, nil
}

func (f *lnFakeChapters) CountByBook(_ context.Context, bookID uuid.UUID) (int, error) {
	return len(f.byBook[bookID]), nil
}

func (f *lnFakeChapters) GetByOrdinal(_ context.Context, bookID uuid.UUID, ordinal int) (*domain.TranslatedChapter, error) {
	for _, c := range f.byBook[bookID] {
		if c.Ordinal == ordinal {
			return c, nil
		}
	}
	return nil, nil
}

type lnFakeGlossary struct {
	entries map[uuid.UUID]*domain.GlossaryEntry
}

func (f *lnFakeGlossary) GetEntriesByIDs(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]*domain.GlossaryEntry, error) {
	out := map[uuid.UUID]*domain.GlossaryEntry{}
	for _, id := range ids {
		if e, ok := f.entries[id]; ok {
			out[id] = e
		}
	}
	return out, nil
}

// ---- harness ----

type lnHarness struct {
	router   *chi.Mux
	books    *lnFakeBooks
	chapters *lnFakeChapters
	glossary *lnFakeGlossary
}

func newLNHarness(books *lnFakeBooks, chapters *lnFakeChapters, glossary *lnFakeGlossary) *lnHarness {
	h := NewLNReaderHandler(books, chapters, glossary, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r := chi.NewRouter()
	r.Route("/api/v1/lnreader", h.Routes)
	r.Route("/.dist", h.DistRoutes)
	return &lnHarness{router: r, books: books, chapters: chapters, glossary: glossary}
}

func (h *lnHarness) get(t *testing.T, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func lnDecode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return v
}

func strptr(s string) *string { return &s }

// ---- tests ----

func TestLNReaderAPIBooksListsTranslatedBooks(t *testing.T) {
	relCover := "/uploads/covers/one.jpg"
	absCover := "https://cdn.example/two.jpg"
	updated := time.Date(2026, 8, 18, 10, 0, 0, 0, time.UTC)

	b1 := &domain.TranslatedBook{ID: uuid.New(), Title: "Шура Ушу", Author: strptr("Автор"), CoverURL: &relCover, UpdatedAt: updated}
	b2 := &domain.TranslatedBook{ID: uuid.New(), Title: "Другая книга", CoverURL: &absCover, UpdatedAt: updated}

	books := &lnFakeBooks{books: []*domain.TranslatedBook{b1, b2}}
	chapters := &lnFakeChapters{byBook: map[uuid.UUID][]*domain.TranslatedChapter{
		b1.ID: {{Ordinal: 1}, {Ordinal: 2}, {Ordinal: 3}},
	}}
	h := newLNHarness(books, chapters, &lnFakeGlossary{})

	type item struct {
		ID           string `json:"id"`
		Title        string `json:"title"`
		Author       string `json:"author"`
		CoverURL     string `json:"cover_url"`
		ChapterCount int    `json:"chapter_count"`
		UpdatedAt    string `json:"updated_at"`
	}
	type resp struct {
		Books []item `json:"books"`
	}

	rec := h.get(t, "/api/v1/lnreader/books", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("CORS header = %q, want *", got)
	}
	got := lnDecode[resp](t, rec)
	if len(got.Books) != 2 {
		t.Fatalf("books = %d, want 2 (%q)", len(got.Books), rec.Body.String())
	}
	if got.Books[0].ID != b1.ID.String() || got.Books[0].Title != "Шура Ушу" || got.Books[0].Author != "Автор" {
		t.Errorf("first book = %+v", got.Books[0])
	}
	if got.Books[0].ChapterCount != 3 {
		t.Errorf("chapter_count = %d, want 3", got.Books[0].ChapterCount)
	}
	if got.Books[0].UpdatedAt == "" {
		t.Errorf("updated_at is empty")
	}
	// Relative cover paths become absolute against the request's base URL;
	// an already absolute cover is left alone.
	if want := "http://example.com/uploads/covers/one.jpg"; got.Books[0].CoverURL != want {
		t.Errorf("cover_url = %q, want %q", got.Books[0].CoverURL, want)
	}
	if got.Books[1].CoverURL != absCover {
		t.Errorf("absolute cover_url = %q, want %q", got.Books[1].CoverURL, absCover)
	}
	if books.limit != 20 || books.offset != 0 || books.search != "" {
		t.Errorf("ListPaged(search=%q, limit=%d, offset=%d), want (empty, 20, 0)", books.search, books.limit, books.offset)
	}

	// ?q= reaches the store as the search term; ?page= becomes an offset.
	rec = h.get(t, "/api/v1/lnreader/books?page=2&q=%D0%A8%D1%83%D1%80%D0%B0", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if books.search != "Шура" || books.limit != 20 || books.offset != 20 {
		t.Errorf("ListPaged(search=%q, limit=%d, offset=%d), want (Шура, 20, 20)", books.search, books.limit, books.offset)
	}
	got = lnDecode[resp](t, rec)
	if got.Books == nil {
		t.Errorf("books past the end = nil, want an empty array")
	}
	if len(got.Books) != 0 {
		t.Errorf("books past the end = %d, want 0", len(got.Books))
	}

	// A first-page search returns the filtered book.
	rec = h.get(t, "/api/v1/lnreader/books?q=%D0%A8%D1%83%D1%80%D0%B0", nil)
	got = lnDecode[resp](t, rec)
	if len(got.Books) != 1 || got.Books[0].Title != "Шура Ушу" {
		t.Errorf("filtered books = %+v, want only Шура Ушу", got.Books)
	}
}

func TestLNReaderAPIBookChaptersAscending(t *testing.T) {
	cover := "/uploads/covers/one.jpg"
	book := &domain.TranslatedBook{
		ID: uuid.New(), Title: "Шура Ушу", Author: strptr("Автор"),
		Description: strptr("Описание"), CoverURL: &cover,
	}
	at := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	chapters := &lnFakeChapters{byBook: map[uuid.UUID][]*domain.TranslatedChapter{
		book.ID: {
			{ID: uuid.New(), Ordinal: 3, TranslatedTitle: strptr("Третья"), TranslatedAt: at},
			{ID: uuid.New(), Ordinal: 1, TranslatedTitle: strptr("Первая"), TranslatedAt: at},
			{ID: uuid.New(), Ordinal: 2, TranslatedAt: at},
		},
	}}
	h := newLNHarness(&lnFakeBooks{books: []*domain.TranslatedBook{book}}, chapters, &lnFakeGlossary{})

	type chapter struct {
		Ordinal      int    `json:"ordinal"`
		Title        string `json:"title"`
		TranslatedAt string `json:"translated_at"`
	}
	type resp struct {
		ID       string    `json:"id"`
		Title    string    `json:"title"`
		Author   string    `json:"author"`
		Summary  string    `json:"summary"`
		CoverURL string    `json:"cover_url"`
		Chapters []chapter `json:"chapters"`
	}

	rec := h.get(t, "/api/v1/lnreader/books/"+book.ID.String(), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	got := lnDecode[resp](t, rec)
	if got.ID != book.ID.String() || got.Title != "Шура Ушу" || got.Author != "Автор" || got.Summary != "Описание" {
		t.Errorf("book = %+v", got)
	}
	if want := "http://example.com/uploads/covers/one.jpg"; got.CoverURL != want {
		t.Errorf("cover_url = %q, want %q", got.CoverURL, want)
	}
	if len(got.Chapters) != 3 {
		t.Fatalf("chapters = %d, want 3", len(got.Chapters))
	}
	for i, want := range []int{1, 2, 3} {
		if got.Chapters[i].Ordinal != want {
			t.Errorf("chapter[%d].ordinal = %d, want %d", i, got.Chapters[i].Ordinal, want)
		}
	}
	if got.Chapters[0].Title != "Первая" {
		t.Errorf("chapter[0].title = %q, want Первая", got.Chapters[0].Title)
	}
	// An untitled chapter is named the same way the web reader names it.
	if got.Chapters[1].Title != "Chapter 2" {
		t.Errorf("chapter[1].title = %q, want Chapter 2", got.Chapters[1].Title)
	}
	if got.Chapters[0].TranslatedAt == "" {
		t.Errorf("translated_at is empty")
	}

	rec = h.get(t, "/api/v1/lnreader/books/"+uuid.New().String(), nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown book status = %d, want 404", rec.Code)
	}
	rec = h.get(t, "/api/v1/lnreader/books/not-a-uuid", nil)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("bad id status = %d, want 400", rec.Code)
	}
}

func TestLNReaderAPIChapterReturnsPlainParagraphs(t *testing.T) {
	book := &domain.TranslatedBook{ID: uuid.New(), Title: "Шура Ушу"}
	snapshotEntry := uuid.New()
	legacyEntry := uuid.New()

	chunksJSON := fmt.Sprintf(`[
		{"text":"Первый абзац про "},
		{"text":"Чу Фэна","glossary_entry_id":%q},
		{"text":" и его меч.\n\nВторой абзац про "},
		{"glossary_entry_id":%q,"form_index":0},
		{"text":"."}
	]`, snapshotEntry, legacyEntry)

	chapters := &lnFakeChapters{byBook: map[uuid.UUID][]*domain.TranslatedChapter{
		book.ID: {{
			ID: uuid.New(), Ordinal: 4, TranslatedTitle: strptr("Четвёртая"),
			TranslatedChunks: []byte(chunksJSON),
		}},
	}}
	glossary := &lnFakeGlossary{entries: map[uuid.UUID]*domain.GlossaryEntry{
		legacyEntry: {
			ID: legacyEntry, TermOriginal: "秦轩", TermTranslated: "Цинь Сюань",
			Singular: domain.Declension{"Цинь Сюань", "Цинь Сюаня", "Цинь Сюаню", "Цинь Сюаня", "Цинь Сюанем", "Цинь Сюане"},
		},
	}}
	h := newLNHarness(&lnFakeBooks{books: []*domain.TranslatedBook{book}}, chapters, glossary)

	type resp struct {
		Title      string   `json:"title"`
		Paragraphs []string `json:"paragraphs"`
	}

	rec := h.get(t, "/api/v1/lnreader/books/"+book.ID.String()+"/chapters/4", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	got := lnDecode[resp](t, rec)
	if got.Title != "Четвёртая" {
		t.Errorf("title = %q, want Четвёртая", got.Title)
	}
	want := []string{
		"Первый абзац про Чу Фэна и его меч.",
		"Второй абзац про Цинь Сюань.",
	}
	if len(got.Paragraphs) != len(want) {
		t.Fatalf("paragraphs = %#v, want %#v", got.Paragraphs, want)
	}
	for i := range want {
		if got.Paragraphs[i] != want[i] {
			t.Errorf("paragraph[%d] = %q, want %q", i, got.Paragraphs[i], want[i])
		}
	}
	// No glossary markup leaks into the plain text.
	if strings.Contains(rec.Body.String(), "data-entry-id") || strings.Contains(rec.Body.String(), "<span") {
		t.Errorf("markup leaked into paragraphs: %s", rec.Body.String())
	}
}

func TestLNReaderAPIChapterUntranslatedIs404(t *testing.T) {
	book := &domain.TranslatedBook{ID: uuid.New(), Title: "Шура Ушу"}
	chapters := &lnFakeChapters{byBook: map[uuid.UUID][]*domain.TranslatedChapter{
		book.ID: {{ID: uuid.New(), Ordinal: 1, TranslatedChunks: []byte(`[{"text":"Есть."}]`)}},
	}}
	h := newLNHarness(&lnFakeBooks{books: []*domain.TranslatedBook{book}}, chapters, &lnFakeGlossary{})

	rec := h.get(t, "/api/v1/lnreader/books/"+book.ID.String()+"/chapters/7", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body %q)", rec.Code, rec.Body.String())
	}
	got := lnDecode[map[string]string](t, rec)
	if got["error"] != "not translated yet" {
		t.Errorf("error = %q, want \"not translated yet\"", got["error"])
	}
	// No original-text fallback: the body carries nothing but the error.
	if strings.Contains(rec.Body.String(), "paragraphs") {
		t.Errorf("404 body leaks content: %s", rec.Body.String())
	}
}

func TestLNReaderIndexUsesRequestHost(t *testing.T) {
	h := newLNHarness(&lnFakeBooks{}, &lnFakeChapters{}, &lnFakeGlossary{})

	rec := h.get(t, "/.dist/plugins.min.json", map[string]string{
		"X-Forwarded-Proto": "https",
		"X-Forwarded-Host":  "novels.example",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("CORS header = %q, want *", got)
	}

	type entry struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Site    string `json:"site"`
		Lang    string `json:"lang"`
		Version string `json:"version"`
		URL     string `json:"url"`
		IconURL string `json:"iconUrl"`
	}
	got := lnDecode[[]entry](t, rec)
	if len(got) != 1 {
		t.Fatalf("index = %d entries, want 1", len(got))
	}
	e := got[0]
	if e.ID != "llm-translator" || e.Name != "LLM Translator" {
		t.Errorf("entry id/name = %q/%q", e.ID, e.Name)
	}
	// LNReader groups the plugin list by the language DISPLAY name.
	if e.Lang != "Русский" {
		t.Errorf("lang = %q, want Русский", e.Lang)
	}
	if e.Version != lnreaderPluginVersion {
		t.Errorf("version = %q, want %q", e.Version, lnreaderPluginVersion)
	}
	if e.Site != "https://novels.example" {
		t.Errorf("site = %q, want https://novels.example", e.Site)
	}
	if e.URL != "https://novels.example/.dist/js/llm-translator.js" {
		t.Errorf("url = %q", e.URL)
	}
	if e.IconURL != "https://novels.example/.dist/icon.png" {
		t.Errorf("iconUrl = %q", e.IconURL)
	}

	// Without the proxy headers the request's own scheme/host are used.
	rec = h.get(t, "/.dist/plugins.min.json", nil)
	got = lnDecode[[]entry](t, rec)
	if got[0].Site != "http://example.com" {
		t.Errorf("site without proxy headers = %q, want http://example.com", got[0].Site)
	}
}

func TestLNReaderPluginJSHasSiteInjected(t *testing.T) {
	h := newLNHarness(&lnFakeBooks{}, &lnFakeChapters{}, &lnFakeGlossary{})

	// The embedded artifact must carry exactly one placeholder to replace and
	// the same version the index advertises — otherwise they silently drift.
	raw, err := assets.ReadFile(lnreaderPluginJSPath)
	if err != nil {
		t.Fatalf("embedded plugin JS: %v", err)
	}
	if n := strings.Count(string(raw), lnreaderSitePlaceholder); n != 1 {
		t.Fatalf("placeholder occurrences in embedded JS = %d, want 1", n)
	}
	if want := "this.version = '" + lnreaderPluginVersion + "'"; !strings.Contains(string(raw), want) {
		t.Errorf("embedded JS does not contain %q", want)
	}

	rec := h.get(t, "/.dist/js/llm-translator.js", map[string]string{"X-Forwarded-Host": "novels.example"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/javascript; charset=utf-8" {
		t.Errorf("content-type = %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("cache-control = %q, want no-cache", cc)
	}
	body := rec.Body.String()
	if strings.Contains(body, lnreaderSitePlaceholder) {
		t.Errorf("placeholder still present in served JS")
	}
	if !strings.Contains(body, "'http://novels.example'") {
		t.Errorf("served JS does not carry the injected site: %q", firstLines(body, 60))
	}
	// LNReader evaluates the file as CommonJS with its own require().
	if !strings.Contains(body, `require("@libs/fetch")`) {
		t.Errorf("served JS lost the bare require(\"@libs/fetch\")")
	}
	if !strings.Contains(body, "exports.default = new LLMTranslatorPlugin()") {
		t.Errorf("served JS has no default export")
	}

	// The icon is embedded too (static/* embeds subdirectories).
	rec = h.get(t, "/.dist/icon.png", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("icon status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("icon content-type = %q", ct)
	}
	if !strings.HasPrefix(rec.Body.String(), "\x89PNG") {
		t.Errorf("icon body is not a PNG")
	}
}

func firstLines(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func TestHomePageHasLNReaderPluginButton(t *testing.T) {
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	renderer.RenderPage(rec, req, "home", map[string]any{"Popular": nil})

	body := rec.Body.String()
	if !strings.Contains(body, "LNReader Plugin") {
		t.Errorf("home page has no LNReader Plugin button")
	}
	if !strings.Contains(body, "/.dist/plugins.min.json") {
		t.Errorf("home page does not copy the repository URL")
	}
	if !strings.Contains(body, "Copied!") {
		t.Errorf("home page button never confirms the copy")
	}
	if !strings.Contains(body, "Add repository") {
		t.Errorf("home page button has no hint about LNReader → Settings → Plugins → Add repository")
	}
}
