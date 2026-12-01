package fetcher

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/forsen/llm_translator/internal/pagecache"
)

// CachedSite wraps a source site with the Postgres page cache (B-54). It
// replaces the old per-process 5-minute in-memory cache: the cache now
// survives restarts and is shared with the translation sites
// (internal/transfetcher), and chapter pages are cached too, so re-running a
// failed import does not re-download them.
//
// Source sites need no credentials, so every entry is stored under the
// anonymous fingerprint. Searches are never cached — they are queries, not
// pages.
type CachedSite struct {
	inner Site
	cache *pagecache.Cache
}

// WithCache returns the site reading through the shared page cache.
func WithCache(site Site, cache *pagecache.Cache) *CachedSite {
	return &CachedSite{inner: site, cache: cache}
}

func (c *CachedSite) ID() string   { return c.inner.ID() }
func (c *CachedSite) Name() string { return c.inner.Name() }

func (c *CachedSite) SearchBooks(ctx context.Context, query string) ([]BookMeta, error) {
	return c.inner.SearchBooks(ctx, query)
}

func (c *CachedSite) FetchBookMeta(ctx context.Context, bookID string) (*BookMeta, error) {
	return loadCached(ctx, c, pagecache.KindBookMeta, bookID, func(ctx context.Context) (*BookMeta, error) {
		return c.inner.FetchBookMeta(ctx, bookID)
	})
}

func (c *CachedSite) FetchChapterList(ctx context.Context, bookID string) ([]ChapterMeta, error) {
	list, err := loadCached(ctx, c, pagecache.KindChapterList, bookID, func(ctx context.Context) (*[]ChapterMeta, error) {
		l, err := c.inner.FetchChapterList(ctx, bookID)
		if err != nil {
			return nil, err
		}
		return &l, nil
	})
	if err != nil {
		return nil, err
	}
	return *list, nil
}

func (c *CachedSite) FetchChapter(ctx context.Context, chapterURL string) (*RawChapter, error) {
	return loadCached(ctx, c, pagecache.KindChapter, chapterURL, func(ctx context.Context) (*RawChapter, error) {
		return c.inner.FetchChapter(ctx, chapterURL)
	})
}

// loadCached runs one page of a source site through the cache. What is stored
// is the PARSED page (JSON): the page kind is part of the key because a book
// id addresses both the meta and the chapter list.
func loadCached[T any](
	ctx context.Context,
	c *CachedSite,
	kind pagecache.Kind,
	url string,
	fetch func(context.Context) (*T, error),
) (*T, error) {
	key := pagecache.Key{
		Site:        c.inner.ID(),
		Kind:        kind,
		URL:         url,
		Fingerprint: pagecache.Anonymous,
	}

	body, err := c.cache.Load(ctx, key, false, func(ctx context.Context) (int, []byte, error) {
		v, err := fetch(ctx)
		if err != nil {
			return 0, nil, err
		}
		encoded, err := json.Marshal(v)
		if err != nil {
			return 0, nil, fmt.Errorf("encode %s page of %s for the cache: %w", kind, url, err)
		}
		return http.StatusOK, encoded, nil
	})
	if err != nil {
		return nil, err
	}

	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode cached %s page of %s: %w", kind, url, err)
	}
	return &out, nil
}
