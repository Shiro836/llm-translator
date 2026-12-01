package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/transfetcher"
	"github.com/google/uuid"
)

// ---- fakes ----

// fakeBatchSite is a translation site that bulk-downloads (§3.17) and has the
// page cache in front of it, i.e. what the registry holds in production.
type fakeBatchSite struct {
	fakeTransSite

	bundle    []transfetcher.Chapter
	batchErr  error
	storeErr  error
	batchCall int
	gotIDs    []string
	gotBook   string
	gotCreds  []transfetcher.Credentials

	stored map[string]*transfetcher.Chapter // by chapter URL
	order  []string
}

func (f *fakeBatchSite) BatchSize(context.Context, string, transfetcher.Credentials) (int, error) {
	return 100, nil
}

func (f *fakeBatchSite) FetchChapterBatch(_ context.Context, bookURL string, ids []string, creds transfetcher.Credentials) ([]transfetcher.Chapter, error) {
	f.batchCall++
	f.gotBook = bookURL
	f.gotIDs = ids
	f.gotCreds = append(f.gotCreds, creds)
	if f.batchErr != nil {
		return nil, f.batchErr
	}
	return f.bundle, nil
}

func (f *fakeBatchSite) StoreChapter(_ context.Context, url string, creds transfetcher.Credentials, ch *transfetcher.Chapter) error {
	if f.storeErr != nil {
		return f.storeErr
	}
	f.gotCreds = append(f.gotCreds, creds)
	if f.stored == nil {
		f.stored = map[string]*transfetcher.Chapter{}
	}
	f.stored[url] = ch
	f.order = append(f.order, url)
	return nil
}

// ---- harness ----

type batchHarness struct {
	site *fakeBatchSite
	job  *domain.Job
	run  func() error
}

func chapterURL(n int) string { return fmt.Sprintf("https://ifreedom.su/book/glava-%d-x/", n) }

// newBatchHarness wires the handler with a bundle of n chapters (site ids
// "10"…, URLs glava-1-x…).
func newBatchHarness(t *testing.T, n int, cookie string, batchErr error) *batchHarness {
	t.Helper()

	site := &fakeBatchSite{batchErr: batchErr}
	ids := make([]string, 0, n)
	urls := make([]string, 0, n)
	for i := 1; i <= n; i++ {
		ids = append(ids, fmt.Sprintf("%d", 100+i))
		urls = append(urls, chapterURL(i))
		site.bundle = append(site.bundle, transfetcher.Chapter{
			Title: fmt.Sprintf("Глава %d. Название", i),
			Text:  fmt.Sprintf("Начало главы %d.\n\nВторой абзац.", i),
		})
	}

	registry := transfetcher.NewRegistry()
	registry.Register(site)
	cookies := SiteCookies{}
	if cookie != "" {
		cookies[site.ID()] = cookie
	}

	payload, err := json.Marshal(FetchBatchPayload{
		TranslatedBookID: uuid.New(),
		SiteID:           site.ID(),
		BookURL:          "https://ifreedom.su/ranobe/kniga/",
		ChapterIDs:       ids,
		ChapterURLs:      urls,
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	h := &batchHarness{site: site}
	h.job = &domain.Job{ID: uuid.New(), JobType: "fetch_batch", Payload: payload}
	handler := FetchBatchHandler(FetchBatchDeps{Sites: registry, Cookies: cookies})
	h.run = func() error { return handler(context.Background(), h.job) }
	return h
}

// ---- tests ----

// The point of §3.17: ONE request fills the page cache for every chapter of
// the group, so the import jobs behind it need no request at all.
func TestFetchBatchStoresEveryChapterInTheCache(t *testing.T) {
	h := newBatchHarness(t, 3, "session=abc", nil)

	if err := h.run(); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if h.site.batchCall != 1 {
		t.Fatalf("bulk downloads = %d, want 1", h.site.batchCall)
	}
	if len(h.site.stored) != 3 {
		t.Fatalf("cached chapters = %d, want 3", len(h.site.stored))
	}
	for i := 1; i <= 3; i++ {
		ch, ok := h.site.stored[chapterURL(i)]
		if !ok {
			t.Fatalf("nothing cached for %s", chapterURL(i))
		}
		if ch.Title != fmt.Sprintf("Глава %d. Название", i) {
			t.Errorf("chapter %d cached as %q", i, ch.Title)
		}
		if !strings.HasPrefix(ch.Text, fmt.Sprintf("Начало главы %d.", i)) {
			t.Errorf("chapter %d cached with text %.40q", i, ch.Text)
		}
	}
	if strings.Join(h.site.gotIDs, ",") != "101,102,103" {
		t.Errorf("requested ids = %v", h.site.gotIDs)
	}
	if h.site.gotBook != "https://ifreedom.su/ranobe/kniga/" {
		t.Errorf("book url = %q", h.site.gotBook)
	}
	for i, c := range h.site.gotCreds {
		if c.Cookie != "session=abc" {
			t.Errorf("call %d ran with cookie %q", i, c.Cookie)
		}
	}
}

// The captcha can only be passed in a browser, so retrying is pointless: the
// job fails permanently and says what to do.
func TestFetchBatchCaptchaIsPermanent(t *testing.T) {
	h := newBatchHarness(t, 2, "session=abc", fmt.Errorf("ifreedom.su: %w", transfetcher.ErrCaptchaRequired))

	err := h.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %T %v, want PermanentError", err, err)
	}
	for _, want := range []string{"Скачать", "captcha"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %q: %v", want, err)
		}
	}
	if len(h.site.stored) != 0 {
		t.Errorf("chapters were cached although the download failed: %v", h.site.order)
	}
}

// No subscription is a configuration fact, not a hiccup.
func TestFetchBatchSubscriptionIsPermanent(t *testing.T) {
	h := newBatchHarness(t, 2, "session=abc", fmt.Errorf("ifreedom.su: %w", transfetcher.ErrSubscriptionRequired))

	err := h.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %T %v, want PermanentError", err, err)
	}
}

// B-55: the "reading too fast" stub is temporary — the queue must retry.
func TestFetchBatchRateLimitIsTransient(t *testing.T) {
	h := newBatchHarness(t, 2, "session=abc", fmt.Errorf("ifreedom.su: %w", transfetcher.ErrRateLimited))

	err := h.run()
	var tr *domain.TransientError
	if !errors.As(err, &tr) {
		t.Fatalf("err = %T %v, want TransientError", err, err)
	}
}

// A cookie is required — the bulk download is only offered to a logged-in,
// subscribed session, and there is no anonymous fallback.
func TestFetchBatchWithoutCookieFails(t *testing.T) {
	h := newBatchHarness(t, 2, "", nil)

	err := h.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %T %v, want PermanentError", err, err)
	}
	if !strings.Contains(err.Error(), "sites.cookies.ifreedom") {
		t.Errorf("error does not name the config key: %v", err)
	}
	if h.site.batchCall != 0 {
		t.Errorf("the site was contacted %d time(s) without a cookie", h.site.batchCall)
	}
}

func TestFetchBatchRejectsMismatchedPayload(t *testing.T) {
	h := newBatchHarness(t, 2, "session=abc", nil)

	var p FetchBatchPayload
	if err := json.Unmarshal(h.job.Payload, &p); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	p.ChapterURLs = p.ChapterURLs[:1]
	payload, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	h.job.Payload = payload

	err = h.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %T %v, want PermanentError", err, err)
	}
	if h.site.batchCall != 0 {
		t.Errorf("the site was contacted with a broken payload")
	}
}

// A site that does not bulk-download must never be asked to: the import falls
// back to nothing, it simply never builds these jobs.
func TestFetchBatchNeedsABatchCapableSite(t *testing.T) {
	site := &fakeTransSite{}
	registry := transfetcher.NewRegistry()
	registry.Register(site)

	payload, err := json.Marshal(FetchBatchPayload{
		TranslatedBookID: uuid.New(),
		SiteID:           site.ID(),
		BookURL:          "https://ifreedom.su/ranobe/kniga/",
		ChapterIDs:       []string{"101"},
		ChapterURLs:      []string{chapterURL(1)},
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	handler := FetchBatchHandler(FetchBatchDeps{
		Sites:   registry,
		Cookies: SiteCookies{site.ID(): "session=abc"},
	})
	err = handler(context.Background(), &domain.Job{ID: uuid.New(), JobType: "fetch_batch", Payload: payload})
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %T %v, want PermanentError", err, err)
	}
}

// A bundle that does not answer with every requested chapter must not be
// stored half-way: the import behind it would fetch the missing ones itself.
func TestFetchBatchRejectsShortBundle(t *testing.T) {
	h := newBatchHarness(t, 3, "session=abc", nil)
	h.site.bundle = h.site.bundle[:2]

	err := h.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %T %v, want PermanentError", err, err)
	}
	if len(h.site.stored) != 0 {
		t.Errorf("cached %d chapters from a short bundle", len(h.site.stored))
	}
}

// A cache write that fails is infrastructure: retry.
func TestFetchBatchCacheWriteIsTransient(t *testing.T) {
	h := newBatchHarness(t, 2, "session=abc", nil)
	h.site.storeErr = fmt.Errorf("connection refused")

	err := h.run()
	var tr *domain.TransientError
	if !errors.As(err, &tr) {
		t.Fatalf("err = %T %v, want TransientError", err, err)
	}
}
