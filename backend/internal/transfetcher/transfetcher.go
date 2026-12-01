// Package transfetcher fetches *already translated* books from translation
// sites (§3.9). It is deliberately separate from internal/fetcher, which knows
// only source-language sites: a translation site needs per-user credentials,
// reports paywalled chapters instead of returning stubs, and numbers chapters
// the way the translator did, not the way the original does.
package transfetcher

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
)

// Credentials are the per-user secrets sent to one site, plus the per-request
// fetch options that travel with them. The cookie is a secret: never log it,
// never render it back into HTML.
type Credentials struct {
	Cookie string
	// Refresh asks the page cache (B-54) to ignore what it has stored for this
	// page and fetch it again. It is the import form's "refresh (ignore
	// cache)" box; without a cache in front of the site it does nothing.
	Refresh bool
}

// Empty reports whether there is nothing to authenticate with.
func (c Credentials) Empty() bool { return c.Cookie == "" }

// BookMeta describes the translated book behind a site URL.
type BookMeta struct {
	URL           string
	Title         string
	Author        string
	Description   string
	CoverURL      string
	SourceLang    string // language of the *original*, as the site states it
	TotalChapters int
	// BatchSize is how many chapters the site bundles into ONE bulk download
	// for this session (§3.17: ifreedom's `data-countdownload`). 0 means the
	// site offers no bulk download here — anonymous, or without a
	// subscription. It rides on the book page because that is the page that
	// states it, which also means the page cache serves it for free.
	BatchSize int
}

// ChapterMeta is one entry of a site's chapter list. Number is the chapter
// number the translation itself uses (parsed from the title or the URL slug),
// 0 when the site states none — never a position in the list, because
// translations skip, merge and insert chapters.
type ChapterMeta struct {
	Number int
	Title  string
	URL    string
	// ID is the site's own identifier for the chapter (ifreedom: the WordPress
	// post id on the list anchor's data-id). It is what the bulk download
	// addresses chapters by (§3.17); "" when the site states none.
	ID string
}

// Chapter is one fetched chapter. Text holds the paragraphs joined by "\n\n".
//
// There is deliberately NO "this text is complete" flag. ifreedom.su is an AUTH
// wall, not a paywall: without a valid session the site returns the chapter
// SILENTLY CUT (e.g. 44 of 133 paragraphs) and the cut text looks like a normal
// chapter — it ends mid-scene with no marker. AuthWallHint is only a hint: some
// cut pages happen to carry a "log in to read the rest" link, but its absence
// proves nothing, so nothing may decide on it. Whether the text is complete can
// only be answered by comparing the content with the original (the aligner's
// closing comparison, §3.9).
type Chapter struct {
	Title string
	Text  string
	// AuthWallHint: the page carried a login prompt where text should be.
	// Informational only — never a completeness signal in either direction.
	AuthWallHint bool
}

// ErrChallenge is returned when the site answered with an anti-bot challenge
// (DDoS-Guard) instead of the page. The cookies are IP-bound, so the only fix
// is fresh cookies — there is no browser fallback.
var ErrChallenge = errors.New("site returned an anti-bot challenge page; refresh your cookies")

// ErrRateLimited is returned when the site answered with its "you are reading
// too fast" CAPTCHA stub instead of the chapter (B-55). ifreedom.su serves it
// to a LOGGED-IN session that requests chapters quickly: the page keeps the
// chapter's title and layout, and the body is only «Вы слишком быстро
// читаете.» — so nothing but this marker distinguishes it from a real, very
// short chapter. It is temporary: waiting and retrying works.
var ErrRateLimited = errors.New("site answered with its \"reading too fast\" captcha stub; slow down and retry")

// ErrCaptchaRequired is returned when the site's captcha precheck answers with
// a captcha form instead of an empty body (§3.17). It is a Contact-Form-7 form
// that has to be passed in a BROWSER — nothing here can solve it, so the only
// answer is to tell the user to open the book page and pass it in the
// «Скачать» tab.
var ErrCaptchaRequired = errors.New("the site wants a captcha passed in the browser before it hands out bulk downloads")

// ErrSubscriptionRequired is returned when the site offers no bulk download to
// this session: anonymous or without an active subscription («Для скачивания
// глав оформите подписку»). Per-chapter fetching still works.
var ErrSubscriptionRequired = errors.New("the site offers no bulk download to this session (subscription required)")

// BatchDownloader is the OPTIONAL half of a translation site: some sites hand
// out many chapters in one request (§3.17, ifreedom's «Скачать» tab). A site
// that does not implement it is imported page by page, exactly as before —
// there is no emulation and no fallback.
type BatchDownloader interface {
	// BatchSize is how many chapters this session may bundle into one request
	// for this book. It is never 0: no bulk download is ErrSubscriptionRequired.
	BatchSize(ctx context.Context, bookURL string, creds Credentials) (int, error)
	// FetchChapterBatch downloads the chapters with these site ids in ONE
	// request and returns them in the order they were asked for.
	FetchChapterBatch(ctx context.Context, bookURL string, ids []string, creds Credentials) ([]Chapter, error)
}

// ChapterCacheWriter fills the page cache with a chapter that was fetched by
// other means, under the key the per-chapter reader looks it up by (§3.17: the
// bulk download writes every chapter of the bundle, and the import jobs then
// read them without a single request). *CachedSite implements it; a site
// without a cache in front of it does not, and bulk download is refused rather
// than fetched into nowhere.
type ChapterCacheWriter interface {
	StoreChapter(ctx context.Context, url string, creds Credentials, ch *Chapter) error
}

// Site is one translation site.
type Site interface {
	ID() string
	Name() string
	// Matches reports whether this site can handle the URL.
	Matches(url string) bool

	FetchBookMeta(ctx context.Context, url string, creds Credentials) (*BookMeta, error)
	FetchChapterList(ctx context.Context, url string, creds Credentials) ([]ChapterMeta, error)
	FetchChapter(ctx context.Context, url string, creds Credentials) (*Chapter, error)
}

// Registry holds the known translation sites (mirrors fetcher.Registry).
type Registry struct {
	sites map[string]Site
	order []string
}

func NewRegistry() *Registry {
	return &Registry{sites: make(map[string]Site)}
}

func (r *Registry) Register(s Site) {
	if _, ok := r.sites[s.ID()]; !ok {
		r.order = append(r.order, s.ID())
	}
	r.sites[s.ID()] = s
}

// Get returns the site with this id.
func (r *Registry) Get(id string) (Site, error) {
	s, ok := r.sites[id]
	if !ok {
		return nil, fmt.Errorf("unknown translation site: %q", id)
	}
	return s, nil
}

// Match returns the site that handles the URL.
func (r *Registry) Match(url string) (Site, error) {
	for _, id := range r.order {
		if s := r.sites[id]; s.Matches(url) {
			return s, nil
		}
	}
	return nil, fmt.Errorf("no known translation site handles %q", url)
}

// List returns the registered sites in registration order.
func (r *Registry) List() []Site {
	out := make([]Site, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.sites[id])
	}
	return out
}

var (
	// «Глава 12. …», «Глава 45 — …», «Глава 7»
	titleNumberRe = regexp.MustCompile(`(?i)глава\s+(\d+)`)
	// …/glava-6752-prichal-zvezdnoj-reki/
	urlNumberRe = regexp.MustCompile(`glava-(\d+)`)
)

// ChapterNumber is layer 1 of the alignment (§3.9): the number the translation
// gives a chapter, taken from its title and, failing that, from the URL slug.
// 0 means "the site states no number" — the caller must not invent one.
func ChapterNumber(title, url string) int {
	if m := titleNumberRe.FindStringSubmatch(title); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil {
			return n
		}
	}
	if m := urlNumberRe.FindStringSubmatch(url); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil {
			return n
		}
	}
	return 0
}
