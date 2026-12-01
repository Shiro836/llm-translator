//go:build integration

package transfetcher_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/forsen/llm_translator/internal/pagecache"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/testdb"
	"github.com/forsen/llm_translator/internal/transfetcher"
)

// tripwireSite forwards to the real site and records every request; once
// blocked, any further request fails the test — that is how "served from the
// cache, zero HTTP requests" is proven.
type tripwireSite struct {
	inner   transfetcher.Site
	t       *testing.T
	blocked bool
	calls   int
}

func (s *tripwireSite) ID() string            { return s.inner.ID() }
func (s *tripwireSite) Name() string          { return s.inner.Name() }
func (s *tripwireSite) Matches(u string) bool { return s.inner.Matches(u) }

func (s *tripwireSite) note(what string) {
	s.calls++
	if s.blocked {
		s.t.Fatalf("the cache let a %s request reach %s", what, s.inner.Name())
	}
}

func (s *tripwireSite) FetchBookMeta(ctx context.Context, url string, c transfetcher.Credentials) (*transfetcher.BookMeta, error) {
	s.note("book meta")
	return s.inner.FetchBookMeta(ctx, url, c)
}

func (s *tripwireSite) FetchChapterList(ctx context.Context, url string, c transfetcher.Credentials) ([]transfetcher.ChapterMeta, error) {
	s.note("chapter list")
	return s.inner.FetchChapterList(ctx, url, c)
}

func (s *tripwireSite) FetchChapter(ctx context.Context, url string, c transfetcher.Credentials) (*transfetcher.Chapter, error) {
	s.note("chapter")
	return s.inner.FetchChapter(ctx, url, c)
}

// B-54 end to end against the real site: the chapter list and one chapter are
// downloaded ONCE, stored in Postgres, and served from there afterwards.
//
// It talks to ifreedom.su, so it is opt-in: set IFREEDOM_LIVE=1 to run it
// (and it skips under -short). Fetching is ANONYMOUS on purpose — B-55: a
// logged-in session that fetches quickly gets a captcha stub back.
func TestIfreedomLivePageCache(t *testing.T) {
	if testing.Short() {
		t.Skip("live site test skipped under -short")
	}
	if os.Getenv("IFREEDOM_LIVE") != "1" {
		t.Skip("set IFREEDOM_LIVE=1 to run the live ifreedom.su page-cache test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	db := testdb.New(t)
	cache := pagecache.New(storage.NewPageCacheRepo(db), slog.New(slog.NewTextHandler(io.Discard, nil)))

	wire := &tripwireSite{inner: transfetcher.NewIfreedom(), t: t}
	site := transfetcher.WithCache(wire, cache)

	const bookURL = "https://ifreedom.su/ranobe/klan-kultivatorov-ya-obretayu-vechnuyu-zhizn-blagodarya-potomkam/"

	list, err := site.FetchChapterList(ctx, bookURL, transfetcher.Credentials{})
	if err != nil {
		t.Fatalf("fetch chapter list: %v", err)
	}
	if len(list) < 200 {
		t.Fatalf("chapter list has %d entries, want the whole book (~211)", len(list))
	}
	var first string
	for _, c := range list {
		if c.Number == 1 {
			first = c.URL
			break
		}
	}
	if first == "" {
		t.Fatalf("the site lists no chapter 1 (%d entries)", len(list))
	}

	chapter, err := site.FetchChapter(ctx, first, transfetcher.Credentials{})
	if err != nil {
		t.Fatalf("fetch chapter 1: %v", err)
	}
	if chapter.Text == "" {
		t.Fatal("chapter 1 came back empty")
	}
	if wire.calls != 2 {
		t.Fatalf("site requests = %d, want 2 (list + chapter)", wire.calls)
	}

	// From here on nothing may reach the site.
	wire.blocked = true

	cachedList, err := site.FetchChapterList(ctx, bookURL, transfetcher.Credentials{})
	if err != nil {
		t.Fatalf("cached chapter list: %v", err)
	}
	if len(cachedList) != len(list) || cachedList[0].URL != list[0].URL {
		t.Fatalf("cached list = %d entries, want the %d stored", len(cachedList), len(list))
	}
	cachedChapter, err := site.FetchChapter(ctx, first, transfetcher.Credentials{})
	if err != nil {
		t.Fatalf("cached chapter: %v", err)
	}
	if cachedChapter.Text != chapter.Text || cachedChapter.Title != chapter.Title {
		t.Fatal("the cached chapter differs from the fetched one")
	}
	if wire.calls != 2 {
		t.Fatalf("site requests = %d after the cached reads, want still 2", wire.calls)
	}
}
