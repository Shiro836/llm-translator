package server

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/forsen/llm_translator/internal/fetcher"
	"github.com/go-chi/chi/v5"
)

type SiteService interface {
	List() []SiteInfo
	SearchBooks(ctx context.Context, siteID, query string) ([]fetcher.BookMeta, error)
	FetchBookMeta(ctx context.Context, siteID, bookID string) (*fetcher.BookMeta, error)
	FetchChapterList(ctx context.Context, siteID, bookID string) ([]fetcher.ChapterMeta, error)
}

type SiteInfo = fetcher.SiteInfo

type SiteHandler struct {
	service SiteService
	logger  *slog.Logger
}

func NewSiteHandler(service SiteService, logger *slog.Logger) *SiteHandler {
	return &SiteHandler{service: service, logger: logger}
}

func (h *SiteHandler) Routes(r chi.Router) {
	r.Get("/", h.list)
	r.Get("/{siteID}/search", h.searchBooks)
	r.Get("/{siteID}/books/{bookID}", h.getBookMeta)
	r.Get("/{siteID}/books/{bookID}/chapters", h.getChapterList)
}

func (h *SiteHandler) list(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.service.List())
}

func (h *SiteHandler) searchBooks(w http.ResponseWriter, r *http.Request) {
	siteID := chi.URLParam(r, "siteID")
	query := r.URL.Query().Get("q")
	if query == "" {
		writeError(w, http.StatusBadRequest, "q parameter is required")
		return
	}

	books, err := h.service.SearchBooks(r.Context(), siteID, query)
	if err != nil {
		h.logger.Error("search books", "site", siteID, "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, books)
}

func (h *SiteHandler) getBookMeta(w http.ResponseWriter, r *http.Request) {
	siteID := chi.URLParam(r, "siteID")
	bookID := chi.URLParam(r, "bookID")

	meta, err := h.service.FetchBookMeta(r.Context(), siteID, bookID)
	if err != nil {
		h.logger.Error("fetch book meta", "site", siteID, "book", bookID, "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, meta)
}

func (h *SiteHandler) getChapterList(w http.ResponseWriter, r *http.Request) {
	siteID := chi.URLParam(r, "siteID")
	bookID := chi.URLParam(r, "bookID")

	chapters, err := h.service.FetchChapterList(r.Context(), siteID, bookID)
	if err != nil {
		h.logger.Error("fetch chapter list", "site", siteID, "book", bookID, "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, chapters)
}
