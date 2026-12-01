package server

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type JobService interface {
	Enqueue(ctx context.Context, p *domain.CreateJobParams) (*domain.Job, error)
	EnqueueBatch(ctx context.Context, params *domain.CreateBatchParams) (*domain.JobBatch, []*domain.Job, error)
	GetJob(ctx context.Context, id uuid.UUID) (*domain.Job, error)
	GetBatch(ctx context.Context, id uuid.UUID) (*domain.JobBatch, error)
	ListBatches(ctx context.Context, limit int) ([]*domain.BatchSummary, error)
	ListJobsByBatch(ctx context.Context, batchID uuid.UUID) ([]*domain.Job, error)
	CancelBatch(ctx context.Context, batchID uuid.UUID) (int, error)
	CancelJob(ctx context.Context, id uuid.UUID) error
	RetryBatch(ctx context.Context, batchID uuid.UUID) (int, error)
}

type JobHandler struct {
	service JobService
	logger  *slog.Logger
}

func NewJobHandler(service JobService, logger *slog.Logger) *JobHandler {
	return &JobHandler{service: service, logger: logger}
}

func (h *JobHandler) Routes(r chi.Router) {
	r.Get("/", h.ListBatches)
	r.Get("/{batchID}", h.GetBatch)
	r.Get("/{batchID}/jobs", h.ListJobs)
	r.Post("/{batchID}/cancel", h.CancelBatch)
	r.Post("/{batchID}/retry", h.RetryBatch)
	r.Get("/jobs/{jobID}", h.GetJob)
	r.Post("/jobs/{jobID}/cancel", h.CancelJob)
}

func (h *JobHandler) ListBatches(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if l := r.URL.Query().Get("limit"); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}

	batches, err := h.service.ListBatches(r.Context(), limit)
	if err != nil {
		h.logger.Error("list batches", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list batches")
		return
	}
	writeJSON(w, http.StatusOK, batches)
}

func (h *JobHandler) GetBatch(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "batchID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid batch id")
		return
	}

	batch, err := h.service.GetBatch(r.Context(), id)
	if err != nil {
		h.logger.Error("get batch", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to get batch")
		return
	}
	if batch == nil {
		writeError(w, http.StatusNotFound, "batch not found")
		return
	}
	writeJSON(w, http.StatusOK, batch)
}

func (h *JobHandler) ListJobs(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "batchID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid batch id")
		return
	}

	jobs, err := h.service.ListJobsByBatch(r.Context(), id)
	if err != nil {
		h.logger.Error("list jobs by batch", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list jobs")
		return
	}
	writeJSON(w, http.StatusOK, jobs)
}

func (h *JobHandler) CancelBatch(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "batchID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid batch id")
		return
	}

	cancelled, err := h.service.CancelBatch(r.Context(), id)
	if err != nil {
		h.logger.Error("cancel batch", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to cancel batch")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"cancelled": cancelled})
}

func (h *JobHandler) RetryBatch(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "batchID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid batch id")
		return
	}

	retried, err := h.service.RetryBatch(r.Context(), id)
	if err != nil {
		h.logger.Error("retry batch", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to retry batch")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"retried": retried})
}

func (h *JobHandler) CancelJob(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "jobID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid job id")
		return
	}

	if err := h.service.CancelJob(r.Context(), id); err != nil {
		h.logger.Error("cancel job", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to cancel job")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *JobHandler) GetJob(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "jobID"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid job id")
		return
	}

	job, err := h.service.GetJob(r.Context(), id)
	if err != nil {
		h.logger.Error("get job", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to get job")
		return
	}
	if job == nil {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	writeJSON(w, http.StatusOK, job)
}
