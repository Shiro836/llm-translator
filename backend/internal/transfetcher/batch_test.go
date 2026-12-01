package transfetcher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/forsen/llm_translator/internal/pagecache"
)

// §3.17: every test here talks to an httptest server or to the saved bundle in
// testdata. NOTHING in the suite may reach ifreedom.su — the operator's
// account throttles, and the mechanism is already verified.

// batchFixture is the real "Скачать" bundle (2 chapters, trimmed).
func batchFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/ifreedom_batch_download.html")
	if err != nil {
		t.Fatalf("read bundle fixture: %v", err)
	}
	return b
}

const (
	fixtureID1 = "1913572"
	fixtureID2 = "1913573"
)

// bookPageHTML is a minimal ifreedom book page: the "Скачать" tab carries the
// batch size, the chapter list carries the post ids.
func bookPageHTML(countDownload string) string {
	tab := ""
	if countDownload != "" {
		tab = `<div data-name="Скачать" data-countdownload="` + countDownload + `">Суточный лимит: 100 / 2000</div>`
	}
	return `<html><body><div class="book-info"><h1>Книга</h1>` + tab + `
<div class="chapterlinks">
  <div class="chapterinfo"><a data-id="` + fixtureID2 + `" href="https://ifreedom.su/kniga/glava-2-x/">Глава 2. Сын Цинван, родители и братья</a></div>
  <div class="chapterinfo"><a data-id="` + fixtureID1 + `" href="https://ifreedom.su/kniga/glava-1-x/">Глава 1. Бессмертный клан, улучшение духовного корня</a></div>
</div></div></body></html>`
}

// batchServer is an httptest stand-in for the site's download flow.
type batchServer struct {
	srv *httptest.Server

	countDownload string // data-countdownload on the book page ("" = no tab)
	captchaBody   string // non-empty = the precheck demands a captcha
	bundle        []byte
	disposition   string

	precheckCalls int
	downloadCalls int
	gotIDs        []string
	gotType       string
	gotCookies    []string
}

func newBatchServer(t *testing.T, s *batchServer) (*Ifreedom, *batchServer) {
	t.Helper()
	if s.disposition == "" {
		s.disposition = `attachment; filename=kniga_1-2.html`
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/kniga/", func(w http.ResponseWriter, r *http.Request) {
		s.gotCookies = append(s.gotCookies, r.Header.Get("Cookie"))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, bookPageHTML(s.countDownload))
	})
	mux.HandleFunc("/wp-admin/admin-ajax.php", func(w http.ResponseWriter, r *http.Request) {
		s.precheckCalls++
		s.gotCookies = append(s.gotCookies, r.Header.Get("Cookie"))
		if err := r.ParseForm(); err != nil {
			t.Errorf("precheck form: %v", err)
		}
		if got := r.FormValue("action"); got != "checkecaptchadownload" {
			t.Errorf("precheck action = %q", got)
		}
		fmt.Fprint(w, s.captchaBody)
	})
	mux.HandleFunc("/skachat-glavy/", func(w http.ResponseWriter, r *http.Request) {
		s.downloadCalls++
		s.gotCookies = append(s.gotCookies, r.Header.Get("Cookie"))
		if err := r.ParseForm(); err != nil {
			t.Errorf("download form: %v", err)
		}
		s.gotIDs = r.Form["download[]"]
		s.gotType = r.FormValue("type")
		if s.disposition != "-" {
			w.Header().Set("Content-Disposition", s.disposition)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(s.bundle)
	})

	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)

	site, err := newIfreedomAt(s.srv.URL, time.Millisecond)
	if err != nil {
		t.Fatalf("build test site: %v", err)
	}
	return site, s
}

func (s *batchServer) bookURL() string { return s.srv.URL + "/kniga/" }

// ---- chapter list ids (§3.17: the batch is addressed by post id) ----

func TestIfreedomChapterListCarriesPostIDs(t *testing.T) {
	p := parseFixture(t, "ifreedom_book.html")

	list, err := parseIfreedomChapterList(p)
	if err != nil {
		t.Fatalf("parse chapter list: %v", err)
	}
	last := list[len(list)-1]
	if last.Number != 6752 {
		t.Fatalf("last.Number = %d, want 6752", last.Number)
	}
	if last.ID != "2040151" {
		t.Errorf("last.ID = %q, want 2040151 (a[data-id])", last.ID)
	}
	for _, c := range list {
		if c.ID == "" {
			t.Fatalf("chapter %d has no post id", c.Number)
		}
	}
}

// ---- the bundle parser ----

func TestIfreedomParsesDownloadBundle(t *testing.T) {
	chapters, err := parseIfreedomBatch(batchFixture(t), []string{fixtureID1, fixtureID2})
	if err != nil {
		t.Fatalf("parse bundle: %v", err)
	}
	if len(chapters) != 2 {
		t.Fatalf("chapters = %d, want 2", len(chapters))
	}
	if chapters[0].Title != "Глава 1. Бессмертный клан, улучшение духовного корня" {
		t.Errorf("chapters[0].Title = %q", chapters[0].Title)
	}
	if chapters[1].Title != "Глава 2. Сын Цинван, родители и братья" {
		t.Errorf("chapters[1].Title = %q", chapters[1].Title)
	}

	first := strings.Split(chapters[0].Text, "\n\n")
	if len(first) < 5 {
		t.Fatalf("chapter 1 paragraphs = %d, want >= 5", len(first))
	}
	if first[0] != "Уезд Чистой Реки, посёлок клана Чэнь." {
		t.Errorf("chapter 1 first paragraph = %q", first[0])
	}
	second := strings.Split(chapters[1].Text, "\n\n")
	if second[0] != "Как только он сделал свой выбор, Колокол Матери и Дитя вновь загудел." {
		t.Errorf("chapter 2 first paragraph = %q", second[0])
	}

	// The reader controls and the table of contents are not chapter text, and
	// chapter 1 must stop where chapter 2 starts.
	for _, bad := range []string{"Оглавление", "Ночной режим", "Размер шрифта", "Колокол Матери"} {
		if strings.Contains(chapters[0].Text, bad) {
			t.Errorf("chapter 1 text leaked %q", bad)
		}
	}
	// Entities are decoded, tags are gone (same normalisation as FetchChapter).
	for _, ch := range chapters {
		if strings.Contains(ch.Text, "&#") || strings.Contains(ch.Text, "<p>") {
			t.Errorf("chapter %q kept markup: %.120q", ch.Title, ch.Text)
		}
	}
}

func TestIfreedomBundleReportsMissingAndUnknownIDs(t *testing.T) {
	// One id that the bundle does not contain.
	_, err := parseIfreedomBatch(batchFixture(t), []string{fixtureID1, fixtureID2, "999"})
	if err == nil {
		t.Fatal("want an error when the bundle misses a requested chapter")
	}
	if !strings.Contains(err.Error(), "999") {
		t.Errorf("error does not name the missing id: %v", err)
	}

	// The bundle carries a chapter that was never asked for.
	_, err = parseIfreedomBatch(batchFixture(t), []string{fixtureID1})
	if err == nil {
		t.Fatal("want an error when the bundle contains chapters that were not requested")
	}
	if !strings.Contains(err.Error(), fixtureID2) {
		t.Errorf("error does not name the unknown id: %v", err)
	}
}

// B-55: the "reading too fast" stub can come back instead of the bundle.
func TestIfreedomBundleRateLimitStub(t *testing.T) {
	stub := []byte(`<html><body><h2 id="1913572">Глава 1</h2><p>Вы слишком быстро читаете. Подождите немного.</p></body></html>`)
	_, err := parseIfreedomBatch(stub, []string{fixtureID1})
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
}

// ---- BatchSize ----

func TestIfreedomBatchSize(t *testing.T) {
	site, srv := newBatchServer(t, &batchServer{countDownload: "100"})

	n, err := site.BatchSize(context.Background(), srv.bookURL(), Credentials{Cookie: "session=x"})
	if err != nil {
		t.Fatalf("BatchSize: %v", err)
	}
	if n != 100 {
		t.Errorf("BatchSize = %d, want 100", n)
	}
	if len(srv.gotCookies) == 0 || srv.gotCookies[0] != "session=x" {
		t.Errorf("the book page was fetched with cookies %v", srv.gotCookies)
	}
}

func TestIfreedomBatchSizeZeroIsSubscriptionError(t *testing.T) {
	for _, count := range []string{"0", ""} {
		site, srv := newBatchServer(t, &batchServer{countDownload: count})
		_, err := site.BatchSize(context.Background(), srv.bookURL(), Credentials{Cookie: "session=x"})
		if !errors.Is(err, ErrSubscriptionRequired) {
			t.Fatalf("data-countdownload=%q: err = %v, want ErrSubscriptionRequired", count, err)
		}
	}
}

// ---- FetchChapterBatch ----

func TestIfreedomFetchChapterBatch(t *testing.T) {
	site, srv := newBatchServer(t, &batchServer{countDownload: "100", bundle: batchFixture(t)})

	chapters, err := site.FetchChapterBatch(context.Background(), srv.bookURL(),
		[]string{fixtureID1, fixtureID2}, Credentials{Cookie: "session=x"})
	if err != nil {
		t.Fatalf("FetchChapterBatch: %v", err)
	}
	if len(chapters) != 2 {
		t.Fatalf("chapters = %d, want 2", len(chapters))
	}
	if !strings.HasPrefix(chapters[0].Text, "Уезд Чистой Реки") {
		t.Errorf("chapters[0].Text = %.60q", chapters[0].Text)
	}
	// One captcha precheck and one download — 2 requests for 2 chapters.
	if srv.precheckCalls != 1 || srv.downloadCalls != 1 {
		t.Errorf("precheck=%d download=%d, want 1 and 1", srv.precheckCalls, srv.downloadCalls)
	}
	if strings.Join(srv.gotIDs, ",") != fixtureID1+","+fixtureID2 {
		t.Errorf("download[] = %v", srv.gotIDs)
	}
	if srv.gotType != "HTML" {
		t.Errorf("type = %q, want HTML", srv.gotType)
	}
	for i, c := range srv.gotCookies {
		if c != "session=x" {
			t.Errorf("request %d went out with cookie %q", i, c)
		}
	}
}

func TestIfreedomFetchChapterBatchCaptcha(t *testing.T) {
	site, srv := newBatchServer(t, &batchServer{
		countDownload: "100",
		bundle:        batchFixture(t),
		captchaBody:   `<form class="wpcf7-form"><input name="captcha"></form>`,
	})

	_, err := site.FetchChapterBatch(context.Background(), srv.bookURL(),
		[]string{fixtureID1}, Credentials{Cookie: "session=x"})
	if !errors.Is(err, ErrCaptchaRequired) {
		t.Fatalf("err = %v, want ErrCaptchaRequired", err)
	}
	if srv.downloadCalls != 0 {
		t.Errorf("the download ran although the precheck demanded a captcha (%d calls)", srv.downloadCalls)
	}
}

func TestIfreedomFetchChapterBatchRateLimited(t *testing.T) {
	site, srv := newBatchServer(t, &batchServer{
		countDownload: "100",
		bundle:        []byte(`<html><body><h2 id="1913572">Глава 1</h2><p>Вы слишком быстро читаете.</p></body></html>`),
	})

	_, err := site.FetchChapterBatch(context.Background(), srv.bookURL(),
		[]string{fixtureID1}, Credentials{Cookie: "session=x"})
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
}

// A page instead of a file download (no content-disposition) is the site
// refusing — it must not be parsed as a bundle.
func TestIfreedomFetchChapterBatchWithoutAttachment(t *testing.T) {
	site, srv := newBatchServer(t, &batchServer{
		countDownload: "100",
		disposition:   "-",
		bundle:        []byte(`<html><body><p>Для скачивания глав оформите подписку</p></body></html>`),
	})

	_, err := site.FetchChapterBatch(context.Background(), srv.bookURL(),
		[]string{fixtureID1}, Credentials{Cookie: "session=x"})
	if err == nil {
		t.Fatal("want an error when the site answers with a page instead of a download")
	}
	if !errors.Is(err, ErrSubscriptionRequired) {
		t.Errorf("err = %v, want ErrSubscriptionRequired", err)
	}
}

// Without a cookie the bulk download is refused before any request goes out —
// anonymously the site serves nothing usable (no fallback).
func TestIfreedomFetchChapterBatchNeedsCookie(t *testing.T) {
	site, srv := newBatchServer(t, &batchServer{countDownload: "100", bundle: batchFixture(t)})

	_, err := site.FetchChapterBatch(context.Background(), srv.bookURL(), []string{fixtureID1}, Credentials{})
	if err == nil {
		t.Fatal("want an error without a session cookie")
	}
	if srv.precheckCalls != 0 || srv.downloadCalls != 0 {
		t.Errorf("requests went out anyway: precheck=%d download=%d", srv.precheckCalls, srv.downloadCalls)
	}
}

// The production site really implements the optional interface.
func TestIfreedomIsABatchDownloader(t *testing.T) {
	var _ BatchDownloader = NewIfreedom()
}

// ---- the cache in front of a batch-capable site ----

// batchCountingSite is countingSite plus the optional bulk download.
type batchCountingSite struct {
	countingSite
	batchCalls int
	bundle     []Chapter
}

func (s *batchCountingSite) BatchSize(context.Context, string, Credentials) (int, error) {
	return 100, nil
}

func (s *batchCountingSite) FetchChapterBatch(_ context.Context, _ string, ids []string, _ Credentials) ([]Chapter, error) {
	s.batchCalls++
	return s.bundle, nil
}

// WithCache must advertise the bulk download only for a site that has one —
// otherwise the import would build batch jobs for a site that cannot serve
// them.
func TestWithCacheKeepsBatchCapability(t *testing.T) {
	cached, _, _ := testCached(t)
	if _, ok := any(cached).(BatchDownloader); ok {
		t.Error("a cached site without a bulk download claims to be a BatchDownloader")
	}

	inner := &batchCountingSite{bundle: []Chapter{{Title: "Глава 1", Text: "Первый абзац."}}}
	repo := newFakeRepo()
	cache := pagecache.New(repo, slog.New(slog.NewTextHandler(io.Discard, nil)))
	wrapped := WithCache(inner, cache)

	bd, ok := wrapped.(BatchDownloader)
	if !ok {
		t.Fatal("the cached site dropped the bulk download of its inner site")
	}
	chapters, err := bd.FetchChapterBatch(context.Background(), "https://ifreedom.su/k/", []string{"1"}, Credentials{Cookie: "c"})
	if err != nil {
		t.Fatalf("FetchChapterBatch: %v", err)
	}
	if len(chapters) != 1 || inner.batchCalls != 1 {
		t.Errorf("chapters = %d, inner calls = %d", len(chapters), inner.batchCalls)
	}
}

// §3.17: what the bulk download stores is exactly what the per-chapter import
// reads — the chapter comes back from the cache without a single request.
func TestCachedSiteStoreChapterServesTheImport(t *testing.T) {
	cached, inner, _ := testCached(t)
	const url = "https://ifreedom.su/k/glava-1-nachalo/"
	creds := Credentials{Cookie: "session=abc"}

	writer, ok := any(cached).(ChapterCacheWriter)
	if !ok {
		t.Fatal("the cached site cannot store a chapter")
	}
	want := &Chapter{Title: "Глава 1. Начало", Text: "Первый абзац.\n\nВторой абзац."}
	if err := writer.StoreChapter(context.Background(), url, creds, want); err != nil {
		t.Fatalf("StoreChapter: %v", err)
	}

	got, err := cached.FetchChapter(context.Background(), url, creds)
	if err != nil {
		t.Fatalf("FetchChapter: %v", err)
	}
	if inner.chapterCalls != 0 {
		t.Errorf("the site was fetched %d time(s) although the chapter was in the cache", inner.chapterCalls)
	}
	if got.Title != want.Title || got.Text != want.Text {
		t.Errorf("got %+v, want %+v", got, want)
	}

	// Another session must not read it: the cookie fingerprint is part of the
	// key (a chapter fetched anonymously is silently cut).
	if _, err := cached.FetchChapter(context.Background(), url, Credentials{Cookie: "other"}); err != nil {
		t.Fatalf("FetchChapter with another session: %v", err)
	}
	if inner.chapterCalls != 1 {
		t.Errorf("inner calls = %d, want 1 (the other session must fetch)", inner.chapterCalls)
	}
}
