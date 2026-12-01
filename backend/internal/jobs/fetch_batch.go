package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/queue"
	"github.com/forsen/llm_translator/internal/transfetcher"
	"github.com/google/uuid"
)

// FetchBatchDeps is what one bulk download needs: the site registry and the
// operator's cookies. It stores nothing in the database — its whole output is
// page-cache entries.
type FetchBatchDeps struct {
	Sites   *transfetcher.Registry
	Cookies SiteCookies
}

// FetchBatchPayload is one bulk download (§3.17): the chapters of one group,
// addressed by the site's own ids, plus the chapter URLs the per-chapter
// import jobs will look them up by. The two slices are parallel.
type FetchBatchPayload struct {
	TranslatedBookID uuid.UUID `json:"translated_book_id"`
	SiteID           string    `json:"site_id"`
	BookURL          string    `json:"book_url"`
	ChapterIDs       []string  `json:"chapter_ids"`
	ChapterURLs      []string  `json:"chapter_urls"`
}

// FetchBatchHandler downloads up to BatchSize chapters from a translation site
// in ONE request and writes each of them into the page cache under its chapter
// URL (§3.17). Nothing else: the `import_chapter` jobs chained behind it then
// find their page in the cache and run their alignment, cut check and storage
// exactly as they do for a per-page import — with zero requests to the site.
//
// A 211-chapter import is 3 requests this way instead of 211, each of which
// (B-55) had to be spaced 3 s apart and could come back as the "reading too
// fast" captcha stub.
func FetchBatchHandler(d FetchBatchDeps) queue.HandlerFunc {
	return func(ctx context.Context, job *domain.Job) error {
		var p FetchBatchPayload
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			return &domain.PermanentError{Err: fmt.Errorf("invalid payload: %w", err)}
		}
		switch {
		case p.SiteID == "":
			return &domain.PermanentError{Err: fmt.Errorf("missing site_id")}
		case p.BookURL == "":
			return &domain.PermanentError{Err: fmt.Errorf("missing book_url")}
		case len(p.ChapterIDs) == 0:
			return &domain.PermanentError{Err: fmt.Errorf("no chapter ids to download")}
		case len(p.ChapterIDs) != len(p.ChapterURLs):
			return &domain.PermanentError{Err: fmt.Errorf(
				"the payload carries %d chapter ids but %d chapter urls", len(p.ChapterIDs), len(p.ChapterURLs))}
		}

		site, err := d.Sites.Get(p.SiteID)
		if err != nil {
			return &domain.PermanentError{Err: fmt.Errorf("unknown translation site %q: %w", p.SiteID, err)}
		}

		// Both capabilities are required, and neither is emulated: a site
		// without the bulk download is imported page by page (the import never
		// builds this job for it), and without the page cache in front of the
		// site the downloaded chapters would have nowhere to go.
		downloader, ok := site.(transfetcher.BatchDownloader)
		if !ok {
			return &domain.PermanentError{Err: fmt.Errorf("%s has no bulk download — import it chapter by chapter", site.Name())}
		}
		cache, ok := site.(transfetcher.ChapterCacheWriter)
		if !ok {
			return &domain.PermanentError{Err: fmt.Errorf(
				"%s is not wired to the page cache, so a bulk download would be thrown away", site.Name())}
		}

		cookie := d.Cookies[p.SiteID]
		if cookie == "" {
			return &domain.PermanentError{Err: fmt.Errorf(
				"no cookie configured for %s: set sites.cookies.%s in cfg.yaml to the Cookie header of a logged-in session and restart the server",
				site.Name(), p.SiteID)}
		}

		if hb, ok := queue.HeartbeatFromContext(ctx); ok {
			hb(ctx, &domain.JobProgress{
				Current: 0, Total: len(p.ChapterIDs),
				Message: fmt.Sprintf("Downloading %d chapters in one request...", len(p.ChapterIDs)),
			})
		}

		// The cookie goes to the site and nowhere else — never into a log line.
		creds := transfetcher.Credentials{Cookie: cookie}
		chapters, err := downloader.FetchChapterBatch(ctx, p.BookURL, p.ChapterIDs, creds)
		if err != nil {
			slog.Error("fetch_batch: download", "error", err,
				"site_id", p.SiteID, "book_id", p.TranslatedBookID, "chapters", len(p.ChapterIDs))
			switch {
			case errors.Is(err, transfetcher.ErrCaptchaRequired):
				return &domain.PermanentError{Err: fmt.Errorf(
					"%s wants a captcha before it hands out bulk downloads: open the book page on %s, pass the captcha in the «Скачать» tab, then retry this job (or untick “batch download” to import chapter by chapter)",
					site.Name(), site.Name())}
			case errors.Is(err, transfetcher.ErrSubscriptionRequired):
				return &domain.PermanentError{Err: fmt.Errorf(
					"%s offers no bulk download to the configured session (the subscription is over, or the cookies are stale): renew it, refresh sites.cookies.%s, or untick “batch download” to import chapter by chapter",
					site.Name(), p.SiteID)}
			case errors.Is(err, transfetcher.ErrChallenge):
				return &domain.PermanentError{Err: fmt.Errorf("bulk download from %s: %w", site.Name(), err)}
			case errors.Is(err, transfetcher.ErrRateLimited):
				return &domain.TransientError{Err: fmt.Errorf(
					"%s answered the bulk download with its \"reading too fast\" captcha stub — the import will retry with a longer pause", site.Name())}
			default:
				return &domain.TransientError{Err: fmt.Errorf("bulk download of %d chapters from %s: %w", len(p.ChapterIDs), site.Name(), err)}
			}
		}
		if len(chapters) != len(p.ChapterIDs) {
			return &domain.PermanentError{Err: fmt.Errorf(
				"%s returned %d chapters for %d requested ids", site.Name(), len(chapters), len(p.ChapterIDs))}
		}

		for i := range chapters {
			ch := chapters[i]
			if ch.Text == "" {
				return &domain.PermanentError{Err: fmt.Errorf(
					"chapter %s (%s) came back empty in the bulk download", p.ChapterIDs[i], p.ChapterURLs[i])}
			}
			if err := cache.StoreChapter(ctx, p.ChapterURLs[i], creds, &ch); err != nil {
				slog.Error("fetch_batch: cache write", "error", err,
					"site_id", p.SiteID, "url", p.ChapterURLs[i], "book_id", p.TranslatedBookID)
				return &domain.TransientError{Err: fmt.Errorf("cache the downloaded chapter %s: %w", p.ChapterURLs[i], err)}
			}
			if hb, ok := queue.HeartbeatFromContext(ctx); ok {
				hb(ctx, &domain.JobProgress{
					Current: i + 1, Total: len(chapters),
					Message: fmt.Sprintf("Cached %d/%d downloaded chapters", i+1, len(chapters)),
				})
			}
		}

		slog.Info("fetch_batch done",
			"site_id", p.SiteID,
			"book_id", p.TranslatedBookID,
			"chapters", len(chapters),
			"first_url", p.ChapterURLs[0],
			"last_url", p.ChapterURLs[len(p.ChapterURLs)-1],
		)
		return nil
	}
}
