package translator

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/forsen/llm_translator/internal/agent"
	"github.com/forsen/llm_translator/internal/chunks"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/forsen/llm_translator/internal/queue"
	"github.com/google/uuid"
)

// PopulateGlossaryPayload is the JSON payload for a populate_glossary job.
type PopulateGlossaryPayload struct {
	TranslatedBookID uuid.UUID `json:"translated_book_id"`
	ChapterID        uuid.UUID `json:"chapter_id"`
	Ordinal          int       `json:"ordinal"`
}

// RefactorChapterPayload is the JSON payload for a refactor_chapter job.
type RefactorChapterPayload struct {
	TranslatedBookID uuid.UUID `json:"translated_book_id"`
	ChapterID        uuid.UUID `json:"chapter_id"`
	Ordinal          int       `json:"ordinal"`
	Instructions     string    `json:"instructions"`
}

// ---------------------------------------------------------------------------
// populate_glossary
// ---------------------------------------------------------------------------

// PopulateGlossaryHandler returns a job handler that mines an already
// translated chapter for glossary terms. It reads the original + the existing
// translation, writes the terms it finds to the book's auto glossary and then
// re-annotates that same chapter with them (B-61): the TEXT is never touched —
// only the glossary markup of `translated_chunks` is replaced, so the title,
// the provenance and the quality verdict of the row stay as they were.
func PopulateGlossaryHandler(d Deps) queue.HandlerFunc {
	return func(ctx context.Context, job *domain.Job) error {
		var p PopulateGlossaryPayload
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			return &domain.PermanentError{Err: fmt.Errorf("invalid payload: %w", err)}
		}

		if err := requireJobContext(d, job); err != nil {
			return err
		}
		// §3.15: leftovers of a killed previous attempt of the same job id.
		discardDrafts(ctx, d, job.ID, "job start")

		slog.Info("populate_glossary start",
			"translated_book_id", p.TranslatedBookID,
			"chapter_id", p.ChapterID,
			"ordinal", p.Ordinal,
		)

		cj, err := loadChapterJob(ctx, d, p.TranslatedBookID, p.ChapterID)
		if err != nil {
			return err
		}

		// The whole point of this job is an existing translation to mine.
		existing, err := d.TranslatedChapters.GetByBookAndChapter(ctx, p.TranslatedBookID, p.ChapterID)
		if err != nil {
			return fmt.Errorf("load translated_chapter: %w", err)
		}
		if existing == nil {
			return &domain.PermanentError{Err: fmt.Errorf(
				"chapter %s of book %s has no translation to populate the glossary from", p.ChapterID, p.TranslatedBookID)}
		}

		translationBody, translationText, err := plainTranslation(ctx, d, existing)
		if err != nil {
			return err
		}

		systemPrompt, err := PromptForMode(ModePopulate, cj.original.SourceLang, cj.book.TargetLang)
		if err != nil {
			return &domain.PermanentError{Err: err}
		}
		systemPrompt = AppendOverride(systemPrompt, cj.book.PromptOverride)

		userMessage := fmt.Sprintf(
			"Chapter %d: %s\n\n## Оригинал\n\n%s\n\n## Готовый перевод\n\n%s",
			p.Ordinal, chapterTitle(cj.chapter), cj.chapter.RawText, translationText)

		executor := cj.newExecutor(ctx, d, p.Ordinal, job.ID)

		// §3.15: this job publishes no chapter, so its commit point is the
		// terminal `done` tool — a pass that never got there is discarded whole
		// instead of leaving the glossary half-populated.
		committed := false
		defer func() {
			if !committed {
				discardDrafts(ctx, d, job.ID, "populate_glossary did not reach done")
			}
		}()

		if hb, ok := queue.HeartbeatFromContext(ctx); ok {
			hb(ctx, &domain.JobProgress{Current: 0, Total: 1, Message: fmt.Sprintf("Glossary ch.%d...", p.Ordinal)})
		}

		llm, err := d.NewLLM(cj.endpoint)
		if err != nil {
			return &domain.PermanentError{Err: err}
		}
		result, err := agent.Run(ctx, llm, executor.Tools(ModePopulate), systemPrompt, []llmclient.Item{
			llmclient.UserItem(userMessage),
		}, agent.Config{
			MaxTurns:      100,
			MaxTokens:     cj.endpoint.MaxOutputTokens,
			MaxNudges:     maxTerminalNudges,
			OnNaturalStop: nudgeUntilTerminal(NudgeDone, func() bool { return executor.Done }),
		})
		if err != nil {
			return &domain.TransientError{Err: fmt.Errorf("agent loop: %w", err)}
		}
		if executor.Done {
			// B-61: the terms this pass mined are worthless to the reader until
			// the chapter they came from links them. Re-annotate the very same
			// text with the job-scoped glossary (the pass's own drafts included,
			// which is why runAnnotationPass reads InScope) — the annotation
			// pass only adds markup, it never retranslates.
			if hb, ok := queue.HeartbeatFromContext(ctx); ok {
				hb(ctx, &domain.JobProgress{Current: 0, Total: 1, Message: fmt.Sprintf("Annotating ch.%d...", p.Ordinal)})
			}
			annotated, err := runAnnotationPass(ctx, llm, translationBody, d.Glossaries, cj.glossaryIDs, executor, cj.endpoint.MaxOutputTokens)
			if err != nil {
				// §3.15: chapter and glossary are one unit. A chapter annotated
				// with entries that were never committed and entries committed
				// without the annotation are both wrong, so the deferred
				// discard drops this run's glossary work with it.
				return &domain.TransientError{Err: fmt.Errorf("annotation pass: %w", err)}
			}
			if msg := annotationChangedText(translationBody, annotated.Chunks); msg != "" {
				// Markup only: an imported (human) translation must never be
				// silently rewritten by the annotating model.
				return &domain.TransientError{Err: fmt.Errorf("annotation pass changed the text of ch.%d: %s", p.Ordinal, msg)}
			}

			// The terminal tool fired: commit what the pass staged together with
			// the chunks that reference it — one transaction, same rule as the
			// publish paths (§3.15).
			if err := d.Tx(ctx, func(ctx context.Context) error {
				chunksJSON, err := commitGlossary(ctx, d, job.ID, annotated.Chunks)
				if err != nil {
					return err
				}
				// NOT Upsert: it would overwrite the provenance, restamp
				// translated_at and reset the quality verdict (§3.14) — all of
				// which still describe this unchanged text.
				if err := d.TranslatedChapters.UpdateChunks(ctx, existing.ID, chunksJSON); err != nil {
					return fmt.Errorf("save annotated chunks: %w", err)
				}
				return nil
			}); err != nil {
				return err
			}
			committed = true
		} else {
			// A partial pass is not a half-glossary any more (§3.15): the
			// deferred discard drops everything this run staged. The job still
			// counts as done — nothing was written, and re-running it is the
			// user's call.
			slog.Warn("populate_glossary: agent stopped without calling done — glossary drafts discarded",
				"ordinal", p.Ordinal, "output", truncate(result.Output, 200))
		}

		// Log against the existing translated chapter row (B-1 semantics).
		toolCallsJSON, _ := json.Marshal(result.ToolCalls)
		usageJSON, _ := json.Marshal(result.TotalUsage)
		if _, err := d.Logs.Create(ctx, &domain.TranslationLog{
			TranslatedChapterID: existing.ID,
			ToolCallsLog:        toolCallsJSON,
			TokenUsage:          usageJSON,
		}); err != nil {
			slog.Error("save translation log", "translated_chapter_id", existing.ID, "error", err)
		}

		slog.Info("populate_glossary done",
			"ordinal", p.Ordinal,
			"turns", result.Turns,
			"total_tokens", result.TotalUsage.TotalTokens,
			"tool_calls", len(result.ToolCalls),
			"summary", executor.DoneSummary,
		)

		d.Bus.Publish(events.TopicJobs, events.Event{
			Type: "glossary.populated",
			Scope: map[string]string{
				"translated_book_id": p.TranslatedBookID.String(),
				"chapter_id":         p.ChapterID.String(),
			},
			Data: map[string]any{
				"ordinal":   p.Ordinal,
				"annotated": executor.Done,
			},
		})
		return nil
	}
}

// ---------------------------------------------------------------------------
// refactor_chapter
// ---------------------------------------------------------------------------

// RefactorChapterHandler returns a job handler that revises an existing
// translation according to free-form instructions and republishes it through
// the same validated publish path as translate_chapter.
func RefactorChapterHandler(d Deps) queue.HandlerFunc {
	return func(ctx context.Context, job *domain.Job) error {
		var p RefactorChapterPayload
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			return &domain.PermanentError{Err: fmt.Errorf("invalid payload: %w", err)}
		}
		// No fallback: a refactor without instructions has nothing to do.
		if strings.TrimSpace(p.Instructions) == "" {
			return &domain.PermanentError{Err: fmt.Errorf("refactor_chapter requires non-empty instructions")}
		}

		if err := requireJobContext(d, job); err != nil {
			return err
		}
		discardDrafts(ctx, d, job.ID, "job start")

		slog.Info("refactor_chapter start",
			"translated_book_id", p.TranslatedBookID,
			"chapter_id", p.ChapterID,
			"ordinal", p.Ordinal,
		)

		cj, err := loadChapterJob(ctx, d, p.TranslatedBookID, p.ChapterID)
		if err != nil {
			return err
		}

		existing, err := d.TranslatedChapters.GetByBookAndChapter(ctx, p.TranslatedBookID, p.ChapterID)
		if err != nil {
			return fmt.Errorf("load translated_chapter: %w", err)
		}
		if existing == nil {
			return &domain.PermanentError{Err: fmt.Errorf(
				"chapter %s of book %s has no translation to refactor", p.ChapterID, p.TranslatedBookID)}
		}

		cs, err := chunks.Parse(existing.TranslatedChunks)
		if err != nil {
			return &domain.PermanentError{Err: fmt.Errorf("parse translated_chunks of %s: %w", existing.ID, err)}
		}

		systemPrompt, err := PromptForMode(ModeRefactor, cj.original.SourceLang, cj.book.TargetLang)
		if err != nil {
			return &domain.PermanentError{Err: err}
		}
		systemPrompt = AppendOverride(systemPrompt, cj.book.PromptOverride)

		executor := cj.newExecutor(ctx, d, p.Ordinal, job.ID)

		// §3.15: same rule as translate_chapter — the glossary work of this run
		// only survives together with the republished chapter.
		published := false
		defer func() {
			if !published {
				discardDrafts(ctx, d, job.ID, "refactor_chapter did not publish")
			}
		}()

		// Render the stored chunks back into the tagged form the agent speaks,
		// and list the entries those tags refer to so the aliases mean something.
		tagged := executor.TaggedText(cs)
		legend, err := executor.entryLegend(ctx, chunks.EntryIDs(cs))
		if err != nil {
			return fmt.Errorf("load referenced glossary entries: %w", err)
		}

		var sb strings.Builder
		fmt.Fprintf(&sb, "Chapter %d: %s\n\n## Оригинал\n\n%s\n\n", p.Ordinal, chapterTitle(cj.chapter), cj.chapter.RawText)
		if existing.TranslatedTitle != nil && *existing.TranslatedTitle != "" {
			fmt.Fprintf(&sb, "## Текущий заголовок перевода\n\n%s\n\n", *existing.TranslatedTitle)
		}
		if legend != "" {
			fmt.Fprintf(&sb, "## Термины глоссария в текущем переводе\n\n%s\n", legend)
		}
		fmt.Fprintf(&sb, "## Текущий перевод (с разметкой глоссария)\n\n%s\n\n## Инструкции по правке\n\n%s",
			tagged, p.Instructions)

		if hb, ok := queue.HeartbeatFromContext(ctx); ok {
			hb(ctx, &domain.JobProgress{Current: 0, Total: 1, Message: fmt.Sprintf("Refactoring ch.%d...", p.Ordinal)})
		}

		llm, err := d.NewLLM(cj.endpoint)
		if err != nil {
			return &domain.PermanentError{Err: err}
		}
		result, err := agent.Run(ctx, llm, executor.Tools(ModeRefactor), systemPrompt, []llmclient.Item{
			llmclient.UserItem(sb.String()),
		}, agent.Config{
			MaxTurns:      100,
			MaxTokens:     cj.endpoint.MaxOutputTokens,
			MaxNudges:     maxTerminalNudges,
			OnNaturalStop: nudgeUntilTerminal(NudgePublishChapter, func() bool { return executor.PublishResult != nil }),
		})
		if err != nil {
			return &domain.TransientError{Err: fmt.Errorf("agent loop: %w", err)}
		}
		if executor.FailReason != "" {
			return &domain.PermanentError{Err: fmt.Errorf("agent aborted: %s", executor.FailReason)}
		}
		if executor.PublishResult == nil {
			return &domain.PermanentError{Err: fmt.Errorf("agent finished without calling publish_chapter (output: %s)", truncate(result.Output, 200))}
		}

		// B-34: the model sometimes republishes the input byte-identically.
		// That is not a successful refactor — do not touch the chapter, say so
		// loudly and report it as its own event instead of translation.done.
		unchanged, err := unchangedRefactor(existing, cs, executor.PublishResult)
		if err != nil {
			return &domain.PermanentError{Err: fmt.Errorf("compare published chunks: %w", err)}
		}

		toolCallsJSON, _ := json.Marshal(result.ToolCalls)
		usageJSON, _ := json.Marshal(result.TotalUsage)

		if unchanged {
			// The chapter is untouched, so nothing was published: the deferred
			// discard drops whatever glossary work this run staged (§3.15).
			slog.Warn("refactor_chapter changed nothing — glossary drafts discarded",
				"ordinal", p.Ordinal,
				"translated_chapter_id", existing.ID,
				"instructions", truncate(p.Instructions, 200),
				"total_tokens", result.TotalUsage.TotalTokens,
			)
			if hb, ok := queue.HeartbeatFromContext(ctx); ok {
				hb(ctx, &domain.JobProgress{Current: 1, Total: 1, Message: fmt.Sprintf("ch.%d: no changes", p.Ordinal)})
			}
			// The tokens were still spent — keep the log against the row.
			if _, err := d.Logs.Create(ctx, &domain.TranslationLog{
				TranslatedChapterID: existing.ID,
				ToolCallsLog:        toolCallsJSON,
				TokenUsage:          usageJSON,
			}); err != nil {
				slog.Error("save translation log", "translated_chapter_id", existing.ID, "error", err)
			}
			d.Bus.Publish(events.TopicJobs, events.Event{
				Type: "refactor.noop",
				Scope: map[string]string{
					"translated_book_id": p.TranslatedBookID.String(),
					"chapter_id":         p.ChapterID.String(),
				},
				Data: map[string]any{
					"ordinal": p.Ordinal,
				},
			})
			return nil
		}

		// §3.21: provenance is the LAST writer. A refactor rewrote the text,
		// so from here on the chapter says it was produced by a refactor with
		// this endpoint's model — whatever produced the text it replaced.
		provEndpointID := cj.endpoint.ID
		provModel := cj.endpoint.ModelName
		provFlow := domain.ChapterFlowRefactor

		var saved *domain.TranslatedChapter
		if err := d.Tx(ctx, func(ctx context.Context) error {
			chunksJSON, err := commitGlossary(ctx, d, job.ID, executor.PublishResult.Chunks)
			if err != nil {
				return err
			}
			saved, err = d.TranslatedChapters.Upsert(ctx, &domain.CreateTranslatedChapterParams{
				TranslatedBookID: p.TranslatedBookID,
				ChapterID:        p.ChapterID,
				Ordinal:          p.Ordinal,
				TranslatedTitle:  executor.PublishResult.Title,
				TranslatedChunks: chunksJSON,
				Source:           domain.ChapterSourceAgent,

				TranslatedByEndpointID: &provEndpointID,
				TranslatedByModel:      &provModel,
				TranslatedByFlow:       &provFlow,
			})
			if err != nil {
				return fmt.Errorf("save translated_chapter: %w", err)
			}
			return nil
		}); err != nil {
			return err
		}
		published = true

		if _, err := d.Logs.Create(ctx, &domain.TranslationLog{
			TranslatedChapterID: saved.ID,
			ToolCallsLog:        toolCallsJSON,
			TokenUsage:          usageJSON,
		}); err != nil {
			slog.Error("save translation log", "translated_chapter_id", saved.ID, "error", err)
		}

		slog.Info("refactor_chapter done",
			"ordinal", p.Ordinal,
			"endpoint_id", provEndpointID,
			"model", provModel,
			"turns", result.Turns,
			"total_tokens", result.TotalUsage.TotalTokens,
			"tool_calls", len(result.ToolCalls),
		)

		d.Bus.Publish(events.TopicJobs, events.Event{
			Type: "translation.done",
			Scope: map[string]string{
				"translated_book_id": p.TranslatedBookID.String(),
				"chapter_id":         p.ChapterID.String(),
			},
			Data: map[string]any{
				"ordinal": p.Ordinal,
			},
		})
		return nil
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// unchangedRefactor reports whether the agent republished the chapter exactly
// as it was: same title, same chunks (B-34). Both sides are compared as
// decoded chunks so formatting of the JSON cannot hide a no-op.
func unchangedRefactor(existing *domain.TranslatedChapter, before []domain.Chunk, published *PublishResult) (bool, error) {
	after, err := chunks.Parse(published.Chunks)
	if err != nil {
		return false, err
	}
	if derefString(existing.TranslatedTitle) != derefString(published.Title) {
		return false, nil
	}
	return reflect.DeepEqual(before, after), nil
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// plainTranslation renders a stored translation as plain reader text. It
// returns the body — the chunks alone, i.e. exactly what `translated_chunks`
// holds — and the same body with the chapter title in front, which is what the
// model is shown as "the finished translation". The two are kept apart because
// the annotation pass rewrites the chunks (B-61): annotating the title along
// with the body would store the title inside the chunks, and the reader
// renders `translated_title` above them, so it would appear twice.
func plainTranslation(ctx context.Context, d Deps, tc *domain.TranslatedChapter) (body, withTitle string, err error) {
	cs, err := chunks.Parse(tc.TranslatedChunks)
	if err != nil {
		return "", "", &domain.PermanentError{Err: fmt.Errorf("parse translated_chunks of %s: %w", tc.ID, err)}
	}
	entries, err := d.Glossaries.GetEntriesByIDs(ctx, chunks.EntryIDs(cs))
	if err != nil {
		return "", "", fmt.Errorf("load glossary entries for chunks: %w", err)
	}
	body = chunks.PlainText(cs, entries)
	withTitle = body
	if tc.TranslatedTitle != nil && *tc.TranslatedTitle != "" {
		withTitle = *tc.TranslatedTitle + "\n\n" + body
	}
	return body, withTitle, nil
}

// entryLegend formats the glossary entries referenced by a chapter so the
// aliases used in the tagged text are resolvable by the model.
func (e *ToolExecutor) entryLegend(ctx context.Context, ids []uuid.UUID) (string, error) {
	if len(ids) == 0 {
		return "", nil
	}
	byID, err := e.glossaryRepo.GetEntriesByIDs(ctx, ids)
	if err != nil {
		return "", err
	}
	list := make([]domain.GlossaryEntry, 0, len(byID))
	for _, entry := range byID {
		list = append(list, *entry)
	}
	sort.Slice(list, func(i, j int) bool { return e.aliasFor(list[i].ID.String()) < e.aliasFor(list[j].ID.String()) })
	return e.formatEntries(list), nil
}

func chapterTitle(ch *domain.OriginalChapter) string {
	if ch.Title == nil {
		return ""
	}
	return *ch.Title
}

// annotationChangedText compares the plain text of annotated chunks with the
// text that was sent for annotation, ignoring whitespace differences (the pass
// trims the model output wholesale). It returns "" when only markup was added
// and a short description of the first difference otherwise.
func annotationChangedText(body string, annotatedChunks json.RawMessage) string {
	cs, err := chunks.Parse(annotatedChunks)
	if err != nil {
		return "unparseable chunks: " + err.Error()
	}
	var sb strings.Builder
	for _, c := range cs {
		sb.WriteString(c.Text)
	}
	return annotationChangedPlainText(body, sb.String())
}

// annotationChangedPlainText is the comparison itself, on plain texts: the
// hybrid publish gate (§3.16) needs the same verdict on the text it already
// has, and the two must never drift apart.
func annotationChangedPlainText(body, annotated string) string {
	want := strings.Join(strings.Fields(body), " ")
	got := strings.Join(strings.Fields(annotated), " ")
	if want == got {
		return ""
	}
	i := 0
	for i < len(want) && i < len(got) && want[i] == got[i] {
		i++
	}
	// Back up to a rune boundary so the excerpt is valid UTF-8.
	for i > 0 && i < len(want) && !utf8.RuneStart(want[i]) {
		i--
	}
	start := i - 30
	if start < 0 {
		start = 0
	}
	for start > 0 && !utf8.RuneStart(want[start]) {
		start--
	}
	return fmt.Sprintf("near %q: got %q", truncate(want[start:], 60), truncate(got[start:], 60))
}
