package translator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/forsen/llm_translator/internal/agent"
	"github.com/forsen/llm_translator/internal/chunks"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/lang"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/forsen/llm_translator/internal/queue"
	"github.com/google/uuid"
)

// TranslateChapterPayload is the JSON payload for a translate_chapter job.
type TranslateChapterPayload struct {
	TranslatedBookID uuid.UUID `json:"translated_book_id"`
	ChapterID        uuid.UUID `json:"chapter_id"`
	Ordinal          int       `json:"ordinal"`
	// §3.21 per-batch model choice. Both are optional and mean "the batch
	// chose this instead of what the book is configured with"; absent means
	// the book's own endpoint/flow. Neither is a fallback: an EndpointID that
	// does not resolve and an unknown Flow both fail the job permanently.
	EndpointID *uuid.UUID `json:"endpoint_id,omitempty"`
	Flow       string     `json:"flow,omitempty"`
}

// TranslateChapterHandler returns a job handler for chapter translation.
func TranslateChapterHandler(d Deps) queue.HandlerFunc {
	endpointRepo := d.Endpoints
	translatedChapterRepo := d.TranslatedChapters
	glossaryRepo := d.Glossaries
	translationLogRepo := d.Logs
	bus := d.Bus
	return func(ctx context.Context, job *domain.Job) error {
		// 1. Parse payload.
		var p TranslateChapterPayload
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			return &domain.PermanentError{Err: fmt.Errorf("invalid payload: %w", err)}
		}
		if p.TranslatedBookID == uuid.Nil || p.ChapterID == uuid.Nil {
			return &domain.PermanentError{Err: fmt.Errorf("missing translated_book_id or chapter_id")}
		}
		if err := requireJobContext(d, job); err != nil {
			return err
		}
		// §3.15: a previous attempt of THIS job id may have died without
		// cleaning up (killed process). Its drafts are invisible to everyone,
		// but they would be promoted by this attempt — remove them first.
		discardDrafts(ctx, d, job.ID, "job start")

		slog.Info("translate_chapter start",
			"translated_book_id", p.TranslatedBookID,
			"chapter_id", p.ChapterID,
			"ordinal", p.Ordinal,
		)

		// 2-6. Shared setup: book, original, chapter, endpoint, glossary scope.
		cj, err := loadChapterJob(ctx, d, p.TranslatedBookID, p.ChapterID)
		if err != nil {
			return err
		}
		// §3.21: the batch may have chosen its own endpoint and flow. Both are
		// resolved before anything is spent, and both fail the job loudly when
		// they do not resolve.
		if err := cj.applyEndpointOverride(ctx, d, p.EndpointID); err != nil {
			return err
		}
		book, original, chapter := cj.book, cj.original, cj.chapter
		endpoint := cj.endpoint
		glossaryIDs := cj.glossaryIDs

		flow, err := resolveFlow(book.Flow, p.Flow)
		if err != nil {
			return err
		}

		// 7. Build system prompt (languages from the original/book, B-9).
		systemPrompt, err := SystemPromptForFlow(flow, original.SourceLang, book.TargetLang)
		if err != nil {
			return &domain.PermanentError{Err: err}
		}
		systemPrompt = AppendOverride(systemPrompt, book.PromptOverride)

		// 8. Determine hybrid mode from flow.
		hybrid := flow == FlowHybrid
		var translationEndpoint *domain.LLMEndpoint
		if hybrid {
			if book.TranslationEndpointID == nil {
				return &domain.PermanentError{Err: fmt.Errorf("hybrid flow requires translation_endpoint_id")}
			}
			translationEndpoint, err = endpointRepo.GetByID(ctx, *book.TranslationEndpointID)
			if err != nil {
				return &domain.PermanentError{Err: fmt.Errorf("load translation endpoint: %w", err)}
			}
			if translationEndpoint == nil {
				return &domain.PermanentError{Err: fmt.Errorf("translation endpoint %s not found", *book.TranslationEndpointID)}
			}
		}

		// 9. Build initial messages.
		chapterTitle := ""
		if chapter.Title != nil {
			chapterTitle = *chapter.Title
		}
		userMessage := fmt.Sprintf("Translate the following chapter (Chapter %d: %s):\n\n%s",
			p.Ordinal, chapterTitle, chapter.RawText)

		input := []llmclient.Item{llmclient.UserItem(userMessage)}

		// 10. Create LLM client and tool executor.
		llm, err := d.NewLLM(endpoint)
		if err != nil {
			return &domain.PermanentError{Err: err}
		}
		executor := cj.newExecutor(ctx, d, p.Ordinal, job.ID)

		// §3.15: everything the run writes to the glossary is staged under the
		// job id and thrown away unless the chapter is published.
		published := false
		defer func() {
			if !published {
				discardDrafts(ctx, d, job.ID, "translate_chapter did not publish")
			}
		}()

		// Report progress.
		if hb, ok := queue.HeartbeatFromContext(ctx); ok {
			hb(ctx, &domain.JobProgress{
				Current: 0,
				Total:   1,
				Message: fmt.Sprintf("Translating ch.%d...", p.Ordinal),
			})
		}

		// 11. Run agent loop.
		mode := ModeTranslate
		if hybrid {
			mode = ModeHybridPrep
		}
		nudge, terminalFired := NudgePublishChapter, func() bool { return executor.PublishResult != nil }
		if hybrid {
			// B-73: the terminal tool of the prep run is `finalize` itself, not
			// the title it carries — a chapter whose original has no title
			// finalizes with an empty one (B-69) and must not look like a run
			// that never finalized at all.
			nudge, terminalFired = NudgeFinalize, func() bool { return executor.Finalized }
		}
		result, err := agent.Run(ctx, llm, executor.Tools(mode), systemPrompt, input, agent.Config{
			MaxTurns:      100,
			MaxTokens:     endpoint.MaxOutputTokens,
			MaxNudges:     maxTerminalNudges,
			OnNaturalStop: nudgeUntilTerminal(nudge, terminalFired),
		})
		if err != nil {
			return &domain.TransientError{Err: fmt.Errorf("agent loop: %w", err)}
		}

		// 12. Check result.
		if executor.FailReason != "" {
			return &domain.PermanentError{Err: fmt.Errorf("agent aborted: %s", executor.FailReason)}
		}

		var publishResult *PublishResult

		if hybrid {
			// 12a. Hybrid mode: agent gathered glossary, now call translation endpoint.
			// B-73: `finalize` fired is the condition — its title is nil for a
			// chapter whose original has no title, which is legal (B-69).
			if !executor.Finalized {
				return &domain.PermanentError{Err: fmt.Errorf("agent finished without calling finalize (output: %s)", truncate(result.Output, 200))}
			}

			if hb, ok := queue.HeartbeatFromContext(ctx); ok {
				hb(ctx, &domain.JobProgress{
					Current: 0,
					Total:   1,
					Message: fmt.Sprintf("Qwen-MT translating ch.%d...", p.Ordinal),
				})
			}

			translationResult, err := runTranslationEndpoint(ctx, d.NewMT(translationEndpoint), glossaryRepo, glossaryIDs, executor, chapter, book, original.SourceLang, translationEndpoint.MaxOutputTokens)
			if err != nil {
				// B-52: a 4xx from the MT provider is a verdict on this text
				// (moderation, bad request). Retrying the job would re-run the
				// whole glossary prep for the same refusal.
				var mtErr *llmclient.QwenMTHTTPError
				if errors.As(err, &mtErr) && mtErr.Permanent() {
					slog.Error("qwen-mt refused the chapter",
						"ordinal", p.Ordinal,
						"status", mtErr.Status,
						"code", mtErr.Code,
						"message", mtErr.Message,
					)
					return &domain.PermanentError{Err: fmt.Errorf(
						"qwen-mt refused the chapter: %s; hybrid flow cannot translate this chapter, use the agent flow", mtErr.Explain())}
				}
				return &domain.TransientError{Err: fmt.Errorf("translation endpoint: %w", err)}
			}

			// §3.16: the hybrid path never goes through publish_chapter, so
			// its gates are applied here. These ones describe the TRANSLATION
			// itself — the annotator may only add markup, so it could never
			// repair them; checking before the annotation pass also saves a
			// full chapter's worth of tokens on a doomed chapter (B-13).
			if msg, err := mtOutputRejected(executor, translationResult.Text); err != nil {
				return &domain.PermanentError{Err: err}
			} else if msg != "" {
				slog.Error("qwen-mt output rejected", "ordinal", p.Ordinal, "reason", msg)
				return &domain.PermanentError{Err: fmt.Errorf("qwen-mt output rejected: %s", msg)}
			}

			// 12b. Annotation pass: agent marks glossary terms in translated text.
			if hb, ok := queue.HeartbeatFromContext(ctx); ok {
				hb(ctx, &domain.JobProgress{
					Current: 0,
					Total:   1,
					Message: fmt.Sprintf("Annotating ch.%d...", p.Ordinal),
				})
			}

			annotationLLM, err := d.NewLLM(endpoint)
			if err != nil {
				return &domain.PermanentError{Err: err}
			}
			publishResult, err = runAnnotationPass(ctx, annotationLLM, translationResult.Text, glossaryRepo, glossaryIDs, executor, endpoint.MaxOutputTokens,
				hybridAnnotationGates(executor, translationResult.Text)...)
			if err != nil {
				// An annotation the model could not repair in three attempts
				// is a dead end: the same MT text and the same prompt would
				// fail the same way, and a job retry would re-pay for the
				// whole glossary prep (B-13).
				var rejected *annotationRejectedError
				if errors.As(err, &rejected) {
					slog.Error("annotation pass rejected", "ordinal", p.Ordinal, "attempts", rejected.Attempts, "reason", rejected.Msg)
					return &domain.PermanentError{Err: fmt.Errorf("annotation pass: %w", err)}
				}
				return &domain.TransientError{Err: fmt.Errorf("annotation pass: %w", err)}
			}
			publishResult.Title = executor.FinalizeTitle
		} else {
			// 12b. Normal mode: agent produced translation via publish_chapter.
			if executor.PublishResult == nil {
				return &domain.PermanentError{Err: fmt.Errorf("agent finished without calling publish_chapter (output: %s)", truncate(result.Output, 200))}
			}
			publishResult = executor.PublishResult
		}

		// 13. Publish as a unit (§3.15): promote the glossary drafts this run
		// created, apply the updates it staged and save the chapter — one
		// transaction, because the chunks reference the entry ids.
		// §3.21: the model snapshot is taken here, from the endpoints this run
		// actually used. On the hybrid flow two models produced the text — the
		// agent that prepped and annotated it and the MT endpoint that
		// translated it — so both are named.
		provEndpointID := endpoint.ID
		provModel := endpoint.ModelName
		provFlow := domain.ChapterFlowAgent
		if hybrid {
			provFlow = domain.ChapterFlowHybrid
			provModel = endpoint.ModelName + " + " + translationEndpoint.ModelName
		}

		var saved *domain.TranslatedChapter
		if err := d.Tx(ctx, func(ctx context.Context) error {
			chunksJSON, err := commitGlossary(ctx, d, job.ID, publishResult.Chunks)
			if err != nil {
				return err
			}
			saved, err = translatedChapterRepo.Upsert(ctx, &domain.CreateTranslatedChapterParams{
				TranslatedBookID: p.TranslatedBookID,
				ChapterID:        p.ChapterID,
				Ordinal:          p.Ordinal,
				TranslatedTitle:  publishResult.Title,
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

		// 14. Save translation log (references the translated chapter row, B-1).
		toolCallsJSON, _ := json.Marshal(result.ToolCalls)
		usageJSON, _ := json.Marshal(result.TotalUsage)
		if _, err := translationLogRepo.Create(ctx, &domain.TranslationLog{
			TranslatedChapterID: saved.ID,
			ToolCallsLog:        toolCallsJSON,
			TokenUsage:          usageJSON,
		}); err != nil {
			slog.Error("save translation log", "translated_chapter_id", saved.ID, "error", err)
		}

		slog.Info("translate_chapter done",
			"ordinal", p.Ordinal,
			"hybrid", hybrid,
			"flow", flow,
			"endpoint_id", provEndpointID,
			"model", provModel,
			"turns", result.Turns,
			"total_tokens", result.TotalUsage.TotalTokens,
			"tool_calls", len(result.ToolCalls),
		)

		// 14. Publish event.
		bus.Publish(events.TopicJobs, events.Event{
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

// glossaryPrep is what the hybrid MT call needs from the prep agent's run: the
// glossary view of the job (§3.15) and the entries the agent actually worked
// with. *ToolExecutor implements it; a test can hand in anything that does.
type glossaryPrep interface {
	Scope() domain.GlossaryScope
	TouchedEntries() map[uuid.UUID]struct{}
}

// runTranslationEndpoint calls a Qwen-MT endpoint with the glossary terms the
// prep agent worked with and returns the raw translation.
func runTranslationEndpoint(
	ctx context.Context,
	client MTClient,
	glossaryRepo GlossaryStore,
	glossaryIDs []uuid.UUID,
	prep glossaryPrep,
	chapter *domain.OriginalChapter,
	book *domain.TranslatedBook,
	sourceLang string,
	maxOutputTokens int,
) (*PublishResult, error) {
	// §3.16: ONLY the entries the prep agent searched, was pointed at, created
	// or updated. Sending the book's whole glossary made Qwen-MT force terms
	// from other chapters into this one (2026-08-19: «клана Юэ» twice in a
	// chapter without a single 岳). Which entries belong to the chapter is the
	// agent's decision — the one component that has read the chapter — never a
	// string match against the text (§3.5).
	touched := prep.TouchedEntries()
	var terms []llmclient.QwenMTTerm
	for _, gid := range glossaryIDs {
		entries, err := glossaryRepo.ListEntriesInScope(ctx, gid, prep.Scope())
		if err != nil {
			// B-64: translating with a partial term list is a silent fallback
			// — the chapter would be published with terms this book already
			// decided on, missing.
			slog.Error("failed to list glossary entries", "glossary_id", gid, "error", err)
			return nil, fmt.Errorf("list glossary entries %s: %w", gid, err)
		}
		for _, e := range entries {
			if _, ok := touched[e.ID]; !ok {
				continue
			}
			terms = append(terms, llmclient.QwenMTTerm{
				Source: e.TermOriginal,
				Target: e.TermTranslated,
			})
		}
	}

	// A prep pass that looked nothing up sends no terms at all — the correct
	// payload for a chapter with no established vocabulary, and worth seeing in
	// the log because it is also what a lazy prep pass looks like.
	slog.Info("qwen-mt translation",
		"terms_count", len(terms),
		"touched_entries", len(touched),
		"text_len", len(chapter.RawText),
	)

	result, err := client.Translate(ctx, &llmclient.QwenMTRequest{
		Text:       chapter.RawText,
		SourceLang: lang.Code(sourceLang),
		TargetLang: lang.Code(book.TargetLang),
		Terms:      terms,
		Domains:    QwenMTDomains,
		MaxTokens:  maxOutputTokens,
	})
	if err != nil {
		return nil, err
	}

	slog.Info("qwen-mt translation done",
		"output_len", len(result.Text),
		"finish_reason", result.FinishReason,
		"tokens", result.Usage.TotalTokens,
	)

	// §3.7/§3.16: the MT endpoint cuts the translation off at max_tokens and
	// reports it only as finish_reason — publishing the truncated half is
	// worse than failing, and the fix is the endpoint's limit, not a retry of
	// the same call.
	if result.FinishReason == "length" {
		slog.Error("qwen-mt output truncated",
			"max_tokens", maxOutputTokens,
			"output_len", len(result.Text),
		)
		return nil, fmt.Errorf("qwen-mt truncated the translation at max_tokens=%d (finish_reason=length): raise the endpoint's max_output_tokens", maxOutputTokens)
	}

	return &PublishResult{
		Text: result.Text,
	}, nil
}

// maxAnnotationRepairs is how many corrected answers the annotator is asked
// for after a rejected one (B-51/B-13): 1 + 2 = at most three calls. The MT
// translation they annotate is paid for exactly once — it is never re-fetched
// for a repair.
const maxAnnotationRepairs = 2

// annotationGate validates one annotation attempt against something the
// annotator must not have broken. It returns "" when the attempt is fine and a
// model-facing message otherwise (the repair turn hands that message back);
// the error return is for infra failures only, the way the tools do it.
type annotationGate func(plain string) (string, error)

// annotationRejectedError is a validation failure the annotator could not
// repair within its budget. It is a dead end, not a hiccup: the same prompt
// over the same MT text fails the same way.
type annotationRejectedError struct {
	Attempts int
	Msg      string
}

func (e *annotationRejectedError) Error() string {
	return fmt.Sprintf("annotation rejected after %d attempt(s): %s", e.Attempts, e.Msg)
}

// hybridAnnotationGates are the publish_chapter checks that the hybrid path has
// to make itself (§3.16). The markup-only rule is the B-61 guard the populate
// pass uses; the rest are re-checked after annotation because the annotator can
// break them (drop paragraphs, drag source text back in).
func hybridAnnotationGates(e *ToolExecutor, mtText string) []annotationGate {
	return []annotationGate{
		func(plain string) (string, error) {
			if msg := annotationChangedPlainText(mtText, plain); msg != "" {
				return "the annotation pass may only ADD glossary tags: the text itself must stay exactly as it was given — " + msg, nil
			}
			return "", nil
		},
		func(plain string) (string, error) { return e.latinResidue(plain), nil },
		func(plain string) (string, error) { return e.cjkResidue(plain), nil },
		func(plain string) (string, error) { return e.coverageShortfall(plain) },
	}
}

// mtOutputRejected reports why a Qwen-MT translation must not be published,
// before a single token is spent annotating it (§3.16). These gates describe
// the TRANSLATION, not its markup: the annotator may only add tags, so it can
// never repair any of them.
func mtOutputRejected(e *ToolExecutor, text string) (string, error) {
	plain := strings.TrimSpace(text)
	if plain == "" {
		return "the translation endpoint returned an empty translation", nil
	}
	if msg := e.latinResidue(plain); msg != "" {
		return msg, nil
	}
	if msg := e.cjkResidue(plain); msg != "" {
		return msg, nil
	}
	return e.coverageShortfall(plain)
}

// runAnnotationPass sends the translated text + glossary to the agent LLM
// to annotate glossary terms with <G1>form</G1> tags. A rejected answer is
// handed back to the model with the validator's message, up to
// maxAnnotationRepairs times (B-51/B-13), exactly like publish_chapter does on
// the agent path.
func runAnnotationPass(
	ctx context.Context,
	client llmclient.Client,
	translatedText string,
	glossaryRepo GlossaryStore,
	glossaryIDs []uuid.UUID,
	executor *ToolExecutor,
	maxOutputTokens int,
	gates ...annotationGate,
) (*PublishResult, error) {
	// Build glossary reference with aliases and numbered forms.
	var glossaryLines []string
	for _, gid := range glossaryIDs {
		// The annotation pass belongs to the same run as the prep agent, so it
		// sees the entries that run created (§3.15).
		entries, err := glossaryRepo.ListEntriesInScope(ctx, gid, executor.Scope())
		if err != nil {
			// B-65: annotating with a partial glossary silently drops the
			// links of every term in the glossary we failed to read.
			slog.Error("annotation: failed to list entries", "glossary_id", gid, "error", err)
			return nil, fmt.Errorf("annotation: list glossary entries %s: %w", gid, err)
		}
		for _, e := range entries {
			alias := executor.assignAlias(e.ID)
			line := fmt.Sprintf("[%s] %s → %s", alias, e.TermOriginal, e.TermTranslated)
			// Same rendering the agent's search_glossary shows (§3.18):
			// index + case label, so a tag index is unambiguous.
			if len(e.Singular) > 0 {
				line += fmt.Sprintf(" sg{%s}", numberedForms(e.Singular, ""))
			}
			if len(e.Plural) > 0 {
				line += fmt.Sprintf(" pl{%s}", numberedForms(e.Plural, "p"))
			}
			glossaryLines = append(glossaryLines, line)
		}
	}

	if len(glossaryLines) == 0 {
		// Nothing to tag: the translation is published as a single chunk. The
		// gates still apply — they are about the text, not about the markup.
		plain := strings.TrimSpace(translatedText)
		if msg, err := runAnnotationGates(plain, gates); err != nil {
			return nil, err
		} else if msg != "" {
			return nil, &annotationRejectedError{Attempts: 0, Msg: msg}
		}
		chunksJSON, err := json.Marshal([]domain.Chunk{{Text: plain}})
		if err != nil {
			return nil, fmt.Errorf("marshal chunks: %w", err)
		}
		return &PublishResult{Chunks: chunksJSON}, nil
	}

	prompt := RenderAnnotationPrompt(strings.Join(glossaryLines, "\n"), translatedText)

	slog.Info("annotation pass",
		"glossary_terms", len(glossaryLines),
		"text_len", len(translatedText),
	)

	// The first turn is the annotation prompt, unchanged: a successful pass
	// looks exactly like it did before the repair loop existed.
	input := []llmclient.Item{llmclient.UserItem(prompt)}
	var lastMsg string
	for attempt := 1; attempt <= maxAnnotationRepairs+1; attempt++ {
		resp, err := client.Complete(ctx, &llmclient.Request{
			Input:           input,
			MaxOutputTokens: maxOutputTokens,
		})
		if err != nil {
			return nil, fmt.Errorf("annotation LLM call: %w", err)
		}

		slog.Info("annotation pass done",
			"attempt", attempt,
			"output_len", len(resp.Text),
			"tokens", resp.Usage.TotalTokens,
		)

		chunksJSON, msg, err := validateAnnotation(ctx, executor, resp.Text, gates)
		if err != nil {
			return nil, err
		}
		if msg == "" {
			return &PublishResult{Chunks: chunksJSON}, nil
		}
		lastMsg = msg
		slog.Warn("annotation attempt rejected",
			"attempt", attempt,
			"reason", msg,
		)
		if attempt > maxAnnotationRepairs {
			break
		}
		// The model sees its own answer (the provider's items, echoed
		// verbatim as everywhere else) plus what was wrong with it.
		input = append(input, resp.OutputItems...)
		input = append(input, llmclient.UserItem(RenderAnnotationRepairPrompt(msg)))
	}

	return nil, &annotationRejectedError{Attempts: maxAnnotationRepairs + 1, Msg: lastMsg}
}

// validateAnnotation checks one annotation attempt: glossary markup first
// (tagResidue/validateChunks — the same checks publish_chapter makes), then the
// caller's gates. It returns the chunks to publish when the attempt is clean,
// or a model-facing message listing everything that is wrong with it.
func validateAnnotation(ctx context.Context, executor *ToolExecutor, output string, gates []annotationGate) (json.RawMessage, string, error) {
	annotatedText := strings.TrimSpace(output)
	if msg := executor.tagResidue(annotatedText); msg != "" {
		return nil, msg, nil
	}
	cs := executor.parseChunks(annotatedText)
	if msg, err := executor.validateChunks(ctx, cs); err != nil {
		return nil, "", err
	} else if msg != "" {
		return nil, msg, nil
	}
	if msg, err := runAnnotationGates(chunks.PlainText(cs, nil), gates); err != nil {
		return nil, "", err
	} else if msg != "" {
		return nil, msg, nil
	}
	chunksJSON, err := json.Marshal(cs)
	if err != nil {
		return nil, "", fmt.Errorf("marshal chunks: %w", err)
	}
	return chunksJSON, "", nil
}

// runAnnotationGates runs every gate and reports ALL failures — a model that
// broke two rules at once should hear about both in the same repair turn.
func runAnnotationGates(plain string, gates []annotationGate) (string, error) {
	var msgs []string
	for _, gate := range gates {
		msg, err := gate(plain)
		if err != nil {
			return "", err
		}
		if msg != "" {
			msgs = append(msgs, msg)
		}
	}
	return strings.Join(msgs, "; "), nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
