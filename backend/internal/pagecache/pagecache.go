// Package pagecache is the Postgres-backed cache of pages fetched from source
// sites (internal/fetcher) and translation sites (internal/transfetcher).
//
// B-54: without it every preview and every import re-downloads the book page,
// the chapter list and the chapter pages. The cache lives in Postgres (not
// Redis — no new infrastructure, and it survives restarts) and is keyed by the
// site, the kind of page, its URL and a FINGERPRINT of the credentials used to
// fetch it: a translation site behind an auth wall serves different content to
// different sessions, and an anonymous fetch of the same URL returns a
// silently truncated page. The cookie itself is a secret and is never stored.
package pagecache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

// Kind is the kind of page cached, which decides its TTL.
type Kind string

const (
	// KindBookMeta is a book's description page.
	KindBookMeta Kind = "meta"
	// KindChapterList is a book's list of chapters.
	KindChapterList Kind = "list"
	// KindChapter is one chapter's page.
	KindChapter Kind = "chapter"
)

// TTLs are explicit per page kind (B-54) — there is no global default.
const (
	// ListTTL covers book meta and chapter lists: they change whenever the
	// site publishes a new chapter, so they go stale quickly.
	ListTTL = 10 * time.Minute
	// ChapterTTL covers chapter pages: once published, a chapter's text
	// practically never changes, so a day is safe and saves the whole import
	// from re-downloading it.
	ChapterTTL = 24 * time.Hour
)

// TTL returns how long a page of this kind stays fresh. An unknown kind is an
// error, never a default (no fallback logic).
func (k Kind) TTL() (time.Duration, error) {
	switch k {
	case KindBookMeta, KindChapterList:
		return ListTTL, nil
	case KindChapter:
		return ChapterTTL, nil
	default:
		return 0, fmt.Errorf("unknown page kind %q", k)
	}
}

// Anonymous is the fingerprint of a fetch made without credentials. Source
// sites always use it; a translation site fetched anonymously must never share
// a cache entry with a logged-in fetch, which is exactly what the fingerprint
// guarantees.
const Anonymous = "anon"

// Fingerprint hashes a credential (a Cookie header) into a short, stable key
// component. The secret itself never leaves the process.
func Fingerprint(secret string) string {
	if secret == "" {
		return Anonymous
	}
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])[:16]
}

// Entry is one cached response.
type Entry struct {
	Status    int
	Body      []byte
	FetchedAt time.Time
}

// Repo is the storage side of the cache (storage.PageCacheRepo satisfies it).
// Get returns (nil, nil) when nothing is cached.
type Repo interface {
	Get(ctx context.Context, site, kind, url, fingerprint string) (*Entry, error)
	Put(ctx context.Context, site, kind, url, fingerprint string, status int, body []byte) error
}

// Key identifies one cached page.
type Key struct {
	Site        string
	Kind        Kind
	URL         string // the site's own identifier for the page (URL or book id)
	Fingerprint string
}

// Fetch performs the real request. It returns the HTTP status so the cache can
// store successes only.
type Fetch func(ctx context.Context) (status int, body []byte, err error)

// Cache reads and writes cached pages.
type Cache struct {
	repo Repo
	now  func() time.Time
	log  *slog.Logger
}

// New builds a cache over a repo.
func New(repo Repo, log *slog.Logger) *Cache {
	return &Cache{repo: repo, now: time.Now, log: log}
}

// Load returns the cached body when it is younger than the kind's TTL, and
// otherwise runs fetch and stores the result. refresh skips the read (the
// import form's "refresh (ignore cache)" box) but still refills the entry.
//
// Only 200 responses are cached. A page truncated by an auth wall is a 200 as
// well — that is fine, because the credential fingerprint is part of the key.
func (c *Cache) Load(ctx context.Context, key Key, refresh bool, fetch Fetch) ([]byte, error) {
	ttl, err := key.Kind.TTL()
	if err != nil {
		return nil, fmt.Errorf("page cache: %w", err)
	}
	if key.Site == "" || key.URL == "" || key.Fingerprint == "" {
		return nil, fmt.Errorf("page cache: incomplete key %+v", key)
	}

	if !refresh {
		entry, err := c.repo.Get(ctx, key.Site, string(key.Kind), key.URL, key.Fingerprint)
		if err != nil {
			c.log.Error("page cache read", "error", err, "site", key.Site, "kind", key.Kind, "url", key.URL)
			return nil, fmt.Errorf("read page cache: %w", err)
		}
		if entry != nil && c.now().Sub(entry.FetchedAt) < ttl {
			c.log.Debug("page cache hit", "site", key.Site, "kind", key.Kind, "url", key.URL,
				"age", c.now().Sub(entry.FetchedAt).Round(time.Second))
			return entry.Body, nil
		}
		c.log.Debug("page cache miss", "site", key.Site, "kind", key.Kind, "url", key.URL, "stale", entry != nil)
	} else {
		c.log.Debug("page cache bypassed (refresh)", "site", key.Site, "kind", key.Kind, "url", key.URL)
	}

	status, body, err := fetch(ctx)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("fetch %s: HTTP %d", key.URL, status)
	}

	if err := c.Store(ctx, key, status, body); err != nil {
		return nil, err
	}
	return body, nil
}

// Store writes a page the caller obtained by other means, so a later Load
// serves it without a request of its own. §3.17 uses it for the bulk download:
// ONE request returns up to 100 chapters, and each of them is stored under its
// own chapter URL, where the per-chapter import reads it.
//
// Only 200 is storable, exactly as in Load — nothing else is a page.
func (c *Cache) Store(ctx context.Context, key Key, status int, body []byte) error {
	if _, err := key.Kind.TTL(); err != nil {
		return fmt.Errorf("page cache: %w", err)
	}
	if key.Site == "" || key.URL == "" || key.Fingerprint == "" {
		return fmt.Errorf("page cache: incomplete key %+v", key)
	}
	if status != http.StatusOK {
		return fmt.Errorf("page cache: refusing to store HTTP %d for %s", status, key.URL)
	}
	if err := c.repo.Put(ctx, key.Site, string(key.Kind), key.URL, key.Fingerprint, status, body); err != nil {
		c.log.Error("page cache write", "error", err, "site", key.Site, "kind", key.Kind, "url", key.URL)
		return fmt.Errorf("write page cache: %w", err)
	}
	return nil
}
