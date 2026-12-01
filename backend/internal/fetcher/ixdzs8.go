package fetcher

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/forsen/llm_translator/pkg/browser"
	"github.com/forsen/llm_translator/pkg/scraper"
)

type Ixdzs8 struct {
	s *scraper.Scraper
	b *browser.Browser
}

func NewIxdzs8(b *browser.Browser) *Ixdzs8 {
	return &Ixdzs8{
		s: scraper.New(300 * time.Millisecond),
		b: b,
	}
}

func (f *Ixdzs8) ID() string   { return "ixdzs8" }
func (f *Ixdzs8) Name() string { return "Ixdzs8" }

func (f *Ixdzs8) SearchBooks(ctx context.Context, query string) ([]BookMeta, error) {
	url := fmt.Sprintf("https://ixdzs8.com/bsearch?q=%s", query)
	doc, err := f.s.FetchDoc(ctx, url)
	if err != nil {
		doc, err = f.b.FetchDocWait(ctx, url, "ul.u-list")
	}
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}

	return parseIxdzs8Search(doc), nil
}

// parseIxdzs8Search reads the /bsearch result list.
func parseIxdzs8Search(doc *goquery.Document) []BookMeta {
	var books []BookMeta
	doc.Find("ul.u-list li.burl").Each(func(_ int, s *goquery.Selection) {
		path, _ := s.Attr("data-url")
		if path == "" {
			path, _ = s.Find(".l-info h3 a").Attr("href")
		}
		name := strings.TrimSpace(s.Find("h3 a").First().Text())
		cover, _ := s.Find(".l-img img").Attr("src")
		if path == "" || name == "" {
			return
		}

		bookID := extractIxdzs8BookID(path)
		if bookID == "" {
			return
		}

		if cover != "" && !strings.HasPrefix(cover, "http") {
			cover = "https://ixdzs8.com" + cover
		}

		author := strings.TrimSpace(s.Find("p a.bauthor").Text())

		books = append(books, BookMeta{
			BookID:   bookID,
			Title:    name,
			Author:   author,
			CoverURL: cover,
		})
	})

	return books
}

func (f *Ixdzs8) FetchBookMeta(ctx context.Context, bookID string) (*BookMeta, error) {
	doc, err := f.s.FetchDoc(ctx, fmt.Sprintf("https://ixdzs8.com/read/%s/", bookID))
	if err != nil {
		return nil, fmt.Errorf("fetch book page: %w", err)
	}

	meta, bid := parseIxdzs8Book(doc, bookID)
	totalChapters := 0
	if bid != "" {
		chapters, err := f.fetchChapterListJSON(ctx, bid)
		if err == nil {
			totalChapters = len(chapters)
		}
	}

	meta.TotalChapters = totalChapters
	return meta, nil
}

// parseIxdzs8Book reads the book page: metadata plus the site's internal bid
// (the value the chapter-list JSON endpoint wants).
func parseIxdzs8Book(doc *goquery.Document, bookID string) (*BookMeta, string) {
	novel := doc.Find("div.novel")
	title := strings.TrimSpace(novel.Find(".n-text h1").First().Text())
	cover, _ := novel.Find(".n-img img").First().Attr("src")
	if cover != "" && !strings.HasPrefix(cover, "http") {
		cover = "https://ixdzs8.com" + cover
	}

	intro := doc.Find("p#intro.pintro").First()
	intro.Find("span.icon").Remove()
	summary := strings.TrimSpace(intro.Text())

	author := strings.TrimSpace(novel.Find(".n-text p a.bauthor").First().Text())

	bid, _ := doc.Find("#bid").Attr("value")
	return &BookMeta{
		BookID:      bookID,
		Title:       title,
		Author:      author,
		Description: summary,
		CoverURL:    cover,
	}, bid
}

func (f *Ixdzs8) FetchChapterList(ctx context.Context, bookID string) ([]ChapterMeta, error) {
	url := fmt.Sprintf("https://ixdzs8.com/read/%s/", bookID)
	doc, err := f.s.FetchDoc(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("fetch book page: %w", err)
	}

	// Try JSON API first
	bid, _ := doc.Find("#bid").Attr("value")
	if bid != "" {
		chapters, err := f.fetchChapterListJSON(ctx, bid)
		if err == nil && len(chapters) > 0 {
			return chapters, nil
		}
	}

	// Fallback: use browser to render the page with JS-loaded chapter list
	doc, err = f.b.FetchDocWait(ctx, url, "#chapterlist")
	if err != nil {
		return nil, fmt.Errorf("fetch chapters (browser): %w", err)
	}

	return f.parseChapterListFromDoc(doc), nil
}

type ixdzs8ChapterResponse struct {
	Rs   int `json:"rs"`
	Data []struct {
		Title    string `json:"title"`
		Ordernum string `json:"ordernum"`
		Ctype    string `json:"ctype"`
	} `json:"data"`
}

func (f *Ixdzs8) fetchChapterListJSON(ctx context.Context, bid string) ([]ChapterMeta, error) {
	body, err := f.s.PostFormRaw(ctx, "https://ixdzs8.com/novel/clist/", map[string]string{"bid": bid})
	if err != nil {
		return nil, fmt.Errorf("fetch chapter list: %w", err)
	}

	var resp ixdzs8ChapterResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("parse chapter list: %w", err)
	}

	if resp.Rs != 200 {
		return nil, fmt.Errorf("chapter list returned rs=%d", resp.Rs)
	}

	var chapters []ChapterMeta
	for i, ch := range resp.Data {
		if ch.Ctype != "0" {
			continue
		}
		chapters = append(chapters, ChapterMeta{
			Ordinal: i + 1,
			Title:   ch.Title,
			URL:     fmt.Sprintf("https://ixdzs8.com/read/%s/p%s.html", bid, ch.Ordernum),
		})
	}

	return chapters, nil
}

func (f *Ixdzs8) parseChapterListFromDoc(doc *goquery.Document) []ChapterMeta {
	var chapters []ChapterMeta
	ordinal := 1
	doc.Find("#chapterlist a, .chapter-list a, ul.chapter li a").Each(func(_ int, s *goquery.Selection) {
		href, exists := s.Attr("href")
		if !exists {
			return
		}
		title := strings.TrimSpace(s.Text())
		if title == "" {
			return
		}
		url := href
		if !strings.HasPrefix(href, "http") {
			url = "https://ixdzs8.com" + href
		}
		chapters = append(chapters, ChapterMeta{
			Ordinal: ordinal,
			Title:   title,
			URL:     url,
		})
		ordinal++
	})
	return chapters
}

func (f *Ixdzs8) FetchChapter(ctx context.Context, chapterURL string) (*RawChapter, error) {
	doc, err := f.s.FetchDocRetry(ctx, chapterURL, 2)
	if err == nil {
		html, _ := doc.Html()
		if !strings.Contains(html, "challenge") && !strings.Contains(html, "正在進行安全驗證") {
			return f.parseChapterDoc(doc, chapterURL)
		}
	}

	// Fallback to browser for challenge/WAF pages
	doc, err = f.b.FetchDocWait(ctx, chapterURL, "article section")
	if err != nil {
		return nil, fmt.Errorf("fetch chapter (browser): %w", err)
	}

	return f.parseChapterDoc(doc, chapterURL)
}

func (f *Ixdzs8) parseChapterDoc(doc *goquery.Document, chapterURL string) (*RawChapter, error) {
	title := strings.TrimSpace(doc.Find("h1").First().Text())

	content := doc.Find("article section").First()
	if content.Length() == 0 {
		return nil, fmt.Errorf("no content found at %s", chapterURL)
	}

	content.Find("script, style, ins, iframe").Remove()
	content.Find("[class*='ads'], [id*='ads'], [class*='google'], [id*='google']").Remove()

	content.Find("p").Each(func(_ int, s *goquery.Selection) {
		if strings.TrimSpace(s.Text()) == "" {
			s.Remove()
		}
	})

	var paragraphs []string
	content.Find("p").Each(func(_ int, s *goquery.Selection) {
		text := strings.TrimSpace(s.Text())
		if text != "" {
			paragraphs = append(paragraphs, text)
		}
	})

	if len(paragraphs) == 0 {
		text := strings.TrimSpace(content.Text())
		if text != "" {
			paragraphs = strings.Split(text, "\n")
		}
	}

	result := strings.Join(paragraphs, "\n\n")
	if result == "" {
		return nil, fmt.Errorf("empty chapter at %s", chapterURL)
	}

	return &RawChapter{Title: title, Content: result}, nil
}

func extractIxdzs8BookID(path string) string {
	path = strings.TrimSuffix(path, "/")
	parts := strings.Split(path, "/")
	if len(parts) > 0 {
		return parts[len(parts)-1]
	}
	return ""
}
