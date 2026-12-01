package fetcher

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/forsen/llm_translator/pkg/scraper"
)

type Shuhaige struct {
	s *scraper.Scraper
	// base is the mobile site (chapter list + chapter pages), desktopBase the
	// desktop one (book metadata). Both are fields so tests can point the
	// fetcher at an httptest server.
	base        string
	desktopBase string
	// retries is the per-page retry count of the list/chapter fetches (tests
	// set it to 1 so a deliberately missing page fails immediately).
	retries int
}

const (
	shuhaigeBase        = "https://m.shuhaige.net"
	shuhaigeDesktopBase = "https://www.shuhaige.net"
)

func NewShuhaige() *Shuhaige {
	return &Shuhaige{
		s:           scraper.NewWithReferer(300*time.Millisecond, shuhaigeBase+"/"),
		base:        shuhaigeBase,
		desktopBase: shuhaigeDesktopBase,
		retries:     3,
	}
}

func (f *Shuhaige) ID() string   { return "shuhaige" }
func (f *Shuhaige) Name() string { return "Shuhaige" }

func (f *Shuhaige) SearchBooks(ctx context.Context, query string) ([]BookMeta, error) {
	// Shuhaige requires a session cookie — GET the page first, then POST.
	f.s.FetchDoc(ctx, f.base+"/search.html")

	doc, err := f.s.PostForm(ctx, f.base+"/search.html", map[string]string{
		"searchkey": query,
	})
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}

	var books []BookMeta
	doc.Find("ul li").Each(func(_ int, s *goquery.Selection) {
		// Title + bookID from p.bookname a
		link := s.Find("p.bookname a").First()
		title := strings.TrimSpace(link.Text())
		href, _ := link.Attr("href")
		if title == "" || href == "" {
			return
		}
		bookID := extractShuhaigeBookID(href)
		if bookID == "" {
			return
		}

		cover, _ := s.Find("img").First().Attr("src")
		author := strings.TrimSpace(s.Find("p.data a[href*='/author/']").First().Text())
		desc := strings.TrimSpace(s.Find("p.intro").First().Text())

		books = append(books, BookMeta{
			BookID:      bookID,
			Title:       title,
			Author:      author,
			Description: desc,
			CoverURL:    cover,
		})
	})

	return books, nil
}

func (f *Shuhaige) FetchBookMeta(ctx context.Context, bookID string) (*BookMeta, error) {
	// The desktop page is only used for the description; title, author and
	// cover come from the mobile list page (B-27).
	doc, err := f.s.FetchDoc(ctx, fmt.Sprintf("%s/shu_%s.html", f.desktopBase, bookID))
	if err != nil {
		return nil, fmt.Errorf("fetch book page: %w", err)
	}

	var descParts []string
	doc.Find(".bookright p").Each(func(_ int, s *goquery.Selection) {
		text := strings.TrimSpace(s.Text())
		if len(text) > 20 {
			descParts = append(descParts, text)
		}
	})
	desc := strings.Join(descParts, "\n")

	// Chapter count, title, author and cover come from the first list page —
	// walking all 125 list pages of a long book just to count them is not
	// worth 125 requests.
	listDoc, err := f.s.FetchDoc(ctx, f.listPageURL(bookID, 1))
	if err != nil {
		return nil, fmt.Errorf("fetch chapter list page 1: %w", err)
	}
	list, err := parseShuhaigeListPage(listDoc, f.base, bookID)
	if err != nil {
		return nil, fmt.Errorf("parse chapter list page 1: %w", err)
	}

	return &BookMeta{
		BookID:        bookID,
		Title:         list.Title,
		Author:        list.Author,
		Description:   desc,
		CoverURL:      list.CoverURL,
		TotalChapters: list.TotalChapters,
	}, nil
}

// shuhaigeListPage is one page of the mobile chapter list (`/<bookID>/`,
// `/<bookID>_N/`).
type shuhaigeListPage struct {
	// Title, Author and CoverURL come from the div.detail header of the list
	// page. The desktop book page is not a usable source for the author: its
	// first `/author/` link is a navigation item ("写作榜"), not the writer.
	Title    string
	Author   string
	CoverURL string
	// Entries are the chapter links of this page, in site order. Ordinal is
	// not set here — it is the position in the whole list (see FetchChapterList).
	Entries []ChapterMeta
	// Pages is the number of list pages, taken from the pagination <select>.
	Pages int
	// TotalChapters is the count the site prints in the caption ("共 N 章").
	TotalChapters int
}

// errShuhaigeGarbled marks a response the site mangled (see cleanShuhaigeTitle);
// re-fetching the same page usually returns a clean one.
var errShuhaigeGarbled = errors.New("garbled shuhaige page")

// parseShuhaigeListPage reads one chapter-list page. Chapter numbers are NOT
// derived from the titles: they use Chinese numerals and carry suffixes like
// "（加更12）", so any digit scan picks up the wrong number (B-24). The list
// order on the site is the chapter order.
func parseShuhaigeListPage(doc *goquery.Document, base, bookID string) (shuhaigeListPage, error) {
	var page shuhaigeListPage

	detail := doc.Find(".detail").First()
	page.Title = cleanShuhaigeTitle(detail.Find("p.name strong").First().Text())
	page.Author = strings.TrimSpace(detail.Find("p.author a[href*='/author/']").First().Text())
	page.CoverURL, _ = detail.Find("img").First().Attr("src")

	prefix := "/" + bookID + "/"
	var parseErr error
	// Only ul.read holds the chapter list; the "latest chapter" link in
	// div.detail and the site's cross-promo links live outside it.
	doc.Find("ul.read li a").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		href, ok := s.Attr("href")
		if !ok || !strings.Contains(href, prefix) || !strings.HasSuffix(href, ".html") {
			parseErr = fmt.Errorf("chapter list entry with unexpected href %q", href)
			return false
		}
		title := cleanShuhaigeTitle(s.Text())
		if title == "" {
			// Randomly, the site replaces an anchor's whole text with its
			// domain (observed live: raw text "shuhaige.net"). The next
			// response for the same page usually has the real title.
			parseErr = fmt.Errorf("%w: chapter list entry with no title (href %q, raw %q)",
				errShuhaigeGarbled, href, strings.TrimSpace(s.Text()))
			return false
		}
		page.Entries = append(page.Entries, ChapterMeta{Title: title, URL: shuhaigeAbsURL(base, href)})
		return true
	})
	if parseErr != nil {
		return shuhaigeListPage{}, parseErr
	}
	if len(page.Entries) == 0 {
		return shuhaigeListPage{}, fmt.Errorf("no chapters in list page (ul.read empty or gone)")
	}

	// Pagination: <select> of "第1 - 50章" options, one per page. A book short
	// enough to fit on one page has no select at all.
	options := doc.Find(".pagelist select option")
	page.Pages = options.Length()
	if page.Pages == 0 {
		page.Pages = 1
	}

	caption := doc.Find(".caption").First().Text()
	total, err := parseShuhaigeChapterCount(caption)
	if err != nil {
		return shuhaigeListPage{}, err
	}
	page.TotalChapters = total

	return page, nil
}

var shuhaigeCountRe = regexp.MustCompile(`共\s*(\d+)\s*章`)

func parseShuhaigeChapterCount(caption string) (int, error) {
	m := shuhaigeCountRe.FindStringSubmatch(caption)
	if m == nil {
		return 0, fmt.Errorf("chapter count missing from list caption %q", strings.TrimSpace(caption))
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, fmt.Errorf("chapter count %q: %w", m[1], err)
	}
	return n, nil
}

// shuhaigeNoiseRe matches the site name shuhaige sprinkles into chapter titles.
// It is inserted at random, sometimes as a suffix ("第六千一百九十四章 不讲武德
// shuhaige.net"), sometimes as a prefix ("shuhaige.net 第一百六十章 胜负已分"),
// and only into some titles of some responses — so it must be removed
// wherever it sits, not cut off at.
var shuhaigeNoiseRe = regexp.MustCompile(`(?i)\s*(?:https?://)?(?:[\w-]+\.)*shuhaige(?:\.net)?[\w./-]*\s*`)

func cleanShuhaigeTitle(raw string) string {
	title := shuhaigeNoiseRe.ReplaceAllString(strings.TrimSpace(raw), " ")
	return strings.TrimSpace(strings.Join(strings.Fields(title), " "))
}

func (f *Shuhaige) listPageURL(bookID string, page int) string {
	if page <= 1 {
		return fmt.Sprintf("%s/%s/", f.base, bookID)
	}
	return fmt.Sprintf("%s/%s_%d/", f.base, bookID, page)
}

func shuhaigeAbsURL(base, href string) string {
	if strings.HasPrefix(href, "http") {
		return href
	}
	return base + href
}

// fetchListPage fetches and parses one list page, re-fetching it while the
// site answers with a mangled response (up to f.retries attempts).
func (f *Shuhaige) fetchListPage(ctx context.Context, bookID string, page int) (shuhaigeListPage, error) {
	var lastErr error
	for range max(f.retries, 1) {
		doc, err := f.s.FetchDocRetry(ctx, f.listPageURL(bookID, page), f.retries)
		if err != nil {
			return shuhaigeListPage{}, fmt.Errorf("fetch: %w", err)
		}
		parsed, err := parseShuhaigeListPage(doc, f.base, bookID)
		if err == nil {
			return parsed, nil
		}
		if !errors.Is(err, errShuhaigeGarbled) {
			return shuhaigeListPage{}, fmt.Errorf("parse: %w", err)
		}
		lastErr = err
	}
	return shuhaigeListPage{}, fmt.Errorf("parse: %w", lastErr)
}

func (f *Shuhaige) FetchChapterList(ctx context.Context, bookID string) ([]ChapterMeta, error) {
	var chapters []ChapterMeta

	pages := 1
	for page := 1; page <= pages; page++ {
		parsed, err := f.fetchListPage(ctx, bookID, page)
		if err != nil {
			return nil, fmt.Errorf("chapter list page %d/%d: %w", page, pages, err)
		}
		if page == 1 {
			pages = parsed.Pages
		}
		for _, e := range parsed.Entries {
			chapters = append(chapters, ChapterMeta{
				Ordinal: len(chapters) + 1,
				Title:   e.Title,
				URL:     e.URL,
			})
		}
	}

	return chapters, nil
}

// parseShuhaigeChapterPage returns the chapter title, its paragraphs and the
// URL of the next *subpage* (long chapters are split across `_2.html`,
// `_3.html`; the last subpage links the next chapter instead).
func parseShuhaigeChapterPage(doc *goquery.Document, base string) (title string, paragraphs []string, nextURL string) {
	title = cleanShuhaigeTitle(doc.Find("h1").First().Text())

	content := doc.Find(".content").First()
	content.Find("script, style, ins, .ads, .ad").Remove()
	content.Find("p").Each(func(_ int, s *goquery.Selection) {
		text := strings.TrimSpace(s.Text())
		if text == "" || text == "\u00a0" {
			return
		}
		if isShuhaigeNoise(text) {
			return
		}
		paragraphs = append(paragraphs, text)
	})

	doc.Find(".pager a").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		if strings.TrimSpace(s.Text()) != "下一页" {
			return true
		}
		href, ok := s.Attr("href")
		if !ok || !strings.HasSuffix(href, ".html") {
			return true
		}
		if strings.HasPrefix(href, "http") {
			nextURL = href
		} else {
			nextURL = base + href
		}
		return false
	})

	return title, paragraphs, nextURL
}

// isShuhaigeNoise matches the site's own navigation/ad paragraphs inside
// .content.
func isShuhaigeNoise(text string) bool {
	for _, marker := range []string{
		"本小章还未完",
		"点击下一页",
		"这章没有结束",
		"请点击下一页继续阅读",
		"shuhaige",
		"书海阁",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func (f *Shuhaige) FetchChapter(ctx context.Context, chapterURL string) (*RawChapter, error) {
	var title string
	var allParagraphs []string
	currentURL := chapterURL

	// Follow pagination within the chapter (some chapters are split across
	// subpages).
	for range 10 {
		doc, err := f.s.FetchDocRetry(ctx, currentURL, f.retries)
		if err != nil {
			return nil, fmt.Errorf("fetch chapter page: %w", err)
		}

		pageTitle, paragraphs, nextURL := parseShuhaigeChapterPage(doc, f.base)
		if title == "" {
			title = pageTitle
		}
		allParagraphs = append(allParagraphs, paragraphs...)

		if nextURL == "" || nextURL == currentURL {
			break
		}
		currentURL = nextURL
	}

	content := strings.Join(allParagraphs, "\n\n")
	if content == "" {
		return nil, fmt.Errorf("empty chapter content at %s", chapterURL)
	}

	return &RawChapter{Title: title, Content: content}, nil
}

func extractShuhaigeBookID(raw string) string {
	raw = strings.TrimSuffix(raw, "/")
	parts := strings.Split(raw, "/")
	for _, p := range parts {
		if p != "" && p[0] >= '0' && p[0] <= '9' {
			return strings.Split(p, "_")[0]
		}
	}
	return ""
}
