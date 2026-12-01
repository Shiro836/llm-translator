package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type TranslatedChapterService interface {
	Create(ctx context.Context, p *domain.CreateTranslatedChapterParams) (*domain.TranslatedChapter, error)
	// ImportChapters upserts already-translated chapters in one transaction (§3.6).
	ImportChapters(ctx context.Context, params []*domain.CreateTranslatedChapterParams) ([]*domain.TranslatedChapter, error)
	GetByID(ctx context.Context, id uuid.UUID) (*domain.TranslatedChapter, error)
	GetByOrdinal(ctx context.Context, bookID uuid.UUID, ordinal int) (*domain.TranslatedChapter, error)
	ListByBook(ctx context.Context, bookID uuid.UUID, sort domain.SortOrder, limit, offset int) ([]*domain.TranslatedChapter, error)
	CountByBook(ctx context.Context, bookID uuid.UUID) (int, error)
	// ListFlaggedByBook/CountFlaggedByBook back the "flagged only" chapter
	// filter and the "Retranslate flagged" batch (§3.14).
	ListFlaggedByBook(ctx context.Context, bookID uuid.UUID, sort domain.SortOrder, limit, offset int) ([]*domain.TranslatedChapter, error)
	CountFlaggedByBook(ctx context.Context, bookID uuid.UUID) (int, error)
	Delete(ctx context.Context, id uuid.UUID) error
}

type TranslatedChapterHandler struct {
	service TranslatedChapterService
	logger  *slog.Logger
}

func NewTranslatedChapterHandler(service TranslatedChapterService, logger *slog.Logger) *TranslatedChapterHandler {
	return &TranslatedChapterHandler{service: service, logger: logger}
}

func (h *TranslatedChapterHandler) Routes(r chi.Router) {
	r.Post("/", h.Create)
	r.Get("/", h.List)
	r.Get("/{chapterID}", h.Get)
	r.Get("/ordinal/{ordinal}", h.GetByOrdinal)
	r.Delete("/{chapterID}", h.Delete)
}

func (h *TranslatedChapterHandler) Create(w http.ResponseWriter, r *http.Request) {
	bookID, err := uuid.Parse(chi.URLParam(r, "bookID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}

	var p domain.CreateTranslatedChapterParams
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	p.TranslatedBookID = bookID

	chapter, err := h.service.Create(r.Context(), &p)
	if err != nil {
		h.logger.Error("create translated chapter", "error", err)
		if errors.Is(err, domain.ErrValidation) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, chapter)
}

func (h *TranslatedChapterHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "chapterID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid chapter id")
		return
	}

	chapter, err := h.service.GetByID(r.Context(), id)
	if err != nil {
		h.logger.Error("get translated chapter", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if chapter == nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}

	writeJSON(w, http.StatusOK, chapter)
}

func (h *TranslatedChapterHandler) GetByOrdinal(w http.ResponseWriter, r *http.Request) {
	bookID, err := uuid.Parse(chi.URLParam(r, "bookID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}

	ordinal, err := strconv.Atoi(chi.URLParam(r, "ordinal"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid ordinal")
		return
	}

	chapter, err := h.service.GetByOrdinal(r.Context(), bookID, ordinal)
	if err != nil {
		h.logger.Error("get translated chapter by ordinal", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if chapter == nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}

	writeJSON(w, http.StatusOK, chapter)
}

func (h *TranslatedChapterHandler) List(w http.ResponseWriter, r *http.Request) {
	bookID, err := uuid.Parse(chi.URLParam(r, "bookID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid book id")
		return
	}

	chapters, err := h.service.ListByBook(r.Context(), bookID, domain.SortAsc, 0, 0)
	if err != nil {
		h.logger.Error("list translated chapters", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, chapters)
}

func (h *TranslatedChapterHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "chapterID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid chapter id")
		return
	}

	if err := h.service.Delete(r.Context(), id); err != nil {
		h.logger.Error("delete translated chapter", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
