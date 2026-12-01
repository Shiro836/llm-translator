package queue

import "github.com/forsen/llm_translator/internal/domain"

// Job is a handle to a job within a batch. Passed to After() to declare dependencies.
type Job struct {
	b   *BatchBuilder
	idx int
}

// After declares that this job depends on the given jobs.
func (j Job) After(deps ...Job) Job {
	for _, d := range deps {
		j.b.jobs[j.idx].DependsOn = append(j.b.jobs[j.idx].DependsOn, d.idx)
	}
	return j
}

// WithPriority overrides the default priority (5).
func (j Job) WithPriority(p int) Job {
	j.b.jobs[j.idx].Priority = p
	return j
}

// WithRetries overrides the default max retries (3).
func (j Job) WithRetries(n int) Job {
	j.b.jobs[j.idx].MaxRetries = n
	return j
}

// WithTimeout overrides the default timeout (120s).
func (j Job) WithTimeout(s int) Job {
	j.b.jobs[j.idx].TimeoutSeconds = s
	return j
}

// BatchBuilder provides a fluent API for constructing a batch with DAG dependencies.
type BatchBuilder struct {
	name string
	jobs []domain.BatchJobParams
}

func NewBatch(name string) *BatchBuilder {
	return &BatchBuilder{name: name}
}

// Add appends a job to the batch and returns a handle for chaining.
func (b *BatchBuilder) Add(jobType, label string, payload any) Job {
	b.jobs = append(b.jobs, domain.BatchJobParams{
		JobType:        jobType,
		Label:          label,
		Payload:        payload,
		Priority:       5,
		MaxRetries:     3,
		TimeoutSeconds: 120,
	})
	return Job{b: b, idx: len(b.jobs) - 1}
}

// Params returns the CreateBatchParams ready for EnqueueBatch.
func (b *BatchBuilder) Params() *domain.CreateBatchParams {
	return &domain.CreateBatchParams{
		Name: b.name,
		Jobs: b.jobs,
	}
}
