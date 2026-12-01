package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/forsen/llm_translator/internal/auth"
	"github.com/forsen/llm_translator/internal/chunks"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/embedder"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/lang"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/forsen/llm_translator/internal/queue"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/translator"
	"github.com/forsen/llm_translator/pkg/s3client"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

const perPage = 12

type PageUserService interface {
	GetByID(ctx context.Context, id uuid.UUID) (*domain.User, error)
	UpdateUsername(ctx context.Context, id uuid.UUID, username string) (*domain.User, error)
	UploadAvatar(ctx context.Context, userID uuid.UUID, file io.Reader, size int64) error
}

type AdminPermRepo interface {
	ListUsersPaged(ctx context.Context, search string, limit, offset int) ([]*domain.User, int, error)
	SearchUsers(ctx context.Context, query string, limit int) ([]*domain.User, error)
	ListPermissionsForUser(ctx context.Context, userID uuid.UUID) ([]storage.UserPermissionRow, error)
	GetPersonalGroupID(ctx context.Context, userID uuid.UUID) (uuid.UUID, error)
	Grant(ctx context.Context, groupID uuid.UUID, action, resourceType string, resourceID *uuid.UUID) error
}

// JobActivityRepo reports which chapters of a book are busy. One active
// chapter-scoped job per (book, ordinal) is the rule — regardless of the job
// type (B-23) — and the same map feeds the "active jobs" badge (B-22).
type JobActivityRepo interface {
	ActiveOrdinalsForBook(ctx context.Context, bookID uuid.UUID) (map[int]bool, error)
}

// EventPublisher is the slice of the event bus the pages need: a file import
// has to announce itself so open book pages refresh (B-26).
type EventPublisher interface {
	Publish(topic string, evt events.Event) error
}

type PageHandler struct {
	render           *Renderer
	originals        OriginalService
	books            TranslatedBookService
	chapters         TranslatedChapterService
	originalChapters OriginalChapterService
	sites            SiteService
	endpoints        EndpointService
	glossaries       *storage.GlossaryRepo
	jobRepo          JobActivityRepo
	embedFn          embedder.EmbedFunc
	jobsSvc          JobService
	users            PageUserService
	ac               *rbac.Checker
	perms            AdminPermRepo
	s3               *s3client.Client
	bus              EventPublisher
	logger           *slog.Logger
	// now is the clock of time-dependent UI (DeepSeek peak hours); tests pin it.
	now func() time.Time

	// §3.9 site import, wired separately by UseSiteImport (nil → the site
	// endpoints answer 503 instead of guessing).
	transSites  TransSiteRegistry
	siteCookies SiteCookies
}

func NewPageHandler(
	render *Renderer,
	originals OriginalService,
	books TranslatedBookService,
	chapters TranslatedChapterService,
	originalChapters OriginalChapterService,
	sites SiteService,
	endpoints EndpointService,
	glossaries *storage.GlossaryRepo,
	jobRepo JobActivityRepo,
	embedFn embedder.EmbedFunc,
	jobsSvc JobService,
	users PageUserService,
	ac *rbac.Checker,
	perms AdminPermRepo,
	s3 *s3client.Client,
	bus EventPublisher,
	logger *slog.Logger,
) *PageHandler {
	return &PageHandler{
		render:           render,
		originals:        originals,
		books:            books,
		chapters:         chapters,
		originalChapters: originalChapters,
		sites:            sites,
		endpoints:        endpoints,
		glossaries:       glossaries,
		jobRepo:          jobRepo,
		embedFn:          embedFn,
		jobsSvc:          jobsSvc,
		users:            users,
		ac:               ac,
		perms:            perms,
		s3:               s3,
		bus:              bus,
		logger:           logger,
		now:              time.Now,
	}
}

func (h *PageHandler) Routes(r chi.Router) {
	r.Get("/", h.home)
	r.Get("/library", h.library)
	r.Get("/books/{id}", h.book)
	r.Get("/sites", h.sources)
	r.Get("/sites/{siteID}/search", h.sourcesSearch)
	r.Get("/sites/{siteID}/books/{bookID}", h.sourcesBookDetail)
	r.Post("/sites/{siteID}/books/{bookID}/import", h.sourcesImport)
	r.Get("/originals", h.originalsList)
	r.Get("/originals/{id}", h.originalDetail)
	r.Get("/originals/{id}/cover", h.originalCoverPartial)
	r.Get("/originals/{id}/chapters-partial", h.originalChaptersPartial)
	r.Post("/originals/{id}/refresh", h.originalRefresh)
	r.Post("/originals/{id}/fetch", h.originalFetch)
	r.Post("/originals/{id}/translate", h.originalCreateTranslation)
	r.Get("/originals/{id}/chapters", h.originalChaptersList)
	r.Get("/originals/{id}/read/{ordinal}", h.readOriginalChapter)
	r.Post("/books/{id}/translate", h.bookStartTranslation)
	r.Get("/translate-peak", h.translatePeak)
	r.Post("/books/{id}/populate-glossary", h.bookPopulateGlossary)
	r.Post("/books/{id}/refactor", h.bookRefactor)
	r.Post("/books/{id}/import/preview", h.bookImportPreview)
	r.Post("/books/{id}/import", h.bookImport)
	r.Get("/books/{id}/import/site/form", h.siteImportForm)
	r.Post("/books/{id}/import/site/preview", h.siteImportPreview)
	r.Post("/books/{id}/import/site", h.siteImport)
	r.Get("/books/{id}/glossary", h.bookGlossary)
	r.Get("/books/{id}/glossary/entries/{entryID}", h.glossaryEntryCard)
	r.Get("/books/{id}/glossary/entries/{entryID}/edit", h.glossaryEntryEditForm)
	r.Post("/books/{id}/glossary/entries", h.glossaryEntryCreate)
	r.Post("/books/{id}/glossary/entries/{entryID}", h.glossaryEntrySave)
	r.Post("/books/{id}/glossary/entries/{entryID}/delete", h.glossaryEntryDelete)
	r.Post("/books/{id}/check-quality", h.bookCheckQuality)
	r.Post("/books/{id}/retranslate-flagged", h.bookRetranslateFlagged)
	r.Get("/books/{id}/chapters-partial", h.bookChaptersPartial)
	r.Get("/books/{id}/chapters", h.bookChaptersList)
	r.Get("/reader/{id}", h.readTranslatedChapter)
	r.Get("/endpoints", h.endpointsList)
	r.Post("/endpoints/create", h.endpointsCreate)
	r.Post("/api/translate-meta", h.translateMeta)
	r.Get("/jobs", h.jobs)
	r.Get("/jobs/batches-partial", h.jobsBatchesPartial)
	r.Get("/jobs/batch/{batchID}", h.batchDetail)
	r.Get("/jobs/batch/{batchID}/jobs-partial", h.batchJobsPartial)
	r.Get("/login", h.login)
	r.Get("/profile", h.profile)
	r.Post("/profile/username", h.profileUpdateUsername)
	r.Post("/profile/avatar", h.profileUploadAvatar)

	// Admin — middleware enforces manage:role so individual handlers don't need to.
	r.Route("/admin", func(r chi.Router) {
		r.Use(h.ac.Require(rbac.ActionManage, rbac.ResRole))
		r.Get("/", h.admin)
		r.Get("/users/{userID}/permissions", h.adminUserPerms)
		r.Post("/users/{userID}/grant", h.adminGrant)
		r.Post("/users/{userID}/revoke", h.adminRevoke)
		r.Get("/users/search", h.adminSearchUsers)
	})
}

// ---- Shared template types ----

type Pagination struct {
	Page       int
	TotalPages int
	PrevURL    string
	NextURL    string
	Target     string
	Transition bool
	// BaseURL/ExtraQuery are the raw link parts, for the jump-to-page input
	// (inline JS builds {BaseURL}?page=N&{ExtraQuery} for elided pages).
	BaseURL    string
	ExtraQuery string
	// Pages is the windowed set of numbered page links (first … around
	// current … last) so a far page is one click, not N arrow clicks.
	Pages []PageLink
}

// PageLink is one entry of Pagination.Pages: either a numbered page (URL empty
// for the current page) or a gap marker ("…").
type PageLink struct {
	Num     int
	URL     string
	Current bool
	Gap     bool
}

func newPagination(baseURL string, page, totalPages int, search, target string, transition bool) *Pagination {
	extra := ""
	if search != "" {
		extra = "q=" + search
	}
	return newPaginationWithQuery(baseURL, page, totalPages, extra, target, transition)
}

// newPaginationWithQuery keeps an arbitrary filter in the page links —
// "flagged=1" must survive paging (§3.14), just like the search query does.
func newPaginationWithQuery(baseURL string, page, totalPages int, extraQuery, target string, transition bool) *Pagination {
	p := &Pagination{Page: page, TotalPages: totalPages, Target: target, Transition: transition, BaseURL: baseURL, ExtraQuery: extraQuery}
	buildURL := func(pg int) string {
		u := fmt.Sprintf("%s?page=%d", baseURL, pg)
		if extraQuery != "" {
			u += "&" + extraQuery
		}
		return u
	}
	if page > 1 {
		p.PrevURL = buildURL(page - 1)
	}
	if page < totalPages {
		p.NextURL = buildURL(page + 1)
	}
	// Windowed numbers: 1, a gap, page±2, a gap, last. Adjacent or
	// overlapping windows merge without a gap.
	prev := 0
	for n := 1; n <= totalPages; n++ {
		if n != 1 && n != totalPages && (n < page-2 || n > page+2) {
			continue
		}
		if prev != 0 && n != prev+1 {
			p.Pages = append(p.Pages, PageLink{Gap: true})
		}
		pl := PageLink{Num: n, Current: n == page}
		if !pl.Current {
			pl.URL = buildURL(n)
		}
		p.Pages = append(p.Pages, pl)
		prev = n
	}
	return p
}

type BackLink struct {
	URL   string
	Label string
}

// BookCard is a flat struct for the home page template.
type BookCard struct {
	ID              string
	Title           string
	OriginalTitle   string
	Author          string
	CoverURL        string
	TargetLang      string
	TranslatedCount int
	TotalChapters   int
	Genres          []string
	Status          string
}

func (h *PageHandler) home(w http.ResponseWriter, r *http.Request) {
	// Popular: first page of books sorted by default (most recent translations)
	popular, err := h.books.ListPaged(r.Context(), "", 6, 0)
	if err != nil {
		h.logger.Error("home: list popular", "error", err)
	}

	allOriginals, _ := h.originals.List(r.Context())
	origMap := buildOrigMap(allOriginals)

	var popularCards []BookCard
	for _, b := range popular {
		popularCards = append(popularCards, buildBookCard(b, origMap))
	}

	h.render.RenderPage(w, r, "home", map[string]any{
		"Popular": popularCards,
	})
}

func (h *PageHandler) library(w http.ResponseWriter, r *http.Request) {
	search := r.URL.Query().Get("q")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	offset := (page - 1) * perPage

	total, _ := h.books.Count(r.Context(), search)
	totalPages := int(math.Ceil(float64(total) / float64(perPage)))

	books, err := h.books.ListPaged(r.Context(), search, perPage, offset)
	if err != nil {
		h.logger.Error("list translated books", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	allOriginals, _ := h.originals.List(r.Context())
	origMap := buildOrigMap(allOriginals)

	var cards []BookCard
	for _, b := range books {
		cards = append(cards, buildBookCard(b, origMap))
	}

	h.render.RenderPage(w, r, "library", map[string]any{
		"Books":      cards,
		"Search":     search,
		"Total":      total,
		"Pagination": newPagination("/library", page, totalPages, search, "#book-results", true),
	})
}

type origInfo struct {
	OriginalTitle string
	Author        string
	TotalChapters int
	Genres        []string
	Status        string
}

func buildOrigMap(originals []*domain.Original) map[uuid.UUID]*origInfo {
	m := make(map[uuid.UUID]*origInfo, len(originals))
	for _, o := range originals {
		info := &origInfo{}
		if o.TotalChapters != nil {
			info.TotalChapters = *o.TotalChapters
		}
		if o.Author != nil {
			info.Author = *o.Author
		}
		if o.OriginalTitle != nil {
			info.OriginalTitle = *o.OriginalTitle
		}
		info.Genres = o.Genres
		info.Status = o.Status
		m[o.ID] = info
	}
	return m
}

func buildBookCard(b *domain.TranslatedBook, origMap map[uuid.UUID]*origInfo) BookCard {
	card := BookCard{
		ID:         b.ID.String(),
		Title:      b.Title,
		TargetLang: b.TargetLang,
	}
	if b.CoverURL != nil {
		card.CoverURL = *b.CoverURL
	}
	if b.Author != nil && *b.Author != "" {
		card.Author = *b.Author
	}
	if orig, ok := origMap[b.OriginalID]; ok {
		card.OriginalTitle = orig.OriginalTitle
		if card.Author == "" {
			card.Author = orig.Author
		}
		card.TotalChapters = orig.TotalChapters
		card.Genres = orig.Genres
		card.Status = orig.Status
	}
	return card
}

// BookDetail is a flat struct for the book detail page.
type BookDetail struct {
	ID              string
	Title           string
	OriginalTitle   string
	Author          string
	Description     string
	CoverURL        string
	TargetLang      string
	Genres          []string
	Status          string
	TotalChapters   int
	TranslatedCount int
}

type ChapterLink struct {
	URL     string
	Ordinal int
	Title   string
	// Imported marks a chapter that came from an upload rather than from the
	// agent (§3.6, translated_chapters.source).
	Imported bool
	// Flags is what the post-translation quality check found (§3.14). Each
	// one is rendered as a pill carrying its evidence in the title attribute.
	Flags []domain.QualityFlag
	// §3.21 provenance of the write that produced this chapter's text. All
	// three are empty for a chapter written before it was recorded, and the
	// list then says nothing rather than inventing a model. Endpoint is the
	// current NAME of the endpoint row (tooltip only): it is empty when that
	// row was deleted — Model is the snapshot that survives.
	Model    string
	Flow     string
	Endpoint string
}

// translatedChapterLinks renders translated chapters as list items, carrying
// the quality verdict (§3.14) so every list shows the same pills, and the
// §3.21 provenance. endpointNames resolves the endpoint id to the name the
// tooltip shows; a missing id is not an error (ON DELETE SET NULL, renamed
// rows) — the model snapshot is the durable part.
func translatedChapterLinks(chapters []*domain.TranslatedChapter, endpointNames map[uuid.UUID]string) []ChapterLink {
	items := make([]ChapterLink, 0, len(chapters))
	for _, ch := range chapters {
		title := fmt.Sprintf("Chapter %d", ch.Ordinal)
		if ch.TranslatedTitle != nil && *ch.TranslatedTitle != "" {
			title = *ch.TranslatedTitle
		}
		item := ChapterLink{
			URL:      fmt.Sprintf("/reader/%s", ch.ID),
			Ordinal:  ch.Ordinal,
			Title:    title,
			Imported: ch.Source == domain.ChapterSourceImport,
			Flags:    ch.QualityFlags,
		}
		if ch.TranslatedByModel != nil {
			item.Model = *ch.TranslatedByModel
		}
		if ch.TranslatedByFlow != nil {
			item.Flow = *ch.TranslatedByFlow
		}
		if ch.TranslatedByEndpointID != nil {
			item.Endpoint = endpointNames[*ch.TranslatedByEndpointID]
		}
		items = append(items, item)
	}
	return items
}

// endpointNames maps endpoint id → name for the provenance tooltips. A failure
// is logged and degrades the TOOLTIP only — never the chapter list, and never
// the model snapshot the list actually shows.
func (h *PageHandler) endpointNames(ctx context.Context) map[uuid.UUID]string {
	eps, err := h.endpoints.List(ctx)
	if err != nil {
		h.logger.Error("list endpoints for chapter provenance", "error", err)
		return nil
	}
	names := make(map[uuid.UUID]string, len(eps))
	for _, ep := range eps {
		names[ep.ID] = ep.Name
	}
	return names
}

// listBookChapters answers the chapter list for a book, optionally filtered to
// the chapters a quality check flagged (§3.14). The filter is a SQL predicate,
// never a slice filtered in Go, so limit/offset stay honest.
func (h *PageHandler) listBookChapters(r *http.Request, bookID uuid.UUID, flaggedOnly bool, sort domain.SortOrder, limit, offset int) ([]*domain.TranslatedChapter, error) {
	if flaggedOnly {
		return h.chapters.ListFlaggedByBook(r.Context(), bookID, sort, limit, offset)
	}
	return h.chapters.ListByBook(r.Context(), bookID, sort, limit, offset)
}

func flaggedOnlyRequested(r *http.Request) bool {
	return r.URL.Query().Get("flagged") == "1"
}

func originalChapterLinks(originalID string, chapters []*domain.OriginalChapter) []ChapterLink {
	links := make([]ChapterLink, 0, len(chapters))
	for _, ch := range chapters {
		title := fmt.Sprintf("Chapter %d", ch.Ordinal)
		if ch.Title != nil && *ch.Title != "" {
			title = *ch.Title
		}
		links = append(links, ChapterLink{
			URL:     fmt.Sprintf("/originals/%s/read/%d", originalID, ch.Ordinal),
			Ordinal: ch.Ordinal,
			Title:   title,
		})
	}
	return links
}

func (h *PageHandler) book(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	book, err := h.books.GetByID(r.Context(), id)
	if err != nil {
		h.logger.Error("get translated book", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if book == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	original, _ := h.originals.GetByID(r.Context(), book.OriginalID)
	chapters, _ := h.chapters.ListByBook(r.Context(), book.ID, domain.SortDesc, 10, 0)
	chapterCount, _ := h.chapters.CountByBook(r.Context(), book.ID)
	originalChapterCount, _ := h.originalChapters.CountByOriginal(r.Context(), book.OriginalID)
	// B-22: every chapter-scoped job counts, not only the translate ones.
	active, err := h.jobRepo.ActiveOrdinalsForBook(r.Context(), book.ID)
	if err != nil {
		h.logger.Error("list active jobs", "error", err, "book_id", book.ID)
	}

	detail := BookDetail{
		ID:              book.ID.String(),
		Title:           book.Title,
		TargetLang:      book.TargetLang,
		TranslatedCount: chapterCount,
	}

	if book.CoverURL != nil {
		detail.CoverURL = *book.CoverURL
	}
	if book.Author != nil && *book.Author != "" {
		detail.Author = *book.Author
	}
	if book.Description != nil && *book.Description != "" {
		detail.Description = *book.Description
	}

	if original != nil {
		if original.OriginalTitle != nil {
			detail.OriginalTitle = *original.OriginalTitle
		}
		if detail.Author == "" && original.Author != nil {
			detail.Author = *original.Author
		}
		if detail.Description == "" && original.Description != nil {
			detail.Description = *original.Description
		}
		if original.TotalChapters != nil {
			detail.TotalChapters = *original.TotalChapters
		}
		detail.Genres = original.Genres
		detail.Status = original.Status
	}

	flaggedCount, err := h.chapters.CountFlaggedByBook(r.Context(), book.ID)
	if err != nil {
		h.logger.Error("count flagged chapters", "error", err, "book_id", book.ID)
	}

	// §3.21: the translate dialog offers the endpoint and flow this batch runs
	// with, defaulted to the book's own.
	endpointChoices, flowChoices := h.translateChoices(r.Context(), book)

	h.render.RenderPage(w, r, "book", map[string]any{
		"NavPath":              "/",
		"BackLink":             BackLink{URL: "/library", Label: "Library"},
		"Book":                 detail,
		"BookID":               book.ID.String(),
		"EndpointChoices":      endpointChoices,
		"FlowChoices":          flowChoices,
		"Chapters":             translatedChapterLinks(chapters, h.endpointNames(r.Context())),
		"ChapterCount":         chapterCount,
		"OriginalChapterCount": originalChapterCount,
		"HasEndpoint":          book.AgentEndpointID != nil,
		"HasFlow":              book.Flow != "",
		"ActiveJobs":           len(active),
		"FlaggedCount":         flaggedCount,
		"FlaggedOnly":          false,
	})
}

func (h *PageHandler) bookStartTranslation(w http.ResponseWriter, r *http.Request) {
	if !h.ac.Can(r.Context(), rbac.ActionWrite, rbac.ResTranslatedBook, nil) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	book, err := h.books.GetByID(r.Context(), bookID)
	if err != nil || book == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if book.AgentEndpointID == nil {
		http.Error(w, "no agent endpoint configured", http.StatusBadRequest)
		return
	}
	if book.Flow == "" {
		http.Error(w, "no flow configured", http.StatusBadRequest)
		return
	}

	fromCh, _ := strconv.Atoi(r.FormValue("from"))
	toCh, _ := strconv.Atoi(r.FormValue("to"))
	if fromCh <= 0 {
		fromCh = 1
	}
	if toCh <= 0 || toCh < fromCh {
		http.Error(w, "invalid chapter range", http.StatusBadRequest)
		return
	}

	// Load original chapters in range.
	allOrigChapters, err := h.originalChapters.ListByOriginal(r.Context(), book.OriginalID, domain.SortAsc, 0, 0)
	if err != nil {
		h.logger.Error("list original chapters", "error", err)
		http.Error(w, "failed to list chapters", http.StatusInternalServerError)
		return
	}

	// Build set of already translated ordinals.
	translatedChapters, _ := h.chapters.ListByBook(r.Context(), bookID, domain.SortAsc, 0, 0)
	translated := make(map[int]bool)
	for _, ch := range translatedChapters {
		translated[ch.Ordinal] = true
	}

	// Skip ordinals that already have a queued/running chapter-scoped job of
	// any type (B-11: double click; B-23: a refactor/populate/import holds the
	// same chapter).
	active, err := h.jobRepo.ActiveOrdinalsForBook(r.Context(), book.ID)
	if err != nil {
		h.logger.Error("list active jobs", "error", err, "book_id", book.ID)
		http.Error(w, "failed to list active jobs", http.StatusInternalServerError)
		return
	}

	// B-60: with the box ticked the already translated chapters in the range
	// are re-enqueued and their current translation is replaced.
	retranslate := r.FormValue("retranslate") != ""
	verb := "Translate"
	if retranslate {
		verb = "Retranslate"
	}

	// §3.21: the dialog may name an endpoint and a flow for THIS batch.
	opts, err := h.parseTranslateOptions(r, book)
	if err != nil {
		h.logger.Error("translate: bad model choice", "error", err, "book_id", book.ID)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	h.logger.Info("translate batch model choice",
		"book_id", book.ID,
		"endpoint_id", opts.EndpointID,
		"flow", opts.Flow,
		"book_agent_endpoint_id", book.AgentEndpointID,
		"book_flow", book.Flow,
	)

	params := TranslateBatch(
		fmt.Sprintf("%s: %s ch.%d-%d", verb, book.Title, fromCh, toCh),
		book.ID,
		planTranslation(allOrigChapters, translated, active, fromCh, toCh, retranslate),
		opts,
	)
	if len(params.Jobs) == 0 {
		http.Redirect(w, r, fmt.Sprintf("/books/%s", bookID), http.StatusSeeOther)
		return
	}

	_, _, err = h.jobsSvc.EnqueueBatch(r.Context(), params)
	if err != nil {
		h.logger.Error("enqueue translate batch", "error", err)
		http.Error(w, "failed to create translation jobs", http.StatusInternalServerError)
		return
	}

	w.Header().Set("HX-Trigger", "translation-started")
	w.WriteHeader(http.StatusOK)
}

func (h *PageHandler) bookChaptersPartial(w http.ResponseWriter, r *http.Request) {
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	flaggedOnly := flaggedOnlyRequested(r)
	chapters, err := h.listBookChapters(r, bookID, flaggedOnly, domain.SortDesc, 10, 0)
	if err != nil {
		h.logger.Error("list translated chapters", "error", err, "book_id", bookID, "flagged_only", flaggedOnly)
		http.Error(w, "failed to list chapters", http.StatusInternalServerError)
		return
	}
	chapterCount, err := h.chapters.CountByBook(r.Context(), bookID)
	if err != nil {
		h.logger.Error("count translated chapters", "error", err, "book_id", bookID)
	}
	flaggedCount, err := h.chapters.CountFlaggedByBook(r.Context(), bookID)
	if err != nil {
		h.logger.Error("count flagged chapters", "error", err, "book_id", bookID)
	}
	// B-22: the badge counts every chapter-scoped job of this book.
	active, err := h.jobRepo.ActiveOrdinalsForBook(r.Context(), bookID)
	if err != nil {
		h.logger.Error("list active jobs", "error", err, "book_id", bookID)
	}

	h.render.RenderPartial(w, "book_chapters", map[string]any{
		"BookID":       bookID.String(),
		"Chapters":     translatedChapterLinks(chapters, h.endpointNames(r.Context())),
		"ChapterCount": chapterCount,
		"ActiveJobs":   len(active),
		"FlaggedCount": flaggedCount,
		"FlaggedOnly":  flaggedOnly,
	})
}

func (h *PageHandler) bookGlossary(w http.ResponseWriter, r *http.Request) {
	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	book, err := h.books.GetByID(r.Context(), bookID)
	if err != nil || book == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	canEdit := h.canEditGlossary(r)

	glossaries, err := h.glossaries.ListByBookAttachment(r.Context(), bookID)
	if err != nil {
		h.logger.Error("book glossary: list glossaries", "book", bookID, "error", err)
	}
	if err != nil || len(glossaries) == 0 {
		// Nothing attached → nothing to list and nothing to write to (§3.5).
		h.render.RenderPage(w, r, "glossary", emptyGlossaryPageData(
			bookID.String(), book.Title,
			BackLink{URL: fmt.Sprintf("/books/%s", bookID), Label: book.Title},
		))
		return
	}

	gid := glossaries[0].ID
	search := r.URL.Query().Get("q")
	mode := r.URL.Query().Get("mode") // "semantic" or ""
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}

	const glossaryPerPage = 50
	var entries []domain.GlossaryEntry
	var total int

	if mode == "semantic" && search != "" && h.embedFn != nil {
		emb, err := h.embedFn(search)
		if err != nil {
			h.logger.Error("book glossary: embed query", "book", bookID, "error", err)
		} else {
			var gids []uuid.UUID
			for _, g := range glossaries {
				gids = append(gids, g.ID)
			}
			entries, err = h.glossaries.SemanticSearch(r.Context(), gids, emb, glossaryPerPage)
			if err != nil {
				h.logger.Error("book glossary: semantic search", "book", bookID, "error", err)
			}
			total = len(entries)
		}
	} else {
		total, err = h.glossaries.CountEntriesSearch(r.Context(), gid, search)
		if err != nil {
			h.logger.Error("book glossary: count entries", "glossary", gid, "error", err)
		}
		offset := (page - 1) * glossaryPerPage
		entries, err = h.glossaries.ListEntriesPaged(r.Context(), gid, search, glossaryPerPage, offset)
		if err != nil {
			h.logger.Error("book glossary: list entries", "glossary", gid, "error", err)
		}
	}

	// One view per entry so the list and every HTMX response render through the
	// same card partial (§3.5).
	views := make([]glossaryEntryView, 0, len(entries))
	for i := range entries {
		views = append(views, newGlossaryEntryView(bookID.String(), &entries[i], canEdit))
	}

	totalPages := int(math.Ceil(float64(total) / float64(glossaryPerPage)))

	baseURL := fmt.Sprintf("/books/%s/glossary", bookID)
	paginationSearch := search
	if mode == "semantic" {
		paginationSearch = "" // no pagination for semantic search
	}

	h.render.RenderPage(w, r, "glossary", map[string]any{
		"NavPath":    "/",
		"BackLink":   BackLink{URL: fmt.Sprintf("/books/%s", bookID), Label: book.Title},
		"BookID":     bookID.String(),
		"BookTitle":  book.Title,
		"Entries":    views,
		"Total":      total,
		"Search":     search,
		"Mode":       mode,
		"CanEdit":    canEdit,
		"Categories": glossaryCategories(),
		// §3.18: the "Add entry" form renders the same 2×6 declension grid as
		// the edit form, blank.
		"NewEntry":   emptyEntryFormCells(),
		"Pagination": newPagination(baseURL, page, totalPages, paginationSearch, "#glossary-results", true),
	})
}

// ---- Sources ----

type SourceSite struct {
	ID   string
	Name string
}

type SearchResult struct {
	SiteID        string
	BookID        string
	Title         string
	Author        string
	Description   string
	CoverURL      string
	TotalChapters int
}

func (h *PageHandler) sources(w http.ResponseWriter, r *http.Request) {
	siteList := h.sites.List()

	var sites []SourceSite
	for _, s := range siteList {
		sites = append(sites, SourceSite{ID: s.ID, Name: s.Name})
	}

	activeSite := ""
	if len(sites) > 0 {
		activeSite = sites[0].ID
	}

	h.render.RenderPage(w, r, "sources", map[string]any{
		"NavPath":    "/sites",
		"Sites":      sites,
		"ActiveSite": activeSite,
	})
}

func (h *PageHandler) sourcesSearch(w http.ResponseWriter, r *http.Request) {
	siteID := chi.URLParam(r, "siteID")
	query := r.URL.Query().Get("q")
	if query == "" {
		h.render.RenderPartial(w, "search_results", map[string]any{
			"Results": []SearchResult{},
		})
		return
	}

	books, err := h.sites.SearchBooks(r.Context(), siteID, query)
	if err != nil {
		h.logger.Error("search books", "site", siteID, "error", err)
		h.render.RenderPartial(w, "search_results", map[string]any{
			"Error": err.Error(),
		})
		return
	}

	var results []SearchResult
	for _, b := range books {
		results = append(results, SearchResult{
			SiteID:        siteID,
			BookID:        b.BookID,
			Title:         b.Title,
			Author:        b.Author,
			Description:   b.Description,
			CoverURL:      b.CoverURL,
			TotalChapters: b.TotalChapters,
		})
	}

	h.render.RenderPartial(w, "search_results", map[string]any{
		"Results": results,
	})
}

func (h *PageHandler) sourcesBookDetail(w http.ResponseWriter, r *http.Request) {
	siteID := chi.URLParam(r, "siteID")
	bookID := chi.URLParam(r, "bookID")

	meta, err := h.sites.FetchBookMeta(r.Context(), siteID, bookID)
	if err != nil {
		h.logger.Error("fetch book meta", "error", err)
		h.render.RenderPartial(w, "source_book_detail", map[string]any{
			"Error": err.Error(),
		})
		return
	}

	chapters, err := h.sites.FetchChapterList(r.Context(), siteID, bookID)
	if err != nil {
		h.logger.Error("fetch chapter list", "error", err)
	}

	h.render.RenderPartial(w, "source_book_detail", map[string]any{
		"SiteID":        siteID,
		"BookID":        bookID,
		"Title":         meta.Title,
		"Author":        meta.Author,
		"Description":   meta.Description,
		"CoverURL":      meta.CoverURL,
		"TotalChapters": meta.TotalChapters,
		"ChapterCount":  len(chapters),
	})
}

// upsertOriginal fetches metadata from source site and creates or updates an Original.
func (h *PageHandler) upsertOriginal(ctx context.Context, siteID, bookID string) (*domain.Original, error) {
	meta, err := h.sites.FetchBookMeta(ctx, siteID, bookID)
	if err != nil {
		return nil, fmt.Errorf("fetch book meta: %w", err)
	}

	sourceURL := fmt.Sprintf("%s/%s", siteID, bookID)

	coverURL := meta.CoverURL

	existing, _ := h.originals.FindBySourceURL(ctx, sourceURL)

	params := &domain.CreateOriginalParams{
		Title:         meta.Title,
		OriginalTitle: &meta.Title,
		Author:        &meta.Author,
		Description:   &meta.Description,
		CoverURL:      &coverURL,
		SourceLang:    "zh",
		SourceURL:     &sourceURL,
		TotalChapters: &meta.TotalChapters,
	}

	var original *domain.Original
	if existing != nil {
		original, err = h.originals.Update(ctx, existing.ID, params)
	} else {
		original, err = h.originals.Create(ctx, params)
	}
	if err != nil {
		return nil, err
	}

	// Enqueue cover download job.
	if coverURL != "" && !strings.HasPrefix(coverURL, "/uploads/") {
		h.jobsSvc.Enqueue(ctx, &domain.CreateJobParams{
			JobType: "download_cover",
			Label:   fmt.Sprintf("Cover: %s", original.Title),
			Payload: map[string]any{
				"original_id": original.ID,
				"cover_url":   coverURL,
				"site_id":     siteID,
				"book_id":     bookID,
			},
			Priority:       5,
			MaxRetries:     3,
			TimeoutSeconds: 60,
		})
	}

	return original, nil
}

func (h *PageHandler) sourcesImport(w http.ResponseWriter, r *http.Request) {
	if !h.ac.Can(r.Context(), rbac.ActionWrite, rbac.ResOriginal, nil) {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	siteID := chi.URLParam(r, "siteID")
	bookID := chi.URLParam(r, "bookID")

	original, err := h.upsertOriginal(r.Context(), siteID, bookID)
	if err != nil {
		h.logger.Error("import original", "error", err)
		http.Error(w, "failed to import", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, fmt.Sprintf("/originals/%s", original.ID), http.StatusSeeOther)
}

// ---- Originals ----

type OriginalCard struct {
	ID            string
	Title         string
	OriginalTitle string
	Author        string
	CoverURL      string
	SourceLang    string
	TotalChapters int
}

func (h *PageHandler) originalsList(w http.ResponseWriter, r *http.Request) {
	originals, err := h.originals.List(r.Context())
	if err != nil {
		h.logger.Error("list originals", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	var cards []OriginalCard
	for _, o := range originals {
		c := OriginalCard{
			ID:         o.ID.String(),
			Title:      o.Title,
			SourceLang: o.SourceLang,
		}
		if o.OriginalTitle != nil {
			c.OriginalTitle = *o.OriginalTitle
		}
		if o.Author != nil {
			c.Author = *o.Author
		}
		if o.CoverURL != nil {
			c.CoverURL = *o.CoverURL
		}
		if o.TotalChapters != nil {
			c.TotalChapters = *o.TotalChapters
		}
		cards = append(cards, c)
	}

	h.render.RenderPage(w, r, "originals", map[string]any{
		"NavPath":   "/originals",
		"Originals": cards,
	})
}

func (h *PageHandler) originalDetail(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	original, err := h.originals.GetByID(r.Context(), id)
	if err != nil || original == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	rawChapters, _ := h.originalChapters.ListByOriginal(r.Context(), id, domain.SortDesc, 10, 0)
	chapterCount, _ := h.originalChapters.CountByOriginal(r.Context(), id)
	translations, _ := h.books.ListByOriginal(r.Context(), id)
	allEps, _ := h.endpoints.List(r.Context())

	var agentEps []*domain.LLMEndpoint
	for _, ep := range allEps {
		if ep.APIType != "qwen-mt" {
			agentEps = append(agentEps, ep)
		}
	}

	chapters := originalChapterLinks(id.String(), rawChapters)

	h.render.RenderPage(w, r, "original", map[string]any{
		"NavPath":                "/originals",
		"BackLink":               BackLink{URL: "/originals", Label: "Originals"},
		"Original":               original,
		"OriginalID":             id.String(),
		"Chapters":               chapters,
		"ChapterCount":           chapterCount,
		"Endpoints":              agentEps,
		"AllEndpoints":           allEps,
		"Flows":                  translator.AllFlows(),
		"Translations":           translations,
		"CanWriteOriginal":       h.ac.Can(r.Context(), rbac.ActionWrite, rbac.ResOriginal, nil),
		"CanWriteTranslatedBook": h.ac.Can(r.Context(), rbac.ActionWrite, rbac.ResTranslatedBook, nil),
	})
}

func (h *PageHandler) originalCoverPartial(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	original, err := h.originals.GetByID(r.Context(), id)
	if err != nil || original == nil {
		http.NotFound(w, r)
		return
	}

	coverURL := ""
	if original.CoverURL != nil {
		coverURL = *original.CoverURL
	}

	h.render.RenderPartial(w, "original_cover", map[string]any{
		"CoverURL": coverURL,
	})
}

func (h *PageHandler) originalChaptersPartial(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	rawChapters, _ := h.originalChapters.ListByOriginal(r.Context(), id, domain.SortDesc, 10, 0)
	chapterCount, _ := h.originalChapters.CountByOriginal(r.Context(), id)

	h.render.RenderPartial(w, "original_chapters", map[string]any{
		"OriginalID":   id.String(),
		"Chapters":     originalChapterLinks(id.String(), rawChapters),
		"ChapterCount": chapterCount,
	})
}

func (h *PageHandler) originalChaptersList(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	original, err := h.originals.GetByID(r.Context(), id)
	if err != nil || original == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	page := 1
	if p, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && p > 0 {
		page = p
	}
	const perPage = 50
	offset := (page - 1) * perPage

	rawChapters, _ := h.originalChapters.ListByOriginal(r.Context(), id, domain.SortAsc, perPage, offset)
	total, _ := h.originalChapters.CountByOriginal(r.Context(), id)
	totalPages := (total + perPage - 1) / perPage

	baseURL := fmt.Sprintf("/originals/%s/chapters", id)
	h.render.RenderPage(w, r, "chapters_list", map[string]any{
		"NavPath":    "/originals",
		"BackLink":   BackLink{URL: fmt.Sprintf("/originals/%s", id), Label: original.Title},
		"Chapters":   originalChapterLinks(id.String(), rawChapters),
		"Total":      total,
		"Pagination": newPagination(baseURL, page, totalPages, "", "#page", true),
	})
}

func (h *PageHandler) bookChaptersList(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	book, err := h.books.GetByID(r.Context(), id)
	if err != nil {
		h.logger.Error("get book for chapters list", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if book == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	page := 1
	if p, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && p > 0 {
		page = p
	}
	const perPage = 50
	offset := (page - 1) * perPage

	flaggedOnly := flaggedOnlyRequested(r)
	chapters, err := h.listBookChapters(r, id, flaggedOnly, domain.SortAsc, perPage, offset)
	if err != nil {
		h.logger.Error("list translated chapters", "error", err, "book_id", id, "flagged_only", flaggedOnly)
		http.Error(w, "failed to list chapters", http.StatusInternalServerError)
		return
	}
	flaggedCount, err := h.chapters.CountFlaggedByBook(r.Context(), id)
	if err != nil {
		h.logger.Error("count flagged chapters", "error", err, "book_id", id)
	}
	total := flaggedCount
	if !flaggedOnly {
		total, err = h.chapters.CountByBook(r.Context(), id)
		if err != nil {
			h.logger.Error("count translated chapters", "error", err, "book_id", id)
		}
	}
	totalPages := (total + perPage - 1) / perPage

	baseURL := fmt.Sprintf("/books/%s/chapters", id)
	query := ""
	if flaggedOnly {
		query = "flagged=1"
	}
	h.render.RenderPage(w, r, "chapters_list", map[string]any{
		"NavPath":      "/",
		"BackLink":     BackLink{URL: fmt.Sprintf("/books/%s", id), Label: book.Title},
		"Chapters":     translatedChapterLinks(chapters, h.endpointNames(r.Context())),
		"Total":        total,
		"BookID":       id.String(),
		"FlaggedOnly":  flaggedOnly,
		"FlaggedCount": flaggedCount,
		"Pagination":   newPaginationWithQuery(baseURL, page, totalPages, query, "#page", true),
	})
}

func (h *PageHandler) originalRefresh(w http.ResponseWriter, r *http.Request) {
	if !h.ac.Can(r.Context(), rbac.ActionWrite, rbac.ResOriginal, nil) {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	original, err := h.originals.GetByID(r.Context(), id)
	if err != nil || original == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if original.SourceURL == nil {
		http.Error(w, "no source URL", http.StatusBadRequest)
		return
	}

	parts := splitSourceURL(*original.SourceURL)
	if parts == nil {
		http.Error(w, "invalid source URL", http.StatusBadRequest)
		return
	}

	_, err = h.upsertOriginal(r.Context(), parts[0], parts[1])
	if err != nil {
		h.logger.Error("refresh original", "error", err)
		http.Error(w, "failed to refresh", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, fmt.Sprintf("/originals/%s", id), http.StatusSeeOther)
}

func (h *PageHandler) originalFetch(w http.ResponseWriter, r *http.Request) {
	if !h.ac.Can(r.Context(), rbac.ActionWrite, rbac.ResOriginal, nil) {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	original, err := h.originals.GetByID(r.Context(), id)
	if err != nil || original == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if original.SourceURL == nil {
		http.Error(w, "no source URL", http.StatusBadRequest)
		return
	}

	parts := splitSourceURL(*original.SourceURL)
	if parts == nil {
		http.Error(w, "invalid source URL format", http.StatusBadRequest)
		return
	}

	fromCh, _ := strconv.Atoi(r.FormValue("from"))
	toCh, _ := strconv.Atoi(r.FormValue("to"))
	overwrite := r.FormValue("overwrite") == "1"
	if fromCh < 1 {
		fromCh = 1
	}
	if toCh < 1 {
		toCh = 999999
	}

	// Build set of already fetched ordinals.
	existingChapters, _ := h.originalChapters.ListByOriginal(r.Context(), id, domain.SortAsc, 0, 0)
	fetched := make(map[int]bool)
	if !overwrite {
		for _, ch := range existingChapters {
			fetched[ch.Ordinal] = true
		}
	}

	// Create batch immediately — jobs resolve chapter URLs themselves via cached FetchChapterList.
	b := queue.NewBatch(fmt.Sprintf("Fetch: %s ch.%d-%d", original.Title, fromCh, toCh))
	var prev *queue.Job
	for ordinal := fromCh; ordinal <= toCh; ordinal++ {
		if fetched[ordinal] {
			continue
		}
		j := b.Add("fetch_chapter", fmt.Sprintf("Ch.%d", ordinal), map[string]any{
			"original_id": original.ID,
			"site_id":     parts[0],
			"book_id":     parts[1],
			"ordinal":     ordinal,
			"overwrite":   overwrite,
		})
		if prev != nil {
			j.After(*prev)
		}
		prev = &j
	}

	params := b.Params()
	if len(params.Jobs) == 0 {
		http.Redirect(w, r, fmt.Sprintf("/originals/%s", id), http.StatusSeeOther)
		return
	}

	_, _, err = h.jobsSvc.EnqueueBatch(r.Context(), params)
	if err != nil {
		h.logger.Error("enqueue fetch batch", "error", err)
		http.Error(w, "failed to create fetch jobs", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, fmt.Sprintf("/originals/%s", id), http.StatusSeeOther)
}

func splitSourceURL(s string) []string {
	// source_url format: "siteID/bookID"
	for i, c := range s {
		if c == '/' {
			if i > 0 && i < len(s)-1 {
				return []string{s[:i], s[i+1:]}
			}
		}
	}
	return nil
}

func (h *PageHandler) originalCreateTranslation(w http.ResponseWriter, r *http.Request) {
	if !h.ac.Can(r.Context(), rbac.ActionWrite, rbac.ResTranslatedBook, nil) {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	userID, _ := auth.UserIDFromContext(r.Context())

	originalID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	original, err := h.originals.GetByID(r.Context(), originalID)
	if err != nil || original == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	title := r.FormValue("title")
	if title == "" {
		title = original.Title
	}
	author := r.FormValue("author")
	description := r.FormValue("description")
	// B-17: no fallback — the form's <select name="target_lang"> always sends a
	// value, and a client that does not gets a 400 from the service.
	targetLang := r.FormValue("target_lang")

	var coverURL *string
	if original.CoverURL != nil {
		coverURL = original.CoverURL
	}
	var authorPtr *string
	if author != "" {
		authorPtr = &author
	}
	var descPtr *string
	if description != "" {
		descPtr = &description
	}

	// B-14: no fallback — the form must send a known flow.
	flow := r.FormValue("flow")
	if !validFlow(flow) {
		http.Error(w, fmt.Sprintf("flow is required and must be one of the supported flows, got %q", flow), http.StatusBadRequest)
		return
	}

	params := &domain.CreateTranslatedBookParams{
		OriginalID:  originalID,
		Title:       title,
		Author:      authorPtr,
		Description: descPtr,
		TargetLang:  targetLang,
		CoverURL:    coverURL,
		Flow:        flow,
		CreatedBy:   &userID,
	}
	if epID, err := uuid.Parse(r.FormValue("agent_endpoint_id")); err == nil {
		params.AgentEndpointID = &epID
	}
	if tepID, err := uuid.Parse(r.FormValue("translation_endpoint_id")); err == nil {
		params.TranslationEndpointID = &tepID
	}

	book, err := h.books.Create(r.Context(), params)
	if err != nil {
		h.logger.Error("create translation", "error", err)
		// B-15: bad input (missing field, unknown original) is 400, not 500.
		if errors.Is(err, domain.ErrValidation) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, "failed to create translation", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, fmt.Sprintf("/books/%s", book.ID), http.StatusSeeOther)
}

func (h *PageHandler) translateMeta(w http.ResponseWriter, r *http.Request) {
	if !h.ac.Can(r.Context(), rbac.ActionWrite, rbac.ResTranslatedBook, nil) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	var req struct {
		EndpointID  string `json:"endpoint_id"`
		TargetLang  string `json:"target_lang"`
		Title       string `json:"title"`
		Author      string `json:"author"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}

	epID, err := uuid.Parse(req.EndpointID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid endpoint_id"})
		return
	}

	ep, err := h.endpoints.GetByID(r.Context(), epID)
	if err != nil || ep == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "endpoint not found"})
		return
	}

	var result struct {
		Title       string `json:"title"`
		Author      string `json:"author"`
		Description string `json:"description"`
	}

	if ep.APIType == "qwen-mt" {
		// Qwen-MT: translate each field separately.
		client := llmclient.NewQwenMT(ep.BaseURL, ep.APIKey, ep.ModelName)
		res, err := translateMetaQwen(r.Context(), client, ep.MaxOutputTokens, req.TargetLang,
			metaFields{Title: req.Title, Author: req.Author, Description: req.Description})
		if err != nil {
			h.logger.Error("translate meta (qwen-mt)", "endpoint", ep.Name, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		result.Title, result.Author, result.Description = res.Title, res.Author, res.Description
	} else {
		// Generic LLM: translate via chat completion.
		langName := lang.Name(lang.Code(req.TargetLang))

		var fields []string
		fields = append(fields, fmt.Sprintf("Title: %s", req.Title))
		if req.Author != "" {
			fields = append(fields, fmt.Sprintf("Author: %s", req.Author))
		}
		if req.Description != "" {
			fields = append(fields, fmt.Sprintf("Description: %s", req.Description))
		}

		prompt := fmt.Sprintf(
			"Translate the following novel metadata to %s. Return ONLY a JSON object with the same fields provided. Transliterate author name phonetically. Do NOT invent or add any information that is not present in the input. No markdown, no explanation.\n\n%s",
			langName, strings.Join(fields, "\n"),
		)

		client, err := llmclient.FromEndpoint(ep)
		if err != nil {
			h.logger.Error("translate meta", "endpoint", ep.Name, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		resp, err := client.Complete(r.Context(), &llmclient.Request{
			Instructions:    "You are a professional translator. Translate only what is given. Never invent or hallucinate content.",
			Input:           []llmclient.Item{llmclient.UserItem(prompt)},
			MaxOutputTokens: ep.MaxOutputTokens,
		})
		if err != nil {
			h.logger.Error("translate meta", "endpoint", ep.Name, "error", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}

		content := strings.TrimSpace(resp.Text)
		content = strings.TrimPrefix(content, "```json")
		content = strings.TrimPrefix(content, "```")
		content = strings.TrimSuffix(content, "```")
		content = strings.TrimSpace(content)

		if err := json.Unmarshal([]byte(content), &result); err != nil {
			result.Title = content
		}
	}

	writeJSON(w, http.StatusOK, result)
}

// ---- Endpoints ----

func (h *PageHandler) endpointsList(w http.ResponseWriter, r *http.Request) {
	if !h.ac.Can(r.Context(), rbac.ActionManage, rbac.ResEndpoint, nil) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	eps, err := h.endpoints.List(r.Context())
	if err != nil {
		h.logger.Error("list endpoints", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	h.render.RenderPage(w, r, "endpoints", map[string]any{
		"NavPath":   "/endpoints",
		"Endpoints": eps,
	})
}

func (h *PageHandler) endpointsCreate(w http.ResponseWriter, r *http.Request) {
	if !h.ac.Can(r.Context(), rbac.ActionManage, rbac.ResEndpoint, nil) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	maxCtx, _ := strconv.Atoi(r.FormValue("max_context_tokens"))
	maxConc, _ := strconv.Atoi(r.FormValue("max_concurrent"))
	if maxConc < 1 {
		maxConc = 2
	}

	var maxCtxPtr *int
	if maxCtx > 0 {
		maxCtxPtr = &maxCtx
	}

	// §3.7: the output limit is required — a bad value is bad input, not a 500.
	maxOut, err := strconv.Atoi(r.FormValue("max_output_tokens"))
	if err != nil || maxOut <= 0 {
		h.logger.Error("create endpoint", "error", "invalid max_output_tokens", "value", r.FormValue("max_output_tokens"))
		http.Error(w, "max_output_tokens is required and must be > 0", http.StatusBadRequest)
		return
	}

	apiType := r.FormValue("api_type")
	if apiType == "" {
		apiType = "openai"
	}

	_, err = h.endpoints.Create(r.Context(), &domain.CreateEndpointParams{
		Name:             r.FormValue("name"),
		BaseURL:          r.FormValue("base_url"),
		APIKey:           r.FormValue("api_key"),
		APIType:          apiType,
		ModelName:        r.FormValue("model_name"),
		MaxContextTokens: maxCtxPtr,
		MaxOutputTokens:  maxOut,
		MaxConcurrent:    maxConc,
	})
	if err != nil {
		h.logger.Error("create endpoint", "error", err)
		if errors.Is(err, domain.ErrValidation) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/endpoints", http.StatusSeeOther)
}

// ---- Reader ----

func textToHTML(text string) template.HTML { return chunks.TextToHTML(text) }

func (h *PageHandler) readOriginalChapter(w http.ResponseWriter, r *http.Request) {
	originalID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	ordinal, err := strconv.Atoi(chi.URLParam(r, "ordinal"))
	if err != nil {
		http.Error(w, "invalid ordinal", http.StatusBadRequest)
		return
	}

	chapter, err := h.originalChapters.GetByOrdinal(r.Context(), originalID, ordinal)
	if err != nil || chapter == nil {
		http.Error(w, "chapter not found", http.StatusNotFound)
		return
	}

	title := fmt.Sprintf("Chapter %d", ordinal)
	if chapter.Title != nil && *chapter.Title != "" {
		title = *chapter.Title
	}

	backURL := fmt.Sprintf("/originals/%s", originalID)
	prevURL := ""
	nextURL := ""
	if ordinal > 1 {
		prevURL = fmt.Sprintf("/originals/%s/read/%d", originalID, ordinal-1)
	}
	nextURL = fmt.Sprintf("/originals/%s/read/%d", originalID, ordinal+1)

	h.render.RenderPage(w, r, "reader", map[string]any{
		"NavPath":   "/originals",
		"Title":     title,
		"Ordinal":   ordinal,
		"Content":   textToHTML(chapter.RawText),
		"BackURL":   backURL,
		"BackLabel": "Original",
		"PrevURL":   prevURL,
		"NextURL":   nextURL,
	})
}

func (h *PageHandler) readTranslatedChapter(w http.ResponseWriter, r *http.Request) {
	chapterID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}

	chapter, err := h.chapters.GetByID(r.Context(), chapterID)
	if err != nil || chapter == nil {
		http.Error(w, "chapter not found", http.StatusNotFound)
		return
	}

	title := fmt.Sprintf("Chapter %d", chapter.Ordinal)
	if chapter.TranslatedTitle != nil && *chapter.TranslatedTitle != "" {
		title = *chapter.TranslatedTitle
	}

	// Parse translated_chunks JSON → render text.
	cs, err := chunks.Parse(chapter.TranslatedChunks)
	if err != nil {
		slog.Error("parse translated chunks", "chapter_id", chapterID, "error", err)
	}
	// One query for all referenced entries (B-7).
	entries, err := h.glossaries.GetEntriesByIDs(r.Context(), chunks.EntryIDs(cs))
	if err != nil {
		slog.Error("load glossary entries", "chapter_id", chapterID, "error", err)
		entries = map[uuid.UUID]*domain.GlossaryEntry{}
	}
	content := chunks.HTML(cs, entries)

	// Glossary data for the reader popover: id → {original, translated, category, context}.
	type glossaryInfo struct {
		Original   string `json:"o"`
		Translated string `json:"t"`
		Category   string `json:"c,omitempty"`
		Context    string `json:"x,omitempty"`
	}
	glossaryData := make(map[string]glossaryInfo, len(entries))
	for id, e := range entries {
		gi := glossaryInfo{Original: e.TermOriginal, Translated: e.TermTranslated}
		if e.Category != nil {
			gi.Category = string(*e.Category)
		}
		if e.Context != nil {
			gi.Context = *e.Context
		}
		glossaryData[id.String()] = gi
	}
	glossaryJSON, err := json.Marshal(glossaryData)
	if err != nil {
		slog.Error("marshal glossary data", "error", err)
		glossaryJSON = []byte("{}")
	}

	// §3.21: one ChapterLink so the reader and the chapter lists derive the
	// provenance the same way (endpoint name from the same map, model
	// snapshot as stored).
	provenance := translatedChapterLinks([]*domain.TranslatedChapter{chapter}, h.endpointNames(r.Context()))[0]

	backURL := fmt.Sprintf("/books/%s", chapter.TranslatedBookID)

	// Find prev/next by listing siblings.
	siblings, _ := h.chapters.ListByBook(r.Context(), chapter.TranslatedBookID, domain.SortAsc, 0, 0)
	prevURL := ""
	nextURL := ""
	for i, s := range siblings {
		if s.ID == chapterID {
			if i > 0 {
				prevURL = fmt.Sprintf("/reader/%s", siblings[i-1].ID)
			}
			if i < len(siblings)-1 {
				nextURL = fmt.Sprintf("/reader/%s", siblings[i+1].ID)
			}
			break
		}
	}

	h.render.RenderPage(w, r, "reader", map[string]any{
		"NavPath":      "/",
		"Title":        title,
		"Ordinal":      chapter.Ordinal,
		"Content":      content,
		"BackURL":      backURL,
		"BackLabel":    "Book",
		"PrevURL":      prevURL,
		"NextURL":      nextURL,
		"GlossaryJSON": template.JS(glossaryJSON),
		"GlossaryURL":  fmt.Sprintf("/books/%s/glossary", chapter.TranslatedBookID),
		"Imported":     chapter.Source == domain.ChapterSourceImport,
		// §3.14: nothing is hidden — the reader says what the check found.
		"QualityFlags": chapter.QualityFlags,
		// §3.21: and what produced the text. Empty for chapters written
		// before it was recorded — the footer then says so, it does not guess.
		"TranslatedBy":         provenance.Model,
		"TranslatedByFlow":     provenance.Flow,
		"TranslatedByEndpoint": provenance.Endpoint,
	})
}

// Need GetByID and ListByBook on TranslatedChapterService for reader.

// ---- Jobs ----

func (h *PageHandler) jobs(w http.ResponseWriter, r *http.Request) {
	batches, err := h.jobsSvc.ListBatches(r.Context(), 50)
	if err != nil {
		h.logger.Error("list batches", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	h.render.RenderPage(w, r, "jobs", map[string]any{
		"NavPath": "/jobs",
		"Batches": batches,
	})
}

func (h *PageHandler) jobsBatchesPartial(w http.ResponseWriter, r *http.Request) {
	batches, err := h.jobsSvc.ListBatches(r.Context(), 50)
	if err != nil {
		h.logger.Error("list batches", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	h.render.RenderPartial(w, "batch_list", map[string]any{
		"Batches": batches,
	})
}

func (h *PageHandler) batchDetail(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "batchID"))
	if err != nil {
		http.Error(w, "invalid batch id", http.StatusBadRequest)
		return
	}

	batch, err := h.jobsSvc.GetBatch(r.Context(), id)
	if err != nil {
		h.logger.Error("get batch", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if batch == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	jobs, _ := h.jobsSvc.ListJobsByBatch(r.Context(), id)

	hasActive := false
	hasFailed := false
	for _, j := range jobs {
		switch j.Status {
		case "pending", "blocked", "running":
			hasActive = true
		case "failed":
			hasFailed = true
		}
	}

	h.render.RenderPage(w, r, "batch", map[string]any{
		"NavPath":       "/jobs",
		"BackLink":      BackLink{URL: "/jobs", Label: "Jobs"},
		"Batch":         batch,
		"Jobs":          jobs,
		"HasActive":     hasActive,
		"HasFailed":     hasFailed,
		"CanManageJobs": h.ac.Can(r.Context(), rbac.ActionManage, rbac.ResJob, nil),
	})
}

func (h *PageHandler) batchJobsPartial(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "batchID"))
	if err != nil {
		http.Error(w, "invalid batch id", http.StatusBadRequest)
		return
	}

	batch, err := h.jobsSvc.GetBatch(r.Context(), id)
	if err != nil || batch == nil {
		http.NotFound(w, r)
		return
	}

	jobs, _ := h.jobsSvc.ListJobsByBatch(r.Context(), id)

	hasActive := false
	hasFailed := false
	for _, j := range jobs {
		switch j.Status {
		case "pending", "blocked", "running":
			hasActive = true
		case "failed":
			hasFailed = true
		}
	}

	h.render.RenderPartial(w, "job_list", map[string]any{
		"Batch":         batch,
		"Jobs":          jobs,
		"HasActive":     hasActive,
		"HasFailed":     hasFailed,
		"CanManageJobs": h.ac.Can(r.Context(), rbac.ActionManage, rbac.ResJob, nil),
	})
}

// ---- Login ----

func (h *PageHandler) login(w http.ResponseWriter, r *http.Request) {
	// Already logged in — go home.
	if _, ok := auth.UserIDFromContext(r.Context()); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	h.render.RenderPage(w, r, "login", map[string]any{
		"NavPath": "/login",
	})
}

// ---- Profile ----

func (h *PageHandler) profile(w http.ResponseWriter, r *http.Request) {
	h.renderProfile(w, r, "")
}

func (h *PageHandler) renderProfile(w http.ResponseWriter, r *http.Request, errMsg string) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	user, err := h.users.GetByID(r.Context(), userID)
	if err != nil || user == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}

	h.render.RenderPage(w, r, "profile", map[string]any{
		"NavPath": "/profile",
		"User":    user,
		"Error":   errMsg,
	})
}

func (h *PageHandler) profileUpdateUsername(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	username := strings.TrimSpace(r.FormValue("username"))
	if username == "" {
		h.renderProfile(w, r, "Username cannot be empty")
		return
	}

	_, err := h.users.UpdateUsername(r.Context(), userID, username)
	if err != nil {
		h.renderProfile(w, r, err.Error())
		return
	}

	http.Redirect(w, r, "/profile", http.StatusSeeOther)
}

func (h *PageHandler) profileUploadAvatar(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if err := r.ParseMultipartForm(5 << 20); err != nil {
		http.Error(w, "file too large", http.StatusBadRequest)
		return
	}

	file, header, err := r.FormFile("avatar")
	if err != nil {
		http.Error(w, "missing file", http.StatusBadRequest)
		return
	}
	defer file.Close()

	if err := h.users.UploadAvatar(r.Context(), userID, file, header.Size); err != nil {
		h.logger.Error("upload avatar", "error", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	http.Redirect(w, r, "/profile", http.StatusSeeOther)
}

// ---- Admin ----

const adminPerPage = 20

func (h *PageHandler) admin(w http.ResponseWriter, r *http.Request) {
	search := r.URL.Query().Get("q")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	offset := (page - 1) * adminPerPage

	users, total, err := h.perms.ListUsersPaged(r.Context(), search, adminPerPage, offset)
	if err != nil {
		h.logger.Error("list users", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	totalPages := (total + adminPerPage - 1) / adminPerPage

	h.render.RenderPage(w, r, "admin", map[string]any{
		"NavPath":    "/admin",
		"Users":      users,
		"Total":      total,
		"Search":     search,
		"Pagination": newPagination("/admin", page, totalPages, search, "#admin-users", false),
	})
}

func (h *PageHandler) adminUserPerms(w http.ResponseWriter, r *http.Request) {
	userID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		http.Error(w, "invalid user id", http.StatusBadRequest)
		return
	}

	user, err := h.users.GetByID(r.Context(), userID)
	if err != nil || user == nil {
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}

	perms, err := h.perms.ListPermissionsForUser(r.Context(), userID)
	if err != nil {
		h.logger.Error("list user permissions", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	h.render.RenderPartial(w, "user_permissions", map[string]any{
		"User":        user,
		"Permissions": perms,
	})
}

func (h *PageHandler) adminGrant(w http.ResponseWriter, r *http.Request) {
	userID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		http.Error(w, "invalid user id", http.StatusBadRequest)
		return
	}

	action := r.FormValue("action")
	resourceType := r.FormValue("resource_type")
	resourceIDRaw := r.FormValue("resource_id")

	if !rbac.ValidActions[action] {
		http.Error(w, "invalid action", http.StatusBadRequest)
		return
	}
	if !rbac.ValidResourceTypes[resourceType] {
		http.Error(w, "invalid resource_type", http.StatusBadRequest)
		return
	}

	var resourceID *uuid.UUID
	if resourceIDRaw != "" {
		id, err := uuid.Parse(resourceIDRaw)
		if err != nil {
			http.Error(w, "invalid resource_id", http.StatusBadRequest)
			return
		}
		resourceID = &id
	}

	if resourceID != nil {
		err = h.ac.GrantForUser(r.Context(), userID, resourceType, *resourceID, action)
	} else {
		// Global grant — go through store directly (GrantForUser requires a specific resource).
		pgID, pgErr := h.perms.GetPersonalGroupID(r.Context(), userID)
		if pgErr != nil {
			http.Error(w, "user not found", http.StatusNotFound)
			return
		}
		err = h.perms.Grant(r.Context(), pgID, action, resourceType, nil)
		h.ac.Invalidate(userID)
	}
	if err != nil {
		h.logger.Error("admin grant", "error", err)
		http.Error(w, "grant failed", http.StatusInternalServerError)
		return
	}

	// Re-render the permissions panel.
	h.adminUserPerms(w, r)
}

func (h *PageHandler) adminRevoke(w http.ResponseWriter, r *http.Request) {
	userID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		http.Error(w, "invalid user id", http.StatusBadRequest)
		return
	}

	action := r.FormValue("action")
	resourceType := r.FormValue("resource_type")
	resourceIDRaw := r.FormValue("resource_id")

	if !rbac.ValidActions[action] || !rbac.ValidResourceTypes[resourceType] {
		http.Error(w, "invalid action or resource_type", http.StatusBadRequest)
		return
	}

	var resourceID *uuid.UUID
	if resourceIDRaw != "" {
		id, err := uuid.Parse(resourceIDRaw)
		if err != nil {
			http.Error(w, "invalid resource_id", http.StatusBadRequest)
			return
		}
		resourceID = &id
	}

	if err := h.ac.RevokeForUser(r.Context(), userID, resourceType, resourceID, action); err != nil {
		h.logger.Error("admin revoke", "error", err)
		http.Error(w, "revoke failed", http.StatusInternalServerError)
		return
	}

	h.adminUserPerms(w, r)
}

func (h *PageHandler) adminSearchUsers(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("q")
	users, _ := h.perms.SearchUsers(r.Context(), query, 10)

	h.render.RenderPartial(w, "user_picker", map[string]any{
		"Users": users,
	})
}
