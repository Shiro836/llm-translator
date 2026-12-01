package browser

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/stealth"
)

// Browser is one shared headless Chromium, launched lazily on first use and
// closed with Close. Every call opens its own tab and closes it before
// returning, so tabs never accumulate. B-59: no rod Must* call anywhere in
// this package — a dead browser or an unclosable tab is an error to the
// caller, never a panic (the job worker has no recover).
type Browser struct {
	once    sync.Once
	mu      sync.Mutex
	browser *rod.Browser
	closed  bool
	err     error
}

func New() *Browser {
	return &Browser{}
}

func (b *Browser) init() error {
	b.once.Do(func() {
		path, found := launcher.LookPath()
		if !found {
			b.err = fmt.Errorf("chromium not found")
			return
		}

		url, err := launcher.New().Bin(path).Headless(true).Launch()
		if err != nil {
			b.err = fmt.Errorf("launch chromium: %w", err)
			return
		}
		br := rod.New().ControlURL(url)
		if err := br.Connect(); err != nil {
			b.err = fmt.Errorf("connect to chromium: %w", err)
			return
		}
		b.browser = br
	})
	if b.err != nil {
		return b.err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return fmt.Errorf("browser is closed")
	}
	return nil
}

// Close shuts the shared Chromium down; later calls return an error.
func (b *Browser) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	if b.browser != nil {
		if err := b.browser.Close(); err != nil {
			slog.Error("browser: close chromium", "error", err)
		}
	}
}

// newPage opens a stealth tab; the returned func closes it and logs (never
// panics) if the close fails.
func (b *Browser) newPage() (*rod.Page, func(), error) {
	page, err := stealth.Page(b.browser)
	if err != nil {
		return nil, nil, fmt.Errorf("open tab: %w", err)
	}
	return page, func() {
		if err := page.Close(); err != nil {
			slog.Error("browser: close tab", "error", err)
		}
	}, nil
}

// FetchDoc navigates to the URL, waits for the page to stabilize, and returns
// a goquery document parsed from the rendered HTML.
func (b *Browser) FetchDoc(ctx context.Context, url string) (*goquery.Document, error) {
	return b.FetchDocWait(ctx, url, "")
}

// FetchDocWait navigates to the URL, optionally waits for a CSS selector to
// appear, then returns the rendered HTML as a goquery document.
func (b *Browser) FetchDocWait(ctx context.Context, url, waitSelector string) (*goquery.Document, error) {
	if err := b.init(); err != nil {
		return nil, err
	}

	page, closeTab, err := b.newPage()
	if err != nil {
		return nil, err
	}
	defer closeTab()

	page = page.Context(ctx)

	if err := page.Navigate(url); err != nil {
		return nil, fmt.Errorf("navigate %s: %w", url, err)
	}
	if err := page.WaitLoad(); err != nil {
		return nil, fmt.Errorf("wait load %s: %w", url, err)
	}

	if waitSelector != "" {
		el, err := page.Timeout(10 * time.Second).Element(waitSelector)
		if err != nil {
			// Selector not found, return what we have
		} else if err := el.WaitVisible(); err != nil {
			// Visible timeout, continue with what we have
		}
	} else {
		page.WaitStable(300 * time.Millisecond)
	}

	html, err := page.HTML()
	if err != nil {
		return nil, fmt.Errorf("get html %s: %w", url, err)
	}

	return goquery.NewDocumentFromReader(strings.NewReader(html))
}

// PostFormAndFetch fills a form on the page and submits it, then returns the
// resulting page as a goquery document.
func (b *Browser) PostFormAndFetch(ctx context.Context, url string, fields map[string]string, submitSelector string) (*goquery.Document, error) {
	if err := b.init(); err != nil {
		return nil, err
	}

	page, closeTab, err := b.newPage()
	if err != nil {
		return nil, err
	}
	defer closeTab()

	page = page.Context(ctx)

	if err := page.Navigate(url); err != nil {
		return nil, fmt.Errorf("navigate %s: %w", url, err)
	}
	if err := page.WaitLoad(); err != nil {
		return nil, fmt.Errorf("wait load %s: %w", url, err)
	}

	for name, value := range fields {
		el, err := page.Element(fmt.Sprintf(`input[name="%s"], textarea[name="%s"]`, name, name))
		if err != nil {
			return nil, fmt.Errorf("find input %q: %w", name, err)
		}
		if err := el.SelectAllText(); err != nil {
			return nil, fmt.Errorf("select input %q: %w", name, err)
		}
		if err := el.Input(value); err != nil {
			return nil, fmt.Errorf("fill input %q: %w", name, err)
		}
	}

	submit, err := page.Element(submitSelector)
	if err != nil {
		return nil, fmt.Errorf("find submit %q: %w", submitSelector, err)
	}
	if err := submit.Click("left", 1); err != nil {
		return nil, fmt.Errorf("click submit: %w", err)
	}

	page.WaitStable(time.Second)

	html, err := page.HTML()
	if err != nil {
		return nil, fmt.Errorf("get html: %w", err)
	}

	return goquery.NewDocumentFromReader(strings.NewReader(html))
}
