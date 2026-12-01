//go:build integration

package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/pagecache"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/testdb"
	"github.com/forsen/llm_translator/internal/transfetcher"
	"github.com/google/uuid"
)

// tripwireSite is the real shape of §3.17's site: it bulk-downloads, and every
// per-chapter fetch is a test failure — after the batch job the import must be
// served by the page cache and touch the site no more.
type tripwireSite struct {
	t          *testing.T
	bundle     []transfetcher.Chapter
	batchCalls int
	pageFetch  int
}

func (s *tripwireSite) ID() string            { return "ifreedom" }
func (s *tripwireSite) Name() string          { return "ifreedom.su" }
func (s *tripwireSite) Matches(u string) bool { return true }

func (s *tripwireSite) FetchBookMeta(context.Context, string, transfetcher.Credentials) (*transfetcher.BookMeta, error) {
	return nil, fmt.Errorf("tripwire: the book page must not be fetched here")
}

func (s *tripwireSite) FetchChapterList(context.Context, string, transfetcher.Credentials) ([]transfetcher.ChapterMeta, error) {
	return nil, fmt.Errorf("tripwire: the chapter list must not be fetched here")
}

func (s *tripwireSite) FetchChapter(_ context.Context, url string, _ transfetcher.Credentials) (*transfetcher.Chapter, error) {
	s.pageFetch++
	s.t.Errorf("the import fetched %s from the site although the batch download had cached it", url)
	return nil, fmt.Errorf("tripwire: no per-chapter fetch after a batch download")
}

func (s *tripwireSite) BatchSize(context.Context, string, transfetcher.Credentials) (int, error) {
	return 100, nil
}

func (s *tripwireSite) FetchChapterBatch(_ context.Context, _ string, ids []string, _ transfetcher.Credentials) ([]transfetcher.Chapter, error) {
	s.batchCalls++
	if len(ids) != len(s.bundle) {
		return nil, fmt.Errorf("tripwire: asked for %d chapters, have %d", len(ids), len(s.bundle))
	}
	return s.bundle, nil
}

// §3.17 end to end over the real Postgres page cache: one `fetch_batch` job
// writes every chapter of the group, and the `import_chapter` job behind it
// stores its chapter without a single request to the site.
func TestFetchBatchFillsThePageCacheForTheImports(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)

	const cookie = "session=integration"
	urls := []string{
		"https://ifreedom.su/kniga/glava-1-x/",
		"https://ifreedom.su/kniga/glava-2-x/",
		"https://ifreedom.su/kniga/glava-3-x/",
	}
	ids := []string{"101", "102", "103"}

	site := &tripwireSite{t: t}
	for i := range urls {
		site.bundle = append(site.bundle, transfetcher.Chapter{
			Title: fmt.Sprintf("Глава %d. Название", i+1),
			Text:  fmt.Sprintf("Начало главы %d.\n\nВторой абзац.", i+1),
		})
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cache := pagecache.New(storage.NewPageCacheRepo(db), logger)
	registry := transfetcher.NewRegistry()
	registry.Register(transfetcher.WithCache(site, cache))
	cookies := SiteCookies{site.ID(): cookie}

	bookID := uuid.New()
	payload, err := json.Marshal(FetchBatchPayload{
		TranslatedBookID: bookID,
		SiteID:           site.ID(),
		BookURL:          "https://ifreedom.su/ranobe/kniga/",
		ChapterIDs:       ids,
		ChapterURLs:      urls,
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	batchJob := &domain.Job{ID: uuid.New(), JobType: "fetch_batch", Payload: payload}
	if err := FetchBatchHandler(FetchBatchDeps{Sites: registry, Cookies: cookies})(ctx, batchJob); err != nil {
		t.Fatalf("fetch_batch: %v", err)
	}
	if site.batchCalls != 1 {
		t.Fatalf("bulk downloads = %d, want 1", site.batchCalls)
	}

	// Every chapter is really in the page cache, under its own URL and the
	// cookie's fingerprint.
	repo := storage.NewPageCacheRepo(db)
	for _, u := range urls {
		entry, err := repo.Get(ctx, site.ID(), string(pagecache.KindChapter), u, pagecache.Fingerprint(cookie))
		if err != nil {
			t.Fatalf("read page cache for %s: %v", u, err)
		}
		if entry == nil {
			t.Fatalf("nothing cached for %s", u)
		}
		if entry.Status != 200 {
			t.Errorf("cached %s with status %d", u, entry.Status)
		}
	}
	// …and nothing was cached for another session.
	entry, err := repo.Get(ctx, site.ID(), string(pagecache.KindChapter), urls[0], pagecache.Fingerprint("другая=сессия"))
	if err != nil {
		t.Fatalf("read page cache: %v", err)
	}
	if entry != nil {
		t.Error("the downloaded chapter is readable with another session's fingerprint")
	}

	// The import job of the second chapter now runs off the cache alone.
	importer := &fakeImporter{}
	bus := &fakeBus{}
	importPayload, err := json.Marshal(ImportChapterPayload{
		TranslatedBookID: bookID,
		ChapterID:        uuid.New(),
		Ordinal:          2,
		SiteNumber:       2,
		URL:              urls[1],
		SiteID:           site.ID(),
	})
	if err != nil {
		t.Fatalf("marshal import payload: %v", err)
	}
	importJob := &domain.Job{ID: uuid.New(), JobType: "import_chapter", Payload: importPayload}

	err = ImportChapterHandler(ImportChapterDeps{
		Sites:      registry,
		Cookies:    cookies,
		Chapters:   importer,
		Dependents: &fakeRetargeter{},
		Bus:        bus,
	})(ctx, importJob)
	if err != nil {
		t.Fatalf("import_chapter: %v", err)
	}
	if site.pageFetch != 0 {
		t.Fatalf("the import made %d request(s) to the site", site.pageFetch)
	}
	if len(importer.got) != 1 {
		t.Fatalf("stored %d chapters, want 1", len(importer.got))
	}
	stored := importer.got[0]
	if stored.Ordinal != 2 {
		t.Errorf("stored ordinal = %d, want 2", stored.Ordinal)
	}
	if stored.TranslatedTitle == nil || *stored.TranslatedTitle != "Глава 2. Название" {
		t.Errorf("stored title = %v", stored.TranslatedTitle)
	}
	var chunks []domain.Chunk
	if err := json.Unmarshal(stored.TranslatedChunks, &chunks); err != nil {
		t.Fatalf("unmarshal chunks: %v", err)
	}
	if len(chunks) != 1 || chunks[0].Text != "Начало главы 2.\n\nВторой абзац." {
		t.Errorf("stored chunks = %+v", chunks)
	}
}
