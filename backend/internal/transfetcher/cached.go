package transfetcher

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/forsen/llm_translator/internal/pagecache"
)

// CachedSite wraps a translation site with the Postgres page cache (B-54).
//
// What is cached is the PARSED page (JSON), not the raw HTML: the site's book
// page yields both the meta and the chapter list, which is why the cache key
// carries the page kind. Everything the wrapper stores was fetched
// successfully, so the stored status is always 200 — a page truncated by the
// auth wall is a 200 too, and it is the credential fingerprint in the key that
// keeps it apart from a full one.
type CachedSite struct {
	inner Site
	cache *pagecache.Cache
}

// WithCache returns the site reading through the shared page cache. A site
// that offers a bulk download (§3.17) keeps offering it through the wrapper —
// and one that does not must NOT appear to, or the import would build batch
// jobs nothing can serve, so the capability is carried by the returned type
// instead of being declared on CachedSite.
func WithCache(inner Site, cache *pagecache.Cache) Site {
	c := &CachedSite{inner: inner, cache: cache}
	if bd, ok := inner.(BatchDownloader); ok {
		return &cachedBatchSite{CachedSite: c, batch: bd}
	}
	return c
}

// cachedBatchSite is a cached site whose inner site can bulk-download. The
// bundle itself is NOT cached (it is one request for many chapters, and the
// job splits it into per-chapter cache entries with StoreChapter); the batch
// size comes from the cached book page.
type cachedBatchSite struct {
	*CachedSite
	batch BatchDownloader
}

func (c *cachedBatchSite) BatchSize(ctx context.Context, url string, creds Credentials) (int, error) {
	meta, err := c.FetchBookMeta(ctx, url, creds)
	if err != nil {
		return 0, err
	}
	return batchSizeOf(meta, c.Name())
}

func (c *cachedBatchSite) FetchChapterBatch(ctx context.Context, url string, ids []string, creds Credentials) ([]Chapter, error) {
	return c.batch.FetchChapterBatch(ctx, url, ids, creds)
}

func (c *CachedSite) ID() string              { return c.inner.ID() }
func (c *CachedSite) Name() string            { return c.inner.Name() }
func (c *CachedSite) Matches(url string) bool { return c.inner.Matches(url) }

func (c *CachedSite) FetchBookMeta(ctx context.Context, url string, creds Credentials) (*BookMeta, error) {
	return loadCached(ctx, c, pagecache.KindBookMeta, url, creds, func(ctx context.Context) (*BookMeta, error) {
		return c.inner.FetchBookMeta(ctx, url, creds)
	})
}

func (c *CachedSite) FetchChapterList(ctx context.Context, url string, creds Credentials) ([]ChapterMeta, error) {
	list, err := loadCached(ctx, c, pagecache.KindChapterList, url, creds, func(ctx context.Context) (*[]ChapterMeta, error) {
		l, err := c.inner.FetchChapterList(ctx, url, creds)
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

func (c *CachedSite) FetchChapter(ctx context.Context, url string, creds Credentials) (*Chapter, error) {
	return loadCached(ctx, c, pagecache.KindChapter, url, creds, func(ctx context.Context) (*Chapter, error) {
		return c.inner.FetchChapter(ctx, url, creds)
	})
}

// loadCached runs one page through the cache. The cookie never leaves the
// process: only its fingerprint is part of the key.
func loadCached[T any](
	ctx context.Context,
	c *CachedSite,
	kind pagecache.Kind,
	url string,
	creds Credentials,
	fetch func(context.Context) (*T, error),
) (*T, error) {
	key := pagecache.Key{
		Site:        c.inner.ID(),
		Kind:        kind,
		URL:         url,
		Fingerprint: pagecache.Fingerprint(creds.Cookie),
	}

	body, err := c.cache.Load(ctx, key, creds.Refresh, func(ctx context.Context) (int, []byte, error) {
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

// StoreChapter writes a chapter into the page cache under the key
// FetchChapter reads it by (§3.17: the bulk download fetches many chapters in
// one request, and the per-chapter import jobs then find them here instead of
// asking the site). The encoding is the same one loadCached stores, because
// the reader is loadCached.
func (c *CachedSite) StoreChapter(ctx context.Context, url string, creds Credentials, ch *Chapter) error {
	if ch == nil {
		return fmt.Errorf("store the chapter page of %s: no chapter", url)
	}
	body, err := json.Marshal(ch)
	if err != nil {
		return fmt.Errorf("encode the chapter page of %s for the cache: %w", url, err)
	}
	return c.cache.Store(ctx, pagecache.Key{
		Site:        c.inner.ID(),
		Kind:        pagecache.KindChapter,
		URL:         url,
		Fingerprint: pagecache.Fingerprint(creds.Cookie),
	}, http.StatusOK, body)
}
