package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/forsen/llm_translator/internal/transfetcher"
	"github.com/google/uuid"
)

// ---- fakes ----

type fakeTransSite struct {
	chapter *transfetcher.Chapter
	err     error
	fetched []string
	creds   []transfetcher.Credentials
}

func (f *fakeTransSite) ID() string          { return "ifreedom" }
func (f *fakeTransSite) Name() string        { return "ifreedom.su" }
func (f *fakeTransSite) Matches(string) bool { return true }
func (f *fakeTransSite) FetchBookMeta(context.Context, string, transfetcher.Credentials) (*transfetcher.BookMeta, error) {
	panic("not used")
}
func (f *fakeTransSite) FetchChapterList(context.Context, string, transfetcher.Credentials) ([]transfetcher.ChapterMeta, error) {
	panic("not used")
}
func (f *fakeTransSite) FetchChapter(_ context.Context, url string, creds transfetcher.Credentials) (*transfetcher.Chapter, error) {
	f.fetched = append(f.fetched, url)
	f.creds = append(f.creds, creds)
	if f.err != nil {
		return nil, f.err
	}
	return f.chapter, nil
}

type fakeImporter struct {
	got []*domain.CreateTranslatedChapterParams
	err error
}

func (f *fakeImporter) ImportChapters(_ context.Context, params []*domain.CreateTranslatedChapterParams) ([]*domain.TranslatedChapter, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.got = append(f.got, params...)
	out := make([]*domain.TranslatedChapter, 0, len(params))
	for _, p := range params {
		out = append(out, &domain.TranslatedChapter{ID: uuid.New(), Ordinal: p.Ordinal, Source: p.Source})
	}
	return out, nil
}

type fakeOriginals struct {
	chapter *domain.OriginalChapter
	err     error
}

func (f *fakeOriginals) GetByID(context.Context, uuid.UUID) (*domain.OriginalChapter, error) {
	return f.chapter, f.err
}

// GetByOrdinal serves the alignment window (B-53): this fake knows one chapter.
func (f *fakeOriginals) GetByOrdinal(_ context.Context, _ uuid.UUID, ordinal int) (*domain.OriginalChapter, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.chapter == nil || f.chapter.Ordinal != ordinal {
		return nil, nil
	}
	return f.chapter, nil
}

type fakeBooks struct{ book *domain.TranslatedBook }

func (f *fakeBooks) GetByID(context.Context, uuid.UUID) (*domain.TranslatedBook, error) {
	return f.book, nil
}

type fakeEndpoints struct{ ep *domain.LLMEndpoint }

func (f *fakeEndpoints) GetByID(context.Context, uuid.UUID) (*domain.LLMEndpoint, error) {
	return f.ep, nil
}

// fakeCutLLM answers the cut check.
type fakeCutLLM struct {
	answer    string
	err       error
	truncated bool
	calls     int
	reqs      []*llmclient.Request
}

func (f *fakeCutLLM) Complete(_ context.Context, req *llmclient.Request) (*llmclient.Response, error) {
	f.calls++
	f.reqs = append(f.reqs, req)
	if f.err != nil {
		return nil, f.err
	}
	return &llmclient.Response{Text: f.answer, Truncated: f.truncated}, nil
}

type fakeBus struct{ events []events.Event }

func (f *fakeBus) Publish(_ string, e events.Event) error {
	f.events = append(f.events, e)
	return nil
}

type importHarness struct {
	site  *fakeTransSite
	chaps *fakeImporter
	bus   *fakeBus
	llm   *fakeCutLLM
	job   *domain.Job
	run   func() error
}

// newImportHarness builds the handler with an LLM the import must never call
// without the alignment (B-57).
func newImportHarness(t *testing.T, chapter *transfetcher.Chapter, fetchErr error, cookie string) *importHarness {
	t.Helper()

	site := &fakeTransSite{chapter: chapter, err: fetchErr}
	registry := transfetcher.NewRegistry()
	registry.Register(site)

	endpointID := uuid.New()
	cookies := SiteCookies{}
	if cookie != "" {
		cookies[site.ID()] = cookie
	}

	h := &importHarness{
		site:  site,
		chaps: &fakeImporter{},
		bus:   &fakeBus{},
		llm:   &fakeCutLLM{},
	}

	payload, err := json.Marshal(ImportChapterPayload{
		TranslatedBookID: uuid.New(),
		ChapterID:        uuid.New(),
		Ordinal:          7,
		URL:              "https://ifreedom.su/book/glava-7-x/",
		SiteID:           "ifreedom",
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	h.job = &domain.Job{ID: uuid.New(), JobType: "import_chapter", Payload: payload}

	handler := ImportChapterHandler(ImportChapterDeps{
		Sites:      registry,
		Cookies:    cookies,
		Dependents: &fakeRetargeter{},
		Chapters:   h.chaps,
		Originals:  &fakeOriginals{chapter: &domain.OriginalChapter{ID: uuid.New(), Ordinal: 7, RawText: "原文的最后一段。他终于离开了。"}},
		Books:      &fakeBooks{book: &domain.TranslatedBook{ID: uuid.New(), AgentEndpointID: &endpointID}},
		Endpoints:  &fakeEndpoints{ep: &domain.LLMEndpoint{ID: endpointID, MaxOutputTokens: 2048}},
		NewLLM:     func(*domain.LLMEndpoint) (llmclient.Client, error) { return h.llm, nil },
		Bus:        h.bus,
	})
	h.run = func() error { return handler(context.Background(), h.job) }
	return h
}

func okChapter() *transfetcher.Chapter {
	return &transfetcher.Chapter{Title: "Глава 7. Духовная медицина", Text: "Первый абзац.\n\nВторой абзац."}
}

// ---- tests ----

func TestImportChapterStoresImportedChapter(t *testing.T) {
	h := newImportHarness(t, okChapter(), nil, "session=abc")

	if err := h.run(); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if len(h.chaps.got) != 1 {
		t.Fatalf("stored %d chapters, want 1", len(h.chaps.got))
	}
	got := h.chaps.got[0]
	if got.Source != domain.ChapterSourceImport {
		t.Errorf("source = %q, want %q", got.Source, domain.ChapterSourceImport)
	}
	// §3.21: the site import records the flow that wrote the row and no model.
	if got.TranslatedByFlow == nil || *got.TranslatedByFlow != domain.ChapterFlowImport {
		t.Errorf("translated_by_flow = %v, want %q", got.TranslatedByFlow, domain.ChapterFlowImport)
	}
	if got.TranslatedByEndpointID != nil || got.TranslatedByModel != nil {
		t.Errorf("import recorded an endpoint/model: %v / %v", got.TranslatedByEndpointID, got.TranslatedByModel)
	}
	if got.Ordinal != 7 {
		t.Errorf("ordinal = %d", got.Ordinal)
	}
	if got.TranslatedTitle == nil || *got.TranslatedTitle != "Глава 7. Духовная медицина" {
		t.Errorf("title = %v", got.TranslatedTitle)
	}

	var chunks []domain.Chunk
	if err := json.Unmarshal(got.TranslatedChunks, &chunks); err != nil {
		t.Fatalf("chunks: %v", err)
	}
	if len(chunks) != 1 || chunks[0].Text != "Первый абзац.\n\nВторой абзац." {
		t.Fatalf("chunks = %+v, want one plain-text chunk", chunks)
	}

	// The user's cookie must reach the site.
	// The cookie comes from cfg.yaml's sites.cookies, keyed by the site ID.
	if len(h.site.creds) != 1 || h.site.creds[0].Cookie != "session=abc" {
		t.Errorf("credentials passed to the site: %+v", h.site.creds)
	}
	if len(h.site.fetched) != 1 || h.site.fetched[0] != "https://ifreedom.su/book/glava-7-x/" {
		t.Errorf("fetched %v", h.site.fetched)
	}

	// B-26: the import must announce itself so open pages refresh — with the
	// same event type as the file import.
	if len(h.bus.events) != 1 || h.bus.events[0].Type != "import.done" {
		t.Fatalf("events = %+v, want one import.done", h.bus.events)
	}
	evt := h.bus.events[0]
	if evt.Scope["translated_book_id"] == "" {
		t.Errorf("event scope = %v, want the translated book", evt.Scope)
	}
	data, ok := evt.Data.(map[string]any)
	if !ok {
		t.Fatalf("event data = %T, want a map", evt.Data)
	}
	if data["ordinal"] != 7 {
		t.Errorf("event ordinal = %v, want 7", data["ordinal"])
	}
}

// A page that answers with a login prompt proves the session was rejected.
func TestImportChapterAuthWallHintIsPermanent(t *testing.T) {
	hinted := &transfetcher.Chapter{Title: "Глава 7", Text: "обрывок", AuthWallHint: true}
	h := newImportHarness(t, hinted, nil, "session=abc")

	err := h.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %T %v, want PermanentError", err, err)
	}
	if len(h.chaps.got) != 0 {
		t.Errorf("stored %d chapters although the site asked to log in", len(h.chaps.got))
	}
	if len(h.bus.events) != 0 {
		t.Errorf("published %d events for a rejected fetch", len(h.bus.events))
	}
}

// B-57: without the alignment the import makes NO LLM call — that is every
// batch-mode import (§3.17), and it is what the removed cut check used to cost.
func TestImportChapterWithoutAlignMakesNoLLMCall(t *testing.T) {
	h := newImportHarness(t, okChapter(), nil, "session=abc")

	if err := h.run(); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if h.llm.calls != 0 {
		t.Errorf("LLM called %d times for an import without alignment", h.llm.calls)
	}
	if len(h.chaps.got) != 1 {
		t.Errorf("stored %d chapters, want 1", len(h.chaps.got))
	}
}

// No cookie in cfg.yaml for this site → the job fails permanently, naming the
// config key, instead of fetching anonymously.
func TestImportChapterWithoutConfiguredCookieIsPermanent(t *testing.T) {
	h := newImportHarness(t, okChapter(), nil, "")

	err := h.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %T %v, want PermanentError", err, err)
	}
	if len(h.site.fetched) != 0 {
		t.Errorf("fetched %v without credentials", h.site.fetched)
	}
	if !strings.Contains(err.Error(), "sites.cookies.ifreedom") || !strings.Contains(err.Error(), "cfg.yaml") {
		t.Errorf("error does not name the config key: %v", err)
	}
}

// The cookie is picked out of the configured map BY SITE ID — another site's
// cookie must never be sent to this one.
func TestImportChapterUsesTheCookieOfItsOwnSite(t *testing.T) {
	site := &fakeTransSite{chapter: okChapter()}
	registry := transfetcher.NewRegistry()
	registry.Register(site)

	payload := mustJSON(t, ImportChapterPayload{
		TranslatedBookID: uuid.New(),
		ChapterID:        uuid.New(),
		Ordinal:          7,
		URL:              "https://ifreedom.su/book/glava-7-x/",
		SiteID:           "ifreedom",
	})
	handler := ImportChapterHandler(ImportChapterDeps{
		Sites:      registry,
		Cookies:    SiteCookies{"othersite": "session=other", "ifreedom": "session=mine"},
		Chapters:   &fakeImporter{},
		Dependents: &fakeRetargeter{},
		Bus:        &fakeBus{},
	})

	if err := handler(context.Background(), &domain.Job{ID: uuid.New(), JobType: "import_chapter", Payload: payload}); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if len(site.creds) != 1 || site.creds[0].Cookie != "session=mine" {
		t.Fatalf("credentials passed to the site: %+v", site.creds)
	}
}

// A DDoS-Guard challenge cannot be retried away — the cookies must be renewed.
func TestImportChapterChallengeIsPermanent(t *testing.T) {
	h := newImportHarness(t, nil, transfetcher.ErrChallenge, "session=abc")

	err := h.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %T %v, want PermanentError", err, err)
	}
}

// A plain network error is worth a retry.
func TestImportChapterFetchErrorIsTransient(t *testing.T) {
	h := newImportHarness(t, nil, errors.New("HTTP 502"), "session=abc")

	err := h.run()
	var tr *domain.TransientError
	if !errors.As(err, &tr) {
		t.Fatalf("err = %T %v, want TransientError", err, err)
	}
}

func TestImportChapterRejectsBadPayload(t *testing.T) {
	registry := transfetcher.NewRegistry()
	registry.Register(&fakeTransSite{chapter: okChapter()})
	chaps := &fakeImporter{}
	handler := ImportChapterHandler(ImportChapterDeps{
		Sites:      registry,
		Cookies:    SiteCookies{"ifreedom": "c"},
		Chapters:   chaps,
		Dependents: &fakeRetargeter{},
		Bus:        &fakeBus{},
	})

	valid := ImportChapterPayload{
		TranslatedBookID: uuid.New(),
		ChapterID:        uuid.New(),
		Ordinal:          1,
		URL:              "https://ifreedom.su/x/glava-1-y/",
		SiteID:           "ifreedom",
	}

	tests := []struct {
		name    string
		payload []byte
	}{
		{"not json", []byte("{")},
		{"no url", mustJSON(t, func() ImportChapterPayload { p := valid; p.URL = ""; return p }())},
		{"no site", mustJSON(t, func() ImportChapterPayload { p := valid; p.SiteID = ""; return p }())},
		{"unknown site", mustJSON(t, func() ImportChapterPayload { p := valid; p.SiteID = "nope"; return p }())},
		{"no chapter", mustJSON(t, func() ImportChapterPayload { p := valid; p.ChapterID = uuid.Nil; return p }())},
		{"no book", mustJSON(t, func() ImportChapterPayload { p := valid; p.TranslatedBookID = uuid.Nil; return p }())},
		{"bad ordinal", mustJSON(t, func() ImportChapterPayload { p := valid; p.Ordinal = 0; return p }())},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := handler(context.Background(), &domain.Job{ID: uuid.New(), Payload: tt.payload})
			var perm *domain.PermanentError
			if !errors.As(err, &perm) {
				t.Fatalf("err = %T %v, want PermanentError", err, err)
			}
		})
	}
	if len(chaps.got) != 0 {
		t.Errorf("stored %d chapters for invalid payloads", len(chaps.got))
	}
}

func mustJSON(t *testing.T, p ImportChapterPayload) []byte {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}
