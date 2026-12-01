package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/forsen/llm_translator/internal/aligner"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/forsen/llm_translator/internal/queue"
	"github.com/forsen/llm_translator/internal/transfetcher"
	"github.com/google/uuid"
)

// alignWindow is how far around the expected ordinal the snippet aligner may
// look (§3.9: ±3).
const alignWindow = 3

// ChapterImporter stores an already-translated chapter (§3.6's service path, so
// validation and the transaction are shared with the file import).
type ChapterImporter interface {
	ImportChapters(ctx context.Context, params []*domain.CreateTranslatedChapterParams) ([]*domain.TranslatedChapter, error)
}

// SiteCookies is the operator's Cookie header per translation site, keyed by
// the transfetcher site ID. It comes from cfg.yaml's sites.cookies: this is a
// single-operator app, so the cookie belongs to the operator's own logged-in
// session, not to a user account. The values are secrets — they go to their
// site and nowhere else, never into a log line.
type SiteCookies map[string]string

// OriginalChapterReader supplies the original text a check compares with.
type OriginalChapterReader interface {
	GetByID(ctx context.Context, id uuid.UUID) (*domain.OriginalChapter, error)
}

// ImportOriginalChapterReader is what a site import needs: the candidate
// window the in-job alignment chooses from, by ordinal (B-53). The import
// reads no original chapter for anything else — B-57 removed its cut check.
type ImportOriginalChapterReader interface {
	GetByOrdinal(ctx context.Context, originalID uuid.UUID, ordinal int) (*domain.OriginalChapter, error)
}

// TranslatedBookReader supplies the book's agent endpoint for the alignment.
type TranslatedBookReader interface {
	GetByID(ctx context.Context, id uuid.UUID) (*domain.TranslatedBook, error)
}

// EndpointReader resolves that endpoint.
type EndpointReader interface {
	GetByID(ctx context.Context, id uuid.UUID) (*domain.LLMEndpoint, error)
}

// QualityFlagWriter records a verdict on a stored translated chapter (§3.14).
type QualityFlagWriter interface {
	SetQualityFlags(ctx context.Context, id uuid.UUID, flags []domain.QualityFlag) error
}

// ChapterDependentRetargeter re-points the jobs that hang off this one at the
// chapter it actually stored (B-56). The import may align a chapter to a
// different ordinal than the batch was built with, and its `check_quality`
// sibling was addressed with the ordinal guessed at enqueue time.
type ChapterDependentRetargeter interface {
	RetargetChapterDependents(ctx context.Context, jobID uuid.UUID, jobType string, chapterID uuid.UUID, ordinal int) (int, error)
}

// EventPublisher is the slice of the event bus this job needs.
type EventPublisher interface {
	Publish(topic string, evt events.Event) error
}

// ImportChapterDeps bundles what one site-import job needs. The LLM parts are
// only used when the payload asks for the alignment — an import without it
// makes no LLM call at all (B-57).
type ImportChapterDeps struct {
	Sites      *transfetcher.Registry
	Cookies    SiteCookies
	Chapters   ChapterImporter
	Quality    QualityFlagWriter
	Originals  ImportOriginalChapterReader
	Books      TranslatedBookReader
	Endpoints  EndpointReader
	NewLLM     func(ep *domain.LLMEndpoint) (llmclient.Client, error)
	Dependents ChapterDependentRetargeter
	Bus        EventPublisher
}

// qualityCheckJobType is the sibling job the import re-points after storing
// (§3.14 chains one behind every chapter job).
const qualityCheckJobType = "check_quality"

// ImportChapterPayload is one chapter of a site import (§3.9).
type ImportChapterPayload struct {
	TranslatedBookID uuid.UUID `json:"translated_book_id"`
	ChapterID        uuid.UUID `json:"chapter_id"` // original chapter this maps to
	Ordinal          int       `json:"ordinal"`
	URL              string    `json:"url"`
	SiteID           string    `json:"site_id"`
	// Align asks for the ±3 snippet alignment (§3.9 layer 2) of THIS chapter,
	// against the original chapters around Ordinal. B-53 moved it here from the
	// preview: the preview no longer fetches a page per chapter, so the only
	// place that has the translated text in hand is this job.
	Align bool `json:"align,omitempty"`
	// SiteNumber is the chapter number the translation site itself states.
	// Required with Align (it identifies the chapter in the aligner's answer),
	// and reported in error messages.
	SiteNumber int `json:"site_number,omitempty"`
}

// ImportChapterHandler fetches one already-translated chapter from a
// translation site and stores it as an imported translated chapter.
//
// It never falls back to an anonymous fetch: without a cookie configured for
// the site the job fails permanently. B-57: it refuses a page only on hard
// evidence — no text, the site's login stub (AuthWallHint), or, with the
// alignment on, no place for the chapter. A "the translation ends early"
// verdict is evidence, not a veto: it is stored as the §3.14 `cut` flag and
// the ending comparison that can fail a chapter lives in `check_quality`.
func ImportChapterHandler(d ImportChapterDeps) queue.HandlerFunc {
	return func(ctx context.Context, job *domain.Job) error {
		var p ImportChapterPayload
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
		case p.URL == "":
			return &domain.PermanentError{Err: fmt.Errorf("missing url")}
		case p.SiteID == "":
			return &domain.PermanentError{Err: fmt.Errorf("missing site_id")}
		case p.Align && p.SiteNumber < 1:
			return &domain.PermanentError{Err: fmt.Errorf("alignment needs the site's own chapter number (site_number), got %d", p.SiteNumber)}
		}

		site, err := d.Sites.Get(p.SiteID)
		if err != nil {
			return &domain.PermanentError{Err: fmt.Errorf("unknown translation site %q: %w", p.SiteID, err)}
		}

		cookie := d.Cookies[p.SiteID]
		if cookie == "" {
			return &domain.PermanentError{Err: fmt.Errorf(
				"no cookie configured for %s: set sites.cookies.%s in cfg.yaml to the Cookie header of a logged-in session and restart the server",
				site.Name(), p.SiteID)}
		}

		if hb, ok := queue.HeartbeatFromContext(ctx); ok {
			hb(ctx, &domain.JobProgress{Current: 0, Total: 1, Message: fmt.Sprintf("Importing ch.%d...", p.Ordinal)})
		}

		// The cookie goes to the site and nowhere else — never into a log line.
		chapter, err := site.FetchChapter(ctx, p.URL, transfetcher.Credentials{Cookie: cookie})
		if err != nil {
			slog.Error("import_chapter: fetch", "error", err, "site_id", p.SiteID, "ordinal", p.Ordinal, "url", p.URL)
			if errors.Is(err, transfetcher.ErrChallenge) {
				return &domain.PermanentError{Err: fmt.Errorf("fetch ch.%d: %w", p.Ordinal, err)}
			}
			// B-55: the site answered with its "you are reading too fast"
			// captcha stub. Waiting helps, so let the queue retry — and never
			// store the stub.
			if errors.Is(err, transfetcher.ErrRateLimited) {
				return &domain.TransientError{Err: fmt.Errorf(
					"fetch ch.%d: %s answered with its \"reading too fast\" captcha stub — the import will retry with a longer pause",
					p.Ordinal, site.Name())}
			}
			return &domain.TransientError{Err: fmt.Errorf("fetch ch.%d: %w", p.Ordinal, err)}
		}
		if chapter.Text == "" {
			return &domain.PermanentError{Err: fmt.Errorf("ch.%d has no text at %s", p.Ordinal, p.URL)}
		}
		// The hint is only ever a positive signal: when the page says "log in",
		// the session was definitely not accepted.
		if chapter.AuthWallHint {
			return &domain.PermanentError{Err: fmt.Errorf(
				"ch.%d came back with a login prompt from %s — the cookies were not accepted (expired?); refresh them and re-run the import", p.Ordinal, site.Name())}
		}

		// B-53: the alignment runs here, on the page this job just fetched.
		// It may move the chapter to a different ordinal (and to a different
		// original chapter), and it is where the cut evidence comes from.
		ordinal, chapterID := p.Ordinal, p.ChapterID
		cut, cutNote := false, ""
		if p.Align {
			res, err := alignChapter(ctx, d, p, chapter)
			if err != nil {
				return err
			}
			ordinal, chapterID = res.ordinal, res.chapterID
			cut, cutNote = res.cut, res.note
			if ordinal != p.Ordinal {
				slog.Info("import_chapter: aligner moved the chapter",
					"book_id", p.TranslatedBookID, "site_number", p.SiteNumber,
					"expected_ordinal", p.Ordinal, "aligned_ordinal", ordinal)
			}
		}

		// B-57: the aligner's cut verdict is evidence about the fetch, never a
		// veto — it rides along on the stored row as the §3.14 `cut` flag.
		cutDetail := ""
		if cut {
			cutDetail = noteOr(cutNote, "the translation ends before the original does")
		}

		chunksJSON, err := json.Marshal([]domain.Chunk{{Text: chapter.Text}})
		if err != nil {
			return fmt.Errorf("marshal chunks for ch.%d: %w", p.Ordinal, err)
		}

		importFlow := domain.ChapterFlowImport
		params := &domain.CreateTranslatedChapterParams{
			TranslatedBookID: p.TranslatedBookID,
			ChapterID:        chapterID,
			Ordinal:          ordinal,
			TranslatedChunks: chunksJSON,
			Source:           domain.ChapterSourceImport,
			// §3.21: fetched from a translation site — a human wrote it, so
			// there is no endpoint and no model, only the flow.
			TranslatedByFlow: &importFlow,
		}
		if chapter.Title != "" {
			title := chapter.Title
			params.TranslatedTitle = &title
		}

		saved, err := d.Chapters.ImportChapters(ctx, []*domain.CreateTranslatedChapterParams{params})
		if err != nil {
			slog.Error("import_chapter: store", "error", err, "book_id", p.TranslatedBookID, "ordinal", ordinal)
			if errors.Is(err, domain.ErrValidation) {
				return &domain.PermanentError{Err: fmt.Errorf("store ch.%d: %w", ordinal, err)}
			}
			return fmt.Errorf("store ch.%d: %w", ordinal, err)
		}

		// §3.14: a chapter imported with a cut verdict carries that verdict on
		// the row — otherwise nothing downstream can tell it apart from a
		// complete import.
		if cutDetail != "" {
			if len(saved) != 1 {
				return fmt.Errorf("store ch.%d returned %d rows, want 1", ordinal, len(saved))
			}
			if d.Quality == nil {
				return &domain.PermanentError{Err: fmt.Errorf("the quality flag writer is not configured on this server")}
			}
			if err := d.Quality.SetQualityFlags(ctx, saved[0].ID, []domain.QualityFlag{
				{Flag: domain.QualityFlagCut, Detail: cutDetail},
			}); err != nil {
				slog.Error("import_chapter: store cut flag", "error", err,
					"translated_chapter_id", saved[0].ID, "ordinal", ordinal)
				return &domain.TransientError{Err: fmt.Errorf("store cut flag for ch.%d: %w", ordinal, err)}
			}
			slog.Info("import_chapter: stored with the cut flag",
				"book_id", p.TranslatedBookID, "ordinal", ordinal,
				"translated_chapter_id", saved[0].ID, "detail", cutDetail)
		}

		// B-56: tell the jobs waiting on this one where the chapter actually
		// landed. Done for every import, not only for a shift, so nothing has
		// to guess — the sibling otherwise checks the ordinal the preview
		// guessed and fails with "has no translation to check".
		if d.Dependents == nil {
			return &domain.PermanentError{Err: fmt.Errorf("the import is not wired to update its quality-check sibling")}
		}
		retargeted, err := d.Dependents.RetargetChapterDependents(ctx, job.ID, qualityCheckJobType, chapterID, ordinal)
		if err != nil {
			slog.Error("import_chapter: retarget quality check", "error", err,
				"job_id", job.ID, "book_id", p.TranslatedBookID, "ordinal", ordinal)
			return &domain.TransientError{Err: fmt.Errorf("point the quality check of ch.%d at the stored chapter: %w", ordinal, err)}
		}

		slog.Info("import_chapter done",
			"site_id", p.SiteID,
			"book_id", p.TranslatedBookID,
			"ordinal", ordinal,
			"chars", len(chapter.Text),
			"cut", cutDetail != "",
			"aligned", p.Align,
			"retargeted_checks", retargeted,
		)

		// B-26: an import used to publish nothing, so other open pages learned
		// about it only through their 30s poll. Both import paths (this job and
		// the file import in server/import.go) publish the same event type.
		if err := d.Bus.Publish(events.TopicJobs, events.Event{
			Type: "import.done",
			Scope: map[string]string{
				"translated_book_id": p.TranslatedBookID.String(),
				"chapter_id":         chapterID.String(),
			},
			Data: map[string]any{
				"ordinal": ordinal,
				"source":  domain.ChapterSourceImport,
			},
		}); err != nil {
			slog.Error("import_chapter: publish event", "error", err, "book_id", p.TranslatedBookID, "ordinal", ordinal)
		}

		return nil
	}
}

// alignResult is where the in-job alignment placed the chapter.
type alignResult struct {
	ordinal   int
	chapterID uuid.UUID
	cut       bool
	note      string
}

// alignChapter runs §3.9 layer 2 for this one chapter: the fetched translation
// against the original chapters within ±alignWindow of the expected ordinal.
//
// B-53 moved this out of the import preview: the preview would have needed one
// page fetch per chapter, which is what capped an import at 50 chapters. Here
// the page is already in hand. A chapter the aligner cannot place is NOT
// imported at the guessed ordinal — the job fails permanently and says so.
func alignChapter(ctx context.Context, d ImportChapterDeps, p ImportChapterPayload, chapter *transfetcher.Chapter) (alignResult, error) {
	llm, maxOutputTokens, err := chapterLLM(ctx, d, p, "the alignment")
	if err != nil {
		return alignResult{}, err
	}

	book, err := d.Books.GetByID(ctx, p.TranslatedBookID)
	if err != nil {
		slog.Error("import_chapter: read book", "error", err, "book_id", p.TranslatedBookID)
		return alignResult{}, &domain.TransientError{Err: fmt.Errorf("read book: %w", err)}
	}
	if book == nil {
		return alignResult{}, &domain.PermanentError{Err: fmt.Errorf("book %s is gone", p.TranslatedBookID)}
	}

	candidates := make([]aligner.Candidate, 0, 2*alignWindow+1)
	originals := make(map[int]*domain.OriginalChapter, 2*alignWindow+1)
	for ord := p.Ordinal - alignWindow; ord <= p.Ordinal+alignWindow; ord++ {
		if ord < 1 {
			continue
		}
		orig, err := d.Originals.GetByOrdinal(ctx, book.OriginalID, ord)
		if err != nil {
			slog.Error("import_chapter: read original chapter by ordinal", "error", err,
				"original_id", book.OriginalID, "ordinal", ord)
			return alignResult{}, &domain.TransientError{Err: fmt.Errorf("read original chapter %d: %w", ord, err)}
		}
		if orig == nil {
			continue
		}
		originals[ord] = orig
		c := aligner.Candidate{
			Ordinal: ord,
			Opening: aligner.Opening(orig.RawText),
			Closing: aligner.Closing(orig.RawText),
		}
		if orig.Title != nil {
			c.Title = *orig.Title
		}
		candidates = append(candidates, c)
	}
	if len(candidates) == 0 {
		return alignResult{}, &domain.PermanentError{Err: fmt.Errorf(
			"cannot align ch.%d: the book has no original chapter within ±%d of ordinal %d",
			p.SiteNumber, alignWindow, p.Ordinal)}
	}

	item := aligner.Item{
		Number:     p.SiteNumber,
		Title:      chapter.Title,
		Opening:    aligner.Opening(chapter.Text),
		Closing:    aligner.Closing(chapter.Text),
		Candidates: candidates,
	}
	// §3.7/B-46: the output limit comes from the endpoint row, never a constant.
	res, err := aligner.Align(ctx, llm, aligner.AlignRequest{Pairs: []aligner.Item{item}, MaxOutputTokens: maxOutputTokens})
	if err != nil {
		slog.Error("import_chapter: align", "error", err, "book_id", p.TranslatedBookID, "ordinal", p.Ordinal)
		return alignResult{}, &domain.TransientError{Err: fmt.Errorf("align ch.%d: %w", p.SiteNumber, err)}
	}

	match, ok := res.Matches[p.SiteNumber]
	if !ok || !match.Matched() {
		return alignResult{}, &domain.PermanentError{Err: fmt.Errorf(
			"could not align ch.%d with any original chapter around ordinal %d (%s) — fix the offset, or untick “Align with the original” to import by chapter number",
			p.SiteNumber, p.Ordinal, noteOr(match.Note, "the aligner found no match"))}
	}

	orig, ok := originals[match.CN]
	if !ok {
		return alignResult{}, &domain.PermanentError{Err: fmt.Errorf(
			"the aligner placed ch.%d at ordinal %d, which has no original chapter", p.SiteNumber, match.CN)}
	}

	return alignResult{ordinal: match.CN, chapterID: orig.ID, cut: match.Cut, note: match.Note}, nil
}

// chapterLLM resolves the book's agent endpoint and builds its client for the
// alignment, which may not fall back to a default endpoint.
func chapterLLM(ctx context.Context, d ImportChapterDeps, p ImportChapterPayload, what string) (llmclient.Client, int, error) {
	if d.Originals == nil || d.Books == nil || d.Endpoints == nil || d.NewLLM == nil {
		return nil, 0, &domain.PermanentError{Err: fmt.Errorf("%s is not configured on this server", what)}
	}

	book, err := d.Books.GetByID(ctx, p.TranslatedBookID)
	if err != nil {
		slog.Error("import_chapter: read book", "error", err, "book_id", p.TranslatedBookID)
		return nil, 0, &domain.TransientError{Err: fmt.Errorf("read book: %w", err)}
	}
	if book == nil {
		return nil, 0, &domain.PermanentError{Err: fmt.Errorf("book %s is gone", p.TranslatedBookID)}
	}
	if book.AgentEndpointID == nil {
		return nil, 0, &domain.PermanentError{Err: fmt.Errorf(
			"%s needs the book's agent endpoint; configure one or untick it in the import dialog", what)}
	}

	ep, err := d.Endpoints.GetByID(ctx, *book.AgentEndpointID)
	if err != nil {
		slog.Error("import_chapter: read endpoint", "error", err, "endpoint_id", *book.AgentEndpointID)
		return nil, 0, &domain.TransientError{Err: fmt.Errorf("read agent endpoint: %w", err)}
	}
	if ep == nil {
		return nil, 0, &domain.PermanentError{Err: fmt.Errorf("the book's agent endpoint no longer exists")}
	}

	llm, err := d.NewLLM(ep)
	if err != nil {
		slog.Error("import_chapter: build LLM client", "endpoint", ep.Name, "error", err)
		return nil, 0, &domain.PermanentError{Err: err}
	}
	return llm, ep.MaxOutputTokens, nil
}

func noteOr(note, fallback string) string {
	if note != "" {
		return note
	}
	return fallback
}
