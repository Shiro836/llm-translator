package jobs

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/queue"
	"github.com/forsen/llm_translator/pkg/s3client"
	"github.com/google/uuid"
)

type CoverUpdater interface {
	UpdateCoverURL(ctx context.Context, id uuid.UUID, coverURL string) error
}

type DownloadCoverPayload struct {
	OriginalID uuid.UUID `json:"original_id"`
	CoverURL   string    `json:"cover_url"`
	SiteID     string    `json:"site_id"`
	BookID     string    `json:"book_id"`
}

func DownloadCoverHandler(s3 *s3client.Client, originals CoverUpdater, bus *events.Bus) queue.HandlerFunc {
	return func(ctx context.Context, job *domain.Job) error {
		var p DownloadCoverPayload
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			return &domain.PermanentError{Err: fmt.Errorf("invalid payload: %w", err)}
		}

		if p.CoverURL == "" {
			return nil
		}

		key := fmt.Sprintf("%s/%s", p.SiteID, p.BookID)
		local, err := s3.DownloadToS3(ctx, p.CoverURL, s3client.CoverBucket, key)
		if err != nil {
			return &domain.TransientError{Err: fmt.Errorf("download cover: %w", err)}
		}

		if err := originals.UpdateCoverURL(ctx, p.OriginalID, local); err != nil {
			return fmt.Errorf("update cover url: %w", err)
		}

		bus.Publish(events.TopicOriginals, events.Event{
			Type:  events.CoverDownloaded,
			Scope: map[string]string{"original_id": p.OriginalID.String()},
			Data: map[string]any{
				"cover_url": local,
			},
		})

		return nil
	}
}
