package transfetcher

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/forsen/llm_translator/pkg/scraper"
)

// §3.17 — ifreedom's «Скачать» tab. A subscribed session may bundle up to
// `data-countdownload` chapters into ONE request, which is what makes a
// 211-chapter import three requests instead of 211 (each spaced by B-55's
// three seconds and each able to trip the "reading too fast" stub).
//
// The flow, read from the site's JS and verified with one live request
// (2026-08-18):
//  1. POST /wp-admin/admin-ajax.php  action=checkecaptchadownload
//     → empty body = go ahead; anything else is a Contact-Form-7 captcha that
//     has to be passed in a browser.
//  2. POST /skachat-glavy/  download[]=<post id> (repeated) + type=HTML
//     → 200, application/octet-stream, content-disposition: attachment.
//     The body is one HTML file: a table of contents, then per chapter an
//     <h2 id="<post id>">Title</h2> followed by its <p> paragraphs.
const (
	ifreedomCaptchaPath  = "/wp-admin/admin-ajax.php"
	ifreedomDownloadPath = "/skachat-glavy/"
	// ifreedomCaptchaAction is the AJAX action of the precheck.
	ifreedomCaptchaAction = "checkecaptchadownload"
	// ifreedomDownloadFormat: HTML keeps the markup this parser reads (EPUB
	// and PDF are the site's other two options).
	ifreedomDownloadFormat = "HTML"
)

// subscriptionMarker is what the site puts where the download controls would
// be when the session has no subscription.
const subscriptionMarker = "оформите подписку"

// BatchSize reports how many chapters this session may download in one request
// for this book. The number lives on the book page, so it comes through the
// same (cached) parse as the book meta — no request of its own.
func (i *Ifreedom) BatchSize(ctx context.Context, bookURL string, creds Credentials) (int, error) {
	meta, err := i.FetchBookMeta(ctx, bookURL, creds)
	if err != nil {
		return 0, err
	}
	return batchSizeOf(meta, i.Name())
}

// batchSizeOf turns a book page's stated batch size into a number or a typed
// error. 0 is never a size: it is the site saying "not for this session".
func batchSizeOf(meta *BookMeta, siteName string) (int, error) {
	if meta.BatchSize <= 0 {
		return 0, fmt.Errorf("%s offers no bulk download for %s: %w", siteName, meta.URL, ErrSubscriptionRequired)
	}
	return meta.BatchSize, nil
}

// FetchChapterBatch downloads the chapters with these site ids in one request
// and returns them in the order they were asked for.
//
// The cookie is required: anonymously the site hands out nothing, and this
// must never quietly degrade into something else (no fallback).
func (i *Ifreedom) FetchChapterBatch(ctx context.Context, bookURL string, ids []string, creds Credentials) ([]Chapter, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("%s bulk download: no chapter ids given", i.Name())
	}
	if creds.Cookie == "" {
		return nil, fmt.Errorf("%s bulk download needs the Cookie header of a logged-in, subscribed session", i.Name())
	}
	origin, err := i.origin(bookURL)
	if err != nil {
		return nil, err
	}

	// The cookie goes to the site and nowhere else — never into a log line.
	headers := map[string]string{
		"Cookie":           creds.Cookie,
		"X-Requested-With": "XMLHttpRequest",
	}

	precheck, err := i.s.PostFormHeaders(ctx, origin+ifreedomCaptchaPath,
		url.Values{"action": {ifreedomCaptchaAction}}, headers)
	if err != nil {
		return nil, fmt.Errorf("%s captcha precheck: %w", i.Name(), err)
	}
	if len(bytes.TrimSpace(precheck.Body)) > 0 {
		return nil, fmt.Errorf("%s: %w", i.Name(), ErrCaptchaRequired)
	}

	form := url.Values{"type": {ifreedomDownloadFormat}}
	form["download[]"] = ids
	resp, err := i.s.PostFormHeaders(ctx, origin+ifreedomDownloadPath, form, headers)
	if err != nil {
		return nil, fmt.Errorf("%s bulk download of %d chapters: %w", i.Name(), len(ids), err)
	}

	// B-55 first: the stub comes back as a normal page, and its marker is the
	// only thing that tells it apart.
	if bytes.Contains(resp.Body, []byte(rateLimitMarker)) {
		return nil, fmt.Errorf("%s bulk download: %w", i.Name(), ErrRateLimited)
	}
	if !isAttachment(resp) {
		if bytes.Contains(resp.Body, []byte(subscriptionMarker)) {
			return nil, fmt.Errorf("%s answered the bulk download with its subscription notice: %w", i.Name(), ErrSubscriptionRequired)
		}
		return nil, fmt.Errorf(
			"%s answered the bulk download with a page instead of a file (content-disposition %q, content-type %q)",
			i.Name(), resp.Header.Get("Content-Disposition"), resp.Header.Get("Content-Type"))
	}

	slog.Info("ifreedom bulk download",
		"chapters", len(ids), "bytes", len(resp.Body),
		"filename", resp.Header.Get("Content-Disposition"))

	return parseIfreedomBatch(resp.Body, ids)
}

// origin is the scheme+host the batch endpoints hang off, taken from the book
// URL this instance accepts.
func (i *Ifreedom) origin(bookURL string) (string, error) {
	if !i.Matches(bookURL) {
		return "", fmt.Errorf("%q is not an %s URL", bookURL, i.Name())
	}
	u, err := url.Parse(bookURL)
	if err != nil {
		return "", fmt.Errorf("parse %q: %w", bookURL, err)
	}
	return u.Scheme + "://" + u.Host, nil
}

// isAttachment reports whether the reply is the downloaded file rather than a
// page. The site sends `content-disposition: attachment; filename=…` for it.
func isAttachment(resp *scraper.Response) bool {
	return strings.Contains(strings.ToLower(resp.Header.Get("Content-Disposition")), "attachment")
}

// parseIfreedomBatch splits one downloaded bundle into chapters, in the order
// the ids were requested. Every requested id must be present and nothing else
// may be: a bundle that does not match what was asked for would silently store
// the wrong text under a chapter URL.
func parseIfreedomBatch(body []byte, ids []string) ([]Chapter, error) {
	// <br> is a line break inside a paragraph; turn it into one before the
	// tags are dropped — same normalisation as the per-chapter parser.
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(brRe.ReplaceAllString(string(body), "\n")))
	if err != nil {
		return nil, fmt.Errorf("parse the downloaded bundle: %w", err)
	}
	doc.Find(".pc-adv, script, style, ins, iframe, .adv, .adsbygoogle").Remove()

	// B-55: the stub is text, so check it on the parsed document too.
	if strings.Contains(doc.Text(), rateLimitMarker) {
		return nil, fmt.Errorf("the downloaded bundle is the captcha stub: %w", ErrRateLimited)
	}

	found := map[string]Chapter{}
	var order []string
	var parseErr error
	doc.Find("h2[id]").Each(func(_ int, h2 *goquery.Selection) {
		id, _ := h2.Attr("id")
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, dup := found[id]; dup {
			parseErr = fmt.Errorf("the downloaded bundle contains chapter %s twice", id)
			return
		}

		var paragraphs []string
		// Everything between this heading and the next one is the chapter.
		h2.NextUntil("h2").Each(func(_ int, s *goquery.Selection) {
			if goquery.NodeName(s) == "p" {
				if text := normalizeParagraph(s.Text()); text != "" {
					paragraphs = append(paragraphs, text)
				}
				return
			}
			s.Find("p").Each(func(_ int, p *goquery.Selection) {
				if text := normalizeParagraph(p.Text()); text != "" {
					paragraphs = append(paragraphs, text)
				}
			})
		})

		order = append(order, id)
		found[id] = Chapter{Title: normalizeSpace(h2.Text()), Text: strings.Join(paragraphs, "\n\n")}
	})
	if parseErr != nil {
		return nil, parseErr
	}

	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	var unknown []string
	for _, id := range order {
		if !wanted[id] {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("the downloaded bundle contains chapters that were not requested: %s", strings.Join(unknown, ", "))
	}

	out := make([]Chapter, 0, len(ids))
	var missing []string
	for _, id := range ids {
		ch, ok := found[id]
		if !ok {
			missing = append(missing, id)
			continue
		}
		if ch.Text == "" {
			return nil, fmt.Errorf("chapter %s came back empty in the downloaded bundle", id)
		}
		out = append(out, ch)
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("the downloaded bundle is missing chapter(s) %s of the %d requested",
			strings.Join(missing, ", "), len(ids))
	}

	return out, nil
}
