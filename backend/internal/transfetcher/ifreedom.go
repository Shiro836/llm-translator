package transfetcher

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/forsen/llm_translator/pkg/scraper"
)

// ifreedomInterval keeps the crawler polite. B-55: one request per second is
// too fast for a LOGGED-IN session — the site answers with a CAPTCHA stub
// («Вы слишком быстро читаете.») instead of the chapter — so chapter fetches
// are spaced at least this far apart. The page cache (B-54) makes the wait
// cheap: a page is fetched once.
const ifreedomInterval = 3 * time.Second

// Ifreedom fetches Russian translations from ifreedom.su.
//
// Book page (https://ifreedom.su/ranobe/<slug>/): title, language of the
// original, description, cover and the FULL chapter list inline (no
// pagination), newest first.
// Chapter page (https://ifreedom.su/<slug>/glava-<n>-<slug>/): <h1> plus the
// paragraphs of .chapter-content, with .pc-adv ad blocks mixed in.
//
// The site is an AUTH wall: with a logged-in session the whole chapter is
// served, without one (or with an expired one) the SAME URL returns a silently
// truncated chapter. The truncation carries no reliable marker — sometimes a
// login link is appended, sometimes not — so the parser reports what it sees
// (AuthWallHint) and never claims the text is complete.
type Ifreedom struct {
	s *scraper.Scraper
	// hosts are the URL hosts this instance accepts. Production is the site's
	// own two names; the tests point it at an httptest server so that NOTHING
	// in the suite ever reaches ifreedom.su (§3.17).
	hosts map[string]bool
}

func NewIfreedom() *Ifreedom {
	return &Ifreedom{
		s:     scraper.NewWithReferer(ifreedomInterval, "https://ifreedom.su/"),
		hosts: map[string]bool{"ifreedom.su": true, "www.ifreedom.su": true},
	}
}

// newIfreedomAt builds the site against another origin with another request
// spacing. Test-only: production always uses NewIfreedom.
func newIfreedomAt(origin string, interval time.Duration) (*Ifreedom, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("bad origin %q: %v", origin, err)
	}
	return &Ifreedom{
		s:     scraper.NewWithReferer(interval, origin),
		hosts: map[string]bool{strings.ToLower(u.Host): true},
	}, nil
}

func (i *Ifreedom) ID() string   { return "ifreedom" }
func (i *Ifreedom) Name() string { return "ifreedom.su" }

func (i *Ifreedom) Matches(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	return i.hosts[strings.ToLower(u.Host)]
}

func (i *Ifreedom) FetchBookMeta(ctx context.Context, bookURL string, creds Credentials) (*BookMeta, error) {
	p, err := i.fetch(ctx, bookURL, creds)
	if err != nil {
		return nil, err
	}
	return parseIfreedomBookMeta(p, bookURL)
}

func (i *Ifreedom) FetchChapterList(ctx context.Context, bookURL string, creds Credentials) ([]ChapterMeta, error) {
	p, err := i.fetch(ctx, bookURL, creds)
	if err != nil {
		return nil, err
	}
	return parseIfreedomChapterList(p)
}

func (i *Ifreedom) FetchChapter(ctx context.Context, chapterURL string, creds Credentials) (*Chapter, error) {
	p, err := i.fetch(ctx, chapterURL, creds)
	if err != nil {
		return nil, err
	}
	return parseIfreedomChapter(p)
}

// fetch loads a page with the user's cookies. The cookie header is a secret:
// it is set on the request and never logged.
func (i *Ifreedom) fetch(ctx context.Context, pageURL string, creds Credentials) (*page, error) {
	if !i.Matches(pageURL) {
		return nil, fmt.Errorf("%q is not an %s URL", pageURL, i.Name())
	}

	headers := map[string]string{}
	if creds.Cookie != "" {
		headers["Cookie"] = creds.Cookie
	}

	doc, err := i.s.FetchDocHeaders(ctx, pageURL, headers)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", pageURL, err)
	}

	p := &page{doc: doc}
	if p.isChallenge() {
		return nil, fmt.Errorf("%s: %w", pageURL, ErrChallenge)
	}
	return p, nil
}

// ---- parsing (pure; the tests drive these with saved HTML) ----

// page is a parsed HTML document plus the checks that apply to every page.
type page struct {
	doc *goquery.Document
}

func newPage(r io.Reader) (*page, error) {
	doc, err := goquery.NewDocumentFromReader(r)
	if err != nil {
		return nil, err
	}
	return &page{doc: doc}, nil
}

// isChallenge reports whether this is a DDoS-Guard interstitial instead of the
// requested page. The markers are explicit: the challenge's own title, its
// content div, or its check script.
func (p *page) isChallenge() bool {
	title := strings.ToLower(strings.TrimSpace(p.doc.Find("title").First().Text()))
	if strings.Contains(title, "ddos-guard") {
		return true
	}
	if p.doc.Find("#ddg-content, #ddg-captcha, div.ddg-block").Length() > 0 {
		return true
	}
	found := false
	p.doc.Find("script[src]").EachWithBreak(func(_ int, s *goquery.Selection) bool {
		src, _ := s.Attr("src")
		if strings.Contains(strings.ToLower(src), "ddos-guard") {
			found = true
			return false
		}
		return true
	})
	return found
}

func parseIfreedomBookMeta(p *page, bookURL string) (*BookMeta, error) {
	info := p.doc.Find(".book-info").First()
	title := strings.TrimSpace(info.Find("h1").First().Text())
	if title == "" {
		return nil, fmt.Errorf("no book title (h1 in .book-info) at %s — is this a book page?", bookURL)
	}

	meta := &BookMeta{URL: bookURL, Title: title}
	meta.Author = strings.TrimSpace(info.Find(`a[href*="authorid="]`).First().Text())
	meta.SourceLang = strings.TrimSpace(info.Find(`a[href*="lang[]="]`).First().Text())

	var paragraphs []string
	info.Find(`[data-name="Описание"] p`).Each(func(_ int, s *goquery.Selection) {
		if text := normalizeSpace(s.Text()); text != "" {
			paragraphs = append(paragraphs, text)
		}
	})
	meta.Description = strings.Join(paragraphs, "\n\n")

	if src, ok := p.doc.Find(".book-img img").First().Attr("src"); ok {
		meta.CoverURL = strings.TrimSpace(src)
	}

	// §3.17: the «Скачать» tab states how many chapters this session may
	// bundle into one download. Absent (anonymous) or "0" (no subscription)
	// both mean "no bulk download" — the callers turn that into
	// ErrSubscriptionRequired, this parser only reports what the page says.
	if raw, ok := p.doc.Find(`[data-countdownload]`).First().Attr("data-countdownload"); ok {
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("unreadable data-countdownload %q at %s", raw, bookURL)
		}
		meta.BatchSize = n
	}

	chapters, err := parseIfreedomChapterList(p)
	if err != nil {
		return nil, err
	}
	meta.TotalChapters = len(chapters)

	return meta, nil
}

func parseIfreedomChapterList(p *page) ([]ChapterMeta, error) {
	var chapters []ChapterMeta
	seen := make(map[string]bool)

	p.doc.Find(".chapterlinks .chapterinfo a[href]").Each(func(_ int, s *goquery.Selection) {
		href, _ := s.Attr("href")
		href = strings.TrimSpace(href)
		title := normalizeSpace(s.Text())
		if href == "" || title == "" || seen[href] {
			return
		}
		seen[href] = true
		// §3.17: data-id is the WordPress post id the bulk download addresses
		// chapters by. Missing on nothing the site renders today, but it is a
		// site detail — an empty id simply means "not bulk-downloadable".
		id, _ := s.Attr("data-id")
		chapters = append(chapters, ChapterMeta{
			Number: ChapterNumber(title, href),
			Title:  title,
			URL:    href,
			ID:     strings.TrimSpace(id),
		})
	})

	if len(chapters) == 0 {
		return nil, fmt.Errorf("no chapter links found (.chapterlinks .chapterinfo a) — is this a book page?")
	}

	// The site lists newest first; callers want ascending chapter numbers.
	// Chapters the site numbered (Number > 0) come first, in numeric order;
	// unnumbered ones keep their document order at the end so nothing is lost.
	sort.SliceStable(chapters, func(a, b int) bool {
		x, y := chapters[a], chapters[b]
		switch {
		case x.Number > 0 && y.Number > 0:
			return x.Number < y.Number
		case x.Number > 0:
			return true
		case y.Number > 0:
			return false
		default:
			return false
		}
	})

	return chapters, nil
}

var brRe = regexp.MustCompile(`(?i)<br\s*/?>`)

// rateLimitMarker is the exact text of the CAPTCHA stub (B-55).
const rateLimitMarker = "Вы слишком быстро читаете"

func parseIfreedomChapter(p *page) (*Chapter, error) {
	content := p.doc.Find(".chapter-content").First()
	if content.Length() == 0 {
		return nil, fmt.Errorf("no .chapter-content on the page — is this a chapter page?")
	}

	title := normalizeSpace(p.doc.Find("h1").First().Text())

	// B-55: the "reading too fast" stub keeps the title and the layout, so it
	// is only recognisable by its body. Check before anything else — a stub
	// parsed as a chapter would be imported as a 65-character chapter.
	if strings.Contains(content.Text(), rateLimitMarker) {
		return nil, fmt.Errorf("chapter %q: %w", title, ErrRateLimited)
	}

	// Some truncated pages append a link to the login page ("Для полного
	// прочтения главы, пожалуйста, авторизуйтесь"). Treat it as a hint only:
	// its presence means the session was not accepted, its ABSENCE means
	// nothing — the site also cuts chapters without saying so.
	hint := content.Find(`a[href*="/auth/"]`).Length() > 0

	html, err := content.Html()
	if err != nil {
		return nil, fmt.Errorf("read chapter content: %w", err)
	}
	// <br> is a line break inside a paragraph; turn it into one before the
	// tags are dropped.
	frag, err := goquery.NewDocumentFromReader(strings.NewReader(brRe.ReplaceAllString(html, "\n")))
	if err != nil {
		return nil, fmt.Errorf("re-parse chapter content: %w", err)
	}
	frag.Find(".pc-adv, script, style, ins, iframe, .adv, .adsbygoogle").Remove()

	var paragraphs []string
	frag.Find("p").Each(func(_ int, s *goquery.Selection) {
		if text := normalizeParagraph(s.Text()); text != "" {
			paragraphs = append(paragraphs, text)
		}
	})

	if len(paragraphs) == 0 && !hint {
		return nil, fmt.Errorf("chapter %q has no paragraphs in .chapter-content", title)
	}

	return &Chapter{
		Title:        title,
		Text:         strings.Join(paragraphs, "\n\n"),
		AuthWallHint: hint,
	}, nil
}

// normalizeSpace collapses whitespace (incl. NBSP) into single spaces.
func normalizeSpace(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, " ", " ")), " ")
}

// normalizeParagraph keeps the line breaks a <br> produced but trims every
// line and drops empty ones.
func normalizeParagraph(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, " ", " "), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if line = normalizeSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}
