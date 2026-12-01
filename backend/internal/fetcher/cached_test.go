package fetcher

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/forsen/llm_translator/internal/pagecache"
)

type fakeRepo struct {
	entries map[string]*pagecache.Entry
	now     func() time.Time
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{entries: map[string]*pagecache.Entry{}, now: time.Now}
}

func (f *fakeRepo) key(site, kind, url, fp string) string {
	return strings.Join([]string{site, kind, url, fp}, "|")
}

func (f *fakeRepo) Get(_ context.Context, site, kind, url, fp string) (*pagecache.Entry, error) {
	return f.entries[f.key(site, kind, url, fp)], nil
}

func (f *fakeRepo) Put(_ context.Context, site, kind, url, fp string, status int, body []byte) error {
	f.entries[f.key(site, kind, url, fp)] = &pagecache.Entry{Status: status, Body: body, FetchedAt: f.now()}
	return nil
}

type countingSource struct {
	meta     int
	list     int
	chapter  int
	searches int
	err      error
}

func (s *countingSource) ID() string   { return "shuhaige" }
func (s *countingSource) Name() string { return "shuhaige.com" }
func (s *countingSource) SearchBooks(context.Context, string) ([]BookMeta, error) {
	s.searches++
	return []BookMeta{{BookID: "58049", Title: "修罗武神"}}, nil
}
func (s *countingSource) FetchBookMeta(_ context.Context, bookID string) (*BookMeta, error) {
	s.meta++
	if s.err != nil {
		return nil, s.err
	}
	return &BookMeta{BookID: bookID, Title: "修罗武神", TotalChapters: 20}, nil
}
func (s *countingSource) FetchChapterList(_ context.Context, bookID string) ([]ChapterMeta, error) {
	s.list++
	if s.err != nil {
		return nil, s.err
	}
	return []ChapterMeta{
		{Ordinal: 1, Title: "第1章", URL: "https://x/" + bookID + "/1.html"},
		{Ordinal: 2, Title: "第2章", URL: "https://x/" + bookID + "/2.html"},
	}, nil
}
func (s *countingSource) FetchChapter(_ context.Context, url string) (*RawChapter, error) {
	s.chapter++
	if s.err != nil {
		return nil, s.err
	}
	return &RawChapter{Title: "第1章", Content: "原文 " + url}, nil
}

func testCached(t *testing.T) (*CachedSite, *countingSource) {
	t.Helper()
	inner := &countingSource{}
	cache := pagecache.New(newFakeRepo(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	return WithCache(inner, cache), inner
}

// B-54: meta, chapter list and chapter pages are all served from the shared
// cache on the second read, and the book id addresses meta and list without
// them colliding.
func TestCachedSourceSiteServesFromCache(t *testing.T) {
	site, inner := testCached(t)
	ctx := context.Background()

	for range 2 {
		meta, err := site.FetchBookMeta(ctx, "58049")
		if err != nil {
			t.Fatalf("meta: %v", err)
		}
		if meta.Title != "修罗武神" || meta.TotalChapters != 20 {
			t.Fatalf("meta = %+v", meta)
		}
		list, err := site.FetchChapterList(ctx, "58049")
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		if len(list) != 2 || list[1].URL != "https://x/58049/2.html" {
			t.Fatalf("list = %+v", list)
		}
		ch, err := site.FetchChapter(ctx, "https://x/58049/1.html")
		if err != nil {
			t.Fatalf("chapter: %v", err)
		}
		if ch.Content != "原文 https://x/58049/1.html" {
			t.Fatalf("chapter = %+v", ch)
		}
	}

	if inner.meta != 1 || inner.list != 1 || inner.chapter != 1 {
		t.Fatalf("site requests: meta %d, list %d, chapter %d — want 1 each", inner.meta, inner.list, inner.chapter)
	}
}

// A failed fetch is passed through and never cached.
func TestCachedSourceSiteDoesNotCacheFailures(t *testing.T) {
	site, inner := testCached(t)
	inner.err = errors.New("HTTP 502")

	if _, err := site.FetchBookMeta(context.Background(), "58049"); err == nil {
		t.Fatal("the fetch error was swallowed")
	}
	inner.err = nil
	if _, err := site.FetchBookMeta(context.Background(), "58049"); err != nil {
		t.Fatalf("second meta: %v", err)
	}
	if inner.meta != 2 {
		t.Fatalf("site requests = %d, want the failed fetch retried", inner.meta)
	}
}

// Searches are queries, not pages: they go straight to the site.
func TestCachedSourceSiteDoesNotCacheSearch(t *testing.T) {
	site, inner := testCached(t)
	for range 2 {
		if _, err := site.SearchBooks(context.Background(), "修罗"); err != nil {
			t.Fatalf("search: %v", err)
		}
	}
	if inner.searches != 2 {
		t.Fatalf("searches = %d, want both to reach the site", inner.searches)
	}
}
