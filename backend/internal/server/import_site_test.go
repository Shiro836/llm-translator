package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/auth"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/jobs"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/forsen/llm_translator/internal/transfetcher"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// ---- fakes ----

// fakeSite serves canned chapters instead of ifreedom.su.
type fakeSite struct {
	meta        *transfetcher.BookMeta
	list        []transfetcher.ChapterMeta
	chapters    map[string]*transfetcher.Chapter // by URL
	err         error
	fetchedURL  []string
	seenCookie  []string
	seenRefresh []bool
}

func (f *fakeSite) ID() string   { return "fakesite" }
func (f *fakeSite) Name() string { return "fake.site" }
func (f *fakeSite) Matches(u string) bool {
	return strings.HasPrefix(u, "https://fake.site/")
}
func (f *fakeSite) FetchBookMeta(_ context.Context, _ string, c transfetcher.Credentials) (*transfetcher.BookMeta, error) {
	f.seenCookie = append(f.seenCookie, c.Cookie)
	f.seenRefresh = append(f.seenRefresh, c.Refresh)
	if f.err != nil {
		return nil, f.err
	}
	return f.meta, nil
}
func (f *fakeSite) FetchChapterList(_ context.Context, _ string, c transfetcher.Credentials) ([]transfetcher.ChapterMeta, error) {
	f.seenCookie = append(f.seenCookie, c.Cookie)
	f.seenRefresh = append(f.seenRefresh, c.Refresh)
	if f.err != nil {
		return nil, f.err
	}
	return f.list, nil
}
func (f *fakeSite) FetchChapter(_ context.Context, u string, c transfetcher.Credentials) (*transfetcher.Chapter, error) {
	f.fetchedURL = append(f.fetchedURL, u)
	f.seenCookie = append(f.seenCookie, c.Cookie)
	if f.err != nil {
		return nil, f.err
	}
	ch, ok := f.chapters[u]
	if !ok {
		return nil, fmt.Errorf("fakeSite: no chapter at %s", u)
	}
	return ch, nil
}

// fakeBatchSite is a fakeSite that also offers the bulk download (§3.17), i.e.
// what ifreedom is behind a subscribed session. A plain fakeSite deliberately
// does NOT implement the interface — that is the per-page path.
type fakeBatchSite struct {
	*fakeSite
	size      int
	sizeErr   error
	sizeCalls int
}

func (f *fakeBatchSite) BatchSize(_ context.Context, _ string, _ transfetcher.Credentials) (int, error) {
	f.sizeCalls++
	if f.sizeErr != nil {
		return 0, f.sizeErr
	}
	return f.size, nil
}

func (f *fakeBatchSite) FetchChapterBatch(context.Context, string, []string, transfetcher.Credentials) ([]transfetcher.Chapter, error) {
	panic("the server never downloads: the fetch_batch job does")
}

type fakeTransRegistry struct{ site transfetcher.Site }

func (f *fakeTransRegistry) Match(u string) (transfetcher.Site, error) {
	if f.site.Matches(u) {
		return f.site, nil
	}
	return nil, fmt.Errorf("no known translation site handles %q", u)
}
func (f *fakeTransRegistry) Get(id string) (transfetcher.Site, error) {
	if id == f.site.ID() {
		return f.site, nil
	}
	return nil, fmt.Errorf("unknown translation site: %q", id)
}
func (f *fakeTransRegistry) List() []transfetcher.Site { return []transfetcher.Site{f.site} }

type fakeJobsSvc struct {
	batches []*domain.CreateBatchParams
	err     error
}

func (f *fakeJobsSvc) Enqueue(context.Context, *domain.CreateJobParams) (*domain.Job, error) {
	panic("not used")
}
func (f *fakeJobsSvc) EnqueueBatch(_ context.Context, p *domain.CreateBatchParams) (*domain.JobBatch, []*domain.Job, error) {
	if f.err != nil {
		return nil, nil, f.err
	}
	f.batches = append(f.batches, p)
	name := p.Name
	return &domain.JobBatch{ID: uuid.New(), Name: &name}, nil, nil
}
func (f *fakeJobsSvc) GetJob(context.Context, uuid.UUID) (*domain.Job, error)        { return nil, nil }
func (f *fakeJobsSvc) GetBatch(context.Context, uuid.UUID) (*domain.JobBatch, error) { return nil, nil }
func (f *fakeJobsSvc) ListBatches(context.Context, int) ([]*domain.BatchSummary, error) {
	return nil, nil
}
func (f *fakeJobsSvc) ListJobsByBatch(context.Context, uuid.UUID) ([]*domain.Job, error) {
	return nil, nil
}
func (f *fakeJobsSvc) CancelBatch(context.Context, uuid.UUID) (int, error) { return 0, nil }
func (f *fakeJobsSvc) CancelJob(context.Context, uuid.UUID) error          { return nil }
func (f *fakeJobsSvc) RetryBatch(context.Context, uuid.UUID) (int, error)  { return 0, nil }

type fakeEndpointSvc struct{ ep *domain.LLMEndpoint }

func (f *fakeEndpointSvc) Create(context.Context, *domain.CreateEndpointParams) (*domain.LLMEndpoint, error) {
	panic("not used")
}
func (f *fakeEndpointSvc) GetByID(context.Context, uuid.UUID) (*domain.LLMEndpoint, error) {
	return f.ep, nil
}
func (f *fakeEndpointSvc) List(context.Context) ([]*domain.LLMEndpoint, error) { return nil, nil }
func (f *fakeEndpointSvc) Update(context.Context, uuid.UUID, *domain.UpdateEndpointParams) (*domain.LLMEndpoint, error) {
	return nil, nil
}
func (f *fakeEndpointSvc) Delete(context.Context, uuid.UUID) error { return nil }

// ---- harness ----

type siteHarness struct {
	handler *PageHandler
	router  *chi.Mux
	book    *domain.TranslatedBook
	site    *fakeSite
	batch   *fakeBatchSite // nil when the site has no bulk download
	jobs    *fakeJobsSvc
	jobRepo *fakeJobActivity
	userID  uuid.UUID
}

type siteHarnessOpts struct {
	originalOrdinals   []int
	translatedOrdinals []int
	siteChapters       []int        // chapter numbers the site offers
	hintedChapters     map[int]bool // pages that carry the login prompt
	canWrite           bool
	// configuredCookie is the cookie for the fake site in cfg.yaml's
	// sites.cookies map. Empty = the operator did not configure this site.
	configuredCookie string
	configured       bool
	// activeOrdinals are the ordinals that already have an active
	// chapter-scoped job (B-29: the import must not queue a second one).
	activeOrdinals map[int]bool
	// batchSize > 0 (or batchSizeErr) makes the site a BatchDownloader
	// (§3.17): it bundles that many chapters into one download.
	batchSize    int
	batchSizeErr error
}

func newSiteHarness(t *testing.T, o siteHarnessOpts) *siteHarness {
	t.Helper()

	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}

	endpointID := uuid.New()
	book := &domain.TranslatedBook{
		ID: uuid.New(), OriginalID: uuid.New(), Title: "Книга", TargetLang: "ru",
		AgentEndpointID: &endpointID,
	}

	origs := make([]*domain.OriginalChapter, 0, len(o.originalOrdinals))
	for _, ord := range o.originalOrdinals {
		title := fmt.Sprintf("第%d章", ord)
		origs = append(origs, &domain.OriginalChapter{
			ID: uuid.New(), OriginalID: book.OriginalID, Ordinal: ord, Title: &title,
			RawText: fmt.Sprintf("原文第%d章的开头。", ord),
		})
	}
	trans := make([]*domain.TranslatedChapter, 0, len(o.translatedOrdinals))
	for _, ord := range o.translatedOrdinals {
		trans = append(trans, &domain.TranslatedChapter{
			ID: uuid.New(), TranslatedBookID: book.ID, Ordinal: ord, Source: domain.ChapterSourceAgent,
		})
	}

	site := &fakeSite{
		meta:     &transfetcher.BookMeta{Title: "Книга на сайте", SourceLang: "Китайский", TotalChapters: len(o.siteChapters)},
		chapters: map[string]*transfetcher.Chapter{},
	}
	for _, n := range o.siteChapters {
		u := fmt.Sprintf("https://fake.site/book/glava-%d-x/", n)
		site.list = append(site.list, transfetcher.ChapterMeta{
			Number: n, Title: fmt.Sprintf("Глава %d. Название", n), URL: u,
			ID: fmt.Sprintf("%d", 100000+n),
		})
		site.chapters[u] = &transfetcher.Chapter{
			Title:        fmt.Sprintf("Глава %d. Название", n),
			Text:         fmt.Sprintf("Начало главы %d.\n\nВторой абзац.", n),
			AuthWallHint: o.hintedChapters[n],
		}
	}

	var perms []rbac.Permission
	if o.canWrite {
		perms = []rbac.Permission{{Action: rbac.ActionWrite, ResourceType: rbac.ResTranslatedBook}}
	}

	cookies := SiteCookies{}
	if o.configuredCookie != "" {
		cookies[site.ID()] = o.configuredCookie
	}
	jobsSvc := &fakeJobsSvc{}
	jobRepo := &fakeJobActivity{active: o.activeOrdinals}

	h := &PageHandler{
		render:           renderer,
		books:            &fakeBookSvc{book: book},
		chapters:         &fakeChapterSvc{existing: trans},
		originalChapters: &fakeOriginalChapterSvc{chapters: origs},
		endpoints:        &fakeEndpointSvc{ep: &domain.LLMEndpoint{ID: endpointID, Name: "ep", MaxOutputTokens: 8192}},
		jobsSvc:          jobsSvc,
		jobRepo:          jobRepo,
		ac:               rbac.NewChecker(&fakePermStore{perms: perms}, 0),
		logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	var registered transfetcher.Site = site
	var batch *fakeBatchSite
	if o.batchSize > 0 || o.batchSizeErr != nil {
		batch = &fakeBatchSite{fakeSite: site, size: o.batchSize, sizeErr: o.batchSizeErr}
		registered = batch
	}
	if o.configured {
		h.UseSiteImport(SiteImportDeps{
			Sites:   &fakeTransRegistry{site: registered},
			Cookies: cookies,
		})
	}

	router := chi.NewRouter()
	router.Get("/books/{id}/import/site/form", h.siteImportForm)
	router.Post("/books/{id}/import/site/preview", h.siteImportPreview)
	router.Post("/books/{id}/import/site", h.siteImport)

	return &siteHarness{
		handler: h, router: router, book: book, site: site, batch: batch,
		jobs: jobsSvc, jobRepo: jobRepo, userID: uuid.New(),
	}
}

// defaults builds a working harness: originals 1..10, site chapters 1..5.
func defaultSiteHarness(t *testing.T) *siteHarness {
	t.Helper()
	return newSiteHarness(t, siteHarnessOpts{
		originalOrdinals: []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
		siteChapters:     []int{1, 2, 3, 4, 5},
		canWrite:         true,
		configuredCookie: "session=cfg",
		configured:       true,
	})
}

func (h *siteHarness) post(t *testing.T, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(auth.WithUserID(req.Context(), h.userID))
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func (h *siteHarness) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req = req.WithContext(auth.WithUserID(req.Context(), h.userID))
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func previewForm(extra map[string]string) url.Values {
	v := url.Values{}
	v.Set("url", "https://fake.site/book/")
	v.Set("from", "1")
	v.Set("to", "5")
	v.Set("offset", "0")
	for k, val := range extra {
		v.Set(k, val)
	}
	return v
}

// ---- tests ----

// Without alignment the preview places chapters by their number + offset and
// writes nothing.
func TestSiteImportPreviewWithoutAlignment(t *testing.T) {
	h := defaultSiteHarness(t)

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site/preview", previewForm(map[string]string{"offset": "2"}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "5 to import") {
		t.Errorf("counts missing:\n%s", body)
	}
	// ch.1 → ordinal 3 with offset 2.
	if !strings.Contains(body, `value="1:3"`) {
		t.Errorf("mapping for chapter 1 missing:\n%s", body)
	}
	if !strings.Contains(body, "Книга на сайте") {
		t.Error("the site's book meta is not shown")
	}
	// B-53: the preview never fetches a chapter page.
	if len(h.site.fetchedURL) != 0 {
		t.Errorf("fetched %v chapter pages with alignment off", h.site.fetchedURL)
	}
	if len(h.jobs.batches) != 0 {
		t.Error("the preview enqueued jobs")
	}
	// The cookie configured in cfg.yaml must reach the site and never the response.
	if strings.Contains(body, "session=cfg") {
		t.Error("the cookie leaked into the rendered HTML")
	}
	if len(h.site.seenCookie) == 0 || h.site.seenCookie[0] != "session=cfg" {
		t.Errorf("cookies passed to the site: %v", h.site.seenCookie)
	}
}

// No cookie for this site in cfg.yaml → an error naming the config key, and
// nothing is fetched (anonymously the site only serves paywalled stubs).
func TestSiteImportPreviewWithoutConfiguredCookie(t *testing.T) {
	for _, path := range []string{"/import/site/preview", "/import/site"} {
		h := newSiteHarness(t, siteHarnessOpts{
			originalOrdinals: []int{1, 2, 3},
			siteChapters:     []int{1, 2, 3},
			canWrite:         true,
			configured:       true,
		})

		form := previewForm(nil)
		form["map"] = []string{"1:1"}
		rec := h.post(t, "/books/"+h.book.ID.String()+path, form)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400", path, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "sites.cookies.fakesite") || !strings.Contains(body, "cfg.yaml") {
			t.Errorf("%s: the error does not name the config key: %s", path, body)
		}
		if len(h.site.seenCookie) != 0 {
			t.Errorf("%s: the site was contacted without credentials: %v", path, h.site.seenCookie)
		}
	}
}

// The form never accepts a cookie: the only source is cfg.yaml, so a cookie
// posted with the form is ignored, not saved and not sent to the site.
func TestSiteImportIgnoresPostedCookie(t *testing.T) {
	h := defaultSiteHarness(t)

	form := previewForm(map[string]string{"cookie": "session=typed"})
	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site/preview", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	for _, c := range h.site.seenCookie {
		if c != "session=cfg" {
			t.Fatalf("cookie sent to the site = %q, want the configured one", c)
		}
	}
	if strings.Contains(rec.Body.String(), "session=typed") {
		t.Error("the posted cookie was rendered back into the HTML")
	}
}

func TestSiteImportPreviewRejectsBadInput(t *testing.T) {
	tests := []struct {
		name string
		form url.Values
		want string
	}{
		{"no url", previewForm(map[string]string{"url": ""}), "paste the URL"},
		{"unknown site", previewForm(map[string]string{"url": "https://example.com/book/"}), "no known translation site"},
		{"to before from", previewForm(map[string]string{"from": "9", "to": "2"}), "must be a chapter number"},
		{"bad offset", previewForm(map[string]string{"offset": "x"}), "offset must be a whole number"},
		{"empty range", previewForm(map[string]string{"from": "900", "to": "905"}), "lists no numbered chapters"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := defaultSiteHarness(t)
			rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site/preview", tt.form)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body: %s)", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tt.want) {
				t.Errorf("body %q does not mention %q", rec.Body.String(), tt.want)
			}
		})
	}
}

// The commit enqueues one chained job per mapped chapter and writes nothing itself.
func TestSiteImportEnqueuesChainedJobs(t *testing.T) {
	h := defaultSiteHarness(t)

	form := previewForm(nil)
	form.Del("from")
	form.Del("to")
	form["map"] = []string{"3:5", "1:3", "2:4"}

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("HX-Trigger") != "translation-started" {
		t.Errorf("HX-Trigger = %q", rec.Header().Get("HX-Trigger"))
	}
	if len(h.jobs.batches) != 1 {
		t.Fatalf("batches = %d, want 1", len(h.jobs.batches))
	}
	batch := h.jobs.batches[0]
	if batch.Name != "Import: Книга ch.3-5" {
		t.Errorf("batch name = %q", batch.Name)
	}
	// 3 imports, each followed by its §3.14 quality check.
	if len(batch.Jobs) != 6 {
		t.Fatalf("jobs = %d, want 6 (3 imports + 3 checks)", len(batch.Jobs))
	}
	for i := 0; i < 6; i += 2 {
		j := batch.Jobs[i]
		if j.JobType != "import_chapter" {
			t.Errorf("job %d type = %q", i, j.JobType)
		}
		// B-53: the job now also fetches the page, aligns it and runs the cut
		// check, so its timeout covers those LLM calls.
		if j.TimeoutSeconds != importChapterTimeout {
			t.Errorf("job %d timeout = %d, want %d", i, j.TimeoutSeconds, importChapterTimeout)
		}
		if i > 0 && (len(j.DependsOn) != 1 || j.DependsOn[0] != i-2) {
			t.Errorf("job %d depends on %v, want [%d] (sequential imports)", i, j.DependsOn, i-2)
		}
	}
	// Ordered by the site's chapter number: ru1→3, ru2→4, ru3→5.
	if batch.Jobs[0].Label != "Import ch.3" || batch.Jobs[4].Label != "Import ch.5" {
		t.Errorf("labels = %q .. %q", batch.Jobs[0].Label, batch.Jobs[4].Label)
	}

	payload, ok := batch.Jobs[0].Payload.(jobs.ImportChapterPayload)
	if !ok {
		t.Fatalf("payload type = %T", batch.Jobs[0].Payload)
	}
	if payload.Ordinal != 3 || payload.SiteID != "fakesite" {
		t.Errorf("payload = %+v", payload)
	}
	if payload.URL != "https://fake.site/book/glava-1-x/" {
		t.Errorf("payload url = %q (must be the site chapter 1)", payload.URL)
	}
	if payload.TranslatedBookID != h.book.ID || payload.ChapterID == uuid.Nil {
		t.Errorf("payload ids = %+v", payload)
	}
}

func TestSiteImportRejectsBrokenMapping(t *testing.T) {
	for _, maps := range [][]string{
		nil,
		{"nonsense"},
		{"1:0"},
		{"1:3", "1:4"},
		{"99:3"}, // chapter the site does not list
		{"1:99"}, // ordinal without an original chapter
	} {
		h := defaultSiteHarness(t)
		form := previewForm(nil)
		form["map"] = maps
		rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site", form)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("map %v: status = %d, want 400 (body %s)", maps, rec.Code, rec.Body.String())
		}
		if len(h.jobs.batches) != 0 {
			t.Errorf("map %v: enqueued a batch", maps)
		}
	}
}

func TestSiteImportRequiresWritePermission(t *testing.T) {
	h := newSiteHarness(t, siteHarnessOpts{
		originalOrdinals: []int{1, 2, 3},
		siteChapters:     []int{1, 2, 3},
		canWrite:         false,
		configuredCookie: "session=cfg",
		configured:       true,
	})

	for _, path := range []string{"/import/site/preview", "/import/site"} {
		rec := h.post(t, "/books/"+h.book.ID.String()+path, previewForm(nil))
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: status = %d, want 403", path, rec.Code)
		}
	}
	if rec := h.get(t, "/books/"+h.book.ID.String()+"/import/site/form"); rec.Code != http.StatusForbidden {
		t.Errorf("form: status = %d, want 403", rec.Code)
	}
}

// Without UseSiteImport the endpoints must say so, not panic.
func TestSiteImportNotConfigured(t *testing.T) {
	h := newSiteHarness(t, siteHarnessOpts{
		originalOrdinals: []int{1},
		siteChapters:     []int{1},
		canWrite:         true,
		configured:       false,
	})

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site/preview", previewForm(nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

// The form lists the sites and where their cookies come from. There is no
// cookie field and no "forget cookies" button any more (§3.9: cfg.yaml).
func TestSiteImportFormListsSites(t *testing.T) {
	h := defaultSiteHarness(t)

	rec := h.get(t, "/books/"+h.book.ID.String()+"/import/site/form")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "fake.site") {
		t.Error("the site is not listed")
	}
	if strings.Contains(body, "session=cfg") {
		t.Error("the cookie value was rendered")
	}
	if strings.Contains(body, `name="cookie"`) {
		t.Errorf("the form still has a cookie field:\n%s", body)
	}
	for _, gone := range []string{"Forget cookies", "import/site/forget"} {
		if strings.Contains(body, gone) {
			t.Errorf("the form still offers %q:\n%s", gone, body)
		}
	}
	if !strings.Contains(body, "sites.cookies.fakesite") {
		t.Errorf("the form does not name the config key:\n%s", body)
	}
}

// A site with no cookie in cfg.yaml is shown as unconfigured, with the key to set.
func TestSiteImportFormReportsMissingCookie(t *testing.T) {
	h := newSiteHarness(t, siteHarnessOpts{
		originalOrdinals: []int{1},
		siteChapters:     []int{1},
		canWrite:         true,
		configured:       true,
	})

	rec := h.get(t, "/books/"+h.book.ID.String()+"/import/site/form")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "sites.cookies.fakesite") {
		t.Errorf("the missing key is not named:\n%s", rec.Body.String())
	}
}

// A challenge page must be reported as "refresh your cookies", not as a
// generic failure.
func TestSiteImportReportsChallenge(t *testing.T) {
	h := defaultSiteHarness(t)
	h.site.err = fmt.Errorf("https://fake.site/book/: %w", transfetcher.ErrChallenge)

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site/preview", previewForm(nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "fresh cookies") {
		t.Errorf("body: %s", rec.Body.String())
	}
}

// The book page's import dialog offers the site tab.
func TestBookPageRendersSiteImportTab(t *testing.T) {
	h := newImportHarness(t, []int{1, 2}, nil, true)
	renderer := h.handler.render

	var buf strings.Builder
	rec := httptest.NewRecorder()
	renderer.RenderPartial(rec, "import_site_form", siteFormData{
		BookID: uuid.New().String(),
		Sites:  []siteFormEntry{{ID: "ifreedom", Name: "ifreedom.su"}},
	})
	buf.WriteString(rec.Body.String())
	if strings.Contains(buf.String(), `name="cookie"`) {
		t.Errorf("form partial still renders a cookie field:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "ifreedom.su") {
		t.Errorf("form partial does not list the site:\n%s", buf.String())
	}
}

// B-57: the cut check is gone. The dialog no longer offers to check every
// chapter for truncated text, nor to "import cut chapters anyway" — a cut
// verdict is evidence (a `cut` flag), never a veto, and the ending comparison
// lives in `check_quality` only.
func TestSiteImportFormHasNoCutCheckboxes(t *testing.T) {
	h := newImportHarness(t, []int{1, 2}, nil, true)

	rec := httptest.NewRecorder()
	h.handler.render.RenderPartial(rec, "import_site_form", siteFormData{
		BookID: uuid.New().String(),
		Sites:  []siteFormEntry{{ID: "ifreedom", Name: "ifreedom.su"}},
	})
	body := rec.Body.String()
	for _, gone := range []string{`name="check_cut"`, `name="import_cut"`, "cut anyway", "truncated text"} {
		if strings.Contains(body, gone) {
			t.Errorf("the form still offers %q:\n%s", gone, body)
		}
	}
}

func TestSiteImportPreviewReportsUnnumberedChapters(t *testing.T) {
	h := defaultSiteHarness(t)
	h.site.list = append(h.site.list, transfetcher.ChapterMeta{
		Number: 0,
		Title:  "лава 5141. Цель Чу Фэна",
		URL:    "https://fake.site/book/lava-5141-cel/",
	})

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site/preview", previewForm(nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "state no chapter number") {
		t.Errorf("the unnumbered chapter is not reported:\n%s", rec.Body.String())
	}
}

// B-29/B-23: an ordinal that already has an active chapter-scoped job (of any
// type — another import, a translate, a refactor) is skipped: two jobs would
// both Upsert the same translated chapter.
func TestSiteImportSkipsOrdinalsWithActiveJob(t *testing.T) {
	h := newSiteHarness(t, siteHarnessOpts{
		originalOrdinals: []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
		siteChapters:     []int{1, 2, 3, 4, 5},
		canWrite:         true,
		configuredCookie: "session=cfg",
		configured:       true,
		activeOrdinals:   map[int]bool{4: true},
	})

	form := previewForm(nil)
	form.Del("from")
	form.Del("to")
	form["map"] = []string{"1:3", "2:4", "3:5"}

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	if len(h.jobs.batches) != 1 {
		t.Fatalf("batches = %d, want 1", len(h.jobs.batches))
	}
	batch := h.jobs.batches[0]
	// 2 imports, each with its §3.14 quality check.
	if len(batch.Jobs) != 4 {
		t.Fatalf("jobs = %d, want 4 (ordinal 4 is busy)", len(batch.Jobs))
	}
	for _, j := range batch.Jobs {
		switch payload := j.Payload.(type) {
		case jobs.ImportChapterPayload:
			if payload.Ordinal == 4 {
				t.Fatalf("enqueued ch.4 although it already has an active job")
			}
		case map[string]any:
			if j.JobType != "check_quality" {
				t.Fatalf("unexpected map payload on %s", j.JobType)
			}
			if payload["ordinal"] == 4 {
				t.Fatalf("enqueued a quality check for busy ch.4")
			}
		default:
			t.Fatalf("payload type = %T", j.Payload)
		}
	}
	if len(h.jobRepo.books) != 1 || h.jobRepo.books[0] != h.book.ID {
		t.Fatalf("active ordinals asked for %v, want one lookup of %s", h.jobRepo.books, h.book.ID)
	}
}

// Every mapped ordinal busy → nothing to enqueue, and the user is told instead
// of getting an empty "0 jobs" success.
func TestSiteImportAllOrdinalsBusy(t *testing.T) {
	h := newSiteHarness(t, siteHarnessOpts{
		originalOrdinals: []int{1, 2, 3, 4, 5},
		siteChapters:     []int{1, 2, 3},
		canWrite:         true,
		configuredCookie: "session=cfg",
		configured:       true,
		activeOrdinals:   map[int]bool{1: true, 2: true},
	})

	form := previewForm(nil)
	form.Del("from")
	form.Del("to")
	form["map"] = []string{"1:1", "2:2"}

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site", form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if len(h.jobs.batches) != 0 {
		t.Fatalf("enqueued %d batches although every ordinal was busy", len(h.jobs.batches))
	}
}

// §3.14: every imported chapter gets a quality check chained behind its own
// import job — the checks run off the sequential import chain.
func TestSiteImportChainsQualityCheck(t *testing.T) {
	h := defaultSiteHarness(t)

	form := previewForm(nil)
	form.Del("from")
	form.Del("to")
	form["map"] = []string{"1:3", "2:4"}

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	if len(h.jobs.batches) != 1 {
		t.Fatalf("batches = %d, want 1", len(h.jobs.batches))
	}
	jobs := h.jobs.batches[0].Jobs
	if len(jobs) != 4 {
		t.Fatalf("jobs = %d, want 4 (2 imports + 2 checks)", len(jobs))
	}
	wantTypes := []string{"import_chapter", "check_quality", "import_chapter", "check_quality"}
	for i, want := range wantTypes {
		if jobs[i].JobType != want {
			t.Fatalf("job %d = %q, want %q", i, jobs[i].JobType, want)
		}
	}
	// Each check depends on its own import…
	if len(jobs[1].DependsOn) != 1 || jobs[1].DependsOn[0] != 0 {
		t.Errorf("check ch.3 depends on %v, want [0]", jobs[1].DependsOn)
	}
	if len(jobs[3].DependsOn) != 1 || jobs[3].DependsOn[0] != 2 {
		t.Errorf("check ch.4 depends on %v, want [2]", jobs[3].DependsOn)
	}
	// …and the second import still waits only for the first import.
	if len(jobs[2].DependsOn) != 1 || jobs[2].DependsOn[0] != 0 {
		t.Errorf("import ch.4 depends on %v, want [0] (the previous import)", jobs[2].DependsOn)
	}
}

// B-53: the whole book previews in one go. The preview reads the book page and
// the chapter list ONCE and maps every chapter by its number — it fetches no
// chapter page and calls no LLM, which is what used to cap an import at 50
// chapters.
func TestSiteImportPreviewsWholeBookWithoutFetchingChapters(t *testing.T) {
	numbers := make([]int, 0, 211)
	ordinals := make([]int, 0, 211)
	for n := 1; n <= 211; n++ {
		numbers = append(numbers, n)
		ordinals = append(ordinals, n)
	}
	h := newSiteHarness(t, siteHarnessOpts{
		originalOrdinals: ordinals,
		siteChapters:     numbers,
		canWrite:         true,
		configuredCookie: "session=cfg",
		configured:       true,
	})

	form := previewForm(map[string]string{"to": "211", "align": "1"})
	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site/preview", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "211 to import") {
		t.Errorf("the preview does not offer all 211 chapters:\n%s", body[:min(len(body), 2000)])
	}
	if !strings.Contains(body, `value="211:211"`) {
		t.Error("the mapping for the last chapter is missing")
	}
	if len(h.site.fetchedURL) != 0 {
		t.Errorf("the preview fetched %d chapter pages, want none", len(h.site.fetchedURL))
	}
	// The book page and the chapter list are read once each.
	if len(h.site.seenCookie) != 2 {
		t.Errorf("site requests = %d (%v), want 2: the book page and the chapter list", len(h.site.seenCookie), h.site.seenCookie)
	}
}

// …and committing that preview enqueues one import job per chapter, chained,
// each with its §3.14 quality check.
func TestSiteImportEnqueuesWholeBook(t *testing.T) {
	numbers := make([]int, 0, 211)
	for n := 1; n <= 211; n++ {
		numbers = append(numbers, n)
	}
	h := newSiteHarness(t, siteHarnessOpts{
		originalOrdinals: numbers,
		siteChapters:     numbers,
		canWrite:         true,
		configuredCookie: "session=cfg",
		configured:       true,
	})

	form := previewForm(nil)
	form.Del("from")
	form.Del("to")
	form.Set("align", "1")
	mapping := make([]string, 0, 211)
	for _, n := range numbers {
		mapping = append(mapping, fmt.Sprintf("%d:%d", n, n))
	}
	form["map"] = mapping

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	if len(h.jobs.batches) != 1 {
		t.Fatalf("batches = %d, want 1", len(h.jobs.batches))
	}
	batch := h.jobs.batches[0]
	if len(batch.Jobs) != 422 {
		t.Fatalf("jobs = %d, want 422 (211 imports + 211 checks)", len(batch.Jobs))
	}
	if batch.Name != "Import: Книга ch.1-211" {
		t.Errorf("batch name = %q", batch.Name)
	}
	for i := 0; i < 422; i += 2 {
		imp := batch.Jobs[i]
		if imp.JobType != "import_chapter" {
			t.Fatalf("job %d = %q, want import_chapter", i, imp.JobType)
		}
		check := batch.Jobs[i+1]
		if check.JobType != "check_quality" {
			t.Fatalf("job %d = %q, want check_quality", i+1, check.JobType)
		}
		// The check hangs off its own import…
		if len(check.DependsOn) != 1 || check.DependsOn[0] != i {
			t.Fatalf("check %d depends on %v, want [%d]", i+1, check.DependsOn, i)
		}
		// …and the imports run one after another (the site is rate-limited).
		if i == 0 {
			if len(imp.DependsOn) != 0 {
				t.Fatalf("the first import depends on %v", imp.DependsOn)
			}
			continue
		}
		if len(imp.DependsOn) != 1 || imp.DependsOn[0] != i-2 {
			t.Fatalf("import %d depends on %v, want [%d] (the previous import)", i, imp.DependsOn, i-2)
		}
	}

	// The alignment inputs travel with the job (B-53).
	last := batch.Jobs[420].Payload.(jobs.ImportChapterPayload)
	if !last.Align {
		t.Error("the alignment choice did not reach the job")
	}
	if last.SiteNumber != 211 || last.Ordinal != 211 {
		t.Errorf("payload = %+v, want site chapter 211 → ordinal 211", last)
	}
	if last.URL != "https://fake.site/book/glava-211-x/" {
		t.Errorf("payload url = %q", last.URL)
	}
}

// The per-chapter choice (align) is the job's input now — the preview only
// maps numbers to ordinals. B-57 removed the cut-check choices; a stale form
// that still posts them changes nothing.
func TestSiteImportPassesChoicesToJobs(t *testing.T) {
	h := defaultSiteHarness(t)

	form := previewForm(nil)
	form.Del("from")
	form.Del("to")
	form.Set("align", "1")
	form.Set("check_cut", "1")
	form.Set("import_cut", "1")
	form["map"] = []string{"1:3"}

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	p := h.jobs.batches[0].Jobs[0].Payload.(jobs.ImportChapterPayload)
	if !p.Align {
		t.Fatalf("payload = %+v, want the alignment choice carried over", p)
	}
	if p.SiteNumber != 1 || p.Ordinal != 3 {
		t.Fatalf("payload = %+v, want site chapter 1 → ordinal 3", p)
	}
}

// B-54: "refresh (ignore cache)" reaches the site through the credentials, so
// the page cache is bypassed for this preview.
func TestSiteImportPreviewRefreshBypassesCache(t *testing.T) {
	h := defaultSiteHarness(t)

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site/preview", previewForm(map[string]string{"refresh": "1"}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	if len(h.site.seenRefresh) == 0 {
		t.Fatal("the site was never contacted")
	}
	for i, r := range h.site.seenRefresh {
		if !r {
			t.Fatalf("request %d did not ask for a fresh page: %v", i, h.site.seenRefresh)
		}
	}

	// …and without the box the cache is used.
	h2 := defaultSiteHarness(t)
	rec = h2.post(t, "/books/"+h2.book.ID.String()+"/import/site/preview", previewForm(nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	for i, r := range h2.site.seenRefresh {
		if r {
			t.Fatalf("request %d bypassed the cache although the box was unticked: %v", i, h2.site.seenRefresh)
		}
	}
}

// ---- §3.17 batch download ----

// batchNumbers is 1..n.
func batchNumbers(n int) []int {
	out := make([]int, 0, n)
	for i := 1; i <= n; i++ {
		out = append(out, i)
	}
	return out
}

// §3.17: a 211-chapter import from a site that bundles 100 chapters per
// download is 3 downloads + 211 imports (each served from the page cache its
// download filled) + 211 quality checks.
func TestSiteImportBatchDownloadDAG(t *testing.T) {
	numbers := batchNumbers(211)
	h := newSiteHarness(t, siteHarnessOpts{
		originalOrdinals: numbers,
		siteChapters:     numbers,
		canWrite:         true,
		configuredCookie: "session=cfg",
		configured:       true,
		batchSize:        100,
	})

	form := previewForm(nil)
	form.Del("from")
	form.Del("to")
	form.Set("align", "1")
	form.Set("batch", "1")
	mapping := make([]string, 0, len(numbers))
	for _, n := range numbers {
		mapping = append(mapping, fmt.Sprintf("%d:%d", n, n))
	}
	form["map"] = mapping

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	if len(h.jobs.batches) != 1 {
		t.Fatalf("batches = %d, want 1", len(h.jobs.batches))
	}
	batch := h.jobs.batches[0].Jobs
	if len(batch) != 3+2*211 {
		t.Fatalf("jobs = %d, want %d (3 downloads + 211 imports + 211 checks)", len(batch), 3+2*211)
	}
	// User rule (2026-08-18): the import is strictly ORDERED — nothing from
	// batch 2 runs while batch 1 has a failed chapter. Walk the batch in order:
	// download → import → import → … → download → import …, each import
	// after the previous import (or its group's download), each download after
	// the last import of the previous group; the quality check hangs off its
	// import and nothing waits for it.
	wantSizes := []int{100, 100, 11}
	idx := 0
	prevImport := -1
	n := 0
	for g, size := range wantSizes {
		dl := batch[idx]
		if dl.JobType != "fetch_batch" {
			t.Fatalf("job %d = %q, want fetch_batch", idx, dl.JobType)
		}
		p := dl.Payload.(jobs.FetchBatchPayload)
		if len(p.ChapterIDs) != size || len(p.ChapterURLs) != size {
			t.Fatalf("download %d carries %d ids / %d urls, want %d", g, len(p.ChapterIDs), len(p.ChapterURLs), size)
		}
		if g == 0 {
			if len(dl.DependsOn) != 0 {
				t.Errorf("the first download depends on %v", dl.DependsOn)
			}
			if p.ChapterIDs[0] != "100001" || p.ChapterIDs[99] != "100100" {
				t.Errorf("first group ids = %q..%q", p.ChapterIDs[0], p.ChapterIDs[99])
			}
			if p.ChapterURLs[0] != "https://fake.site/book/glava-1-x/" {
				t.Errorf("first group url = %q", p.ChapterURLs[0])
			}
		} else if len(dl.DependsOn) != 1 || dl.DependsOn[0] != prevImport {
			t.Errorf("download %d depends on %v, want [%d] (the last import of the previous group)", g, dl.DependsOn, prevImport)
		}
		if g == 2 && p.ChapterIDs[10] != "100211" {
			t.Errorf("last group ends with id %q", p.ChapterIDs[10])
		}
		after := idx
		idx++
		for k := 0; k < size; k++ {
			n++
			imp := batch[idx]
			if imp.JobType != "import_chapter" {
				t.Fatalf("job %d = %q, want import_chapter", idx, imp.JobType)
			}
			if len(imp.DependsOn) != 1 || imp.DependsOn[0] != after {
				t.Fatalf("import of ch.%d depends on %v, want [%d]", n, imp.DependsOn, after)
			}
			ip := imp.Payload.(jobs.ImportChapterPayload)
			if ip.SiteNumber != n || ip.Ordinal != n {
				t.Fatalf("import %d payload = %+v", idx, ip)
			}
			check := batch[idx+1]
			if check.JobType != "check_quality" {
				t.Fatalf("job %d = %q, want check_quality", idx+1, check.JobType)
			}
			if len(check.DependsOn) != 1 || check.DependsOn[0] != idx {
				t.Fatalf("check of ch.%d depends on %v, want [%d]", n, check.DependsOn, idx)
			}
			after = idx
			prevImport = idx
			idx += 2
		}
	}
	if n != 211 {
		t.Fatalf("walked %d imports, want 211", n)
	}
}

// The commit reports what it built, and the preview says it beforehand.
func TestSiteImportPreviewAnnouncesBatchDownload(t *testing.T) {
	numbers := batchNumbers(211)
	h := newSiteHarness(t, siteHarnessOpts{
		originalOrdinals: numbers,
		siteChapters:     numbers,
		canWrite:         true,
		configuredCookie: "session=cfg",
		configured:       true,
		batchSize:        100,
	})

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site/preview",
		previewForm(map[string]string{"to": "211", "batch": "1"}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "3 batch download") || !strings.Contains(body, "100 chapter") {
		t.Errorf("the preview does not announce the bulk download:\n%s", body[:min(len(body), 2500)])
	}
}

// Unticking the box is the debugging path: the old per-page shape, unchanged.
func TestSiteImportBatchUnticked(t *testing.T) {
	numbers := batchNumbers(5)
	h := newSiteHarness(t, siteHarnessOpts{
		originalOrdinals: numbers,
		siteChapters:     numbers,
		canWrite:         true,
		configuredCookie: "session=cfg",
		configured:       true,
		batchSize:        100,
	})

	form := previewForm(nil)
	form.Del("from")
	form.Del("to")
	form["map"] = []string{"1:1", "2:2", "3:3"}

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	batch := h.jobs.batches[0].Jobs
	if len(batch) != 6 {
		t.Fatalf("jobs = %d, want 6 (3 imports + 3 checks)", len(batch))
	}
	for i, j := range batch {
		if j.JobType == "fetch_batch" {
			t.Fatalf("job %d is a bulk download although the box was unticked", i)
		}
	}
	// …and the imports are chained again, because every one of them fetches.
	if len(batch[2].DependsOn) != 1 || batch[2].DependsOn[0] != 0 {
		t.Errorf("import 2 depends on %v, want [0]", batch[2].DependsOn)
	}
	if h.batch != nil && h.batch.sizeCalls != 0 {
		t.Errorf("the site was asked for its batch size %d time(s)", h.batch.sizeCalls)
	}
}

// A site without the interface is imported page by page even with the box
// ticked — there is nothing to fall back to and nothing to emulate.
func TestSiteImportBatchOnASiteWithoutBulkDownload(t *testing.T) {
	h := defaultSiteHarness(t)

	form := previewForm(nil)
	form.Del("from")
	form.Del("to")
	form.Set("batch", "1")
	form["map"] = []string{"1:1", "2:2"}

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	batch := h.jobs.batches[0].Jobs
	if len(batch) != 4 {
		t.Fatalf("jobs = %d, want 4 (2 imports + 2 checks)", len(batch))
	}
	for i, j := range batch {
		if j.JobType == "fetch_batch" {
			t.Fatalf("job %d is a bulk download although the site has none", i)
		}
	}
}

// The site refusing the bulk download (no subscription) is an error, not a
// silent per-page import: the user asked for it and must be told.
func TestSiteImportBatchWithoutSubscriptionFails(t *testing.T) {
	numbers := batchNumbers(5)
	h := newSiteHarness(t, siteHarnessOpts{
		originalOrdinals: numbers,
		siteChapters:     numbers,
		canWrite:         true,
		configuredCookie: "session=cfg",
		configured:       true,
		batchSizeErr:     fmt.Errorf("fake.site: %w", transfetcher.ErrSubscriptionRequired),
	})

	form := previewForm(nil)
	form.Del("from")
	form.Del("to")
	form.Set("batch", "1")
	form["map"] = []string{"1:1"}

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site", form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
	if len(h.jobs.batches) != 0 {
		t.Fatalf("jobs were enqueued anyway: %d batch(es)", len(h.jobs.batches))
	}
	if !strings.Contains(rec.Body.String(), "batch download") {
		t.Errorf("the error does not tell the user how to proceed: %s", rec.Body.String())
	}
}

// A chapter the site lists without its own id cannot be bulk-downloaded, and
// guessing one would import the wrong text: the commit refuses and names it.
func TestSiteImportBatchNeedsSiteIDs(t *testing.T) {
	numbers := batchNumbers(3)
	h := newSiteHarness(t, siteHarnessOpts{
		originalOrdinals: numbers,
		siteChapters:     numbers,
		canWrite:         true,
		configuredCookie: "session=cfg",
		configured:       true,
		batchSize:        100,
	})
	h.site.list[1].ID = "" // chapter 2 has no data-id

	form := previewForm(nil)
	form.Del("from")
	form.Del("to")
	form.Set("batch", "1")
	form["map"] = []string{"1:1", "2:2", "3:3"}

	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site", form)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "2") {
		t.Errorf("the error does not name the chapter: %s", rec.Body.String())
	}
	if len(h.jobs.batches) != 0 {
		t.Fatalf("jobs were enqueued anyway")
	}
}

// A preview refused because the requested chapters have no fetched original
// must say so and point at the original's Fetch Chapters action — a hidden
// button with a small "N without an original" pill was read as "UI broken"
// (2026-08-18: original with 0 fetched chapters after a DB reset).
func TestSiteImportPreviewExplainsMissingOriginals(t *testing.T) {
	h := newSiteHarness(t, siteHarnessOpts{
		originalOrdinals: nil, // nothing fetched yet
		siteChapters:     []int{1, 2, 3, 4, 5},
		canWrite:         true,
		configuredCookie: "session=cfg",
		configured:       true,
	})
	rec := h.post(t, "/books/"+h.book.ID.String()+"/import/site/preview", previewForm(nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "Start import") {
		t.Error("the import button must not be offered when nothing can be imported")
	}
	if !strings.Contains(body, "nothing can be imported yet") {
		t.Errorf("no explanation of the refusal:\n%s", body)
	}
	if !strings.Contains(body, "/originals/"+h.book.OriginalID.String()) {
		t.Errorf("no link to the original's page:\n%s", body)
	}
	if !strings.Contains(body, "Fetch Chapters") {
		t.Errorf("does not name the action:\n%s", body)
	}
}
