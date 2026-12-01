package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/queue"
	"github.com/forsen/llm_translator/internal/translator"
	"github.com/google/uuid"
)

// qwenMTAPIType is the machine-translation dialect (§3.12). An endpoint with
// this api_type cannot run the agent loop, so it is never offered as an agent
// endpoint.
const qwenMTAPIType = "qwen-mt"

// TranslateOptions is the per-batch model choice of a translation start
// (§3.21). Both fields are optional and both mean the same thing when set:
// "this batch runs with THIS instead of what the book is configured with".
// Zero values mean the book's own endpoint and flow — the job handler resolves
// them, so nothing is duplicated into the payload.
type TranslateOptions struct {
	// EndpointID is a validated, existing llm_endpoints row. The handlers
	// refuse the request before enqueueing anything if it does not resolve.
	EndpointID *uuid.UUID
	// Flow is a registered flow id (domain.ValidFlow).
	Flow string
}

// translateJobPayload builds the payload of one translate_chapter job. The
// per-batch choice is written only when it was actually made, so a default
// batch enqueues exactly the payload it always did.
func translateJobPayload(bookID, chapterID uuid.UUID, ordinal int, opts TranslateOptions) map[string]any {
	payload := map[string]any{
		"translated_book_id": bookID,
		"chapter_id":         chapterID,
		"ordinal":            ordinal,
	}
	if opts.EndpointID != nil {
		payload["endpoint_id"] = *opts.EndpointID
	}
	if opts.Flow != "" {
		payload["flow"] = opts.Flow
	}
	return payload
}

// TranslateBatch builds the batch a translation start enqueues: one
// translate_chapter per planned chapter, chained so a book is translated one
// chapter at a time, plus the §3.14 check_quality sibling of each chapter.
//
// The shape is the point: the check hangs off ITS chapter's translate and
// nothing hangs off the check, so chapter N+1 starts while chapter N is still
// being judged. Exported so the DAG can be exercised against a real queue
// without re-implementing it (server_test.TestTranslateBatchRunsQualityChecksOffTheCriticalPath).
func TranslateBatch(name string, bookID uuid.UUID, chapters []*domain.OriginalChapter, opts TranslateOptions) *domain.CreateBatchParams {
	b := queue.NewBatch(name)
	var prev *queue.Job
	for _, ch := range chapters {
		j := b.Add("translate_chapter", fmt.Sprintf("Ch.%d", ch.Ordinal),
			translateJobPayload(bookID, ch.ID, ch.Ordinal, opts)).WithTimeout(600)
		if prev != nil {
			j.After(*prev)
		}
		// §3.14: the quality check hangs off this chapter's translate and
		// nothing hangs off the check — the next chapter must not wait for it.
		addQualityCheck(b, bookID, ch.ID, ch.Ordinal, &j)
		prev = &j
	}
	return b.Params()
}

// planTranslation selects the original chapters in [from, to] that need a
// translate job: not yet translated and without an active chapter-scoped job.
// active comes from JobRepo.ActiveOrdinalsForBook and covers every job type
// that occupies a chapter (B-23), not just translate_chapter.
//
// B-60: with retranslate the translated set is ignored — the user asked for
// those chapters to be done again and the job's Upsert replaces the current
// translation. The active set is NEVER ignored: a second job on an ordinal
// another job already holds would Upsert the same chapter (B-23).
func planTranslation(all []*domain.OriginalChapter, translated, active map[int]bool, from, to int, retranslate bool) []*domain.OriginalChapter {
	var out []*domain.OriginalChapter
	for _, ch := range all {
		if ch.Ordinal < from || ch.Ordinal > to {
			continue
		}
		if !retranslate && translated[ch.Ordinal] {
			continue
		}
		if active[ch.Ordinal] {
			continue
		}
		out = append(out, ch)
	}
	return out
}

// planExisting selects the translated chapters in [from, to] that a
// glossary-population or refactor batch should cover: the chapter must already
// have a translation (the opposite of planTranslation) and must not have any
// active chapter-scoped job queued/running — one job per ordinal, whatever its
// type (B-23).
func planExisting(all []*domain.TranslatedChapter, active map[int]bool, from, to int) []*domain.TranslatedChapter {
	var out []*domain.TranslatedChapter
	for _, ch := range all {
		if ch.Ordinal < from || ch.Ordinal > to {
			continue
		}
		if active[ch.Ordinal] {
			continue
		}
		out = append(out, ch)
	}
	return out
}

// EndpointChoice is one option of the translate dialog's endpoint selector
// (§3.21). Model is shown next to the name because the name alone does not say
// what the batch will actually run on.
type EndpointChoice struct {
	ID       string
	Name     string
	Model    string
	Selected bool
}

// FlowChoice is one option of the translate dialog's flow selector.
type FlowChoice struct {
	ID          string
	Name        string
	Description string
	Selected    bool
}

// translateChoices builds the two selectors of the translate dialog, defaulted
// to what the book is configured with. Endpoints whose api_type is the
// machine-translation dialect are left out: they cannot run an agent (§3.12),
// so offering them would only produce jobs that fail. A failure to read the
// endpoint table is logged and yields no options — the dialog then offers only
// the book's own configuration, which is what an empty selection means anyway.
func (h *PageHandler) translateChoices(ctx context.Context, book *domain.TranslatedBook) ([]EndpointChoice, []FlowChoice) {
	eps, err := h.endpoints.List(ctx)
	if err != nil {
		h.logger.Error("list endpoints for the translate dialog", "error", err, "book_id", book.ID)
	}
	endpoints := make([]EndpointChoice, 0, len(eps))
	for _, ep := range eps {
		if ep.APIType == qwenMTAPIType {
			continue
		}
		endpoints = append(endpoints, EndpointChoice{
			ID:       ep.ID.String(),
			Name:     ep.Name,
			Model:    ep.ModelName,
			Selected: book.AgentEndpointID != nil && *book.AgentEndpointID == ep.ID,
		})
	}

	flows := make([]FlowChoice, 0, 2)
	for _, f := range translator.AllFlows() {
		flows = append(flows, FlowChoice{
			ID:          f.ID,
			Name:        f.Name,
			Description: f.Description,
			Selected:    f.ID == book.Flow,
		})
	}
	return endpoints, flows
}

// parseTranslateOptions reads the per-batch model choice from the posted form
// (§3.21). An empty field means "the book's own", the only other outcome is an
// error: an endpoint that does not exist and an unknown flow are refused here,
// at enqueue time, so no job is created that would fail inside a worker hours
// later. No fallback — a bad selection is never silently replaced by the
// book's configuration.
func (h *PageHandler) parseTranslateOptions(r *http.Request, book *domain.TranslatedBook) (TranslateOptions, error) {
	var opts TranslateOptions

	if raw := strings.TrimSpace(r.FormValue("endpoint_id")); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			return opts, fmt.Errorf("invalid endpoint id %q", raw)
		}
		ep, err := h.endpoints.GetByID(r.Context(), id)
		if err != nil {
			h.logger.Error("translate options: load endpoint", "error", err, "endpoint_id", id, "book_id", book.ID)
			return opts, fmt.Errorf("failed to load endpoint %s", id)
		}
		if ep == nil {
			return opts, fmt.Errorf("endpoint %s does not exist", id)
		}
		opts.EndpointID = &ep.ID
	}

	if raw := strings.TrimSpace(r.FormValue("flow")); raw != "" {
		if !validFlow(raw) {
			return opts, fmt.Errorf("unknown flow %q", raw)
		}
		opts.Flow = raw
	}

	return opts, nil
}
