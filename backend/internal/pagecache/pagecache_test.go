package pagecache

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"
)

// fakeRepo is an in-memory stand-in for storage.PageCacheRepo.
type fakeRepo struct {
	entries map[string]*Entry
	gets    []string
	puts    []string
	getErr  error
	putErr  error
}

func newFakeRepo() *fakeRepo { return &fakeRepo{entries: map[string]*Entry{}} }

func repoKey(site, kind, url, fingerprint string) string {
	return site + "|" + kind + "|" + url + "|" + fingerprint
}

func (f *fakeRepo) Get(_ context.Context, site, kind, url, fingerprint string) (*Entry, error) {
	k := repoKey(site, kind, url, fingerprint)
	f.gets = append(f.gets, k)
	if f.getErr != nil {
		return nil, f.getErr
	}
	return f.entries[k], nil
}

func (f *fakeRepo) Put(_ context.Context, site, kind, url, fingerprint string, status int, body []byte) error {
	k := repoKey(site, kind, url, fingerprint)
	f.puts = append(f.puts, k)
	if f.putErr != nil {
		return f.putErr
	}
	f.entries[k] = &Entry{Status: status, Body: body, FetchedAt: time.Now()}
	return nil
}

func testCache(t *testing.T, repo Repo) *Cache {
	t.Helper()
	return New(repo, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func okFetch(body string, calls *int) Fetch {
	return func(context.Context) (int, []byte, error) {
		*calls++
		return 200, []byte(body), nil
	}
}

// A miss fetches and stores; the next Load of the same key is served from the
// cache without touching the site.
func TestCacheMissThenHit(t *testing.T) {
	repo := newFakeRepo()
	c := testCache(t, repo)
	key := Key{Site: "ifreedom", Kind: KindChapter, URL: "https://x/glava-1/", Fingerprint: Fingerprint("session=a")}

	calls := 0
	body, err := c.Load(context.Background(), key, false, okFetch("<html>1</html>", &calls))
	if err != nil {
		t.Fatalf("first load: %v", err)
	}
	if string(body) != "<html>1</html>" {
		t.Fatalf("body = %q", body)
	}
	if calls != 1 {
		t.Fatalf("fetches = %d, want 1", calls)
	}
	if len(repo.puts) != 1 {
		t.Fatalf("puts = %v, want one", repo.puts)
	}

	body, err = c.Load(context.Background(), key, false, okFetch("SHOULD NOT BE FETCHED", &calls))
	if err != nil {
		t.Fatalf("second load: %v", err)
	}
	if calls != 1 {
		t.Fatalf("fetches = %d after the second load, want the cached page (1)", calls)
	}
	if string(body) != "<html>1</html>" {
		t.Fatalf("cached body = %q", body)
	}
}

// An entry older than its kind's TTL is refetched.
func TestCacheTTLExpiry(t *testing.T) {
	repo := newFakeRepo()
	c := testCache(t, repo)
	now := time.Now()
	c.now = func() time.Time { return now }

	chapter := Key{Site: "s", Kind: KindChapter, URL: "u", Fingerprint: Anonymous}
	list := Key{Site: "s", Kind: KindChapterList, URL: "u", Fingerprint: Anonymous}

	calls := 0
	if _, err := c.Load(context.Background(), chapter, false, okFetch("chapter", &calls)); err != nil {
		t.Fatalf("chapter load: %v", err)
	}
	if _, err := c.Load(context.Background(), list, false, okFetch("list", &calls)); err != nil {
		t.Fatalf("list load: %v", err)
	}
	if calls != 2 {
		t.Fatalf("fetches = %d, want 2", calls)
	}

	// 11 minutes later the list is stale (10 min) and the chapter is not (24 h).
	now = now.Add(11 * time.Minute)
	if _, err := c.Load(context.Background(), chapter, false, okFetch("chapter2", &calls)); err != nil {
		t.Fatalf("chapter load: %v", err)
	}
	if calls != 2 {
		t.Fatalf("the chapter page was refetched after 11 min (TTL is %v)", ChapterTTL)
	}
	if _, err := c.Load(context.Background(), list, false, okFetch("list2", &calls)); err != nil {
		t.Fatalf("list load: %v", err)
	}
	if calls != 3 {
		t.Fatalf("fetches = %d, want the stale chapter list refetched", calls)
	}

	// A day later the chapter page is stale too.
	now = now.Add(25 * time.Hour)
	if _, err := c.Load(context.Background(), chapter, false, okFetch("chapter3", &calls)); err != nil {
		t.Fatalf("chapter load: %v", err)
	}
	if calls != 4 {
		t.Fatalf("fetches = %d, want the stale chapter refetched", calls)
	}
}

// The auth wall serves different content per session, so two different cookies
// must never share a cache entry — and the cookie itself is never a key.
func TestCacheSeparatesCredentials(t *testing.T) {
	repo := newFakeRepo()
	c := testCache(t, repo)

	a := Key{Site: "ifreedom", Kind: KindChapter, URL: "u", Fingerprint: Fingerprint("session=a")}
	b := Key{Site: "ifreedom", Kind: KindChapter, URL: "u", Fingerprint: Fingerprint("session=b")}
	anon := Key{Site: "ifreedom", Kind: KindChapter, URL: "u", Fingerprint: Fingerprint("")}

	calls := 0
	for _, k := range []Key{a, b, anon} {
		if _, err := c.Load(context.Background(), k, false, okFetch("x", &calls)); err != nil {
			t.Fatalf("load: %v", err)
		}
	}
	if calls != 3 {
		t.Fatalf("fetches = %d, want one per credential", calls)
	}
	if anon.Fingerprint != Anonymous {
		t.Errorf("anonymous fingerprint = %q, want %q", anon.Fingerprint, Anonymous)
	}
	for _, k := range repo.puts {
		if containsSecret(k) {
			t.Fatalf("the cookie itself became part of the key: %q", k)
		}
	}
}

func containsSecret(k string) bool {
	return len(k) > 0 && (contains(k, "session=a") || contains(k, "session=b"))
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

// "Refresh (ignore cache)" skips the read but refills the entry.
func TestCacheRefreshBypassesRead(t *testing.T) {
	repo := newFakeRepo()
	c := testCache(t, repo)
	key := Key{Site: "s", Kind: KindChapterList, URL: "u", Fingerprint: Anonymous}

	calls := 0
	if _, err := c.Load(context.Background(), key, false, okFetch("old", &calls)); err != nil {
		t.Fatalf("load: %v", err)
	}
	gets := len(repo.gets)

	body, err := c.Load(context.Background(), key, true, okFetch("new", &calls))
	if err != nil {
		t.Fatalf("refresh load: %v", err)
	}
	if calls != 2 {
		t.Fatalf("fetches = %d, want the refresh to bypass the cache", calls)
	}
	if string(body) != "new" {
		t.Fatalf("body = %q, want the freshly fetched page", body)
	}
	if len(repo.gets) != gets {
		t.Fatalf("the refresh still read the cache: %v", repo.gets)
	}

	// …and the fresh page replaced the cached one.
	body, err = c.Load(context.Background(), key, false, okFetch("SHOULD NOT BE FETCHED", &calls))
	if err != nil {
		t.Fatalf("load after refresh: %v", err)
	}
	if calls != 2 || string(body) != "new" {
		t.Fatalf("after the refresh the cache holds %q (fetches %d)", body, calls)
	}
}

// Only 200s are cached: anything else is returned to the caller and stored
// nowhere, so the next attempt really retries.
func TestCacheStoresOnly200(t *testing.T) {
	repo := newFakeRepo()
	c := testCache(t, repo)
	key := Key{Site: "s", Kind: KindChapter, URL: "u", Fingerprint: Anonymous}

	calls := 0
	if _, err := c.Load(context.Background(), key, false, func(context.Context) (int, []byte, error) {
		calls++
		return 503, []byte("boom"), nil
	}); err == nil {
		t.Fatal("a 503 was reported as a successful page")
	}
	if len(repo.puts) != 0 {
		t.Fatalf("puts = %v, want none for a non-200", repo.puts)
	}

	if _, err := c.Load(context.Background(), key, false, func(context.Context) (int, []byte, error) {
		calls++
		return 0, nil, errors.New("dial tcp: connection refused")
	}); err == nil {
		t.Fatal("a transport failure was swallowed")
	}
	if len(repo.puts) != 0 {
		t.Fatalf("puts = %v, want none for a failed fetch", repo.puts)
	}
	if calls != 2 {
		t.Fatalf("fetches = %d, want both attempts to reach the site", calls)
	}
}

// An unknown page kind has no TTL — that is an error, never a default.
func TestCacheRejectsUnknownKind(t *testing.T) {
	c := testCache(t, newFakeRepo())
	calls := 0
	_, err := c.Load(context.Background(), Key{Site: "s", Kind: "nonsense", URL: "u"}, false, okFetch("x", &calls))
	if err == nil {
		t.Fatal("an unknown kind was accepted")
	}
	if calls != 0 {
		t.Fatal("the site was contacted with an unknown page kind")
	}
}

// A cache read failure is reported, never silently treated as a miss that
// hides a broken database.
func TestCacheReadErrorIsReported(t *testing.T) {
	repo := newFakeRepo()
	repo.getErr = errors.New("connection reset")
	c := testCache(t, repo)

	calls := 0
	_, err := c.Load(context.Background(), Key{Site: "s", Kind: KindChapter, URL: "u", Fingerprint: Anonymous}, false, okFetch("x", &calls))
	if err == nil {
		t.Fatal("the repo failure was swallowed")
	}
}
