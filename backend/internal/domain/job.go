package domain

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

// Job statuses.
const (
	JobPending   = "pending"
	JobBlocked   = "blocked"
	JobRunning   = "running"
	JobCompleted = "completed"
	JobFailed    = "failed"
	JobCancelled = "cancelled"
)

// Error classes — determines retry behaviour.
const (
	ErrClassTransient = "transient"
	ErrClassPermanent = "permanent"
)

type Job struct {
	ID             uuid.UUID       `json:"id"`
	BatchID        *uuid.UUID      `json:"batch_id,omitempty"`
	JobType        string          `json:"job_type"`
	Label          string          `json:"label"`
	Payload        json.RawMessage `json:"payload"`
	Status         string          `json:"status"`
	ErrorClass     *string         `json:"error_class,omitempty"`
	Priority       int             `json:"priority"`
	Progress       *JobProgress    `json:"progress,omitempty"`
	WorkerID       *string         `json:"worker_id,omitempty"`
	Attempts       int             `json:"attempts"`
	MaxRetries     int             `json:"max_retries"`
	TimeoutSeconds int             `json:"timeout_seconds"`
	ScheduledAt    time.Time       `json:"scheduled_at"`
	ClaimedAt      *time.Time      `json:"claimed_at,omitempty"`
	CompletedAt    *time.Time      `json:"completed_at,omitempty"`
	Error          *string         `json:"error,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

type JobProgress struct {
	Current int    `json:"current"`
	Total   int    `json:"total"`
	Message string `json:"message,omitempty"`
}

type JobBatch struct {
	ID        uuid.UUID  `json:"id"`
	Name      *string    `json:"name,omitempty"`
	CreatedBy *uuid.UUID `json:"created_by,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

type BatchSummary struct {
	JobBatch
	Total     int `json:"total"`
	Pending   int `json:"pending"`
	Blocked   int `json:"blocked"`
	Running   int `json:"running"`
	Completed int `json:"completed"`
	Failed    int `json:"failed"`
	Cancelled int `json:"cancelled"`
}

// CreateJobParams describes a single job to enqueue.
// HasDeps is set by the service layer when the job has dependencies
// so the storage layer knows to create it as blocked.
type CreateJobParams struct {
	JobType        string `json:"job_type"`
	Label          string `json:"label"`
	Payload        any    `json:"payload"`
	Priority       int    `json:"priority"`
	MaxRetries     int    `json:"max_retries"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	HasDeps        bool   `json:"-"`
}

// BatchJobParams describes a job within a batch. DependsOn contains
// indices into the parent CreateBatchParams.Jobs slice.
type BatchJobParams struct {
	JobType        string `json:"job_type"`
	Label          string `json:"label"`
	Payload        any    `json:"payload"`
	Priority       int    `json:"priority"`
	MaxRetries     int    `json:"max_retries"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	DependsOn      []int  `json:"depends_on,omitempty"`
}

// CreateBatchParams groups multiple jobs into a batch with a DAG.
type CreateBatchParams struct {
	Name string          `json:"name"`
	Jobs []BatchJobParams `json:"jobs"`
}

// TransientError wraps an error as transient (will be retried).
type TransientError struct{ Err error }

func (e *TransientError) Error() string { return e.Err.Error() }
func (e *TransientError) Unwrap() error { return e.Err }

// PermanentError wraps an error as permanent (no retry, immediate fail).
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

func IsTransient(err error) bool {
	var t *TransientError
	return errors.As(err, &t)
}

func IsPermanent(err error) bool {
	var p *PermanentError
	return errors.As(err, &p)
}
