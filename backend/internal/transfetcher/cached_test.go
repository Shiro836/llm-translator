package transfetcher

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

// ---- fakes ----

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

// countingSite counts what really reaches the network.
type countingSite struct {
	metaCalls    int
	listCalls    int
	chapterCalls int
	cookies      []string
	err          error
}

func (s *countingSite) ID() string            { return "ifreedom" }
func (s *countingSite) Name() string          { return "ifreedom.su" }
func (s *countingSite) Matches(u string) bool { return strings.HasPrefix(u, "https://ifreedom.su/") }

func (s *countingSite) FetchBookMeta(_ context.Context, url string, creds Credentials) (*BookMeta, error) {
	s.metaCalls++
	s.cookies = append(s.cookies, creds.Cookie)
	if s.err != nil {
		return nil, s.err
	}
	return &BookMeta{URL: url, Title: "Клан культиваторов", TotalChapters: 211}, nil
}

func (s *countingSite) FetchChapterList(_ context.Context, _ string, creds Credentials) ([]ChapterMeta, error) {
	s.listCalls++
	s.cookies = append(s.cookies, creds.Cookie)
	if s.err != nil {
		return nil, s.err
	}
	return []ChapterMeta{
		{Number: 1, Title: "Глава 1. Начало", URL: "https://ifreedom.su/k/glava-1-nachalo/"},
		{Number: 2, Title: "Глава 2. Дальше", URL: "https://ifreedom.su/k/glava-2-dalshe/"},
	}, nil
}

func (s *countingSite) FetchChapter(_ context.Context, url string, creds Credentials) (*Chapter, error) {
	s.chapterCalls++
	s.cookies = append(s.cookies, creds.Cookie)
	if s.err != nil {
		return nil, s.err
	}
	suffix := ""
	if creds.Cookie == "" {
		suffix = " (обрывок)"
	}
	return &Chapter{Title: "Глава 1", Text: "Первый абзац." + suffix, AuthWallHint: creds.Cookie == ""}, nil
}

func testCached(t *testing.T) (Site, *countingSite, *fakeRepo) {
	t.Helper()
	inner := &countingSite{}
	repo := newFakeRepo()
	cache := pagecache.New(repo, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return WithCache(inner, cache), inner, repo
}

// ---- tests ----

// B-54: the second import of the same chapter is served from the cache.
func TestCachedSiteChapterHit(t *testing.T) {
	site, inner, _ := testCached(t)
	creds := Credentials{Cookie: "session=a"}
	ctx := context.Background()

	first, err := site.FetchChapter(ctx, "https://ifreedom.su/k/glava-1-nachalo/", creds)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	second, err := site.FetchChapter(ctx, "https://ifreedom.su/k/glava-1-nachalo/", creds)
	if err != nil {
		t.Fatalf("fetch (cached): %v", err)
	}
	if inner.chapterCalls != 1 {
		t.Fatalf("site requests = %d, want 1 (the second read must come from the cache)", inner.chapterCalls)
	}
	if first.Text != second.Text || first.Title != second.Title || first.AuthWallHint != second.AuthWallHint {
		t.Fatalf("cached chapter = %+v, want %+v", second, first)
	}
}

// The book page yields both the meta and the chapter list: those must not
// overwrite each other in the cache.
func TestCachedSiteMetaAndListDoNotCollide(t *testing.T) {
	site, inner, _ := testCached(t)
	creds := Credentials{Cookie: "session=a"}
	ctx := context.Background()
	url := "https://ifreedom.su/ranobe/klan/"

	meta, err := site.FetchBookMeta(ctx, url, creds)
	if err != nil {
		t.Fatalf("meta: %v", err)
	}
	list, err := site.FetchChapterList(ctx, url, creds)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if meta.Title != "Клан культиваторов" || len(list) != 2 {
		t.Fatalf("meta = %+v, list = %+v", meta, list)
	}

	meta2, err := site.FetchBookMeta(ctx, url, creds)
	if err != nil {
		t.Fatalf("meta (cached): %v", err)
	}
	list2, err := site.FetchChapterList(ctx, url, creds)
	if err != nil {
		t.Fatalf("list (cached): %v", err)
	}
	if inner.metaCalls != 1 || inner.listCalls != 1 {
		t.Fatalf("site requests: meta %d, list %d — want 1 each", inner.metaCalls, inner.listCalls)
	}
	if meta2.Title != meta.Title || meta2.TotalChapters != meta.TotalChapters {
		t.Fatalf("cached meta = %+v, want %+v", meta2, meta)
	}
	if len(list2) != 2 || list2[1].URL != list[1].URL || list2[0].Number != 1 {
		t.Fatalf("cached list = %+v, want %+v", list2, list)
	}
}

// The auth wall serves a truncated page to a session it does not accept, so a
// page fetched with one cookie must never be served to another.
func TestCachedSiteSeparatesCredentials(t *testing.T) {
	site, inner, repo := testCached(t)
	ctx := context.Background()
	url := "https://ifreedom.su/k/glava-1-nachalo/"

	full, err := site.FetchChapter(ctx, url, Credentials{Cookie: "session=a"})
	if err != nil {
		t.Fatalf("fetch (a): %v", err)
	}
	anon, err := site.FetchChapter(ctx, url, Credentials{})
	if err != nil {
		t.Fatalf("fetch (anonymous): %v", err)
	}
	if inner.chapterCalls != 2 {
		t.Fatalf("site requests = %d, want one per credential", inner.chapterCalls)
	}
	if full.Text == anon.Text {
		t.Fatalf("the anonymous fetch was served the logged-in page: %q", anon.Text)
	}
	if !anon.AuthWallHint {
		t.Error("the auth-wall hint was lost through the cache")
	}
	for k := range repo.entries {
		if strings.Contains(k, "session=a") {
			t.Fatalf("the cookie itself is part of the cache key: %q", k)
		}
	}
}

// "Refresh (ignore cache)" re-reads the page from the site and stores it.
func TestCachedSiteRefreshBypasses(t *testing.T) {
	site, inner, _ := testCached(t)
	ctx := context.Background()
	url := "https://ifreedom.su/ranobe/klan/"

	if _, err := site.FetchChapterList(ctx, url, Credentials{Cookie: "c"}); err != nil {
		t.Fatalf("list: %v", err)
	}
	if _, err := site.FetchChapterList(ctx, url, Credentials{Cookie: "c", Refresh: true}); err != nil {
		t.Fatalf("list (refresh): %v", err)
	}
	if inner.listCalls != 2 {
		t.Fatalf("site requests = %d, want the refresh to skip the cache", inner.listCalls)
	}
	if _, err := site.FetchChapterList(ctx, url, Credentials{Cookie: "c"}); err != nil {
		t.Fatalf("list (after refresh): %v", err)
	}
	if inner.listCalls != 2 {
		t.Fatalf("site requests = %d — the refreshed page was not cached", inner.listCalls)
	}
}

// A failed fetch is passed through and cached nowhere.
func TestCachedSiteDoesNotCacheFailures(t *testing.T) {
	site, inner, repo := testCached(t)
	inner.err = ErrChallenge
	ctx := context.Background()

	if _, err := site.FetchChapter(ctx, "https://ifreedom.su/k/glava-1-nachalo/", Credentials{Cookie: "c"}); !errors.Is(err, ErrChallenge) {
		t.Fatalf("err = %v, want the site's challenge error", err)
	}
	if len(repo.entries) != 0 {
		t.Fatalf("cached %d entries for a failed fetch", len(repo.entries))
	}
}

// The wrapper is transparent about which site it is.
func TestCachedSiteDelegatesIdentity(t *testing.T) {
	site, inner, _ := testCached(t)
	if site.ID() != inner.ID() || site.Name() != inner.Name() {
		t.Fatalf("identity = %q/%q", site.ID(), site.Name())
	}
	if !site.Matches("https://ifreedom.su/ranobe/klan/") || site.Matches("https://example.com/") {
		t.Fatal("Matches is not delegated")
	}
}

// B-55: the "reading too fast" CAPTCHA stub must never end up in the cache —
// caching it would serve the stub for the next 24 hours instead of the chapter.
func TestCachedSiteDoesNotCacheRateLimitStub(t *testing.T) {
	site, inner, repo := testCached(t)
	inner.err = ErrRateLimited
	ctx := context.Background()
	url := "https://ifreedom.su/k/glava-1-nachalo/"

	if _, err := site.FetchChapter(ctx, url, Credentials{Cookie: "c"}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
	if len(repo.entries) != 0 {
		t.Fatalf("cached %d entries for a rate-limit stub", len(repo.entries))
	}

	// Once the site answers properly again, the chapter is fetched and cached.
	inner.err = nil
	ch, err := site.FetchChapter(ctx, url, Credentials{Cookie: "c"})
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if ch.Text == "" {
		t.Fatal("the retried chapter is empty")
	}
	if len(repo.entries) != 1 {
		t.Fatalf("cached %d entries after the successful retry, want 1", len(repo.entries))
	}
}
