package service

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/google/uuid"
)

type JobRepoInterface interface {
	Create(ctx context.Context, p *domain.CreateJobParams, batchID *uuid.UUID) (*domain.Job, error)
	AddDependency(ctx context.Context, jobID, dependsOn uuid.UUID) error
	GetByID(ctx context.Context, id uuid.UUID) (*domain.Job, error)
	GetStatus(ctx context.Context, id uuid.UUID) (string, error)
	ListByBatch(ctx context.Context, batchID uuid.UUID) ([]*domain.Job, error)
	Cancel(ctx context.Context, id uuid.UUID) error
	CancelBatch(ctx context.Context, batchID uuid.UUID) (int, error)
	RetryBatch(ctx context.Context, batchID uuid.UUID) (int, error)
}

type BatchRepoInterface interface {
	Create(ctx context.Context, name string) (*domain.JobBatch, error)
	GetByID(ctx context.Context, id uuid.UUID) (*domain.JobBatch, error)
	ListSummaries(ctx context.Context, limit int) ([]*domain.BatchSummary, error)
}

type JobService struct {
	db      *storage.DB
	jobs    JobRepoInterface
	batches BatchRepoInterface
}

func NewJobService(db *storage.DB, jobs JobRepoInterface, batches BatchRepoInterface) *JobService {
	return &JobService{db: db, jobs: jobs, batches: batches}
}

// EnqueueBatch creates a batch with jobs and DAG dependencies in a single transaction.
// DependsOn in each BatchJobParams contains indices into the Jobs slice.
func (s *JobService) EnqueueBatch(ctx context.Context, params *domain.CreateBatchParams) (*domain.JobBatch, []*domain.Job, error) {
	var batch *domain.JobBatch
	var jobs []*domain.Job

	err := storage.Tx(ctx, s.db, func(ctx context.Context) error {
		var err error
		batch, err = s.batches.Create(ctx, params.Name)
		if err != nil {
			return fmt.Errorf("create batch: %w", err)
		}

		// First pass: create all jobs.
		jobs = make([]*domain.Job, len(params.Jobs))
		for i, bp := range params.Jobs {
			cp := &domain.CreateJobParams{
				JobType:        bp.JobType,
				Label:          bp.Label,
				Payload:        bp.Payload,
				Priority:       bp.Priority,
				MaxRetries:     bp.MaxRetries,
				TimeoutSeconds: bp.TimeoutSeconds,
			}
			// If it has dependencies, Create will set status=blocked.
			// We pass hasDeps so Create knows.
			if len(bp.DependsOn) > 0 {
				cp.HasDeps = true
			}
			jobs[i], err = s.jobs.Create(ctx, cp, &batch.ID)
			if err != nil {
				return fmt.Errorf("create job %d: %w", i, err)
			}
		}

		// Second pass: wire up dependencies using real IDs.
		for i, bp := range params.Jobs {
			for _, depIdx := range bp.DependsOn {
				if depIdx < 0 || depIdx >= len(jobs) {
					return fmt.Errorf("job %d: dependency index %d out of range", i, depIdx)
				}
				if depIdx == i {
					return fmt.Errorf("job %d: cannot depend on itself", i)
				}
				err = s.jobs.AddDependency(ctx, jobs[i].ID, jobs[depIdx].ID)
				if err != nil {
					return fmt.Errorf("add dep %d->%d: %w", i, depIdx, err)
				}
			}
		}

		return nil
	})

	return batch, jobs, err
}

// Enqueue creates a single job (no batch).
func (s *JobService) Enqueue(ctx context.Context, p *domain.CreateJobParams) (*domain.Job, error) {
	return s.jobs.Create(ctx, p, nil)
}

// CancelBatch cancels all non-terminal jobs in a batch.
func (s *JobService) CancelBatch(ctx context.Context, batchID uuid.UUID) (int, error) {
	return s.jobs.CancelBatch(ctx, batchID)
}

// CancelJob cancels a single job.
func (s *JobService) CancelJob(ctx context.Context, id uuid.UUID) error {
	return s.jobs.Cancel(ctx, id)
}

// RetryBatch retries all failed jobs in a batch.
func (s *JobService) RetryBatch(ctx context.Context, batchID uuid.UUID) (int, error) {
	return s.jobs.RetryBatch(ctx, batchID)
}

// GetJob returns a job by ID.
func (s *JobService) GetJob(ctx context.Context, id uuid.UUID) (*domain.Job, error) {
	return s.jobs.GetByID(ctx, id)
}

// GetBatch returns a batch by ID.
func (s *JobService) GetBatch(ctx context.Context, id uuid.UUID) (*domain.JobBatch, error) {
	return s.batches.GetByID(ctx, id)
}

// ListBatches returns batch summaries.
func (s *JobService) ListBatches(ctx context.Context, limit int) ([]*domain.BatchSummary, error) {
	if limit <= 0 {
		limit = 50
	}
	return s.batches.ListSummaries(ctx, limit)
}

// ListJobsByBatch returns all jobs in a batch.
func (s *JobService) ListJobsByBatch(ctx context.Context, batchID uuid.UUID) ([]*domain.Job, error) {
	return s.jobs.ListByBatch(ctx, batchID)
}

// EncodePayload is a helper for callers to create JSON payloads.
func EncodePayload(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
