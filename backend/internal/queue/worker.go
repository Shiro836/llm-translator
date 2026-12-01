package queue

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/google/uuid"
)

// HandlerFunc processes a job. Return a *domain.TransientError or
// *domain.PermanentError to control retry behaviour. Any other error
// is treated as transient.
type HandlerFunc func(ctx context.Context, job *domain.Job) error

// HeartbeatFunc lets handlers report progress.
type HeartbeatFunc func(ctx context.Context, progress *domain.JobProgress) error

// contextKey is unexported to avoid collisions.
type contextKey struct{}

// HeartbeatFromContext extracts the heartbeat function stored by the worker.
func HeartbeatFromContext(ctx context.Context) (HeartbeatFunc, bool) {
	fn, ok := ctx.Value(contextKey{}).(HeartbeatFunc)
	return fn, ok
}

type Pool struct {
	jobs     *storage.JobRepo
	bus      *events.Bus
	handlers map[string]HandlerFunc

	pollInterval       time.Duration
	cancelPollInterval time.Duration
	reapInterval       time.Duration
	workerCount        int
}

type Config struct {
	Workers            int           `yaml:"workers"`
	PollInterval       time.Duration `yaml:"poll_interval"`
	CancelPollInterval time.Duration `yaml:"cancel_poll_interval"`
	ReapInterval       time.Duration `yaml:"reap_interval"`
}

func NewPool(jobs *storage.JobRepo, bus *events.Bus, cfg Config) *Pool {
	if cfg.Workers <= 0 {
		cfg.Workers = 2
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 500 * time.Millisecond
	}
	if cfg.CancelPollInterval <= 0 {
		cfg.CancelPollInterval = 3 * time.Second
	}
	if cfg.ReapInterval <= 0 {
		cfg.ReapInterval = 30 * time.Second
	}

	return &Pool{
		jobs:               jobs,
		bus:                bus,
		handlers:           make(map[string]HandlerFunc),
		pollInterval:       cfg.PollInterval,
		cancelPollInterval: cfg.CancelPollInterval,
		reapInterval:       cfg.ReapInterval,
		workerCount:        cfg.Workers,
	}
}

// Handle registers a handler for a job type.
func (p *Pool) Handle(jobType string, fn HandlerFunc) {
	p.handlers[jobType] = fn
}

// Run starts all workers and the reaper. Blocks until ctx is cancelled.
func (p *Pool) Run(ctx context.Context) {
	var wg sync.WaitGroup

	for i := range p.workerCount {
		workerID := fmt.Sprintf("w-%d", i)
		wg.Go(func() { p.workerLoop(ctx, workerID) })
	}

	// Stale job reaper
	wg.Go(func() { p.reaperLoop(ctx) })

	slog.Info("worker pool started", "workers", p.workerCount)
	<-ctx.Done()

	slog.Info("worker pool shutting down, waiting for jobs to finish")
	wg.Wait()
	slog.Info("worker pool stopped")
}

func (p *Pool) workerLoop(ctx context.Context, workerID string) {
	slog.Info("worker started", "id", workerID)
	ticker := time.NewTicker(p.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.processNext(ctx, workerID)
		}
	}
}

func (p *Pool) processNext(parentCtx context.Context, workerID string) {
	job, err := p.jobs.Claim(parentCtx, workerID)
	if err != nil {
		slog.Error("claim job", "worker", workerID, "error", err)
		return
	}
	if job == nil {
		return
	}

	handler, ok := p.handlers[job.JobType]
	if !ok {
		errMsg := fmt.Sprintf("unknown job type: %s", job.JobType)
		slog.Error(errMsg, "job", job.ID)
		p.jobs.Fail(parentCtx, job.ID, domain.ErrClassPermanent, errMsg)
		p.publishJobEvent(job, domain.JobFailed)
		return
	}

	slog.Info("processing job", "id", job.ID, "type", job.JobType, "worker", workerID)

	// Cancellable context for this job.
	jobCtx, jobCancel := context.WithCancel(parentCtx)
	defer jobCancel()

	// Cancel poller — checks DB every 3s for status changes.
	go p.cancelPoller(jobCtx, jobCancel, job.ID)

	// Inject heartbeat into context.
	hb := func(ctx context.Context, progress *domain.JobProgress) error {
		err := p.jobs.Heartbeat(ctx, job.ID, progress)
		if err == nil {
			p.publishProgressEvent(job, progress)
		}
		return err
	}
	jobCtx = context.WithValue(jobCtx, contextKey{}, HeartbeatFunc(hb))

	// Execute handler.
	jobErr := handler(jobCtx, job)

	// Server shutting down — put job back.
	if parentCtx.Err() != nil {
		slog.Info("shutting down, unclaiming job", "id", job.ID)
		p.jobs.Unclaim(context.Background(), job.ID)
		return
	}

	// Job was cancelled externally.
	if jobCtx.Err() != nil && parentCtx.Err() == nil {
		slog.Info("job cancelled externally", "id", job.ID)
		p.publishJobEvent(job, domain.JobCancelled)
		return
	}

	if jobErr == nil {
		ok, err := p.jobs.Complete(parentCtx, job.ID)
		if err != nil {
			slog.Error("complete job", "id", job.ID, "error", err)
		} else if !ok {
			slog.Info("job was cancelled before completion", "id", job.ID)
		} else {
			slog.Info("job completed", "id", job.ID)
			p.publishJobEvent(job, domain.JobCompleted)
		}
		return
	}

	// Classify error.
	errClass := domain.ErrClassTransient
	if domain.IsPermanent(jobErr) {
		errClass = domain.ErrClassPermanent
	}

	slog.Error("job failed", "id", job.ID, "class", errClass, "error", jobErr)

	if errClass == domain.ErrClassPermanent || job.Attempts >= job.MaxRetries {
		p.jobs.Fail(parentCtx, job.ID, errClass, jobErr.Error())
		p.publishJobEvent(job, domain.JobFailed)
		return
	}

	// Transient — retry with backoff.
	delay := BackoffDelay(job.Attempts)
	scheduledAt := time.Now().Add(delay)
	slog.Info("retrying job", "id", job.ID, "attempt", job.Attempts, "delay", delay)
	p.jobs.Retry(parentCtx, job.ID, scheduledAt)
	p.publishJobEvent(job, domain.JobPending)
}

func (p *Pool) publishJobEvent(job *domain.Job, status string) {
	scope := map[string]string{
		"job_id": job.ID.String(),
	}
	if job.BatchID != nil {
		scope["batch_id"] = job.BatchID.String()
	}

	p.bus.Publish(events.TopicJobs, events.Event{
		Type:  events.JobStatusChanged,
		Scope: scope,
		Data: map[string]any{
			"job_id": job.ID,
			"status": status,
			"label":  job.Label,
		},
	})
}

func (p *Pool) publishProgressEvent(job *domain.Job, progress *domain.JobProgress) {
	scope := map[string]string{
		"job_id": job.ID.String(),
	}
	if job.BatchID != nil {
		scope["batch_id"] = job.BatchID.String()
	}

	p.bus.Publish(events.TopicJobs, events.Event{
		Type:  events.JobProgress,
		Scope: scope,
		Data:  progress,
	})
}

func (p *Pool) cancelPoller(ctx context.Context, cancel context.CancelFunc, jobID uuid.UUID) {
	ticker := time.NewTicker(p.cancelPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			status, err := p.jobs.GetStatus(ctx, jobID)
			if err != nil {
				continue
			}
			if status == domain.JobCancelled || status == domain.JobFailed {
				slog.Info("job cancelled/failed externally", "id", jobID)
				cancel()
				return
			}
		}
	}
}

func (p *Pool) reaperLoop(ctx context.Context) {
	ticker := time.NewTicker(p.reapInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n, err := p.jobs.ReapStale(ctx)
			if err != nil {
				slog.Error("reap stale jobs", "error", err)
			} else if n > 0 {
				slog.Info("reaped stale jobs", "count", n)
			}
		}
	}
}

// BackoffDelay returns the delay for a given attempt number.
// 5s, 30s, 2m30s, 10m, ...
func BackoffDelay(attempt int) time.Duration {
	seconds := 5.0 * math.Pow(6, float64(attempt-1))
	if seconds > 600 {
		seconds = 600 // cap at 10 minutes
	}
	return time.Duration(seconds) * time.Second
}
