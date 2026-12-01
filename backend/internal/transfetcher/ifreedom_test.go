package transfetcher

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// parseFixture loads a saved page from testdata. The fixtures are the real
// site's HTML reduced to the regions the parser reads (no account data).
func parseFixture(t *testing.T, name string) *page {
	t.Helper()
	f, err := os.Open("testdata/" + name)
	if err != nil {
		t.Fatalf("open fixture %s: %v", name, err)
	}
	defer f.Close()
	p, err := newPage(f)
	if err != nil {
		t.Fatalf("parse fixture %s: %v", name, err)
	}
	return p
}

func TestIfreedomBookMeta(t *testing.T) {
	p := parseFixture(t, "ifreedom_book.html")
	const bookURL = "https://ifreedom.su/ranobe/voinstvennyj-bog-asura-2/"

	meta, err := parseIfreedomBookMeta(p, bookURL)
	if err != nil {
		t.Fatalf("parse book meta: %v", err)
	}
	if meta.Title != "Воинственный Бог Асура ♔" {
		t.Errorf("Title = %q", meta.Title)
	}
	if meta.SourceLang != "Китайский" {
		t.Errorf("SourceLang = %q, want Китайский", meta.SourceLang)
	}
	if meta.URL != bookURL {
		t.Errorf("URL = %q", meta.URL)
	}
	if !strings.Contains(meta.Description, "Асурой") {
		t.Errorf("Description = %q", meta.Description)
	}
	if !strings.HasPrefix(meta.CoverURL, "https://ifreedom.su/wp-content/uploads/") {
		t.Errorf("CoverURL = %q", meta.CoverURL)
	}
	// The fixture keeps 40 of the 6764 links; the count is the parsed list.
	if meta.TotalChapters != 40 {
		t.Errorf("TotalChapters = %d, want 40", meta.TotalChapters)
	}
}

func TestIfreedomBookMetaWithoutTitleFails(t *testing.T) {
	p, err := newPage(strings.NewReader(`<html><body><div class="book-info"></div></body></html>`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := parseIfreedomBookMeta(p, "https://ifreedom.su/ranobe/x/"); err == nil {
		t.Fatal("want an error for a page without a book title, got nil")
	}
}

func TestIfreedomChapterList(t *testing.T) {
	p := parseFixture(t, "ifreedom_book.html")

	list, err := parseIfreedomChapterList(p)
	if err != nil {
		t.Fatalf("parse chapter list: %v", err)
	}
	if len(list) != 40 {
		t.Fatalf("len(list) = %d, want 40", len(list))
	}

	// The site renders newest first; the parser sorts ascending by number.
	for i := 1; i < len(list); i++ {
		if list[i-1].Number >= list[i].Number {
			t.Fatalf("not sorted ascending at %d: %d then %d", i, list[i-1].Number, list[i].Number)
		}
	}
	first := list[0]
	if first.Number != 1 {
		t.Errorf("first.Number = %d, want 1", first.Number)
	}
	if first.Title != "Глава 1. Ученики перед входом" {
		t.Errorf("first.Title = %q", first.Title)
	}
	if first.URL != "https://ifreedom.su/voinstvennyj-bog-asura-2/glava-1-ucheniki-pered-vhodom/" {
		t.Errorf("first.URL = %q", first.URL)
	}
	last := list[len(list)-1]
	if last.Number != 6752 {
		t.Errorf("last.Number = %d, want 6752", last.Number)
	}
}

func TestIfreedomChapterListEmptyFails(t *testing.T) {
	p, err := newPage(strings.NewReader(`<html><body><div class="book-info"><h1>Книга</h1></div></body></html>`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := parseIfreedomChapterList(p); err == nil {
		t.Fatal("want an error for a page with no chapter links, got nil")
	}
}

func TestIfreedomChapterText(t *testing.T) {
	p := parseFixture(t, "ifreedom_chapter.html")

	ch, err := parseIfreedomChapter(p)
	if err != nil {
		t.Fatalf("parse chapter: %v", err)
	}
	if ch.AuthWallHint {
		t.Error("AuthWallHint = true for a chapter fetched with a valid session")
	}
	if ch.Title != "Глава 1. Ученики перед входом" {
		t.Errorf("Title = %q", ch.Title)
	}
	paras := strings.Split(ch.Text, "\n\n")
	if len(paras) != 15 {
		t.Fatalf("paragraphs = %d, want 15 (the fixture keeps 15)", len(paras))
	}
	if !strings.HasPrefix(paras[0], "Ночь. Полная луна") {
		t.Errorf("first paragraph = %q", paras[0])
	}
	// The Yandex ad block inside .chapter-content must be gone.
	for _, bad := range []string{"yandex_rtb", "AdvManager", "<script"} {
		if strings.Contains(ch.Text, bad) {
			t.Errorf("ad/script leaked into the text: %q", bad)
		}
	}
	// Entities are decoded, not left as &#171;.
	if strings.Contains(ch.Text, "&#") {
		t.Errorf("undecoded entity in text: %q", ch.Text[:200])
	}
}

// An anonymously fetched chapter is silently truncated. The parser may report
// the login hint, but it must NOT pretend to know whether the text is complete:
// the returned text is the (possibly cut) text, for the aligner to judge.
func TestIfreedomChapterTruncatedAnonymously(t *testing.T) {
	p := parseFixture(t, "ifreedom_cut_anon.html")

	ch, err := parseIfreedomChapter(p)
	if err != nil {
		t.Fatalf("parse chapter: %v", err)
	}
	if !ch.AuthWallHint {
		t.Fatal("AuthWallHint = false although the page carries the login prompt")
	}
	if ch.Title != "Глава 6752. Причал звездной реки" {
		t.Errorf("Title = %q", ch.Title)
	}
	// The truncated text is still returned — only a content comparison can tell
	// it is cut, so the parser hands it over instead of dropping it.
	if ch.Text == "" {
		t.Error("Text is empty; the truncated paragraphs should still be parsed")
	}
}

func TestIfreedomChapterWithoutContentFails(t *testing.T) {
	p, err := newPage(strings.NewReader(`<html><body><h1>Глава 1</h1></body></html>`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := parseIfreedomChapter(p); err == nil {
		t.Fatal("want an error for a page without .chapter-content, got nil")
	}
}

// A DDoS-Guard challenge page must be reported as ErrChallenge ("refresh your
// cookies"), never parsed as an empty chapter.
func TestIfreedomChallengeDetected(t *testing.T) {
	const challenge = `<html><head><title>DDoS-Guard</title></head>
<body><div id="ddg-content">Checking your browser</div>
<script src="https://check.ddos-guard.net/check.js"></script></body></html>`
	p, err := newPage(strings.NewReader(challenge))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !p.isChallenge() {
		t.Fatal("challenge page not detected")
	}

	// The real pages must not be mistaken for a challenge.
	for _, name := range []string{"ifreedom_book.html", "ifreedom_chapter.html", "ifreedom_cut_anon.html"} {
		if parseFixture(t, name).isChallenge() {
			t.Errorf("%s wrongly detected as a challenge page", name)
		}
	}
}

func TestChapterNumberFromTitleAndURL(t *testing.T) {
	tests := []struct {
		name  string
		title string
		url   string
		want  int
	}{
		{"title with dot", "Глава 12. Ожесточенный характер", "https://ifreedom.su/x/glava-12-y/", 12},
		{"title only", "Глава 6752. Причал звездной реки", "https://ifreedom.su/x/prichal/", 6752},
		{"url only", "Пролог", "https://ifreedom.su/x/glava-3-prolog/", 3},
		{"url wins over prose numbers", "Том 2 «Начало»", "https://ifreedom.su/x/glava-101-nachalo/", 101},
		{"no number anywhere", "Экстра: интервью", "https://ifreedom.su/x/ekstra-intervju/", 0},
		{"title dash form", "Глава 45 — Возвращение", "https://ifreedom.su/x/whatever/", 45},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ChapterNumber(tt.title, tt.url); got != tt.want {
				t.Errorf("ChapterNumber(%q, %q) = %d, want %d", tt.title, tt.url, got, tt.want)
			}
		})
	}
}

func TestIfreedomMatches(t *testing.T) {
	s := NewIfreedom()
	yes := []string{
		"https://ifreedom.su/ranobe/voinstvennyj-bog-asura-2/",
		"http://ifreedom.su/voinstvennyj-bog-asura-2/glava-1-x/",
		"https://www.ifreedom.su/ranobe/x/",
	}
	no := []string{"https://example.com/ranobe/x/", "not a url", "https://ifreedom.su.evil.com/x/"}
	for _, u := range yes {
		if !s.Matches(u) {
			t.Errorf("Matches(%q) = false, want true", u)
		}
	}
	for _, u := range no {
		if s.Matches(u) {
			t.Errorf("Matches(%q) = true, want false", u)
		}
	}
}

func TestRegistryMatchAndGet(t *testing.T) {
	r := NewRegistry()
	site := NewIfreedom()
	r.Register(site)

	got, err := r.Match("https://ifreedom.su/ranobe/x/")
	if err != nil {
		t.Fatalf("Match: %v", err)
	}
	if got.ID() != site.ID() {
		t.Errorf("Match returned %q", got.ID())
	}
	if _, err := r.Match("https://example.com/x"); err == nil {
		t.Error("want an error for an unsupported URL")
	}
	if _, err := r.Get(site.ID()); err != nil {
		t.Errorf("Get: %v", err)
	}
	if _, err := r.Get("nope"); err == nil {
		t.Error("want an error for an unknown site id")
	}
	if len(r.List()) != 1 {
		t.Errorf("List() = %d sites", len(r.List()))
	}
}

// B-55: a logged-in session that fetches chapters quickly gets a CAPTCHA stub
// instead of the chapter — the layout and the title are intact, only the body
// is «Вы слишком быстро читаете.». It must never be parsed as a chapter.
func TestIfreedomRateLimitStub(t *testing.T) {
	p := parseFixture(t, "ifreedom_ratelimit_stub.html")

	ch, err := parseIfreedomChapter(p)
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
	if ch != nil {
		t.Fatalf("chapter = %+v, want nothing for a stub page", ch)
	}
}

// A real chapter is not mistaken for the stub.
func TestIfreedomRealChapterIsNotRateLimited(t *testing.T) {
	p := parseFixture(t, "ifreedom_chapter.html")

	ch, err := parseIfreedomChapter(p)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if ch.Text == "" {
		t.Fatal("the real chapter came back empty")
	}
}

// B-55: the polite spacing between ifreedom requests is what provokes the stub
// when it is too small.
func TestIfreedomRequestSpacing(t *testing.T) {
	if ifreedomInterval < 3*time.Second {
		t.Fatalf("ifreedomInterval = %v, want >= 3s (B-55: faster fetches get the CAPTCHA stub)", ifreedomInterval)
	}
}
