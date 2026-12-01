package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/google/uuid"
)

// ---- fakes ----

type fakeTranslations struct {
	chapter *domain.TranslatedChapter
	getErr  error
	setErr  error
	setID   uuid.UUID
	setArgs [][]domain.QualityFlag
}

func (f *fakeTranslations) GetByBookAndChapter(context.Context, uuid.UUID, uuid.UUID) (*domain.TranslatedChapter, error) {
	return f.chapter, f.getErr
}

func (f *fakeTranslations) SetQualityFlags(_ context.Context, id uuid.UUID, flags []domain.QualityFlag) error {
	if f.setErr != nil {
		return f.setErr
	}
	f.setID = id
	f.setArgs = append(f.setArgs, flags)
	return nil
}

type fakeSources struct{ original *domain.Original }

func (f *fakeSources) GetByID(context.Context, uuid.UUID) (*domain.Original, error) {
	return f.original, nil
}

// ---- harness ----

type qualityHarness struct {
	trans *fakeTranslations
	llm   *fakeCutLLM
	bus   *fakeBus
	job   *domain.Job
	run   func() error
}

type qualityOpts struct {
	// originalParagraphs/translatedParagraphs shape the coverage check.
	originalParagraphs   int
	translatedParagraphs int
	// cutAnswer is the raw JSON the cut-check LLM returns.
	cutAnswer string
	llmErr    error
	// existingFlags are the flags already on the row (e.g. the import verdict).
	existingFlags []domain.QualityFlag
	noTranslation bool
	noOriginal    bool
	noEndpoint    bool
	sourceLang    string
	chunksJSON    string
}

func newQualityHarness(t *testing.T, o qualityOpts) *qualityHarness {
	t.Helper()

	bookID, chapterID, transID, epID := uuid.New(), uuid.New(), uuid.New(), uuid.New()

	if o.sourceLang == "" {
		o.sourceLang = "zh"
	}
	if o.originalParagraphs == 0 {
		o.originalParagraphs = 10
	}
	if o.translatedParagraphs == 0 {
		o.translatedParagraphs = 10
	}
	if o.cutAnswer == "" {
		o.cutAnswer = `{"cut":false,"note":""}`
	}

	origParas := make([]string, 0, o.originalParagraphs)
	for i := 0; i < o.originalParagraphs; i++ {
		origParas = append(origParas, "原文段落，长度足够长以便计算比例。")
	}
	transParas := make([]string, 0, o.translatedParagraphs)
	for i := 0; i < o.translatedParagraphs; i++ {
		transParas = append(transParas, "Русский абзац перевода, достаточно длинный для подсчёта символов.")
	}
	chunksJSON := o.chunksJSON
	if chunksJSON == "" {
		raw, err := json.Marshal([]domain.Chunk{{Text: strings.Join(transParas, "\n\n")}})
		if err != nil {
			t.Fatalf("marshal chunks: %v", err)
		}
		chunksJSON = string(raw)
	}

	h := &qualityHarness{
		trans: &fakeTranslations{chapter: &domain.TranslatedChapter{
			ID:               transID,
			TranslatedBookID: bookID,
			ChapterID:        chapterID,
			Ordinal:          7,
			TranslatedChunks: json.RawMessage(chunksJSON),
			Source:           domain.ChapterSourceAgent,
			QualityFlags:     o.existingFlags,
		}},
		llm: &fakeCutLLM{answer: o.cutAnswer, err: o.llmErr},
		bus: &fakeBus{},
	}
	if o.noTranslation {
		h.trans.chapter = nil
	}

	origChapter := &domain.OriginalChapter{ID: chapterID, Ordinal: 7, RawText: strings.Join(origParas, "\n\n")}
	originals := &fakeOriginals{chapter: origChapter}
	if o.noOriginal {
		originals = &fakeOriginals{chapter: nil}
	}

	book := &domain.TranslatedBook{ID: bookID, OriginalID: uuid.New(), AgentEndpointID: &epID}
	if o.noEndpoint {
		book.AgentEndpointID = nil
	}

	payload, err := json.Marshal(CheckQualityPayload{
		TranslatedBookID: bookID,
		ChapterID:        chapterID,
		Ordinal:          7,
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	h.job = &domain.Job{ID: uuid.New(), JobType: "check_quality", Payload: payload}

	handler := CheckQualityHandler(CheckQualityDeps{
		Translations: h.trans,
		Originals:    originals,
		Books:        &fakeBooks{book: book},
		Sources:      &fakeSources{original: &domain.Original{ID: book.OriginalID, SourceLang: o.sourceLang}},
		Endpoints:    &fakeEndpoints{ep: &domain.LLMEndpoint{ID: epID, Name: "ep", MaxOutputTokens: 2048}},
		NewLLM:       func(*domain.LLMEndpoint) (llmclient.Client, error) { return h.llm, nil },
		Bus:          h.bus,
	})
	h.run = func() error { return handler(context.Background(), h.job) }
	return h
}

func (h *qualityHarness) written(t *testing.T) []domain.QualityFlag {
	t.Helper()
	if len(h.trans.setArgs) != 1 {
		t.Fatalf("SetQualityFlags called %d times, want 1", len(h.trans.setArgs))
	}
	return h.trans.setArgs[0]
}

func hasFlag(flags []domain.QualityFlag, name string) *domain.QualityFlag {
	for i := range flags {
		if flags[i].Flag == name {
			return &flags[i]
		}
	}
	return nil
}

// ---- tests ----

// A complete translation of a complete original gets an empty verdict — which
// is not the same as "never checked": the row is stamped either way.
func TestCheckQuality_CleanChapterWritesEmptyVerdict(t *testing.T) {
	h := newQualityHarness(t, qualityOpts{})

	if err := h.run(); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if got := h.written(t); len(got) != 0 {
		t.Fatalf("flags = %+v, want none", got)
	}
	if h.llm.calls != 1 {
		t.Fatalf("cut-check LLM calls = %d, want 1", h.llm.calls)
	}
}

// The fcia ch.16 shape: far fewer paragraphs than the original.
func TestCheckQuality_FlagsSummarised(t *testing.T) {
	h := newQualityHarness(t, qualityOpts{originalParagraphs: 84, translatedParagraphs: 23})

	if err := h.run(); err != nil {
		t.Fatalf("handler: %v", err)
	}
	flags := h.written(t)
	f := hasFlag(flags, domain.QualityFlagSummarised)
	if f == nil {
		t.Fatalf("flags = %+v, want a %q flag", flags, domain.QualityFlagSummarised)
	}
	if !strings.Contains(f.Detail, "84") || !strings.Contains(f.Detail, "23") {
		t.Fatalf("detail must carry the evidence, got %q", f.Detail)
	}
}

// CheckCut says the translation ends before the original does.
func TestCheckQuality_FlagsUnfinished(t *testing.T) {
	h := newQualityHarness(t, qualityOpts{
		cutAnswer: `{"cut":true,"note":"перевод обрывается на середине сцены"}`,
	})

	if err := h.run(); err != nil {
		t.Fatalf("handler: %v", err)
	}
	flags := h.written(t)
	f := hasFlag(flags, domain.QualityFlagUnfinished)
	if f == nil {
		t.Fatalf("flags = %+v, want a %q flag", flags, domain.QualityFlagUnfinished)
	}
	if !strings.Contains(f.Detail, "обрывается") {
		t.Fatalf("detail = %q, want the model's note", f.Detail)
	}
}

// The check replaces what it measured and keeps what it cannot re-derive: the
// import-time `cut` verdict is evidence about the SOURCE fetch, not about the
// translation, so a later check must not silently erase it.
func TestCheckQuality_PreservesImportCutFlag(t *testing.T) {
	h := newQualityHarness(t, qualityOpts{
		existingFlags: []domain.QualityFlag{
			{Flag: domain.QualityFlagCut, Detail: "сайт отдал урезанную главу"},
			{Flag: domain.QualityFlagSummarised, Detail: "stale verdict from the previous run"},
		},
	})

	if err := h.run(); err != nil {
		t.Fatalf("handler: %v", err)
	}
	flags := h.written(t)
	if f := hasFlag(flags, domain.QualityFlagCut); f == nil || f.Detail != "сайт отдал урезанную главу" {
		t.Fatalf("flags = %+v, want the import cut flag preserved", flags)
	}
	if hasFlag(flags, domain.QualityFlagSummarised) != nil {
		t.Fatalf("flags = %+v, the stale summarised verdict must be replaced", flags)
	}
}

// The event lets open pages refresh without polling (same shape as import.done).
func TestCheckQuality_PublishesEvent(t *testing.T) {
	h := newQualityHarness(t, qualityOpts{originalParagraphs: 84, translatedParagraphs: 23})

	if err := h.run(); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if len(h.bus.events) != 1 {
		t.Fatalf("published %d events, want 1", len(h.bus.events))
	}
	evt := h.bus.events[0]
	if evt.Type != "quality.checked" {
		t.Fatalf("event type = %q", evt.Type)
	}
	if evt.Scope["translated_book_id"] == "" || evt.Scope["chapter_id"] == "" {
		t.Fatalf("event scope = %v, want book + chapter", evt.Scope)
	}
	data, ok := evt.Data.(map[string]any)
	if !ok {
		t.Fatalf("event data = %#v, want a map", evt.Data)
	}
	if data["ordinal"] != 7 {
		t.Fatalf("event ordinal = %v, want 7", data["ordinal"])
	}
	flags, ok := data["flags"].([]domain.QualityFlag)
	if !ok || len(flags) == 0 {
		t.Fatalf("event data flags = %#v, want the written verdict", data["flags"])
	}
}

// Nothing to check → permanent: retrying cannot conjure a translation.
func TestCheckQuality_MissingTranslationIsPermanent(t *testing.T) {
	h := newQualityHarness(t, qualityOpts{noTranslation: true})

	err := h.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v (%T), want PermanentError", err, err)
	}
	if len(h.trans.setArgs) != 0 {
		t.Fatalf("wrote flags %v although there is no translation", h.trans.setArgs)
	}
}

func TestCheckQuality_MissingOriginalIsPermanent(t *testing.T) {
	h := newQualityHarness(t, qualityOpts{noOriginal: true})

	err := h.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v (%T), want PermanentError", err, err)
	}
}

// No endpoint is configuration, not weather.
func TestCheckQuality_MissingEndpointIsPermanent(t *testing.T) {
	h := newQualityHarness(t, qualityOpts{noEndpoint: true})

	err := h.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v (%T), want PermanentError", err, err)
	}
}

// An LLM failure says nothing about the text — retry it.
func TestCheckQuality_LLMFailureIsTransient(t *testing.T) {
	h := newQualityHarness(t, qualityOpts{llmErr: fmt.Errorf("502 bad gateway")})

	err := h.run()
	var tr *domain.TransientError
	if !errors.As(err, &tr) {
		t.Fatalf("err = %v (%T), want TransientError", err, err)
	}
	if len(h.trans.setArgs) != 0 {
		t.Fatalf("wrote flags %v although the check failed", h.trans.setArgs)
	}
}

// An empty translation is not something to retry forever: CheckCut has nothing
// to compare, so the job fails permanently and says why.
func TestCheckQuality_EmptyTranslationIsPermanent(t *testing.T) {
	h := newQualityHarness(t, qualityOpts{chunksJSON: `[{"text":"   "}]`})

	err := h.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v (%T), want PermanentError", err, err)
	}
	if h.llm.calls != 0 {
		t.Fatalf("LLM called %d times for an empty translation", h.llm.calls)
	}
}
