package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/forsen/llm_translator/internal/auth"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/jobs"
	"github.com/forsen/llm_translator/internal/queue"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/forsen/llm_translator/internal/transfetcher"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// importChapterTimeout bounds one import job: the fetch (spaced by the site's
// rate limit), plus the optional alignment LLM call that B-53 moved into the
// job.
const importChapterTimeout = 300

// fetchBatchTimeout bounds one bulk download (§3.17): a single request that
// returns up to BatchSize chapters as one file, plus writing them into the
// page cache.
const fetchBatchTimeout = 600

// TransSiteRegistry is the set of translation sites the import can read.
type TransSiteRegistry interface {
	Match(url string) (transfetcher.Site, error)
	Get(id string) (transfetcher.Site, error)
	List() []transfetcher.Site
}

// SiteCookies is the operator's Cookie header per translation site, keyed by
// the transfetcher site ID. It comes straight from cfg.yaml's sites.cookies
// (this is a single-operator app: there is no per-user cookie storage and no
// paste field). The values are secrets: they go to their site and nowhere
// else — never rendered back into HTML, never logged.
type SiteCookies map[string]string

// SiteImportDeps wires §3.9. It is a separate setter instead of two more
// parameters on the already 16-parameter NewPageHandler.
//
// B-53: no LLM here any more — the preview does not align, and the import jobs
// build their own client from the book's endpoint.
type SiteImportDeps struct {
	Sites   TransSiteRegistry
	Cookies SiteCookies
}

// UseSiteImport enables the "From site" import. Without it the site endpoints
// answer 503 — they never guess a site or fetch without credentials.
func (h *PageHandler) UseSiteImport(d SiteImportDeps) {
	h.transSites = d.Sites
	h.siteCookies = d.Cookies
}

// ---- template data ----

// siteFormData drives partials/import_site_form.
type siteFormData struct {
	BookID string
	Sites  []siteFormEntry
	Error  string
}

type siteFormEntry struct {
	ID string
	// ConfigKey is the cfg.yaml key holding this site's cookie.
	ConfigKey string
	Name      string
	HasCookie bool // whether that key is set — never the cookie itself
}

// sitePreviewData drives partials/import_site_preview.
type sitePreviewData struct {
	BookID   string
	SiteID   string
	SiteName string
	Book     *transfetcher.BookMeta
	Plan     *ImportPlan
	Aligned  bool
	Error    string
	Refused  bool
	// OriginalID links the refusal notice to the original's page (Fetch
	// Chapters lives there): an import needs a fetched original chapter per
	// translated chapter (FK), so a book with none fetched cannot import.
	OriginalID string
	Result     *siteImportResult
	// Unnumbered counts the site's chapter links whose number could not be
	// parsed (typo'd titles/slugs, e.g. «лава 5141.» on ifreedom.su). They can
	// not be placed, so they are listed nowhere — but the user is told.
	Unnumbered int
	// Batch describes the bulk download this import will use (§3.17), nil when
	// it fetches one page per chapter.
	Batch *siteBatchPlan
}

// siteBatchPlan is how the import will be downloaded in bulk: Groups requests
// of at most Size chapters each.
type siteBatchPlan struct {
	Groups int
	Size   int
}

type siteImportResult struct {
	Jobs  int
	From  int
	To    int
	Batch string
	// Downloads is how many bulk downloads (§3.17) feed those import jobs, 0
	// when every chapter is fetched by its own job.
	Downloads int
	BatchSize int
}

// siteImportInput is the validated form shared by preview and commit.
type siteImportInput struct {
	URL         string
	Offset      int
	From        int
	To          int
	Align       bool
	Overwrite   bool
	SkipMissing bool
	// Refresh makes every fetch of this request ignore the page cache (B-54).
	Refresh bool
	// Batch asks for the site's bulk download (§3.17) instead of one request
	// per chapter. Default ON in the form when the site offers one; unticking
	// it is the debugging path back to the per-page import.
	Batch bool
}

// ---- handlers ----

// siteImportForm renders the "From site" tab of the import dialog: the known
// translation sites and whether cfg.yaml carries a cookie for them. There is
// no cookie field and no "forget" button: the cookies come from the config
// file only (§3.9).
func (h *PageHandler) siteImportForm(w http.ResponseWriter, r *http.Request) {
	bookID, ok := h.siteImportPrelude(w, r)
	if !ok {
		return
	}

	data := siteFormData{BookID: bookID.String()}
	for _, s := range h.transSites.List() {
		data.Sites = append(data.Sites, siteFormEntry{
			ID:        s.ID(),
			ConfigKey: siteCookieConfigKey(s),
			Name:      s.Name(),
			HasCookie: h.siteCookies[s.ID()] != "",
		})
	}

	h.render.RenderPartial(w, "import_site_form", data)
}

// siteImportPreview reads the book page and the chapter list ONCE and renders
// the mapping (chapter number + offset) for the whole range. B-53: it fetches
// no chapter page and calls no LLM, so any range previews in one request — the
// per-chapter fetch and the alignment happen in the import jobs.
// It writes nothing at all.
func (h *PageHandler) siteImportPreview(w http.ResponseWriter, r *http.Request) {
	h.handleSiteImport(w, r, false)
}

// siteImport enqueues one import_chapter job per row of the confirmed mapping.
func (h *PageHandler) siteImport(w http.ResponseWriter, r *http.Request) {
	h.handleSiteImport(w, r, true)
}

// siteImportPrelude does the checks every site-import endpoint shares.
func (h *PageHandler) siteImportPrelude(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	ctx := r.Context()
	if h.transSites == nil {
		h.logger.Error("site import is not configured (UseSiteImport was never called)")
		http.Error(w, "site import is not configured", http.StatusServiceUnavailable)
		return uuid.Nil, false
	}
	if !h.ac.Can(ctx, rbac.ActionWrite, rbac.ResTranslatedBook, nil) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return uuid.Nil, false
	}

	bookID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return uuid.Nil, false
	}

	if _, ok := auth.UserIDFromContext(ctx); !ok {
		http.Error(w, "sign in to import from a site", http.StatusForbidden)
		return uuid.Nil, false
	}

	return bookID, true
}

func (h *PageHandler) handleSiteImport(w http.ResponseWriter, r *http.Request, commit bool) {
	ctx := r.Context()
	bookID, ok := h.siteImportPrelude(w, r)
	if !ok {
		return
	}

	book, err := h.books.GetByID(ctx, bookID)
	if err != nil {
		h.logger.Error("get translated book", "error", err, "book_id", bookID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if book == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	in, err := parseSiteImportInput(r, commit)
	if err != nil {
		h.renderSiteError(w, bookID.String(), err.Error())
		return
	}

	site, err := h.transSites.Match(in.URL)
	if err != nil {
		h.renderSiteError(w, bookID.String(), fmt.Sprintf("%v. Supported sites: %s.", err, h.siteNames()))
		return
	}

	creds, err := h.resolveCredentialsFor(site, in.Refresh)
	if err != nil {
		h.renderSiteError(w, bookID.String(), err.Error())
		return
	}

	if commit {
		h.commitSiteImport(w, r, book, site, creds, in)
		return
	}
	h.previewSiteImport(w, r, book, site, creds, in)
}

// siteCookieConfigKey names the cfg.yaml key holding one site's cookie.
func siteCookieConfigKey(site transfetcher.Site) string {
	return "sites.cookies." + site.ID()
}

// resolveCredentialsFor returns the credentials to use for one site: the
// cookie configured in cfg.yaml, and nothing else. A missing cookie is an
// error naming the key, never an anonymous fetch — anonymously the site
// serves paywalled stubs.
func (h *PageHandler) resolveCredentialsFor(site transfetcher.Site, refresh bool) (transfetcher.Credentials, error) {
	cookie := h.siteCookies[site.ID()]
	if cookie == "" {
		return transfetcher.Credentials{}, fmt.Errorf(
			"no cookie configured for %s: set %s in cfg.yaml to the Cookie header of a logged-in session and restart the server — without it the site only serves paywalled stubs",
			site.Name(), siteCookieConfigKey(site))
	}
	return transfetcher.Credentials{Cookie: cookie, Refresh: refresh}, nil
}

func (h *PageHandler) previewSiteImport(
	w http.ResponseWriter,
	r *http.Request,
	book *domain.TranslatedBook,
	site transfetcher.Site,
	creds transfetcher.Credentials,
	in siteImportInput,
) {
	ctx := r.Context()
	bookID := book.ID.String()

	meta, err := site.FetchBookMeta(ctx, in.URL, creds)
	if err != nil {
		h.logger.Error("fetch site book meta", "error", err, "site_id", site.ID(), "url", in.URL)
		h.renderSiteError(w, bookID, h.siteFetchMessage(site, err))
		return
	}

	list, err := site.FetchChapterList(ctx, in.URL, creds)
	if err != nil {
		h.logger.Error("fetch site chapter list", "error", err, "site_id", site.ID(), "url", in.URL)
		h.renderSiteError(w, bookID, h.siteFetchMessage(site, err))
		return
	}

	unnumbered := 0
	for _, c := range list {
		if c.Number <= 0 {
			unnumbered++
		}
	}

	selected := selectSiteChapters(list, in.From, in.To)
	if len(selected) == 0 {
		h.renderSiteError(w, bookID, fmt.Sprintf(
			"%s lists no numbered chapters between %d and %d (the list has %d entries).", site.Name(), in.From, in.To, len(list)))
		return
	}

	originals, existing, err := h.bookAlignmentContext(ctx, book)
	if err != nil {
		h.logger.Error("load alignment context", "error", err, "book_id", book.ID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	plan := planSiteImport(selected, in.Offset, originals, existing, in.Overwrite, in.SkipMissing)

	// The batch size is read off the book page, which this request has just
	// fetched — so ask for the cached one even with "refresh" ticked, instead
	// of downloading the same page twice in one preview.
	cached := creds
	cached.Refresh = false
	bulk, err := h.resolveBatchDownload(ctx, site, cached, in)
	if err != nil {
		h.renderSiteError(w, bookID, err.Error())
		return
	}

	h.render.RenderPartial(w, "import_site_preview", sitePreviewData{
		BookID:     bookID,
		SiteID:     site.ID(),
		SiteName:   site.Name(),
		Book:       meta,
		Plan:       &plan,
		Aligned:    in.Align,
		Refused:    plan.Refused(),
		OriginalID: book.OriginalID.String(),
		Unnumbered: unnumbered,
		Batch:      bulk.planFor(len(plan.Importable())),
	})
}

func (h *PageHandler) commitSiteImport(
	w http.ResponseWriter,
	r *http.Request,
	book *domain.TranslatedBook,
	site transfetcher.Site,
	creds transfetcher.Credentials,
	in siteImportInput,
) {
	ctx := r.Context()
	bookID := book.ID.String()

	mapping, err := parseSiteMapping(r.Form["map"])
	if err != nil {
		h.renderSiteError(w, bookID, err.Error())
		return
	}
	list, err := site.FetchChapterList(ctx, in.URL, creds)
	if err != nil {
		h.logger.Error("fetch site chapter list", "error", err, "site_id", site.ID(), "url", in.URL)
		h.renderSiteError(w, bookID, h.siteFetchMessage(site, err))
		return
	}
	urls := make(map[int]string, len(list))
	siteIDs := make(map[int]string, len(list))
	for _, c := range list {
		if c.Number > 0 {
			urls[c.Number] = c.URL
			siteIDs[c.Number] = c.ID
		}
	}

	originals, _, err := h.bookAlignmentContext(ctx, book)
	if err != nil {
		h.logger.Error("load alignment context", "error", err, "book_id", book.ID)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// B-29/B-23: never queue a second chapter-scoped job for an ordinal that
	// already has one (another import, a translate, a refactor) — both would
	// Upsert the same translated chapter.
	active, err := h.jobRepo.ActiveOrdinalsForBook(ctx, book.ID)
	if err != nil {
		h.logger.Error("list active jobs", "error", err, "book_id", book.ID)
		http.Error(w, "failed to list active jobs", http.StatusInternalServerError)
		return
	}

	numbers := make([]int, 0, len(mapping))
	for ru := range mapping {
		numbers = append(numbers, ru)
	}
	sort.Ints(numbers)

	bulk, err := h.resolveBatchDownload(ctx, site, creds, in)
	if err != nil {
		h.renderSiteError(w, bookID, err.Error())
		return
	}

	minOrdinal, maxOrdinal := 0, 0
	rows := make([]siteImportRow, 0, len(numbers))
	skipped := 0
	for _, ru := range numbers {
		ordinal := mapping[ru]
		url, ok := urls[ru]
		if !ok {
			h.renderSiteError(w, bookID, fmt.Sprintf(
				"%s no longer lists chapter %d — run the preview again.", site.Name(), ru))
			return
		}
		orig, ok := originals[ordinal]
		if !ok {
			h.renderSiteError(w, bookID, fmt.Sprintf(
				"There is no original chapter %d to attach translated chapter %d to — run the preview again.", ordinal, ru))
			return
		}
		if active[ordinal] {
			h.logger.Info("site import skips busy ordinal", "book_id", book.ID, "ordinal", ordinal)
			skipped++
			continue
		}
		// §3.17: the bulk download addresses chapters by the site's own id.
		// A chapter listed without one cannot be in a group, and guessing an
		// id would download somebody else's text.
		if bulk != nil && siteIDs[ru] == "" {
			h.renderSiteError(w, bookID, fmt.Sprintf(
				"%s lists chapter %d without an id of its own, so it cannot be part of a batch download — untick “batch download” to import chapter by chapter.",
				site.Name(), ru))
			return
		}

		if minOrdinal == 0 || ordinal < minOrdinal {
			minOrdinal = ordinal
		}
		if ordinal > maxOrdinal {
			maxOrdinal = ordinal
		}

		rows = append(rows, siteImportRow{
			number:     ru,
			ordinal:    ordinal,
			url:        url,
			siteID:     siteIDs[ru],
			originalID: orig.ID,
		})
	}

	if len(rows) == 0 {
		if skipped > 0 {
			h.renderSiteError(w, bookID, fmt.Sprintf(
				"Nothing to import: all %d chapter(s) already have a job running or queued for them.", skipped))
			return
		}
		h.renderSiteError(w, bookID, "Nothing to import: the preview offered no importable chapters.")
		return
	}

	b, count := buildSiteImportBatch(book, site, in, rows, bulk)

	params := b.Params()
	params.Name = fmt.Sprintf("Import: %s ch.%d-%d", book.Title, minOrdinal, maxOrdinal)

	if _, _, err := h.jobsSvc.EnqueueBatch(ctx, params); err != nil {
		h.logger.Error("enqueue site import batch", "error", err, "book_id", book.ID, "jobs", count)
		w.WriteHeader(http.StatusInternalServerError)
		h.render.RenderPartial(w, "import_site_preview", sitePreviewData{
			BookID: bookID,
			Error:  fmt.Sprintf("Could not create the import jobs: %v", err),
		})
		return
	}

	result := bulk.planFor(count)

	w.Header().Set("HX-Trigger", "translation-started")
	h.render.RenderPartial(w, "import_site_preview", sitePreviewData{
		BookID:   bookID,
		SiteID:   site.ID(),
		SiteName: site.Name(),
		Result: &siteImportResult{
			Jobs:      count,
			From:      minOrdinal,
			To:        maxOrdinal,
			Batch:     params.Name,
			Downloads: result.groups(),
			BatchSize: result.chapters(),
		},
	})
}

// siteImportRow is one chapter the commit will import: what the preview
// mapped, plus what the site needs to hand it over.
type siteImportRow struct {
	number     int    // the chapter number the site states
	ordinal    int    // the ordinal it is attached to
	url        string // the chapter page URL (also the page-cache key)
	siteID     string // the site's own id for the chapter (§3.17, may be "")
	originalID uuid.UUID
}

// siteBulkDownload is the site's bulk download as this request will use it.
// nil means "one request per chapter" — the site has none, or the user
// unticked the box.
type siteBulkDownload struct {
	size int
}

// planFor describes how many downloads n chapters take. It answers on a nil
// receiver so the callers do not have to branch.
func (d *siteBulkDownload) planFor(n int) *siteBatchPlan {
	if d == nil || n == 0 {
		return nil
	}
	return &siteBatchPlan{Groups: (n + d.size - 1) / d.size, Size: d.size}
}

// groups and chapters read a plan that may be nil (no bulk download).
func (p *siteBatchPlan) groups() int {
	if p == nil {
		return 0
	}
	return p.Groups
}

func (p *siteBatchPlan) chapters() int {
	if p == nil {
		return 0
	}
	return p.Size
}

// resolveBatchDownload decides whether this import uses the site's bulk
// download (§3.17). It returns nil (per-page import, exactly as before) when
// the box is unticked or the site does not offer one — but a site that offers
// one and then refuses is an ERROR, never a silent per-page import: the user
// asked for it and has to be told what to do about it.
func (h *PageHandler) resolveBatchDownload(
	ctx context.Context,
	site transfetcher.Site,
	creds transfetcher.Credentials,
	in siteImportInput,
) (*siteBulkDownload, error) {
	if !in.Batch {
		return nil, nil
	}
	downloader, ok := site.(transfetcher.BatchDownloader)
	if !ok {
		return nil, nil
	}
	size, err := downloader.BatchSize(ctx, in.URL, creds)
	if err != nil {
		h.logger.Error("site batch size", "error", err, "site_id", site.ID(), "url", in.URL)
		return nil, fmt.Errorf(
			"%s will not bulk-download this book: %v. Untick “batch download” to import chapter by chapter, or fix the session in %s.",
			site.Name(), err, siteCookieConfigKey(site))
	}
	if size < 1 {
		return nil, fmt.Errorf(
			"%s reports a batch download size of %d — untick “batch download” to import chapter by chapter.", site.Name(), size)
	}
	return &siteBulkDownload{size: size}, nil
}

// buildSiteImportBatch turns the mapped chapters into the job DAG, and returns
// it with the number of import jobs in it.
//
// Without a bulk download (bulk == nil) it is what B-53 built: one
// `import_chapter` per chapter, chained, each with its §3.14 `check_quality`
// sibling — chained because every one of those jobs fetches a page from a
// rate-limited site with one session.
//
// With one (§3.17) the chapters are grouped into ≤ bulk.size `fetch_batch`
// jobs; the whole thing stays one strict chain (download → its imports, one
// after another → next download …) so a failed chapter blocks everything
// after it — the user must never end up with chapters 101–200 while 1–100
// have gaps (2026-08-18).
func buildSiteImportBatch(
	book *domain.TranslatedBook,
	site transfetcher.Site,
	in siteImportInput,
	rows []siteImportRow,
	bulk *siteBulkDownload,
) (*queue.BatchBuilder, int) {
	b := queue.NewBatch("")

	addImport := func(row siteImportRow, after *queue.Job) queue.Job {
		j := b.Add("import_chapter", fmt.Sprintf("Import ch.%d", row.ordinal), jobs.ImportChapterPayload{
			TranslatedBookID: book.ID,
			ChapterID:        row.originalID,
			Ordinal:          row.ordinal,
			SiteNumber:       row.number,
			URL:              row.url,
			SiteID:           site.ID(),
			Align:            in.Align,
		}).WithTimeout(importChapterTimeout)
		if after != nil {
			j.After(*after)
		}
		// §3.14: the check hangs off this import only — the next import must
		// not wait for it.
		addQualityCheck(b, book.ID, row.originalID, row.ordinal, &j)
		return j
	}

	if bulk == nil {
		var prev *queue.Job
		for _, row := range rows {
			j := addImport(row, prev)
			prev = &j
		}
		return b, len(rows)
	}

	// §3.17 + user rule (2026-08-18): the import stays strictly ORDERED even
	// with bulk downloads — download group 1 → import ch.1 → ch.2 → … →
	// download group 2 → import ch.101 → …. A failed chapter blocks everything
	// after it, so there are never chapters 101–200 while 1–100 have gaps.
	groups := chunkImportRows(rows, bulk.size)
	var prev *queue.Job
	for _, g := range groups {
		ids := make([]string, 0, len(g))
		urls := make([]string, 0, len(g))
		for _, row := range g {
			ids = append(ids, row.siteID)
			urls = append(urls, row.url)
		}
		dl := b.Add("fetch_batch",
			fmt.Sprintf("Download ch.%d-%d (%d chapters)", g[0].number, g[len(g)-1].number, len(g)),
			jobs.FetchBatchPayload{
				TranslatedBookID: book.ID,
				SiteID:           site.ID(),
				BookURL:          in.URL,
				ChapterIDs:       ids,
				ChapterURLs:      urls,
			}).WithTimeout(fetchBatchTimeout)
		if prev != nil {
			dl.After(*prev)
		}
		prev = &dl
		for _, row := range g {
			j := addImport(row, prev)
			prev = &j
		}
	}
	return b, len(rows)
}

// chunkImportRows splits the rows into groups of at most size, in order.
func chunkImportRows(rows []siteImportRow, size int) [][]siteImportRow {
	groups := make([][]siteImportRow, 0, (len(rows)+size-1)/size)
	for start := 0; start < len(rows); start += size {
		end := min(start+size, len(rows))
		groups = append(groups, rows[start:end])
	}
	return groups
}

// bookAlignmentContext loads the book's original chapters (by ordinal) and the
// ordinals that already have a translation.
func (h *PageHandler) bookAlignmentContext(ctx context.Context, book *domain.TranslatedBook) (map[int]*domain.OriginalChapter, map[int]bool, error) {
	originalChapters, err := h.originalChapters.ListByOriginal(ctx, book.OriginalID, domain.SortAsc, 0, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("list original chapters: %w", err)
	}
	originals := make(map[int]*domain.OriginalChapter, len(originalChapters))
	for _, ch := range originalChapters {
		originals[ch.Ordinal] = ch
	}

	translated, err := h.chapters.ListByBook(ctx, book.ID, domain.SortAsc, 0, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("list translated chapters: %w", err)
	}
	existing := make(map[int]bool, len(translated))
	for _, ch := range translated {
		existing[ch.Ordinal] = true
	}

	return originals, existing, nil
}

// ---- input parsing ----

func parseSiteImportInput(r *http.Request, commit bool) (siteImportInput, error) {
	if err := r.ParseForm(); err != nil {
		return siteImportInput{}, fmt.Errorf("could not read the form: %v", err)
	}

	in := siteImportInput{
		URL:         strings.TrimSpace(r.FormValue("url")),
		Align:       r.FormValue("align") != "",
		Overwrite:   r.FormValue("overwrite") != "",
		SkipMissing: r.FormValue("skip_missing") != "",
		Refresh:     r.FormValue("refresh") != "",
		Batch:       r.FormValue("batch") != "",
	}

	if in.URL == "" {
		return in, fmt.Errorf("paste the URL of the book's page on the translation site")
	}

	if raw := strings.TrimSpace(r.FormValue("offset")); raw != "" {
		offset, err := strconv.Atoi(raw)
		if err != nil {
			return in, fmt.Errorf("offset must be a whole number, got %q", raw)
		}
		in.Offset = offset
	}

	// The commit works off the mapping the preview produced; the range only
	// matters while building that mapping.
	if commit {
		return in, nil
	}

	from, err := strconv.Atoi(strings.TrimSpace(r.FormValue("from")))
	if err != nil || from < 1 {
		return in, fmt.Errorf("“from” must be a chapter number >= 1")
	}
	to, err := strconv.Atoi(strings.TrimSpace(r.FormValue("to")))
	if err != nil || to < from {
		return in, fmt.Errorf("“to” must be a chapter number >= “from”")
	}
	in.From, in.To = from, to

	return in, nil
}

// selectSiteChapters keeps the numbered chapters inside the range.
func selectSiteChapters(list []transfetcher.ChapterMeta, from, to int) []SiteChapter {
	var out []SiteChapter
	for _, c := range list {
		if c.Number < from || c.Number > to {
			continue
		}
		out = append(out, SiteChapter{Number: c.Number, Title: c.Title, URL: c.URL})
	}
	return out
}

// parseSiteMapping reads the hidden "<ru>:<cn>" rows the preview rendered.
func parseSiteMapping(values []string) (map[int]int, error) {
	mapping := make(map[int]int, len(values))
	for _, v := range values {
		ru, cn, ok := strings.Cut(strings.TrimSpace(v), ":")
		if !ok {
			return nil, fmt.Errorf("malformed chapter mapping %q — run the preview again", v)
		}
		ruN, err := strconv.Atoi(ru)
		if err != nil || ruN < 1 {
			return nil, fmt.Errorf("malformed chapter mapping %q — run the preview again", v)
		}
		cnN, err := strconv.Atoi(cn)
		if err != nil || cnN < 1 {
			return nil, fmt.Errorf("malformed chapter mapping %q — run the preview again", v)
		}
		if _, dup := mapping[ruN]; dup {
			return nil, fmt.Errorf("chapter %d is mapped twice — run the preview again", ruN)
		}
		mapping[ruN] = cnN
	}
	if len(mapping) == 0 {
		return nil, fmt.Errorf("nothing to import: run the preview and confirm the alignment first")
	}
	return mapping, nil
}

// siteFetchMessage turns a fetch failure into something the user can act on.
func (h *PageHandler) siteFetchMessage(site transfetcher.Site, err error) string {
	if errors.Is(err, transfetcher.ErrChallenge) {
		return fmt.Sprintf(
			"%s answered with an anti-bot challenge. The cookies are bound to the browser's IP — open the site in your browser and put fresh cookies into %s in cfg.yaml.",
			site.Name(), siteCookieConfigKey(site))
	}
	return fmt.Sprintf("Could not read %s: %v", site.Name(), err)
}

func (h *PageHandler) siteNames() string {
	var names []string
	for _, s := range h.transSites.List() {
		names = append(names, s.Name())
	}
	return strings.Join(names, ", ")
}

// renderSiteError answers with the preview partial (400 so the dialog's
// beforeSwap hook shows it instead of htmx dropping the body).
func (h *PageHandler) renderSiteError(w http.ResponseWriter, bookID, msg string) {
	w.WriteHeader(http.StatusBadRequest)
	h.render.RenderPartial(w, "import_site_preview", sitePreviewData{BookID: bookID, Error: msg})
}
