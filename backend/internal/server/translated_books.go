package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/forsen/llm_translator/internal/auth"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type TranslatedBookService interface {
	Create(ctx context.Context, p *domain.CreateTranslatedBookParams) (*domain.TranslatedBook, error)
	GetByID(ctx context.Context, id uuid.UUID) (*domain.TranslatedBook, error)
	ListByOriginal(ctx context.Context, originalID uuid.UUID) ([]*domain.TranslatedBook, error)
	List(ctx context.Context) ([]*domain.TranslatedBook, error)
	ListPaged(ctx context.Context, search string, limit, offset int) ([]*domain.TranslatedBook, error)
	Count(ctx context.Context, search string) (int, error)
	Update(ctx context.Context, id uuid.UUID, p *domain.UpdateTranslatedBookParams) (*domain.TranslatedBook, error)
	Delete(ctx context.Context, id uuid.UUID) error
}

type TranslatedBookHandler struct {
	service TranslatedBookService
	logger  *slog.Logger
}

func NewTranslatedBookHandler(service TranslatedBookService, logger *slog.Logger) *TranslatedBookHandler {
	return &TranslatedBookHandler{service: service, logger: logger}
}

func (h *TranslatedBookHandler) Routes(r chi.Router) {
	r.Post("/", h.Create)
	r.Get("/", h.List)
	r.Get("/{id}", h.Get)
	r.Patch("/{id}", h.Update)
	r.Delete("/{id}", h.Delete)
}

func (h *TranslatedBookHandler) Create(w http.ResponseWriter, r *http.Request) {
	var p domain.CreateTranslatedBookParams
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if uid, ok := auth.UserIDFromContext(r.Context()); ok {
		p.CreatedBy = &uid
	}

	book, err := h.service.Create(r.Context(), &p)
	if err != nil {
		h.logger.Error("create translated book", "error", err)
		// B-15: bad input (missing field, unknown original) is 400, not 500.
		if errors.Is(err, domain.ErrValidation) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, book)
}

func (h *TranslatedBookHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}

	book, err := h.service.GetByID(r.Context(), id)
	if err != nil {
		h.logger.Error("get translated book", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if book == nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}

	writeJSON(w, http.StatusOK, book)
}

func (h *TranslatedBookHandler) List(w http.ResponseWriter, r *http.Request) {
	if raw := r.URL.Query().Get("original_id"); raw != "" {
		originalID, err := uuid.Parse(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid original_id")
			return
		}
		books, err := h.service.ListByOriginal(r.Context(), originalID)
		if err != nil {
			h.logger.Error("list translated books by original", "error", err)
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, books)
		return
	}

	books, err := h.service.List(r.Context())
	if err != nil {
		h.logger.Error("list translated books", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, books)
}

func (h *TranslatedBookHandler) Update(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}

	var p domain.UpdateTranslatedBookParams
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	book, err := h.service.Update(r.Context(), id, &p)
	if err != nil {
		h.logger.Error("update translated book", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if book == nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}

	writeJSON(w, http.StatusOK, book)
}

func (h *TranslatedBookHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}

	if err := h.service.Delete(r.Context(), id); err != nil {
		h.logger.Error("delete translated book", "error", err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
