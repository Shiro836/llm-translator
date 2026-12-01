package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/forsen/llm_translator/internal/aligner"
	"github.com/forsen/llm_translator/internal/chunks"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/forsen/llm_translator/internal/quality"
	"github.com/forsen/llm_translator/internal/queue"
	"github.com/google/uuid"
)

// TranslatedChapterQualityStore is the slice of the translated-chapter repo
// this job needs: read the translation it must judge, write the verdict.
type TranslatedChapterQualityStore interface {
	GetByBookAndChapter(ctx context.Context, bookID, chapterID uuid.UUID) (*domain.TranslatedChapter, error)
	SetQualityFlags(ctx context.Context, id uuid.UUID, flags []domain.QualityFlag) error
}

// OriginalReader supplies the book's original — the source LANGUAGE lives
// there, and the coverage check is language-aware (§3.14/B-47).
type OriginalReader interface {
	GetByID(ctx context.Context, id uuid.UUID) (*domain.Original, error)
}

// CheckQualityDeps bundles what the post-translation check needs.
type CheckQualityDeps struct {
	Translations TranslatedChapterQualityStore
	Originals    OriginalChapterReader
	Books        TranslatedBookReader
	Sources      OriginalReader
	Endpoints    EndpointReader
	NewLLM       func(ep *domain.LLMEndpoint) (llmclient.Client, error)
	Bus          EventPublisher
}

// CheckQualityPayload identifies the chapter to check. It carries the ordinal
// so the event and the log lines read like every other chapter job's.
type CheckQualityPayload struct {
	TranslatedBookID uuid.UUID `json:"translated_book_id"`
	ChapterID        uuid.UUID `json:"chapter_id"` // ORIGINAL chapter id
	Ordinal          int       `json:"ordinal"`
}

// CheckQualityHandler is the post-translation quality check (§3.14): it runs
// AFTER a chapter has landed, off the critical path, and records what it found
// on the row instead of refusing anything. Two checks, both narrow:
//
//   - `summarised` — internal/quality, the SAME code as the publish gate, so
//     the two layers can never disagree;
//   - `unfinished` — aligner.CheckCut, one small call comparing the end of the
//     translation with the end of the original.
//
// It is deliberately NOT an "is it good" judge. It is also read-only with
// respect to the chapter text, which is why it is not a chapter-scoped job
// type (see storage.chapterScopedJobTypes): it never blocks a translate.
func CheckQualityHandler(d CheckQualityDeps) queue.HandlerFunc {
	return func(ctx context.Context, job *domain.Job) error {
		var p CheckQualityPayload
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			return &domain.PermanentError{Err: fmt.Errorf("invalid payload: %w", err)}
		}
		switch {
		case p.TranslatedBookID == uuid.Nil:
			return &domain.PermanentError{Err: fmt.Errorf("missing translated_book_id")}
		case p.ChapterID == uuid.Nil:
			return &domain.PermanentError{Err: fmt.Errorf("missing chapter_id")}
		case p.Ordinal < 1:
			return &domain.PermanentError{Err: fmt.Errorf("ordinal must be >= 1, got %d", p.Ordinal)}
		}
		if d.Translations == nil || d.Originals == nil || d.Books == nil || d.Sources == nil || d.Endpoints == nil || d.NewLLM == nil || d.Bus == nil {
			return &domain.PermanentError{Err: fmt.Errorf("the quality check is not configured on this server")}
		}

		tc, err := d.Translations.GetByBookAndChapter(ctx, p.TranslatedBookID, p.ChapterID)
		if err != nil {
			slog.Error("check_quality: read translated chapter", "error", err,
				"book_id", p.TranslatedBookID, "ordinal", p.Ordinal)
			return &domain.TransientError{Err: fmt.Errorf("read translated chapter: %w", err)}
		}
		if tc == nil {
			return &domain.PermanentError{Err: fmt.Errorf(
				"ch.%d of book %s has no translation to check", p.Ordinal, p.TranslatedBookID)}
		}

		orig, err := d.Originals.GetByID(ctx, p.ChapterID)
		if err != nil {
			slog.Error("check_quality: read original chapter", "error", err, "chapter_id", p.ChapterID)
			return &domain.TransientError{Err: fmt.Errorf("read original chapter: %w", err)}
		}
		if orig == nil {
			return &domain.PermanentError{Err: fmt.Errorf("original chapter %s is gone", p.ChapterID)}
		}

		book, err := d.Books.GetByID(ctx, p.TranslatedBookID)
		if err != nil {
			slog.Error("check_quality: read book", "error", err, "book_id", p.TranslatedBookID)
			return &domain.TransientError{Err: fmt.Errorf("read book: %w", err)}
		}
		if book == nil {
			return &domain.PermanentError{Err: fmt.Errorf("book %s is gone", p.TranslatedBookID)}
		}
		// No fallback: the cut check is an LLM call and the endpoint is
		// configuration (§3.7).
		if book.AgentEndpointID == nil {
			return &domain.PermanentError{Err: fmt.Errorf(
				"the quality check needs the book's agent endpoint; configure one for %s", p.TranslatedBookID)}
		}

		source, err := d.Sources.GetByID(ctx, book.OriginalID)
		if err != nil {
			slog.Error("check_quality: read original", "error", err, "original_id", book.OriginalID)
			return &domain.TransientError{Err: fmt.Errorf("read original: %w", err)}
		}
		if source == nil {
			return &domain.PermanentError{Err: fmt.Errorf("original %s is gone", book.OriginalID)}
		}

		ep, err := d.Endpoints.GetByID(ctx, *book.AgentEndpointID)
		if err != nil {
			slog.Error("check_quality: read endpoint", "error", err, "endpoint_id", *book.AgentEndpointID)
			return &domain.TransientError{Err: fmt.Errorf("read agent endpoint: %w", err)}
		}
		if ep == nil {
			return &domain.PermanentError{Err: fmt.Errorf("the book's agent endpoint no longer exists")}
		}
		if ep.MaxOutputTokens <= 0 {
			return &domain.PermanentError{Err: fmt.Errorf(
				"agent endpoint %s (%s) has no max_output_tokens configured", ep.ID, ep.Name)}
		}

		cs, err := chunks.Parse(tc.TranslatedChunks)
		if err != nil {
			slog.Error("check_quality: parse translated chunks", "error", err, "translated_chapter_id", tc.ID)
			return &domain.PermanentError{Err: fmt.Errorf("parse translated chunks of ch.%d: %w", p.Ordinal, err)}
		}
		plain := chunks.PlainText(cs, nil)
		// No text, nothing to compare: retrying would fail the same way for
		// ever, so this is a permanent failure with a clear reason.
		if strings.TrimSpace(plain) == "" {
			return &domain.PermanentError{Err: fmt.Errorf(
				"the stored translation of ch.%d has no text to check", p.Ordinal)}
		}

		// The import-time `cut` verdict is evidence about the SOURCE fetch
		// (§3.9), which this check cannot re-derive — so it is carried over
		// while everything this run measures is replaced wholesale.
		var flags []domain.QualityFlag
		for _, f := range tc.QualityFlags {
			if f.Flag == domain.QualityFlagCut {
				flags = append(flags, f)
			}
		}

		rep, shortfall := quality.Coverage(source.SourceLang, orig.RawText, plain)
		slog.Info("check_quality coverage",
			"book_id", p.TranslatedBookID,
			"ordinal", p.Ordinal,
			"source_lang", rep.SourceLang,
			"original_paragraphs", rep.OriginalParagraphs,
			"published_paragraphs", rep.PublishedParagraphs,
			"source_cjk_chars", rep.SourceCJKChars,
			"published_runes", rep.PublishedRunes,
			"runes_per_cjk_char", rep.RunesPerCJKChar,
			"floor_applicable", rep.FloorApplicable,
		)
		if shortfall != "" {
			flags = append(flags, domain.QualityFlag{Flag: domain.QualityFlagSummarised, Detail: shortfall})
		}

		llm, err := d.NewLLM(ep)
		if err != nil {
			slog.Error("check_quality: build LLM client", "error", err, "endpoint", ep.Name)
			return &domain.PermanentError{Err: err}
		}
		// §3.7/B-46: the output limit comes from the endpoint row.
		cut, note, err := aligner.CheckCut(ctx, llm, ep.MaxOutputTokens, aligner.Closing(plain), aligner.Closing(orig.RawText))
		if err != nil {
			slog.Error("check_quality: cut check", "error", err,
				"book_id", p.TranslatedBookID, "ordinal", p.Ordinal)
			return &domain.TransientError{Err: fmt.Errorf("cut check for ch.%d: %w", p.Ordinal, err)}
		}
		if cut {
			flags = append(flags, domain.QualityFlag{
				Flag:   domain.QualityFlagUnfinished,
				Detail: noteOr(note, "the translation ends before the original does"),
			})
		}

		if err := d.Translations.SetQualityFlags(ctx, tc.ID, flags); err != nil {
			slog.Error("check_quality: store flags", "error", err, "translated_chapter_id", tc.ID)
			return &domain.TransientError{Err: fmt.Errorf("store quality flags for ch.%d: %w", p.Ordinal, err)}
		}

		slog.Info("check_quality done",
			"book_id", p.TranslatedBookID,
			"ordinal", p.Ordinal,
			"flags", len(flags),
		)

		if err := d.Bus.Publish(events.TopicJobs, events.Event{
			Type: "quality.checked",
			Scope: map[string]string{
				"translated_book_id": p.TranslatedBookID.String(),
				"chapter_id":         p.ChapterID.String(),
			},
			Data: map[string]any{
				"ordinal": p.Ordinal,
				"flags":   flags,
			},
		}); err != nil {
			slog.Error("check_quality: publish event", "error", err,
				"book_id", p.TranslatedBookID, "ordinal", p.Ordinal)
		}

		return nil
	}
}
