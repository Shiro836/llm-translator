package jobs

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/fetcher"
	"github.com/forsen/llm_translator/internal/queue"
	"github.com/google/uuid"
)

type ChapterCreator interface {
	Upsert(ctx context.Context, p *domain.CreateOriginalChapterParams) (*domain.OriginalChapter, error)
	GetByOrdinal(ctx context.Context, originalID uuid.UUID, ordinal int) (*domain.OriginalChapter, error)
}

type FetchChapterPayload struct {
	OriginalID uuid.UUID `json:"original_id"`
	SiteID     string    `json:"site_id"`
	BookID     string    `json:"book_id"`
	Ordinal    int       `json:"ordinal"`
	Overwrite  bool      `json:"overwrite"`
}

func FetchChapterHandler(registry *fetcher.Registry, chapters ChapterCreator, bus *events.Bus) queue.HandlerFunc {
	return func(ctx context.Context, job *domain.Job) error {
		var p FetchChapterPayload
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			return &domain.PermanentError{Err: fmt.Errorf("invalid payload: %w", err)}
		}

		if p.SiteID == "" || p.BookID == "" {
			return &domain.PermanentError{Err: fmt.Errorf("missing site_id or book_id")}
		}

		if !p.Overwrite {
			existing, _ := chapters.GetByOrdinal(ctx, p.OriginalID, p.Ordinal)
			if existing != nil {
				return nil
			}
		}

		site, err := registry.Get(p.SiteID)
		if err != nil {
			return &domain.PermanentError{Err: fmt.Errorf("unknown site %q: %w", p.SiteID, err)}
		}

		if hb, ok := queue.HeartbeatFromContext(ctx); ok {
			hb(ctx, &domain.JobProgress{
				Current: 0,
				Total:   1,
				Message: fmt.Sprintf("Fetching ch.%d...", p.Ordinal),
			})
		}

		// Resolve chapter URL from chapter list (cached after first call).
		chapterList, err := site.FetchChapterList(ctx, p.BookID)
		if err != nil {
			return &domain.TransientError{Err: fmt.Errorf("fetch chapter list: %w", err)}
		}

		var chapterURL string
		for _, ch := range chapterList {
			if ch.Ordinal == p.Ordinal {
				chapterURL = ch.URL
				break
			}
		}
		if chapterURL == "" {
			return &domain.PermanentError{Err: fmt.Errorf("chapter %d not found in chapter list", p.Ordinal)}
		}

		raw, err := site.FetchChapter(ctx, chapterURL)
		if err != nil {
			return &domain.TransientError{Err: fmt.Errorf("fetch chapter %d: %w", p.Ordinal, err)}
		}

		if raw.Content == "" {
			return &domain.TransientError{Err: fmt.Errorf("empty content for chapter %d", p.Ordinal)}
		}

		_, err = chapters.Upsert(ctx, &domain.CreateOriginalChapterParams{
			OriginalID: p.OriginalID,
			Ordinal:    p.Ordinal,
			Title:      &raw.Title,
			RawText:    raw.Content,
			SourceURL:  &chapterURL,
		})
		if err != nil {
			return fmt.Errorf("save chapter %d: %w", p.Ordinal, err)
		}

		bus.Publish(events.TopicOriginals, events.Event{
			Type:  events.ChapterFetched,
			Scope: map[string]string{"original_id": p.OriginalID.String()},
			Data: map[string]any{
				"ordinal": p.Ordinal,
				"title":   raw.Title,
			},
		})

		return nil
	}
}
