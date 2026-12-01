package fetcher

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/forsen/llm_translator/pkg/browser"
	"github.com/forsen/llm_translator/pkg/scraper"
)

type Shu69 struct {
	s *scraper.Scraper
	b *browser.Browser
}

func NewShu69(b *browser.Browser) *Shu69 {
	return &Shu69{
		s: scraper.NewWithReferer(300*time.Millisecond, "https://www.69shu.xyz/"),
		b: b,
	}
}

func (f *Shu69) ID() string   { return "69shu" }
func (f *Shu69) Name() string { return "69shu" }

func (f *Shu69) SearchBooks(ctx context.Context, query string) ([]BookMeta, error) {
	// 69shu has CAPTCHA protection on search — use browser to render results
	doc, err := f.b.FetchDocWait(ctx,
		fmt.Sprintf("https://www.69shu.xyz/search/%s", query),
		"div.book-coverlist",
	)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}

	var books []BookMeta
	doc.Find("div.book-coverlist").Each(func(_ int, s *goquery.Selection) {
		href, _ := s.Find("a.cover").Attr("href")
		title := strings.TrimSpace(s.Find("h4.name").Text())
		cover, _ := s.Find("a.cover > img").Attr("src")
		if href == "" || title == "" {
			return
		}

		bookID := extract69shuBookID(href)
		if bookID == "" {
			return
		}

		books = append(books, BookMeta{
			BookID:   bookID,
			Title:    title,
			CoverURL: cover,
		})
	})

	return books, nil
}

func (f *Shu69) FetchBookMeta(ctx context.Context, bookID string) (*BookMeta, error) {
	doc, err := f.s.FetchDoc(ctx, fmt.Sprintf("https://www.69shu.xyz/book/%s", bookID))
	if err != nil {
		return nil, fmt.Errorf("fetch book page: %w", err)
	}

	title := strings.TrimSpace(doc.Find("h1").First().Text())
	cover, _ := doc.Find("div.cover > img").First().Attr("src")
	summary := strings.TrimSpace(doc.Find("#bookIntro").First().Text())
	author, _ := doc.Find("div.caption-bookinfo > p a").First().Attr("title")

	return &BookMeta{
		BookID:      bookID,
		Title:       title,
		Author:      strings.TrimSpace(author),
		Description: summary,
		CoverURL:    cover,
	}, nil
}

func (f *Shu69) FetchChapterList(ctx context.Context, bookID string) ([]ChapterMeta, error) {
	doc, err := f.s.FetchDoc(ctx, fmt.Sprintf("https://www.69shu.xyz/book/%s", bookID))
	if err != nil {
		return nil, fmt.Errorf("fetch book page: %w", err)
	}

	allURL, exists := doc.Find("dd.all > a").Attr("href")
	if !exists || allURL == "" {
		return f.scrapeChaptersFromPage(doc), nil
	}

	if !strings.HasPrefix(allURL, "http") {
		allURL = "https://www.69shu.xyz" + allURL
	}

	var chapters []ChapterMeta
	seen := make(map[string]bool)
	ordinal := 1

	for {
		doc, err := f.s.FetchDoc(ctx, allURL)
		if err != nil {
			break
		}

		doc.Find("dl.panel-chapterlist dd a").Each(func(_ int, s *goquery.Selection) {
			href, exists := s.Attr("href")
			if !exists {
				return
			}
			name := strings.TrimSpace(s.Text())
			if name == "" || seen[href] {
				return
			}
			seen[href] = true

			url := href
			if !strings.HasPrefix(href, "http") {
				url = "https://www.69shu.xyz" + href
			}

			chapters = append(chapters, ChapterMeta{
				Ordinal: ordinal,
				Title:   name,
				URL:     url,
			})
			ordinal++
		})

		nextURL := ""
		doc.Find("div.listpage a.onclick").Each(func(_ int, s *goquery.Selection) {
			if strings.Contains(s.Text(), "下一页") {
				href, _ := s.Attr("href")
				if href != "" && href != "javascript:void(0);" {
					if !strings.HasPrefix(href, "http") {
						href = "https://www.69shu.xyz" + href
					}
					nextURL = href
				}
			}
		})

		if nextURL == "" || nextURL == allURL {
			break
		}
		allURL = nextURL
	}

	return chapters, nil
}

func (f *Shu69) FetchChapter(ctx context.Context, chapterURL string) (*RawChapter, error) {
	doc, err := f.s.FetchDocRetry(ctx, chapterURL, 3)
	if err != nil {
		return nil, err
	}

	title := strings.TrimSpace(doc.Find("h1").First().Text())

	var paragraphs []string
	doc.Find("#chaptercontent p").Each(func(_ int, s *goquery.Selection) {
		text := strings.TrimSpace(s.Text())
		if text != "" && !strings.Contains(text, "69书吧") {
			paragraphs = append(paragraphs, text)
		}
	})

	content := strings.Join(paragraphs, "\n\n")
	if content == "" {
		return nil, fmt.Errorf("empty chapter content at %s", chapterURL)
	}

	return &RawChapter{Title: title, Content: content}, nil
}

func (f *Shu69) scrapeChaptersFromPage(doc *goquery.Document) []ChapterMeta {
	var chapters []ChapterMeta
	ordinal := 1
	doc.Find("div.panel dl.panel-chapterlist:nth-child(2) dd a").Each(func(_ int, s *goquery.Selection) {
		href, exists := s.Attr("href")
		if !exists {
			return
		}
		name := strings.TrimSpace(s.Text())
		url := href
		if !strings.HasPrefix(href, "http") {
			url = "https://www.69shu.xyz" + href
		}
		chapters = append(chapters, ChapterMeta{
			Ordinal: ordinal,
			Title:   name,
			URL:     url,
		})
		ordinal++
	})
	return chapters
}

func extract69shuBookID(raw string) string {
	raw = strings.TrimSuffix(raw, "/")
	parts := strings.Split(raw, "/")
	if len(parts) > 0 {
		return parts[len(parts)-1]
	}
	return ""
}
