package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type OriginalService interface {
	Create(ctx context.Context, p *domain.CreateOriginalParams) (*domain.Original, error)
	GetByID(ctx context.Context, id uuid.UUID) (*domain.Original, error)
	FindBySourceURL(ctx context.Context, sourceURL string) (*domain.Original, error)
	Update(ctx context.Context, id uuid.UUID, p *domain.CreateOriginalParams) (*domain.Original, error)
	UpdateCoverURL(ctx context.Context, id uuid.UUID, coverURL string) error
	List(ctx context.Context) ([]*domain.Original, error)
	Delete(ctx context.Context, id uuid.UUID) error
}

type OriginalHandler struct {
	service OriginalService
	logger  *slog.Logger
}

func NewOriginalHandler(service OriginalService, logger *slog.Logger) *OriginalHandler {
	return &OriginalHandler{service: service, logger: logger}
}

func (h *OriginalHandler) Routes(r chi.Router) {
	r.Post("/", h.Create)
	r.Get("/", h.List)
	r.Get("/{id}", h.Get)
}

func (h *OriginalHandler) Create(w http.ResponseWriter, r *http.Request) {
	var p domain.CreateOriginalParams
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	original, err := h.service.Create(r.Context(), &p)
	if err != nil {
		h.logger.Error("create original", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, original)
}

func (h *OriginalHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}

	original, err := h.service.GetByID(r.Context(), id)
	if err != nil {
		h.logger.Error("get original", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if original == nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}

	writeJSON(w, http.StatusOK, original)
}

func (h *OriginalHandler) List(w http.ResponseWriter, r *http.Request) {
	originals, err := h.service.List(r.Context())
	if err != nil {
		h.logger.Error("list originals", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, originals)
}

func (h *OriginalHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}

	if err := h.service.Delete(r.Context(), id); err != nil {
		h.logger.Error("delete original", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
