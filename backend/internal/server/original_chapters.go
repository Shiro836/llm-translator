package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type OriginalChapterService interface {
	Upsert(ctx context.Context, p *domain.CreateOriginalChapterParams) (*domain.OriginalChapter, error)
	GetByID(ctx context.Context, id uuid.UUID) (*domain.OriginalChapter, error)
	GetByOrdinal(ctx context.Context, originalID uuid.UUID, ordinal int) (*domain.OriginalChapter, error)
	ListByOriginal(ctx context.Context, originalID uuid.UUID, sort domain.SortOrder, limit, offset int) ([]*domain.OriginalChapter, error)
	CountByOriginal(ctx context.Context, originalID uuid.UUID) (int, error)
}

type OriginalChapterHandler struct {
	service OriginalChapterService
	logger  *slog.Logger
}

func NewOriginalChapterHandler(service OriginalChapterService, logger *slog.Logger) *OriginalChapterHandler {
	return &OriginalChapterHandler{service: service, logger: logger}
}

func (h *OriginalChapterHandler) Routes(r chi.Router) {
	r.Post("/", h.Create)
	r.Get("/", h.List)
	r.Get("/{chapterID}", h.Get)
	r.Get("/ordinal/{ordinal}", h.GetByOrdinal)
}

func (h *OriginalChapterHandler) Create(w http.ResponseWriter, r *http.Request) {
	originalID, err := uuid.Parse(chi.URLParam(r, "originalID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid original id")
		return
	}

	var p domain.CreateOriginalChapterParams
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	p.OriginalID = originalID

	chapter, err := h.service.Upsert(r.Context(), &p)
	if err != nil {
		h.logger.Error("create original chapter", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, chapter)
}

func (h *OriginalChapterHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "chapterID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid chapter id")
		return
	}

	chapter, err := h.service.GetByID(r.Context(), id)
	if err != nil {
		h.logger.Error("get original chapter", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if chapter == nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}

	writeJSON(w, http.StatusOK, chapter)
}

func (h *OriginalChapterHandler) GetByOrdinal(w http.ResponseWriter, r *http.Request) {
	originalID, err := uuid.Parse(chi.URLParam(r, "originalID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid original id")
		return
	}

	ordinal, err := strconv.Atoi(chi.URLParam(r, "ordinal"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid ordinal")
		return
	}

	chapter, err := h.service.GetByOrdinal(r.Context(), originalID, ordinal)
	if err != nil {
		h.logger.Error("get original chapter by ordinal", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if chapter == nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}

	writeJSON(w, http.StatusOK, chapter)
}

func (h *OriginalChapterHandler) List(w http.ResponseWriter, r *http.Request) {
	originalID, err := uuid.Parse(chi.URLParam(r, "originalID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid original id")
		return
	}

	chapters, err := h.service.ListByOriginal(r.Context(), originalID, domain.SortAsc, 0, 0)
	if err != nil {
		h.logger.Error("list original chapters", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, chapters)
}
