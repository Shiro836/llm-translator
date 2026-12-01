// LNReader integration (§3.20): a small read-only JSON API for the LNReader
// mobile app plus the plugin repository the app installs from.
//
// The API is deliberately separate from /api/books: LNReader wants flat,
// reader-ready data (plain paragraphs, no glossary markup), not domain rows.
// Everything here is anonymous GET data, exactly like the web reader — there
// is no token and no per-user scope.
package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/forsen/llm_translator/internal/chunks"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// lnreaderPluginVersion is the version reported in the repository index. It
// must match the version baked into the embedded plugin JS —
// TestLNReaderPluginJSHasSiteInjected asserts they cannot drift.
const lnreaderPluginVersion = "2.0.0"

// lnreaderSitePlaceholder is what the plugin source carries instead of a
// server URL; the JS handler replaces it with this server's base URL, so the
// plugin needs no "server URL" setting.
const lnreaderSitePlaceholder = "__LLM_TRANSLATOR_SITE__"

// Embedded build artifacts of lnreader-plugin/ (see lnreader-plugin/build.sh).
const (
	lnreaderPluginJSPath = "static/lnreader/llm-translator.js"
	lnreaderIconPath     = "static/lnreader/icon.png"
)

// lnreaderBooksPerPage is the page size of the book list.
const lnreaderBooksPerPage = 20

// lnreaderLang is the language DISPLAY name LNReader groups plugins by
// (its `languagesMapping`); "Russian" would not group under Русский.
const lnreaderLang = "Русский"

type LNReaderBookService interface {
	ListPaged(ctx context.Context, search string, limit, offset int) ([]*domain.TranslatedBook, error)
	GetByID(ctx context.Context, id uuid.UUID) (*domain.TranslatedBook, error)
}

type LNReaderChapterService interface {
	ListByBook(ctx context.Context, bookID uuid.UUID, sort domain.SortOrder, limit, offset int) ([]*domain.TranslatedChapter, error)
	CountByBook(ctx context.Context, bookID uuid.UUID) (int, error)
	GetByOrdinal(ctx context.Context, bookID uuid.UUID, ordinal int) (*domain.TranslatedChapter, error)
}

type LNReaderGlossaryRepo interface {
	GetEntriesByIDs(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*domain.GlossaryEntry, error)
}

type LNReaderHandler struct {
	books      LNReaderBookService
	chapters   LNReaderChapterService
	glossaries LNReaderGlossaryRepo
	logger     *slog.Logger
}

func NewLNReaderHandler(books LNReaderBookService, chapters LNReaderChapterService, glossaries LNReaderGlossaryRepo, logger *slog.Logger) *LNReaderHandler {
	return &LNReaderHandler{books: books, chapters: chapters, glossaries: glossaries, logger: logger}
}

// Routes mounts the JSON API (under /api/v1/lnreader).
func (h *LNReaderHandler) Routes(r chi.Router) {
	r.Use(lnreaderCORS)
	r.Get("/books", h.ListBooks)
	r.Get("/books/{id}", h.GetBook)
	r.Get("/books/{id}/chapters/{ordinal}", h.GetChapter)
}

// DistRoutes mounts the plugin repository (under /.dist), which is what the
// user pastes into LNReader → Settings → Plugins → Add repository.
func (h *LNReaderHandler) DistRoutes(r chi.Router) {
	r.Use(lnreaderCORS)
	r.Get("/plugins.min.json", h.PluginIndex)
	r.Get("/js/llm-translator.js", h.PluginJS)
	r.Get("/icon.png", h.PluginIcon)
}

// lnreaderCORS lets any origin read these endpoints: LNReader fetches them
// from a WebView/React Native runtime whose origin we cannot know.
func lnreaderCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		next.ServeHTTP(w, r)
	})
}

// ---- JSON shapes ----

type lnreaderBookItem struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Author       string    `json:"author"`
	CoverURL     string    `json:"cover_url"`
	ChapterCount int       `json:"chapter_count"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type lnreaderBookList struct {
	Books []lnreaderBookItem `json:"books"`
}

type lnreaderChapterItem struct {
	Ordinal      int       `json:"ordinal"`
	Title        string    `json:"title"`
	TranslatedAt time.Time `json:"translated_at"`
}

type lnreaderBook struct {
	ID       string                `json:"id"`
	Title    string                `json:"title"`
	Author   string                `json:"author"`
	Summary  string                `json:"summary"`
	CoverURL string                `json:"cover_url"`
	Chapters []lnreaderChapterItem `json:"chapters"`
}

type lnreaderChapter struct {
	Title      string   `json:"title"`
	Paragraphs []string `json:"paragraphs"`
}

type lnreaderPlugin struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Site    string `json:"site"`
	Lang    string `json:"lang"`
	Version string `json:"version"`
	URL     string `json:"url"`
	IconURL string `json:"iconUrl"`
}

// ---- API ----

// ListBooks answers the plugin's popularNovels/searchNovels: one page of
// translated books, newest first, optionally filtered by title (?q=).
func (h *LNReaderHandler) ListBooks(w http.ResponseWriter, r *http.Request) {
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	search := r.URL.Query().Get("q")

	books, err := h.books.ListPaged(r.Context(), search, lnreaderBooksPerPage, (page-1)*lnreaderBooksPerPage)
	if err != nil {
		h.logger.Error("lnreader: list books", "search", search, "page", page, "error", err)
		writeError(w, http.StatusInternalServerError, "cannot list books")
		return
	}

	base := requestBaseURL(r)
	items := make([]lnreaderBookItem, 0, len(books))
	for _, b := range books {
		count, err := h.chapters.CountByBook(r.Context(), b.ID)
		if err != nil {
			h.logger.Error("lnreader: count chapters", "book", b.ID, "error", err)
			writeError(w, http.StatusInternalServerError, "cannot count chapters")
			return
		}
		items = append(items, lnreaderBookItem{
			ID:           b.ID.String(),
			Title:        b.Title,
			Author:       derefString(b.Author),
			CoverURL:     h.absoluteURL(base, derefString(b.CoverURL)),
			ChapterCount: count,
			UpdatedAt:    b.UpdatedAt,
		})
	}

	writeJSON(w, http.StatusOK, lnreaderBookList{Books: items})
}

// GetBook answers the plugin's parseNovel: book metadata plus every
// TRANSLATED chapter, ascending by ordinal.
func (h *LNReaderHandler) GetBook(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}

	book, err := h.books.GetByID(r.Context(), id)
	if err != nil {
		h.logger.Error("lnreader: get book", "book", id, "error", err)
		writeError(w, http.StatusInternalServerError, "cannot load book")
		return
	}
	if book == nil {
		writeError(w, http.StatusNotFound, "book not found")
		return
	}

	count, err := h.chapters.CountByBook(r.Context(), id)
	if err != nil {
		h.logger.Error("lnreader: count chapters", "book", id, "error", err)
		writeError(w, http.StatusInternalServerError, "cannot count chapters")
		return
	}
	chapterRows, err := h.chapters.ListByBook(r.Context(), id, domain.SortAsc, count, 0)
	if err != nil {
		h.logger.Error("lnreader: list chapters", "book", id, "error", err)
		writeError(w, http.StatusInternalServerError, "cannot list chapters")
		return
	}

	items := make([]lnreaderChapterItem, 0, len(chapterRows))
	for _, c := range chapterRows {
		items = append(items, lnreaderChapterItem{
			Ordinal:      c.Ordinal,
			Title:        lnreaderChapterTitle(c),
			TranslatedAt: c.TranslatedAt,
		})
	}

	writeJSON(w, http.StatusOK, lnreaderBook{
		ID:       book.ID.String(),
		Title:    book.Title,
		Author:   derefString(book.Author),
		Summary:  derefString(book.Description),
		CoverURL: h.absoluteURL(requestBaseURL(r), derefString(book.CoverURL)),
		Chapters: items,
	})
}

// GetChapter answers the plugin's parseChapter with the plain paragraphs the
// web reader shows. A chapter that is not translated is a 404 — there is no
// original-text fallback.
func (h *LNReaderHandler) GetChapter(w http.ResponseWriter, r *http.Request) {
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	ordinal, err := strconv.Atoi(chi.URLParam(r, "ordinal"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid ordinal")
		return
	}

	chapter, err := h.chapters.GetByOrdinal(r.Context(), bookID, ordinal)
	if err != nil {
		h.logger.Error("lnreader: get chapter", "book", bookID, "ordinal", ordinal, "error", err)
		writeError(w, http.StatusInternalServerError, "cannot load chapter")
		return
	}
	if chapter == nil {
		writeError(w, http.StatusNotFound, "not translated yet")
		return
	}

	cs, err := chunks.Parse(chapter.TranslatedChunks)
	if err != nil {
		h.logger.Error("lnreader: parse translated chunks", "chapter", chapter.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "cannot render chapter")
		return
	}
	// One query for all referenced entries: legacy chunks without a snapshot
	// resolve their form from the entry (a chunk is never dropped).
	entries, err := h.glossaries.GetEntriesByIDs(r.Context(), chunks.EntryIDs(cs))
	if err != nil {
		h.logger.Error("lnreader: load glossary entries", "chapter", chapter.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "cannot render chapter")
		return
	}

	writeJSON(w, http.StatusOK, lnreaderChapter{
		Title:      lnreaderChapterTitle(chapter),
		Paragraphs: lnreaderParagraphs(cs, entries),
	})
}

// ---- plugin repository ----

// PluginIndex is the repository index LNReader reads when the user adds this
// server as a plugin repository.
func (h *LNReaderHandler) PluginIndex(w http.ResponseWriter, r *http.Request) {
	base := requestBaseURL(r)
	writeJSON(w, http.StatusOK, []lnreaderPlugin{{
		ID:      "llm-translator",
		Name:    "LLM Translator",
		Site:    base,
		Lang:    lnreaderLang,
		Version: lnreaderPluginVersion,
		URL:     base + "/.dist/js/llm-translator.js",
		IconURL: base + "/.dist/icon.png",
	}})
}

// PluginJS serves the embedded plugin with this server's base URL injected,
// which is why the plugin needs neither a serverUrl setting nor a token.
func (h *LNReaderHandler) PluginJS(w http.ResponseWriter, r *http.Request) {
	raw, err := assets.ReadFile(lnreaderPluginJSPath)
	if err != nil {
		h.logger.Error("lnreader: read embedded plugin js", "path", lnreaderPluginJSPath, "error", err)
		http.Error(w, "plugin unavailable", http.StatusInternalServerError)
		return
	}

	js := strings.ReplaceAll(string(raw), lnreaderSitePlaceholder, requestBaseURL(r))

	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	if _, err := w.Write([]byte(js)); err != nil {
		h.logger.Error("lnreader: write plugin js", "error", err)
	}
}

func (h *LNReaderHandler) PluginIcon(w http.ResponseWriter, r *http.Request) {
	raw, err := assets.ReadFile(lnreaderIconPath)
	if err != nil {
		h.logger.Error("lnreader: read embedded plugin icon", "path", lnreaderIconPath, "error", err)
		http.Error(w, "icon unavailable", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	if _, err := w.Write(raw); err != nil {
		h.logger.Error("lnreader: write plugin icon", "error", err)
	}
}

// ---- helpers ----

// requestBaseURL is the externally visible base URL of this server as seen by
// the caller: the reverse proxy's X-Forwarded-* headers win, otherwise the
// request's own TLS state and Host. It is what goes into the plugin index and
// into the plugin file itself, so both always point back at the host the user
// actually typed.
func requestBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p != "" {
		scheme = p
	}
	host := r.Host
	if h := r.Header.Get("X-Forwarded-Host"); h != "" {
		host = h
	}
	return scheme + "://" + host
}

// absoluteURL makes a stored cover path absolute for the mobile app, which has
// no page origin to resolve against. Already-absolute covers (external CDNs)
// are returned untouched.
func (h *LNReaderHandler) absoluteURL(base, raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		h.logger.Error("lnreader: parse cover url", "url", raw, "error", err)
		return ""
	}
	if u.IsAbs() {
		return raw
	}
	return base + "/" + strings.TrimPrefix(raw, "/")
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// lnreaderChapterTitle names a chapter exactly like the web reader does.
func lnreaderChapterTitle(c *domain.TranslatedChapter) string {
	if c.TranslatedTitle != nil && *c.TranslatedTitle != "" {
		return *c.TranslatedTitle
	}
	return fmt.Sprintf("Chapter %d", c.Ordinal)
}

// lnreaderParagraphs flattens chunks into the paragraphs chunks.HTML renders
// for the web reader, minus the markup: paragraph breaks are newlines inside
// TEXT chunks, a glossary chunk is inline text that is never dropped, and
// blank paragraphs are skipped. Kept in step with chunks.HTML by
// TestLNReaderAPIChapterReturnsPlainParagraphs.
func lnreaderParagraphs(cs []domain.Chunk, entries map[uuid.UUID]*domain.GlossaryEntry) []string {
	paragraphs := []string{}
	var para strings.Builder
	flush := func() {
		if s := strings.TrimSpace(para.String()); s != "" {
			paragraphs = append(paragraphs, s)
		}
		para.Reset()
	}
	for _, c := range cs {
		text := chunks.Text(c, entries)
		if isGlossaryChunk(c) {
			para.WriteString(text)
			continue
		}
		for i, line := range strings.Split(text, "\n") {
			if i > 0 {
				flush()
			}
			para.WriteString(line)
		}
	}
	flush()
	return paragraphs
}

// isGlossaryChunk mirrors the reference check chunks.HTML makes: a chunk with
// an unparseable entry ID is treated as plain text (and logged there).
func isGlossaryChunk(c domain.Chunk) bool {
	if c.GlossaryEntryID == nil {
		return false
	}
	_, err := uuid.Parse(*c.GlossaryEntryID)
	return err == nil
}
