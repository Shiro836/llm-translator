package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/forsen/llm_translator/internal/domain"
)

var jobCols = []string{
	"id", "batch_id", "job_type", "label", "payload", "status", "error_class",
	"priority", "progress", "worker_id", "attempts", "max_retries",
	"timeout_seconds", "scheduled_at", "claimed_at", "completed_at",
	"error", "created_at", "updated_at",
}

var batchCols = []string{"id", "name", "created_by", "created_at"}

type JobRepo struct{ db *DB }

func NewJobRepo(db *DB) *JobRepo { return &JobRepo{db: db} }

func scanJob(row pgx.Row) (*domain.Job, error) {
	var j domain.Job
	err := row.Scan(
		&j.ID, &j.BatchID, &j.JobType, &j.Label, &j.Payload, &j.Status, &j.ErrorClass,
		&j.Priority, &j.Progress, &j.WorkerID, &j.Attempts, &j.MaxRetries,
		&j.TimeoutSeconds, &j.ScheduledAt, &j.ClaimedAt, &j.CompletedAt,
		&j.Error, &j.CreatedAt, &j.UpdatedAt,
	)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

func scanJobs(rows pgx.Rows) ([]*domain.Job, error) {
	defer rows.Close()
	var jobs []*domain.Job
	for rows.Next() {
		var j domain.Job
		if err := rows.Scan(
			&j.ID, &j.BatchID, &j.JobType, &j.Label, &j.Payload, &j.Status, &j.ErrorClass,
			&j.Priority, &j.Progress, &j.WorkerID, &j.Attempts, &j.MaxRetries,
			&j.TimeoutSeconds, &j.ScheduledAt, &j.ClaimedAt, &j.CompletedAt,
			&j.Error, &j.CreatedAt, &j.UpdatedAt,
		); err != nil {
			return nil, err
		}
		jobs = append(jobs, &j)
	}
	return jobs, rows.Err()
}

// Create inserts a single job. If it has dependencies, status should be "blocked".
func (r *JobRepo) Create(ctx context.Context, p *domain.CreateJobParams, batchID *uuid.UUID) (*domain.Job, error) {
	payloadBytes, err := json.Marshal(p.Payload)
	if err != nil {
		return nil, fmt.Errorf("marshal payload: %w", err)
	}

	status := domain.JobPending
	if p.HasDeps {
		status = domain.JobBlocked
	}

	maxRetries := p.MaxRetries
	if maxRetries == 0 {
		maxRetries = 3
	}
	timeout := p.TimeoutSeconds
	if timeout == 0 {
		timeout = 600
	}

	q := QB.
		Insert("jobs").
		Columns(
			"batch_id", "job_type", "label", "payload", "status",
			"priority", "max_retries", "timeout_seconds",
		).
		Values(
			batchID, p.JobType, p.Label, payloadBytes, status,
			p.Priority, maxRetries, timeout,
		).
		Suffix("RETURNING " + joinCols(jobCols))

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build insert job: %w", err)
	}

	j, err := scanJob(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		return nil, fmt.Errorf("insert job: %w", err)
	}
	return j, nil
}

// AddDependency inserts a DAG edge.
func (r *JobRepo) AddDependency(ctx context.Context, jobID, dependsOn uuid.UUID) error {
	q := QB.
		Insert("job_dependencies").
		Columns("job_id", "depends_on").
		Values(jobID, dependsOn)

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build add dep: %w", err)
	}

	_, err = r.db.Exec(ctx, sql, args...)
	return err
}

// Claim atomically claims a pending job whose deps are all completed
// and scheduled_at has passed.
// RetargetChapterDependents re-points the jobs of one type that depend on
// jobID at the chapter a job actually stored (B-56): it merges chapter_id and
// ordinal into their payload. A site import may align its chapter to a
// different ordinal than the batch was built with, and its `check_quality`
// sibling was addressed with the ordinal guessed at enqueue time.
//
// Raw SQL inside the Set/Where expressions: squirrel cannot express the JSONB
// merge operator (`||` with jsonb_build_object) nor the dependency subquery.
func (r *JobRepo) RetargetChapterDependents(ctx context.Context, jobID uuid.UUID, jobType string, chapterID uuid.UUID, ordinal int) (int, error) {
	q := QB.
		Update("jobs").
		Set("payload", sq.Expr("payload || jsonb_build_object('chapter_id', ?::text, 'ordinal', ?::int)", chapterID, ordinal)).
		Set("updated_at", sq.Expr("now()")).
		Where(sq.Eq{"job_type": jobType}).
		Where(sq.Expr("id IN (SELECT job_id FROM job_dependencies WHERE depends_on = ?)", jobID))

	sql, args, err := q.ToSql()
	if err != nil {
		return 0, fmt.Errorf("build retarget dependents: %w", err)
	}

	tag, err := r.db.Exec(ctx, sql, args...)
	if err != nil {
		return 0, fmt.Errorf("retarget dependents of %s: %w", jobID, err)
	}
	return int(tag.RowsAffected()), nil
}

func (r *JobRepo) Claim(ctx context.Context, workerID string) (*domain.Job, error) {
	// squirrel can't express FOR UPDATE SKIP LOCKED subquery with NOT EXISTS
	raw := `
		UPDATE jobs SET
			status = 'running',
			worker_id = $1,
			claimed_at = now(),
			attempts = attempts + 1,
			updated_at = now()
		WHERE id = (
			SELECT j.id FROM jobs j
			WHERE j.status = 'pending'
			  AND j.scheduled_at <= now()
			  AND NOT EXISTS (
				  SELECT 1 FROM job_dependencies jd
				  JOIN jobs dep ON dep.id = jd.depends_on
				  WHERE jd.job_id = j.id
				    AND dep.status != 'completed'
			  )
			ORDER BY j.priority DESC, j.scheduled_at, j.created_at
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		)
		RETURNING ` + joinCols(jobCols)

	j, err := scanJob(r.db.QueryRow(ctx, raw, workerID))
	if err != nil {
		return nil, fmt.Errorf("claim job: %w", err)
	}
	return j, nil
}

// Complete marks a job as completed and promotes blocked dependents.
// Returns false if the job was not in running state (e.g. cancelled).
func (r *JobRepo) Complete(ctx context.Context, id uuid.UUID) (bool, error) {
	var ok bool
	err := Tx(ctx, r.db, func(ctx context.Context) error {
		q := QB.
			Update("jobs").
			Set("status", domain.JobCompleted).
			Set("completed_at", sq.Expr("now()")).
			Set("updated_at", sq.Expr("now()")).
			Where("id = ?", id).
			Where("status = ?", domain.JobRunning)

		sql, args, err := q.ToSql()
		if err != nil {
			return fmt.Errorf("build complete: %w", err)
		}

		tag, err := r.db.Exec(ctx, sql, args...)
		if err != nil {
			return fmt.Errorf("complete job: %w", err)
		}

		if tag.RowsAffected() == 0 {
			return nil
		}

		ok = true
		return r.promoteDependents(ctx, id)
	})
	return ok, err
}

// promoteDependents moves blocked jobs to pending if all their deps are completed.
func (r *JobRepo) promoteDependents(ctx context.Context, completedJobID uuid.UUID) error {
	raw := `
		UPDATE jobs SET status = 'pending', updated_at = now()
		WHERE status = 'blocked'
		  AND id IN (
			  SELECT jd.job_id FROM job_dependencies jd
			  WHERE jd.depends_on = $1
		  )
		  AND NOT EXISTS (
			  SELECT 1 FROM job_dependencies jd2
			  JOIN jobs dep ON dep.id = jd2.depends_on
			  WHERE jd2.job_id = jobs.id
			    AND dep.status != 'completed'
		  )`

	_, err := r.db.Exec(ctx, raw, completedJobID)
	return err
}

// Fail marks a job as failed with an error class and message.
func (r *JobRepo) Fail(ctx context.Context, id uuid.UUID, errClass, errMsg string) error {
	q := QB.
		Update("jobs").
		Set("status", domain.JobFailed).
		Set("error_class", errClass).
		Set("error", errMsg).
		Set("worker_id", nil).
		Set("updated_at", sq.Expr("now()")).
		Where("id = ?", id).
		Where("status = ?", domain.JobRunning)

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build fail: %w", err)
	}

	_, err = r.db.Exec(ctx, sql, args...)
	return err
}

// Retry moves a failed job back to pending (or blocked if it has unmet deps)
// with a scheduled_at for backoff.
func (r *JobRepo) Retry(ctx context.Context, id uuid.UUID, scheduledAt time.Time) error {
	// Check if the job has unmet dependencies to decide pending vs blocked
	raw := `
		UPDATE jobs SET
			status = CASE
				WHEN EXISTS (
					SELECT 1 FROM job_dependencies jd
					JOIN jobs dep ON dep.id = jd.depends_on
					WHERE jd.job_id = $1
					  AND dep.status != 'completed'
				) THEN 'blocked'
				ELSE 'pending'
			END,
			error = NULL,
			error_class = NULL,
			worker_id = NULL,
			scheduled_at = $2,
			updated_at = now()
		WHERE id = $1`

	_, err := r.db.Exec(ctx, raw, id, scheduledAt)
	return err
}

// Cancel marks a job as cancelled.
func (r *JobRepo) Cancel(ctx context.Context, id uuid.UUID) error {
	q := QB.
		Update("jobs").
		Set("status", domain.JobCancelled).
		Set("worker_id", nil).
		Set("updated_at", sq.Expr("now()")).
		Where("id = ?", id).
		Where("status IN ('pending', 'blocked', 'running')")

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build cancel: %w", err)
	}

	_, err = r.db.Exec(ctx, sql, args...)
	return err
}

// CancelBatch cancels all non-terminal jobs in a batch.
func (r *JobRepo) CancelBatch(ctx context.Context, batchID uuid.UUID) (int, error) {
	q := QB.
		Update("jobs").
		Set("status", domain.JobCancelled).
		Set("worker_id", nil).
		Set("updated_at", sq.Expr("now()")).
		Where("batch_id = ?", batchID).
		Where("status IN ('pending', 'blocked', 'running')")

	sql, args, err := q.ToSql()
	if err != nil {
		return 0, fmt.Errorf("build cancel batch: %w", err)
	}

	tag, err := r.db.Exec(ctx, sql, args...)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// RetryBatch retries all failed jobs in a batch.
func (r *JobRepo) RetryBatch(ctx context.Context, batchID uuid.UUID) (int, error) {
	raw := `
		UPDATE jobs SET
			status = CASE
				WHEN EXISTS (
					SELECT 1 FROM job_dependencies jd
					JOIN jobs dep ON dep.id = jd.depends_on
					WHERE jd.job_id = jobs.id
					  AND dep.status != 'completed'
				) THEN 'blocked'
				ELSE 'pending'
			END,
			error = NULL,
			error_class = NULL,
			worker_id = NULL,
			attempts = 0,
			scheduled_at = now(),
			updated_at = now()
		WHERE batch_id = $1 AND status = 'failed'`

	tag, err := r.db.Exec(ctx, raw, batchID)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// Heartbeat updates progress for a running job.
func (r *JobRepo) Heartbeat(ctx context.Context, id uuid.UUID, progress *domain.JobProgress) error {
	progressJSON, err := json.Marshal(progress)
	if err != nil {
		return fmt.Errorf("marshal progress: %w", err)
	}

	q := QB.
		Update("jobs").
		Set("progress", progressJSON).
		Set("updated_at", sq.Expr("now()")).
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build heartbeat: %w", err)
	}

	_, err = r.db.Exec(ctx, sql, args...)
	return err
}

// Unclaim puts a running job back to pending without counting as a failed attempt.
func (r *JobRepo) Unclaim(ctx context.Context, id uuid.UUID) error {
	q := QB.
		Update("jobs").
		Set("status", domain.JobPending).
		Set("worker_id", nil).
		Set("claimed_at", nil).
		Set("attempts", sq.Expr("attempts - 1")).
		Set("updated_at", sq.Expr("now()")).
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return fmt.Errorf("build unclaim: %w", err)
	}

	_, err = r.db.Exec(ctx, sql, args...)
	return err
}

// GetByID returns a single job.
func (r *JobRepo) GetByID(ctx context.Context, id uuid.UUID) (*domain.Job, error) {
	q := QB.
		Select(jobCols...).
		From("jobs").
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get job: %w", err)
	}

	j, err := scanJob(r.db.QueryRow(ctx, sql, args...))
	if err != nil {
		return nil, fmt.Errorf("get job: %w", err)
	}
	return j, nil
}

// GetStatus returns just the status of a job (for cancel polling).
func (r *JobRepo) GetStatus(ctx context.Context, id uuid.UUID) (string, error) {
	q := QB.
		Select("status").
		From("jobs").
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return "", err
	}

	var status string
	err = r.db.QueryRow(ctx, sql, args...).Scan(&status)
	return status, err
}

// ListByBatch returns all jobs in a batch.
func (r *JobRepo) ListByBatch(ctx context.Context, batchID uuid.UUID) ([]*domain.Job, error) {
	q := QB.
		Select(jobCols...).
		From("jobs").
		Where("batch_id = ?", batchID).
		OrderBy(
			"CASE status WHEN 'running' THEN 0 WHEN 'pending' THEN 1 WHEN 'blocked' THEN 2 WHEN 'failed' THEN 3 WHEN 'completed' THEN 4 WHEN 'cancelled' THEN 5 END",
			"id ASC",
		)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build list by batch: %w", err)
	}

	rows, err := r.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("list by batch: %w", err)
	}
	return scanJobs(rows)
}

// ReapStale marks timed-out running jobs as failed or back to pending.
func (r *JobRepo) ReapStale(ctx context.Context) (int, error) {
	raw := `
		UPDATE jobs SET
			status = CASE WHEN attempts < max_retries THEN 'pending' ELSE 'failed' END,
			error_class = 'transient',
			worker_id = NULL,
			error = 'timeout: worker did not complete in time',
			updated_at = now()
		WHERE status = 'running'
		  AND claimed_at + (timeout_seconds || ' seconds')::interval < now()`

	tag, err := r.db.Exec(ctx, raw)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// chapterScopedJobTypes are the job types that occupy one chapter of a
// translated book: each of them reads or writes the (translated_book_id,
// ordinal) pair carried in its payload. Two of them running on the same
// ordinal race each other (B-23), so one active job of any of these types
// blocks the rest.
var chapterScopedJobTypes = []string{
	"translate_chapter",
	"refactor_chapter",
	"populate_glossary",
	"import_chapter",
}

// ActiveOrdinalsForBook returns the ordinals of the book that currently have a
// non-terminal (pending/blocked/running) chapter-scoped job — regardless of
// its type. It is the guard every enqueue path shares (B-23/B-29) and the
// source of the book page's "active jobs" badge (B-22).
func (r *JobRepo) ActiveOrdinalsForBook(ctx context.Context, bookID uuid.UUID) (map[int]bool, error) {
	// Raw SQL: JSON path operators are not expressible in squirrel.
	sql := `SELECT DISTINCT (payload->>'ordinal')::int FROM jobs
		WHERE job_type = ANY($1)
		  AND payload->>'translated_book_id' = $2
		  AND payload->>'ordinal' IS NOT NULL
		  AND status IN ('pending', 'blocked', 'running')`
	rows, err := r.db.Query(ctx, sql, chapterScopedJobTypes, bookID.String())
	if err != nil {
		return nil, fmt.Errorf("active ordinals for book: %w", err)
	}
	defer rows.Close()
	out := map[int]bool{}
	for rows.Next() {
		var ord int
		if err := rows.Scan(&ord); err != nil {
			return nil, err
		}
		out[ord] = true
	}
	return out, rows.Err()
}

// --- Batch operations ---

type BatchRepo struct{ db *DB }

func NewBatchRepo(db *DB) *BatchRepo { return &BatchRepo{db: db} }

func (r *BatchRepo) Create(ctx context.Context, name string) (*domain.JobBatch, error) {
	q := QB.
		Insert("job_batches").
		Columns("name").
		Values(name).
		Suffix("RETURNING " + joinCols(batchCols))

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build create batch: %w", err)
	}

	var b domain.JobBatch
	err = r.db.QueryRow(ctx, sql, args...).Scan(&b.ID, &b.Name, &b.CreatedBy, &b.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("create batch: %w", err)
	}
	return &b, nil
}

func (r *BatchRepo) GetByID(ctx context.Context, id uuid.UUID) (*domain.JobBatch, error) {
	q := QB.
		Select(batchCols...).
		From("job_batches").
		Where("id = ?", id)

	sql, args, err := q.ToSql()
	if err != nil {
		return nil, fmt.Errorf("build get batch: %w", err)
	}

	var b domain.JobBatch
	err = r.db.QueryRow(ctx, sql, args...).Scan(&b.ID, &b.Name, &b.CreatedBy, &b.CreatedAt)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get batch: %w", err)
	}
	return &b, nil
}

// ListSummaries returns all batches with aggregated job counts.
func (r *BatchRepo) ListSummaries(ctx context.Context, limit int) ([]*domain.BatchSummary, error) {
	raw := `
		SELECT
			b.id, b.name, b.created_by, b.created_at,
			count(*)                                        AS total,
			count(*) FILTER (WHERE j.status = 'pending')   AS pending,
			count(*) FILTER (WHERE j.status = 'blocked')   AS blocked,
			count(*) FILTER (WHERE j.status = 'running')   AS running,
			count(*) FILTER (WHERE j.status = 'completed') AS completed,
			count(*) FILTER (WHERE j.status = 'failed')    AS failed,
			count(*) FILTER (WHERE j.status = 'cancelled') AS cancelled
		FROM job_batches b
		JOIN jobs j ON j.batch_id = b.id
		GROUP BY b.id
		ORDER BY b.created_at DESC
		LIMIT $1`

	rows, err := r.db.Query(ctx, raw, limit)
	if err != nil {
		return nil, fmt.Errorf("list batch summaries: %w", err)
	}
	defer rows.Close()

	var summaries []*domain.BatchSummary
	for rows.Next() {
		var s domain.BatchSummary
		if err := rows.Scan(
			&s.ID, &s.Name, &s.CreatedBy, &s.CreatedAt,
			&s.Total, &s.Pending, &s.Blocked, &s.Running,
			&s.Completed, &s.Failed, &s.Cancelled,
		); err != nil {
			return nil, err
		}
		summaries = append(summaries, &s)
	}
	return summaries, rows.Err()
}
