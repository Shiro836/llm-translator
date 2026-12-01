package fetcher

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/forsen/llm_translator/pkg/scraper"
)

// loadDoc parses a saved page from internal/fetcher/testdata.
func loadDoc(t *testing.T, name string) *goquery.Document {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("open fixture: %v", err)
	}
	defer f.Close()
	doc, err := goquery.NewDocumentFromReader(f)
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	return doc
}

func TestShuhaigeParseListPageFirstPage(t *testing.T) {
	doc := loadDoc(t, "shuhaige/list.html")

	page, err := parseShuhaigeListPage(doc, shuhaigeBase, "58049")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if page.Pages != 125 {
		t.Errorf("pages = %d, want 125", page.Pages)
	}
	if page.TotalChapters != 6249 {
		t.Errorf("total chapters = %d, want 6249", page.TotalChapters)
	}
	if len(page.Entries) != 50 {
		t.Fatalf("entries = %d, want 50", len(page.Entries))
	}

	if page.Title != "修罗武神" {
		t.Errorf("title = %q, want 修罗武神", page.Title)
	}
	if page.Author != "善良的蜜蜂" {
		t.Errorf("author = %q, want 善良的蜜蜂 (the desktop page's first /author/ link is a nav item)", page.Author)
	}
	if page.CoverURL != "https://img.shuhaige.net/58049/17072.jpg" {
		t.Errorf("cover = %q", page.CoverURL)
	}

	first := page.Entries[0]
	if first.Title != "第一章 外门弟子" {
		t.Errorf("first title = %q, want 第一章 外门弟子", first.Title)
	}
	if first.URL != "https://m.shuhaige.net/58049/10417478.html" {
		t.Errorf("first url = %q", first.URL)
	}
	if got := page.Entries[1].Title; got != "第二章 美女长老" {
		t.Errorf("second title = %q", got)
	}
	if got := page.Entries[2].Title; got != "第三章 考核开始（加更1）" {
		t.Errorf("third title = %q", got)
	}
	if got := page.Entries[49].Title; got != "第五十章 掌握玄功（加更34）" {
		t.Errorf("last title = %q", got)
	}
	for _, e := range page.Entries {
		if !strings.HasPrefix(e.URL, "https://m.shuhaige.net/58049/") || !strings.HasSuffix(e.URL, ".html") {
			t.Fatalf("bad url %q for %q", e.URL, e.Title)
		}
	}
}

func TestShuhaigeParseListPageSecondPage(t *testing.T) {
	page, err := parseShuhaigeListPage(loadDoc(t, "shuhaige/list_2.html"), shuhaigeBase, "58049")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if page.Pages != 125 || len(page.Entries) != 50 {
		t.Fatalf("pages=%d entries=%d, want 125/50", page.Pages, len(page.Entries))
	}
	if got := page.Entries[0].Title; got != "第五十一章 界灵罗盘" {
		t.Errorf("first title on page 2 = %q", got)
	}
	if got := page.Entries[0].URL; got != "https://m.shuhaige.net/58049/10417547.html" {
		t.Errorf("first url on page 2 = %q", got)
	}
	if got := page.Entries[49].Title; got != "第一百章 赶尽杀绝" {
		t.Errorf("last title on page 2 = %q", got)
	}
}

// The last page carries site-inserted noise in some titles.
func TestShuhaigeParseListPageStripsSiteSuffix(t *testing.T) {
	page, err := parseShuhaigeListPage(loadDoc(t, "shuhaige/list_125.html"), shuhaigeBase, "58049")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := page.Entries[0].Title; got != "第六千一百九十四章 不讲武德" {
		t.Errorf("title = %q, want the shuhaige.net suffix stripped", got)
	}
	for _, e := range page.Entries {
		if strings.Contains(strings.ToLower(e.Title), "shuhaige") {
			t.Fatalf("title still carries site noise: %q", e.Title)
		}
	}
}

// FetchChapterList must walk every page of the pagination and number the
// chapters by their position in the site's list (1-based, gapless) — chapter
// titles use Chinese numerals and some carry "（加更N）" suffixes, so the title
// is never a source of ordinals.
func TestShuhaigeFetchChapterListPaginates(t *testing.T) {
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.URL.Path)
		page := 1
		switch r.URL.Path {
		case "/77/":
			page = 1
		case "/77_2/":
			page = 2
		case "/77_3/":
			page = 3
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var b strings.Builder
		b.WriteString(`<html><body><div class="detail"><p class="new">最新章节：<a href="/77/999.html">第九章 最新</a></p></div>`)
		b.WriteString(`<div class="caption">【77】&nbsp;共 6 章</div><ul class="read">`)
		for i := range 2 {
			n := (page-1)*2 + i + 1
			fmt.Fprintf(&b, `<li><a href="/77/%d.html">第%d章 标题</a></li>`, 100+n, n)
		}
		b.WriteString(`</ul><div class="pagelist"><span class="pagenum"><select>`)
		for p := 1; p <= 3; p++ {
			sel := ""
			if p == page {
				sel = " selected"
			}
			fmt.Fprintf(&b, `<option value="/77_%d/"%s>p%d</option>`, p, sel, p)
		}
		b.WriteString(`</select></span></div></body></html>`)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(b.String()))
	}))
	defer srv.Close()

	f := &Shuhaige{s: scraper.New(time.Millisecond), base: srv.URL, retries: 1}
	chapters, err := f.FetchChapterList(context.Background(), "77")
	if err != nil {
		t.Fatalf("fetch chapter list: %v", err)
	}
	if len(chapters) != 6 {
		t.Fatalf("got %d chapters, want 6 (3 pages x 2)", len(chapters))
	}
	for i, c := range chapters {
		if c.Ordinal != i+1 {
			t.Fatalf("chapter %d has ordinal %d", i, c.Ordinal)
		}
	}
	if chapters[0].Title != "第1章 标题" {
		t.Errorf("first title = %q", chapters[0].Title)
	}
	if chapters[5].URL != srv.URL+"/77/106.html" {
		t.Errorf("last url = %q", chapters[5].URL)
	}
	want := []string{"/77/", "/77_2/", "/77_3/"}
	if strings.Join(hits, ",") != strings.Join(want, ",") {
		t.Errorf("requested %v, want %v", hits, want)
	}
}

// A page that cannot be fetched must fail loudly instead of silently
// truncating the book (B-24).
func TestShuhaigeFetchChapterListFailsOnMissingPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/77/" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(`<html><body><div class="caption">共 4 章</div><ul class="read">
			<li><a href="/77/101.html">第一章 甲</a></li></ul>
			<div class="pagelist"><span class="pagenum"><select>
			<option value="/77_1/" selected>p1</option><option value="/77_2/">p2</option>
			</select></span></div></body></html>`))
	}))
	defer srv.Close()

	f := &Shuhaige{s: scraper.New(time.Millisecond), base: srv.URL, retries: 1}
	if _, err := f.FetchChapterList(context.Background(), "77"); err == nil {
		t.Fatal("expected an error when page 2 cannot be fetched")
	}
}

// The site name is injected into random chapter titles of random responses,
// as a prefix or a suffix (observed live 2026-08-17).
func TestCleanShuhaigeTitle(t *testing.T) {
	cases := map[string]string{
		"第六千一百九十四章 不讲武德 shuhaige.net": "第六千一百九十四章 不讲武德",
		"shuhaige.net 第一百六十章 胜负已分":    "第一百六十章 胜负已分",
		"  第一章 外门弟子  ":                "第一章 外门弟子",
		"第二章 美女长老 m.shuhaige.net":     "第二章 美女长老",
	}
	for in, want := range cases {
		if got := cleanShuhaigeTitle(in); got != want {
			t.Errorf("cleanShuhaigeTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

// The site sometimes answers with a page where an anchor's whole text is
// replaced by its domain. That page must be re-fetched, not turned into a
// chapter with no title (and not silently dropped).
func TestShuhaigeFetchChapterListRetriesGarbledPage(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		title := "第一章 甲"
		if requests == 1 {
			title = "shuhaige.net"
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<html><body><div class="caption">共 1 章</div><ul class="read">
			<li><a href="/77/101.html">%s</a></li></ul></body></html>`, title)
	}))
	defer srv.Close()

	f := &Shuhaige{s: scraper.New(time.Millisecond), base: srv.URL, retries: 3}
	chapters, err := f.FetchChapterList(context.Background(), "77")
	if err != nil {
		t.Fatalf("fetch chapter list: %v", err)
	}
	if requests != 2 {
		t.Errorf("made %d requests, want 2 (one garbled, one clean)", requests)
	}
	if len(chapters) != 1 || chapters[0].Title != "第一章 甲" {
		t.Fatalf("got %+v", chapters)
	}
}

func TestShuhaigeFetchChapterListFailsOnPersistentlyGarbledPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<html><body><div class="caption">共 1 章</div><ul class="read">
			<li><a href="/77/101.html">shuhaige.net</a></li></ul></body></html>`)
	}))
	defer srv.Close()

	f := &Shuhaige{s: scraper.New(time.Millisecond), base: srv.URL, retries: 3}
	_, err := f.FetchChapterList(context.Background(), "77")
	if err == nil {
		t.Fatal("expected an error, got a chapter list with a titleless chapter")
	}
	if !strings.Contains(err.Error(), "no title") {
		t.Errorf("error = %v, want it to name the problem", err)
	}
}

func TestShuhaigeParseChapterPage(t *testing.T) {
	title, paras, next := parseShuhaigeChapterPage(loadDoc(t, "shuhaige/chapter1.html"), "https://m.shuhaige.net")

	if title != "第一章 外门弟子" {
		t.Errorf("title = %q", title)
	}
	if len(paras) < 30 {
		t.Fatalf("got %d paragraphs, want the whole subpage", len(paras))
	}
	if paras[0] != "夜，圆月高挂，繁星点点。" {
		t.Errorf("first paragraph = %q", paras[0])
	}
	for _, p := range paras {
		if strings.Contains(p, "shuhaige") || strings.Contains(p, "书海阁") ||
			strings.Contains(p, "点击下一页") || strings.Contains(p, "本小章还未完") {
			t.Fatalf("ad/navigation line kept: %q", p)
		}
	}
	if next != "https://m.shuhaige.net/58049/10417478_2.html" {
		t.Errorf("next subpage = %q", next)
	}
}

func TestShuhaigeParseChapterLastSubpageHasNoNext(t *testing.T) {
	title, paras, next := parseShuhaigeChapterPage(loadDoc(t, "shuhaige/chapter1_2.html"), "https://m.shuhaige.net")
	if title != "第一章 外门弟子" {
		t.Errorf("title = %q", title)
	}
	if next != "" {
		t.Errorf("next = %q, want empty (the pager links the next chapter, not a subpage)", next)
	}
	if len(paras) == 0 {
		t.Fatal("no paragraphs on the second subpage")
	}
	last := paras[len(paras)-1]
	if strings.Contains(last, "shuhaige") {
		t.Fatalf("trailing ad kept: %q", last)
	}
}
