//go:build integration

package storage_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/forsen/llm_translator/internal/pagecache"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/testdb"
	"github.com/google/uuid"
)

// B-54: the page cache round-trips a fetched page, replaces it on a second
// fetch of the same key, and keeps the credential fingerprints apart.
func TestPageCacheRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)
	repo := storage.NewPageCacheRepo(db)

	site := "ifreedom-" + uuid.NewString()
	url := "https://ifreedom.su/x/glava-1/"
	fpA := pagecache.Fingerprint("session=a")
	fpB := pagecache.Fingerprint("session=b")

	// Nothing cached yet.
	got, err := repo.Get(ctx, site, string(pagecache.KindChapter), url, fpA)
	if err != nil {
		t.Fatalf("get (empty): %v", err)
	}
	if got != nil {
		t.Fatalf("get (empty) = %+v, want nil", got)
	}

	if err := repo.Put(ctx, site, string(pagecache.KindChapter), url, fpA, 200, []byte("<html>полный текст</html>")); err != nil {
		t.Fatalf("put: %v", err)
	}
	got, err = repo.Get(ctx, site, string(pagecache.KindChapter), url, fpA)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got == nil {
		t.Fatal("get returned nothing after put")
	}
	if got.Status != 200 || string(got.Body) != "<html>полный текст</html>" {
		t.Fatalf("entry = %+v", got)
	}
	if time.Since(got.FetchedAt) > time.Minute || got.FetchedAt.IsZero() {
		t.Fatalf("fetched_at = %v, want ~now", got.FetchedAt)
	}
	first := got.FetchedAt

	// The same key with different cookies is a different page: the auth wall
	// serves a truncated body to a session it does not accept.
	if err := repo.Put(ctx, site, string(pagecache.KindChapter), url, fpB, 200, []byte("<html>обрывок</html>")); err != nil {
		t.Fatalf("put (other cookie): %v", err)
	}
	got, err = repo.Get(ctx, site, string(pagecache.KindChapter), url, fpA)
	if err != nil {
		t.Fatalf("get after other cookie: %v", err)
	}
	if string(got.Body) != "<html>полный текст</html>" {
		t.Fatalf("body = %q — a different session overwrote the entry", got.Body)
	}

	// Kind is part of the key: the book page serves both meta and list.
	if err := repo.Put(ctx, site, string(pagecache.KindBookMeta), url, fpA, 200, []byte("meta")); err != nil {
		t.Fatalf("put (meta): %v", err)
	}
	if err := repo.Put(ctx, site, string(pagecache.KindChapterList), url, fpA, 200, []byte("list")); err != nil {
		t.Fatalf("put (list): %v", err)
	}
	for kind, want := range map[pagecache.Kind]string{
		pagecache.KindBookMeta:    "meta",
		pagecache.KindChapterList: "list",
		pagecache.KindChapter:     "<html>полный текст</html>",
	} {
		got, err := repo.Get(ctx, site, string(kind), url, fpA)
		if err != nil {
			t.Fatalf("get %s: %v", kind, err)
		}
		if got == nil || string(got.Body) != want {
			t.Fatalf("%s body = %+v, want %q", kind, got, want)
		}
	}

	// Re-fetching the same page replaces the body and re-stamps fetched_at.
	time.Sleep(10 * time.Millisecond)
	if err := repo.Put(ctx, site, string(pagecache.KindChapter), url, fpA, 200, []byte("<html>новая версия</html>")); err != nil {
		t.Fatalf("put (again): %v", err)
	}
	got, err = repo.Get(ctx, site, string(pagecache.KindChapter), url, fpA)
	if err != nil {
		t.Fatalf("get (again): %v", err)
	}
	if string(got.Body) != "<html>новая версия</html>" {
		t.Fatalf("body = %q, want the replaced page", got.Body)
	}
	if !got.FetchedAt.After(first) {
		t.Fatalf("fetched_at = %v, want it re-stamped (was %v)", got.FetchedAt, first)
	}
}

// The TTL is enforced by pagecache.Cache over what the repo stores, so an old
// row must come back with its real age and be treated as a miss.
func TestPageCacheExpiryOverRepo(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)
	repo := storage.NewPageCacheRepo(db)

	site := "site-" + uuid.NewString()
	if err := repo.Put(ctx, site, string(pagecache.KindChapterList), "u", pagecache.Anonymous, 200, []byte("old")); err != nil {
		t.Fatalf("put: %v", err)
	}
	// Age the row past the 10-minute list TTL.
	if _, err := db.Exec(ctx,
		"UPDATE page_cache SET fetched_at = now() - interval '1 hour' WHERE site = $1", site); err != nil {
		t.Fatalf("age row: %v", err)
	}

	cache := pagecache.New(repo, slog.New(slog.NewTextHandler(io.Discard, nil)))
	calls := 0
	body, err := cache.Load(ctx, pagecache.Key{
		Site: site, Kind: pagecache.KindChapterList, URL: "u", Fingerprint: pagecache.Anonymous,
	}, false, func(context.Context) (int, []byte, error) {
		calls++
		return 200, []byte("fresh"), nil
	})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if calls != 1 || string(body) != "fresh" {
		t.Fatalf("stale row served from cache (fetches = %d, body = %q)", calls, body)
	}

	// …and the refreshed row is served without a fetch.
	body, err = cache.Load(ctx, pagecache.Key{
		Site: site, Kind: pagecache.KindChapterList, URL: "u", Fingerprint: pagecache.Anonymous,
	}, false, func(context.Context) (int, []byte, error) {
		calls++
		return 200, []byte("SHOULD NOT BE FETCHED"), nil
	})
	if err != nil {
		t.Fatalf("load (cached): %v", err)
	}
	if calls != 1 || string(body) != "fresh" {
		t.Fatalf("fetches = %d, body = %q — the refreshed row was not cached", calls, body)
	}
}
