package translator

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
)

// chapterJob is the resolved context every chapter-scoped job needs: the book,
// its original and the chapter to work on, the agent endpoint and the glossary
// scope (all attached glossaries for reading, the auto glossary for writing).
type chapterJob struct {
	book            *domain.TranslatedBook
	original        *domain.Original
	chapter         *domain.OriginalChapter
	endpoint        *domain.LLMEndpoint
	glossaries      []domain.Glossary
	glossaryIDs     []uuid.UUID
	writeGlossaryID uuid.UUID
}

// loadChapterJob resolves the shared setup for translate_chapter,
// populate_glossary and refactor_chapter. Every missing piece is a
// configuration error, i.e. a PermanentError — retrying cannot fix it.
// Only transport-level failures are returned unwrapped (retryable).
func loadChapterJob(ctx context.Context, d Deps, bookID, chapterID uuid.UUID) (*chapterJob, error) {
	if bookID == uuid.Nil || chapterID == uuid.Nil {
		return nil, &domain.PermanentError{Err: fmt.Errorf("missing translated_book_id or chapter_id")}
	}

	book, err := d.Books.GetByID(ctx, bookID)
	if err != nil {
		return nil, &domain.PermanentError{Err: fmt.Errorf("load translated_book: %w", err)}
	}
	if book == nil {
		return nil, &domain.PermanentError{Err: fmt.Errorf("translated_book %s not found", bookID)}
	}

	original, err := d.Originals.GetByID(ctx, book.OriginalID)
	if err != nil {
		return nil, &domain.PermanentError{Err: fmt.Errorf("load original: %w", err)}
	}
	if original == nil {
		return nil, &domain.PermanentError{Err: fmt.Errorf("original %s not found", book.OriginalID)}
	}

	chapter, err := d.Chapters.GetByID(ctx, chapterID)
	if err != nil {
		return nil, &domain.PermanentError{Err: fmt.Errorf("load original_chapter: %w", err)}
	}
	if chapter == nil {
		return nil, &domain.PermanentError{Err: fmt.Errorf("original_chapter %s not found", chapterID)}
	}

	if book.AgentEndpointID == nil {
		return nil, &domain.PermanentError{Err: fmt.Errorf("translated_book has no agent_endpoint_id")}
	}
	endpoint, err := d.Endpoints.GetByID(ctx, *book.AgentEndpointID)
	if err != nil {
		return nil, &domain.PermanentError{Err: fmt.Errorf("load agent endpoint: %w", err)}
	}
	if endpoint == nil {
		return nil, &domain.PermanentError{Err: fmt.Errorf("agent endpoint %s not found", *book.AgentEndpointID)}
	}
	// §3.7: the per-call output limit is endpoint configuration, with no
	// default anywhere — without it every turn would fail at the client.
	if endpoint.MaxOutputTokens <= 0 {
		return nil, &domain.PermanentError{Err: fmt.Errorf(
			"agent endpoint %s (%s) has no max_output_tokens configured", endpoint.ID, endpoint.Name)}
	}

	// The book's auto glossary is provisioned at book creation (service layer)
	// — never lazily here (B-4, no fallbacks).
	glossaries, err := d.Glossaries.ListByBookAttachment(ctx, bookID)
	if err != nil {
		return nil, fmt.Errorf("list glossaries: %w", err)
	}
	cj := &chapterJob{
		book:            book,
		original:        original,
		chapter:         chapter,
		endpoint:        endpoint,
		glossaries:      glossaries,
		writeGlossaryID: uuid.Nil,
	}
	for _, g := range glossaries {
		cj.glossaryIDs = append(cj.glossaryIDs, g.ID)
		if g.IsAuto && cj.writeGlossaryID == uuid.Nil {
			cj.writeGlossaryID = g.ID
		}
	}
	if cj.writeGlossaryID == uuid.Nil {
		return nil, &domain.PermanentError{Err: fmt.Errorf("translated_book %s has no auto glossary attached", bookID)}
	}
	return cj, nil
}

// applyEndpointOverride swaps the resolved agent endpoint for the one a job
// payload names (§3.21 per-batch model choice). No id → the book's endpoint
// stays, which is the normal case. An id that does not resolve — or resolves
// to an endpoint without the mandatory output limit (§3.7) — is a
// configuration error: the job says so instead of quietly translating the
// chapter with a model the user did not pick.
func (cj *chapterJob) applyEndpointOverride(ctx context.Context, d Deps, id *uuid.UUID) error {
	if id == nil {
		return nil
	}
	if *id == uuid.Nil {
		return &domain.PermanentError{Err: fmt.Errorf("job payload carries an empty endpoint_id")}
	}
	if *id == cj.endpoint.ID {
		return nil
	}
	ep, err := d.Endpoints.GetByID(ctx, *id)
	if err != nil {
		return &domain.PermanentError{Err: fmt.Errorf("load endpoint %s named by the job payload: %w", *id, err)}
	}
	if ep == nil {
		return &domain.PermanentError{Err: fmt.Errorf("endpoint %s named by the job payload not found", *id)}
	}
	if ep.MaxOutputTokens <= 0 {
		return &domain.PermanentError{Err: fmt.Errorf(
			"endpoint %s (%s) has no max_output_tokens configured", ep.ID, ep.Name)}
	}
	slog.Info("chapter job uses the endpoint chosen for this batch",
		"endpoint_id", ep.ID,
		"endpoint", ep.Name,
		"model", ep.ModelName,
		"book_agent_endpoint_id", cj.book.AgentEndpointID,
	)
	cj.endpoint = ep
	return nil
}

// resolveFlow picks the flow a chapter job runs with: the one the batch chose,
// or the book's. An unknown flow is a validation error (B-14/B-16), never a
// reason to guess one.
func resolveFlow(bookFlow, payloadFlow string) (string, error) {
	if payloadFlow == "" {
		return bookFlow, nil
	}
	if !domain.ValidFlow(payloadFlow) {
		return "", &domain.PermanentError{Err: fmt.Errorf("unknown flow %q in the job payload", payloadFlow)}
	}
	return payloadFlow, nil
}

// newExecutor builds a ToolExecutor for a resolved chapter job with aliases
// preloaded. jobID scopes every glossary write the run makes (§3.15): the
// entries it creates are drafts of that job and are promoted — or deleted —
// by the handler. It is passed explicitly by every caller; there is no
// ambient default.
func (cj *chapterJob) newExecutor(ctx context.Context, d Deps, ordinal int, jobID uuid.UUID) *ToolExecutor {
	e := NewToolExecutor(d.Glossaries, d.Chapters, cj.glossaryIDs, cj.writeGlossaryID, cj.chapter.OriginalID, ordinal, cj.book.TargetLang, d.Embed, jobID)
	// B-47: publish_chapter compares the published text against the ORIGINAL of
	// this same chapter, and B-69: it requires a translated title exactly when
	// that original has one. Set here, at the single place every chapter-scoped job
	// builds its executor, so no mode can end up without it. populate/hybrid-prep
	// never publish, but carrying the original costs nothing and cannot be forgotten.
	e.SetSourceChapter(cj.original.SourceLang, chapterTitle(cj.chapter), cj.chapter.RawText)
	e.PreloadAliases(ctx)
	return e
}

// nudgeUntilTerminal builds the agent.Config.OnNaturalStop hook for a mode
// with a terminal tool (B-35): while the tool has not fired, the model is
// reminded of it; once it has, the run ends normally.
func nudgeUntilTerminal(message string, fired func() bool) func(string) (string, bool) {
	return func(content string) (string, bool) {
		if fired() {
			return "", false
		}
		slog.Warn("agent answered with content instead of the terminal tool",
			"content", truncate(content, 200))
		return message, true
	}
}
