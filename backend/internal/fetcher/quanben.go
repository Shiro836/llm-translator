package fetcher

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/forsen/llm_translator/pkg/scraper"
)

type Quanben struct {
	s *scraper.Scraper
}

func NewQuanben() *Quanben {
	return &Quanben{s: scraper.New(300 * time.Millisecond)}
}

func (q *Quanben) ID() string   { return "quanben" }
func (q *Quanben) Name() string { return "Quanben" }

func (q *Quanben) SearchBooks(ctx context.Context, query string) ([]BookMeta, error) {
	doc, err := q.s.FetchDoc(ctx, fmt.Sprintf("https://www.quanben.io/index.php?c=book&a=search&keywords=%s", query))
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}

	var books []BookMeta
	doc.Find("div.list2").Each(func(_ int, s *goquery.Selection) {
		link := s.Find("h3 a").First()
		href, _ := link.Attr("href")
		title := strings.TrimSpace(link.Text())
		if title == "" || href == "" {
			return
		}

		slug := extractQuanbenSlug(href)
		if slug == "" {
			return
		}

		author := strings.TrimSpace(s.Find("p:contains('作者:') span, p:contains('作者：') span").First().Text())

		description := strings.TrimSpace(s.Find(".description p").First().Text())

		coverURL, _ := s.Find("img").First().Attr("src")
		coverURL = resolveQuanbenURL(coverURL)

		books = append(books, BookMeta{
			BookID:      slug,
			Title:       title,
			Author:      author,
			Description: description,
			CoverURL:    coverURL,
		})
	})

	return books, nil
}

func (q *Quanben) FetchBookMeta(ctx context.Context, bookID string) (*BookMeta, error) {
	doc, err := q.s.FetchDoc(ctx, fmt.Sprintf("https://www.quanben.io/n/%s/", bookID))
	if err != nil {
		return nil, fmt.Errorf("fetch book page: %w", err)
	}

	info := doc.Find("div.list2").First()
	title := strings.TrimSpace(info.Find("h3").First().Text())
	if title == "" {
		title = strings.TrimSpace(doc.Find("h1").First().Text())
	}

	author := strings.TrimSpace(info.Find("p:contains('作者:') span, p:contains('作者：') span").First().Text())

	description := strings.TrimSpace(doc.Find("div.description p").First().Text())
	if description == "" {
		description = strings.TrimSpace(doc.Find("div.description").First().Text())
	}

	coverURL, _ := info.Find("img").First().Attr("src")
	if coverURL != "" && !strings.HasPrefix(coverURL, "http") {
		coverURL = "https://www.quanben.io" + coverURL
	}

	chapters, _ := q.FetchChapterList(ctx, bookID)

	return &BookMeta{
		BookID:        bookID,
		Title:         title,
		Author:        author,
		Description:   description,
		CoverURL:      coverURL,
		TotalChapters: len(chapters),
	}, nil
}

func (q *Quanben) FetchChapterList(ctx context.Context, bookID string) ([]ChapterMeta, error) {
	doc, err := q.s.FetchDoc(ctx, fmt.Sprintf("https://www.quanben.io/n/%s/list.html", bookID))
	if err != nil {
		return nil, fmt.Errorf("fetch chapter list: %w", err)
	}

	var chapters []ChapterMeta
	doc.Find("ul.list3 li a").Each(func(_ int, s *goquery.Selection) {
		href, exists := s.Attr("href")
		if !exists {
			return
		}
		title := strings.TrimSpace(s.Text())

		// Extract ordinal from filename like /n/slug/123.html
		parts := strings.Split(strings.TrimSuffix(href, ".html"), "/")
		if len(parts) == 0 {
			return
		}
		numStr := parts[len(parts)-1]
		ordinal, err := strconv.Atoi(numStr)
		if err != nil {
			return
		}

		fullURL := href
		if !strings.HasPrefix(href, "http") {
			fullURL = "https://www.quanben.io" + href
		}

		chapters = append(chapters, ChapterMeta{
			Ordinal: ordinal,
			Title:   title,
			URL:     fullURL,
		})
	})

	sort.Slice(chapters, func(i, j int) bool {
		return chapters[i].Ordinal < chapters[j].Ordinal
	})

	return chapters, nil
}

func (q *Quanben) FetchChapter(ctx context.Context, chapterURL string) (*RawChapter, error) {
	doc, err := q.s.FetchDocRetry(ctx, chapterURL, 3)
	if err != nil {
		return nil, err
	}

	title := strings.TrimSpace(doc.Find(".headline").First().Text())

	// Try multiple content selectors
	var contentEl *goquery.Selection
	for _, sel := range []string{"#contentbody", "#content", ".content"} {
		el := doc.Find(sel).First()
		if el.Length() > 0 {
			contentEl = el
			break
		}
	}

	if contentEl == nil {
		return nil, fmt.Errorf("no content element found at %s", chapterURL)
	}

	contentEl.Find("script, style, ins, .ads, .ad").Remove()

	var paragraphs []string
	contentEl.Find("p").Each(func(_ int, s *goquery.Selection) {
		text := strings.TrimSpace(s.Text())
		if text != "" && text != "\u00a0" {
			paragraphs = append(paragraphs, text)
		}
	})

	// If no <p> tags, try raw text
	if len(paragraphs) == 0 {
		text := strings.TrimSpace(contentEl.Text())
		if text != "" {
			paragraphs = strings.Split(text, "\n")
		}
	}

	content := strings.Join(paragraphs, "\n\n")
	if content == "" {
		return nil, fmt.Errorf("empty chapter content at %s", chapterURL)
	}

	return &RawChapter{Title: title, Content: content}, nil
}


func resolveQuanbenURL(u string) string {
	if u == "" {
		return ""
	}
	if strings.HasPrefix(u, "//") {
		return "https:" + u
	}
	if !strings.HasPrefix(u, "http") {
		return "https://www.quanben.io" + u
	}
	return u
}

func extractQuanbenSlug(raw string) string {
	raw = strings.TrimSuffix(raw, "/")
	parts := strings.Split(raw, "/")
	for i, p := range parts {
		if p == "n" && i+1 < len(parts) {
			return parts[i+1]
		}
	}
	return ""
}
