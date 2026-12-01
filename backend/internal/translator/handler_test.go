package translator

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/google/uuid"
)

func publishTurn(title, text string) scriptedTurn {
	return scriptedTurn{calls: []scriptedCall{{name: "publish_chapter", args: map[string]any{"title": title, "text": text}}}}
}

// B-1: translation log must reference the translated chapter row, not the
// original chapter id.
func TestTranslateChapter_SavesLogWithTranslatedChapterID(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.llm.turns = []scriptedTurn{publishTurn("Глава 1", "Линь Фэн пришёл.")}

	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.tcs.saved) != 1 {
		t.Fatalf("saved chapters = %d, want 1", len(f.tcs.saved))
	}
	if len(f.logs.logs) != 1 {
		t.Fatalf("logs = %d, want 1", len(f.logs.logs))
	}
	if got, want := f.logs.logs[0].TranslatedChapterID, f.tcs.saved[0].ID; got != want {
		t.Errorf("log.TranslatedChapterID = %s (chapter_id=%s), want translated chapter id %s", got, f.chapter.ID, want)
	}
}

// B-4 policy: no fallback lazy creation. A book without an attached auto
// glossary is a configuration error → PermanentError, and nothing is created.
func TestTranslateChapter_NoGlossaryAttached_IsPermanentError(t *testing.T) {
	f := newFixture(FlowAgent)
	f.llm.turns = []scriptedTurn{publishTurn("x", "y")}

	err := f.run()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Errorf("error = %T %v, want PermanentError", err, err)
	}
	if f.gl.createCalls != 0 {
		t.Errorf("glossary Create called %d times, want 0 (no lazy creation)", f.gl.createCalls)
	}
	if len(f.tcs.saved) != 0 {
		t.Errorf("chapter saved despite missing glossary")
	}
}

// B-9: prompt language comes from the original, not from the glossary.
func TestTranslateChapter_UsesOriginalSourceLang(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	g.SourceLang = "ko"
	f.gl.attachments[f.book.ID][0].SourceLang = "ko" // glossary says Korean
	f.original.SourceLang = "zh"                     // original says Chinese
	// A plausible-length translation: the fixture original is 4 Han chars, and
	// publish_chapter rejects a text far shorter than its original (B-47).
	f.llm.turns = []scriptedTurn{publishTurn("x", "Линь Фэн пришёл.")}

	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	sys := f.llm.requests[0].Instructions
	if !strings.Contains(sys, "Chinese") || strings.Contains(sys, "Korean") {
		t.Errorf("system prompt should use original.SourceLang (Chinese); got snippet: %.120s", sys)
	}
}

// B-10: new entries go to the book's *auto* glossary regardless of the order
// attachments are listed in.
func TestTranslateChapter_ProposeWritesToAutoGlossary(t *testing.T) {
	f := newFixture(FlowAgent)
	base := f.gl.addGlossary("Shared base", "base", f.book.ID, false) // listed first
	auto := f.gl.addGlossary("Auto", "auto", f.book.ID, true)         // listed second
	f.llm.turns = []scriptedTurn{
		{calls: []scriptedCall{{name: "propose_glossary_entry", args: map[string]any{
			"term_original": "林峰", "term_translated": "Линь Фэн", "category": "character",
			"number": "sg", "singular": declArg(decl("Линь Фэн")),
		}}}},
		publishTurn("x", "<G1:0>Линь Фэн</G1> пришёл."),
	}
	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if e, _ := f.gl.FindByOriginalTerm(t.Context(), auto.ID, "林峰"); e == nil {
		t.Errorf("entry not written to auto glossary %s", auto.ID)
	}
	if e, _ := f.gl.FindByOriginalTerm(t.Context(), base.ID, "林峰"); e != nil {
		t.Errorf("entry wrongly written to base glossary")
	}
}

// Main functionality: agent flow end-to-end — glossary ref chunk carries the
// snapshot text, entry id, form index; title saved; event published.
func TestTranslateChapter_AgentFlow_PublishesChunks(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	e := f.gl.addEntry(g.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
	f.llm.turns = []scriptedTurn{
		{calls: []scriptedCall{{name: "search_glossary", args: map[string]any{"queries": []any{"林峰"}}}}},
		publishTurn("Глава 1. Начало", "Меч <G1:1>Линь Фэна</G1> сверкнул.\n\nВторой абзац."),
	}
	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	saved := f.tcs.saved[0]
	if saved.TranslatedTitle == nil || *saved.TranslatedTitle != "Глава 1. Начало" {
		t.Errorf("title = %v", saved.TranslatedTitle)
	}
	if saved.Source != domain.ChapterSourceAgent {
		t.Errorf("source = %q, want %q (§3.6: agent output is never marked as imported)", saved.Source, domain.ChapterSourceAgent)
	}
	cs := decodeChunks(saved.TranslatedChunks)
	if len(cs) != 3 {
		t.Fatalf("chunks = %d, want 3: %+v", len(cs), cs)
	}
	ref := cs[1]
	if ref.GlossaryEntryID == nil || *ref.GlossaryEntryID != e.ID.String() {
		t.Errorf("chunk[1] entry id = %v, want %s", ref.GlossaryEntryID, e.ID)
	}
	if ref.FormIndex == nil || *ref.FormIndex != 1 {
		t.Errorf("chunk[1] form index = %v, want 1", ref.FormIndex)
	}
	if ref.Text != "Линь Фэна" {
		t.Errorf("chunk[1] snapshot text = %q, want %q", ref.Text, "Линь Фэна")
	}
	if len(f.bus.events) != 1 || f.bus.events[0].Type != "translation.done" {
		t.Errorf("events = %+v", f.bus.events)
	}
}

// Main functionality: hybrid flow — agent finalizes, MT translates with
// glossary terms, annotation pass tags terms.
func TestTranslateChapter_HybridFlow(t *testing.T) {
	f := newFixture(FlowHybrid)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	e := f.gl.addEntry(g.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
	f.mt.text = "Линь Фэн пришёл."
	f.llm.turns = []scriptedTurn{
		// §3.16: the MT term list is what the prep agent looked up, so a prep
		// pass that looks nothing up sends nothing — search first, as a real one does.
		{calls: []scriptedCall{{name: "search_glossary", args: map[string]any{"queries": []string{"林峰"}}}}},
		{calls: []scriptedCall{{name: "finalize", args: map[string]any{"title": "Глава 1"}}}},
		{content: "<G1:0>Линь Фэн</G1> пришёл."}, // annotation pass (plain completion)
	}
	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.mt.requests) != 1 {
		t.Fatalf("mt requests = %d", len(f.mt.requests))
	}
	if len(f.mt.requests[0].Terms) != 1 || f.mt.requests[0].Terms[0].Target != "Линь Фэн" {
		t.Errorf("mt terms = %+v", f.mt.requests[0].Terms)
	}
	saved := f.tcs.saved[0]
	if saved.TranslatedTitle == nil || *saved.TranslatedTitle != "Глава 1" {
		t.Errorf("title = %v", saved.TranslatedTitle)
	}
	cs := decodeChunks(saved.TranslatedChunks)
	if len(cs) != 2 || cs[0].GlossaryEntryID == nil || *cs[0].GlossaryEntryID != e.ID.String() {
		t.Fatalf("chunks = %+v", cs)
	}
	if cs[0].Text != "Линь Фэн" {
		t.Errorf("snapshot text = %q", cs[0].Text)
	}
}

// fail_chapter → PermanentError, nothing saved.
func TestTranslateChapter_FailChapter(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.llm.turns = []scriptedTurn{{calls: []scriptedCall{{name: "fail_chapter", args: map[string]any{"reason": "empty"}}}}}
	err := f.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v, want PermanentError", err)
	}
	if len(f.tcs.saved) != 0 {
		t.Error("chapter saved after fail_chapter")
	}
}

// Agent that stops without publishing → PermanentError.
func TestTranslateChapter_NoPublish_IsPermanentError(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	// B-35: the model is nudged twice before the job is given up on.
	f.llm.turns = []scriptedTurn{{content: "done, I guess"}, {content: "still no tool"}, {content: "nope"}}
	err := f.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v, want PermanentError", err)
	}
}

func TestTranslateChapter_InvalidPayload(t *testing.T) {
	f := newFixture(FlowAgent)
	err := TranslateChapterHandler(f.deps)(t.Context(), &domain.Job{ID: uuid.New(), Payload: []byte(`{"translated_book_id":"00000000-0000-0000-0000-000000000000"}`)})
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v, want PermanentError", err)
	}
}

// ---------------------------------------------------------------------------
// B-35: the model sometimes writes the translation as assistant content
// instead of calling publish_chapter. The paid-for text must not be discarded
// on the first stop — the agent is nudged, and only a stubborn model fails.
// ---------------------------------------------------------------------------

func TestTranslateChapter_ContentInsteadOfPublish_IsNudgedAndSaved(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.llm.turns = []scriptedTurn{
		{content: "Глава 1. Начало\n\nЛинь Фэн пришёл."},
		publishTurn("Глава 1. Начало", "Линь Фэн пришёл."),
	}

	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.tcs.saved) != 1 {
		t.Fatalf("saved chapters = %d, want 1 (the nudged publish)", len(f.tcs.saved))
	}
	if len(f.llm.requests) != 2 {
		t.Fatalf("LLM calls = %d, want 2", len(f.llm.requests))
	}
	if nudge := lastItemUserText(t, f.llm.requests[1]); !strings.Contains(nudge, "publish_chapter") {
		t.Errorf("nudge message = %q, want a user item naming publish_chapter", nudge)
	}
}

func TestTranslateChapter_ContentOnlyThreeTimes_IsPermanentError(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.llm.turns = []scriptedTurn{
		{content: "первый вариант перевода"},
		{content: "второй вариант перевода"},
		{content: "третий вариант перевода"},
	}

	err := f.run()
	if err == nil {
		t.Fatal("expected an error after the nudges are exhausted")
	}
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("error = %T %v, want PermanentError", err, err)
	}
	if !strings.Contains(err.Error(), "третий вариант перевода") {
		t.Errorf("error must carry the discarded content: %v", err)
	}
	if len(f.llm.requests) != 3 {
		t.Errorf("LLM calls = %d, want 3 (initial + 2 nudges)", len(f.llm.requests))
	}
	if len(f.tcs.saved) != 0 {
		t.Errorf("chapter saved despite no publish call")
	}
}

func TestTranslateChapter_HybridFinalizeIsNudged(t *testing.T) {
	f := newFixture(FlowHybrid)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.llm.turns = []scriptedTurn{
		{content: "Я закончил разбор терминов."},
		{calls: []scriptedCall{{name: "finalize", args: map[string]any{"title": "Глава 1"}}}},
		{content: "Линь Фэн пришёл."}, // annotation pass (single call, no tools)
	}

	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if nudge := lastItemUserText(t, f.llm.requests[1]); !strings.Contains(nudge, "finalize") {
		t.Errorf("nudge message = %q, want a user item naming finalize", nudge)
	}
	if len(f.tcs.saved) != 1 {
		t.Errorf("saved chapters = %d, want 1", len(f.tcs.saved))
	}
}

// ---------------------------------------------------------------------------
// §3.7: the per-call output limit is the endpoint's, never a hard-coded one.
// ---------------------------------------------------------------------------

func TestTranslateChapter_MaxTokensComesFromEndpoint(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.agentEP.MaxOutputTokens = 12345
	f.llm.turns = []scriptedTurn{publishTurn("Глава 1", "Текст.")}

	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := f.llm.requests[0].MaxOutputTokens; got != 12345 {
		t.Errorf("max tokens = %d, want the endpoint's 12345", got)
	}
}

func TestTranslateChapter_EndpointWithoutMaxOutputTokens_IsPermanentError(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.agentEP.MaxOutputTokens = 0
	f.llm.turns = []scriptedTurn{publishTurn("Глава 1", "Текст.")}

	err := f.run()
	if err == nil {
		t.Fatal("expected an error for an endpoint without max_output_tokens")
	}
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Errorf("error = %T %v, want PermanentError", err, err)
	}
	if len(f.llm.requests) != 0 {
		t.Errorf("LLM called %d times despite the missing limit", len(f.llm.requests))
	}
}

func TestTranslateChapter_AnnotationPassUsesEndpointLimit(t *testing.T) {
	f := newFixture(FlowHybrid)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.gl.addEntry(g.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
	f.agentEP.MaxOutputTokens = 4321
	// The annotator adds markup to the MT output and nothing else (§3.16):
	// the two texts must match, or the markup-only gate rejects the pass.
	f.mt.text = "Линь Фэн пришёл."
	f.llm.turns = []scriptedTurn{
		{calls: []scriptedCall{{name: "finalize", args: map[string]any{"title": "Глава 1"}}}},
		{content: "<G1:0>Линь Фэн</G1> пришёл."},
	}
	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := f.llm.requests[1].MaxOutputTokens; got != 4321 {
		t.Errorf("annotation max tokens = %d, want the endpoint's 4321", got)
	}
}

// ---------------------------------------------------------------------------
// Hybrid robustness: B-52 (provider refusal), B-51/B-13 (annotation repair
// loop), §3.16 publish gates, B-64 (glossary read error), B-63 (CJK residue).
// ---------------------------------------------------------------------------

func finalizeTurn(title string) scriptedTurn {
	return scriptedTurn{calls: []scriptedCall{{name: "finalize", args: map[string]any{"title": title}}}}
}

// hybridFixture: a hybrid book with one glossary entry (so the annotation pass
// actually runs), the MT output and the annotator replies scripted.
func hybridFixture(mtText string, annotations ...string) *fixture {
	f := newFixture(FlowHybrid)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.gl.addEntry(g.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
	f.mt.text = mtText
	f.llm.turns = []scriptedTurn{finalizeTurn("Глава 1")}
	for _, a := range annotations {
		f.llm.turns = append(f.llm.turns, scriptedTurn{content: a})
	}
	return f
}

// B-69 on the hybrid path: the prep agent finalizes without a title although
// the original chapter has one. The tool answers with an error instead of
// terminating the run, the agent finalizes again with the translated title, and
// the chapter lands titled.
func TestHybrid_TitlelessFinalizeOfTitledOriginalIsRejected(t *testing.T) {
	f := newFixture(FlowHybrid)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.mt.text = "Линь Фэн пришёл."
	// The fixture's original chapter has a title (第1章 开始).
	f.llm.turns = []scriptedTurn{finalizeTurn(""), finalizeTurn("Глава 1")}

	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.llm.requests) != 2 {
		t.Fatalf("llm requests = %d, want 2 (the titleless finalize must not end the run)", len(f.llm.requests))
	}
	if len(f.tcs.saved) != 1 {
		t.Fatalf("saved chapters = %d, want 1", len(f.tcs.saved))
	}
	if got := f.tcs.saved[0].TranslatedTitle; got == nil || *got != "Глава 1" {
		t.Errorf("title = %v, want %q", got, "Глава 1")
	}
}

// B-69 / B-73, the allowed branch: an original chapter without a title finalizes
// with an empty title, and the hybrid chapter is published titleless instead of
// failing the job with "agent finished without calling finalize".
func TestHybrid_UntitledOriginalPublishesWithoutTitle(t *testing.T) {
	f := newFixture(FlowHybrid)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.chapter.Title = nil
	f.mt.text = "Линь Фэн пришёл."
	f.llm.turns = []scriptedTurn{finalizeTurn("")}

	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.tcs.saved) != 1 {
		t.Fatalf("saved chapters = %d, want 1", len(f.tcs.saved))
	}
	if got := f.tcs.saved[0].TranslatedTitle; got != nil {
		t.Errorf("title = %q, want NULL for an original without a title", *got)
	}
}

// B-52: Qwen's content filter refuses whole chapters with HTTP 400
// data_inspection_failed. That is a verdict on the text — the job must fail
// once, with an explanation, instead of being retried three times.
func TestHybrid_ModerationRefusalIsPermanent(t *testing.T) {
	f := hybridFixture("")
	f.mt.err = fmt.Errorf("qwen-mt translate: %w", &llmclient.QwenMTHTTPError{
		Status:  400,
		Code:    "data_inspection_failed",
		Message: "Input data may contain inappropriate content.",
	})

	err := f.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v (%T), want PermanentError", err, err)
	}
	for _, want := range []string{"data_inspection_failed", "content filter", "agent flow"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to mention %q", err, want)
		}
	}
	if len(f.tcs.saved) != 0 {
		t.Errorf("chapter saved despite the refusal")
	}
	if len(f.llm.requests) != 1 {
		t.Errorf("LLM calls = %d, want 1 (no annotation pass after a refusal)", len(f.llm.requests))
	}
}

// A 5xx from the same endpoint is NOT a verdict: it stays retryable.
func TestHybrid_ServerErrorStaysTransient(t *testing.T) {
	f := hybridFixture("")
	f.mt.err = fmt.Errorf("qwen-mt translate after 3 retries: %w", &llmclient.QwenMTHTTPError{
		Status: 500, Code: "internal_error", Message: "boom",
	})

	err := f.run()
	var trans *domain.TransientError
	if !errors.As(err, &trans) {
		t.Fatalf("err = %v (%T), want TransientError", err, err)
	}
}

// §3.16: Qwen-MT truncates at max_tokens without an error — only
// finish_reason=length says so. Publishing half a chapter is worse than
// failing, and the annotation pass must not be paid for at all.
func TestHybrid_TruncatedMTOutputIsRejected(t *testing.T) {
	f := hybridFixture("Линь Фэн приш")
	f.mt.finishReason = "length"

	err := f.run()
	if err == nil {
		t.Fatal("truncated MT output published")
	}
	if !strings.Contains(err.Error(), "max_output_tokens") {
		t.Errorf("err = %v, want it to name max_output_tokens", err)
	}
	if len(f.tcs.saved) != 0 {
		t.Error("chapter saved from a truncated translation")
	}
	if len(f.llm.requests) != 1 {
		t.Errorf("LLM calls = %d, want 1 (no annotation pass after truncation)", len(f.llm.requests))
	}
}

// B-64: a glossary the job cannot read means the chapter would go to the MT
// endpoint without its terms — a silent fallback. It must fail instead.
func TestHybrid_GlossaryListErrorFailsJob(t *testing.T) {
	f := hybridFixture("Линь Фэн пришёл.", "<G1:0>Линь Фэн</G1> пришёл.")
	f.gl.listErr = errors.New("connection reset")

	err := f.run()
	var trans *domain.TransientError
	if !errors.As(err, &trans) {
		t.Fatalf("err = %v (%T), want TransientError", err, err)
	}
	if !strings.Contains(err.Error(), "connection reset") {
		t.Errorf("err = %v, want the repo error", err)
	}
	if len(f.mt.requests) != 0 {
		t.Errorf("MT called %d times with an unreadable glossary", len(f.mt.requests))
	}
	if len(f.tcs.saved) != 0 {
		t.Error("chapter saved despite the glossary read failure")
	}
}

// B-51/B-13: a malformed tag in the annotator's answer used to fail the whole
// job and throw away the paid MT translation. The model gets the error back
// and fixes it, exactly like publish_chapter — and the MT call is not repeated.
func TestAnnotationPass_RepairsTagResidueOnce(t *testing.T) {
	f := hybridFixture("Линь Фэн пришёл.",
		"Взгляд <G20:1>Чэнь Цз", // the recorded ch.4 residue (hybrid A/B 2026-08-18)
		"<G1:0>Линь Фэн</G1> пришёл.",
	)

	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.mt.requests) != 1 {
		t.Errorf("MT calls = %d, want 1 (the translation is paid for once)", len(f.mt.requests))
	}
	if len(f.llm.requests) != 3 {
		t.Fatalf("LLM calls = %d, want 3 (prep + annotation + repair)", len(f.llm.requests))
	}
	repair := lastItemUserText(t, f.llm.requests[2])
	if !strings.Contains(repair, "malformed glossary tag") {
		t.Errorf("repair turn = %q, want the validator message", repair)
	}
	prev := false
	for _, it := range f.llm.requests[2].Input {
		if strings.Contains(string(it), "Чэнь Цз") {
			prev = true
		}
	}
	if !prev {
		t.Error("repair turn does not carry the model's previous output")
	}
	if len(f.tcs.saved) != 1 {
		t.Fatalf("saved chapters = %d, want 1", len(f.tcs.saved))
	}
	cs := decodeChunks(f.tcs.saved[0].TranslatedChunks)
	if len(cs) != 2 || cs[0].GlossaryEntryID == nil {
		t.Errorf("chunks = %+v, want the repaired annotation", cs)
	}
}

// The budget is bounded: after two repairs the job gives up — and it gives up
// PERMANENTLY, because a job retry would re-run the whole glossary prep and
// re-pay the MT call for the same dead end.
func TestAnnotationPass_GivesUpAfterTwoRepairs(t *testing.T) {
	f := hybridFixture("Линь Фэн пришёл.",
		"Взгляд <G20:1>Чэнь Цз",
		"Взгляд <G20:1>Чэнь Цз",
		"Взгляд <G20:1>Чэнь Цз",
	)

	err := f.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v (%T), want PermanentError", err, err)
	}
	if len(f.llm.requests) != 4 {
		t.Errorf("LLM calls = %d, want 4 (prep + 3 annotation attempts)", len(f.llm.requests))
	}
	if len(f.mt.requests) != 1 {
		t.Errorf("MT calls = %d, want 1", len(f.mt.requests))
	}
	if len(f.tcs.saved) != 0 {
		t.Error("chapter saved after an unrepairable annotation")
	}
}

// §3.16: the hybrid path never goes through publish_chapter, so the B-61
// markup-only rule has to be enforced here — the annotator adds tags, it does
// not rewrite the translation.
func TestHybrid_AnnotatorChangedTextIsRejected(t *testing.T) {
	rewrite := "<G1:0>Линь Фэн</G1> ушёл."
	f := hybridFixture("Линь Фэн пришёл.", rewrite, rewrite, rewrite)

	err := f.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v (%T), want PermanentError", err, err)
	}
	if !strings.Contains(err.Error(), "only ADD") {
		t.Errorf("err = %v, want it to say the annotator may only add markup", err)
	}
	if len(f.tcs.saved) != 0 {
		t.Error("rewritten chapter saved")
	}
}

// §3.16 + B-47: an MT output that lost most of the original's paragraphs is a
// summary, and the hybrid path must refuse it just like publish_chapter does.
// It is refused BEFORE the annotation pass: the annotator cannot fix a
// translation without breaking the markup-only rule.
func TestHybrid_CoverageShortfallIsRejected(t *testing.T) {
	f := hybridFixture(ruParagraphs(23, 100))
	f.chapter.RawText = cjkParagraphs(84, 23)

	err := f.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v (%T), want PermanentError", err, err)
	}
	if !strings.Contains(err.Error(), "84 paragraphs") {
		t.Errorf("err = %v, want the paragraph evidence", err)
	}
	if len(f.llm.requests) != 1 {
		t.Errorf("LLM calls = %d, want 1 (no annotation pass for a summary)", len(f.llm.requests))
	}
	if len(f.tcs.saved) != 0 {
		t.Error("summary saved")
	}
}

// §3.16 + B-39: untranslated Latin words in a Russian translation are residue
// on the hybrid path too.
func TestHybrid_LatinResidueIsRejected(t *testing.T) {
	f := hybridFixture("Линь Фэн начал cultivation.")

	err := f.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v (%T), want PermanentError", err, err)
	}
	if !strings.Contains(err.Error(), "cultivation") {
		t.Errorf("err = %v, want it to name the untranslated word", err)
	}
	if len(f.tcs.saved) != 0 {
		t.Error("chapter with Latin residue saved")
	}
}

// B-63: leftover source characters used to be deleted, punching a hole in the
// sentence. In the MT output they are a translation failure, reported with the
// offending snippet — and the annotator is never asked to "fix" them, because
// fixing them would mean rewriting the text.
func TestHybrid_CJKResidueInMTOutputIsRejected(t *testing.T) {
	f := hybridFixture("Линь Фэн 来了 в город.")

	err := f.run()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v (%T), want PermanentError", err, err)
	}
	if !strings.Contains(err.Error(), "来了") {
		t.Errorf("err = %v, want the offending characters", err)
	}
	if len(f.tcs.saved) != 0 {
		t.Error("chapter with CJK residue saved")
	}
	if len(f.llm.requests) != 1 {
		t.Errorf("LLM calls = %d, want 1 (no annotation pass)", len(f.llm.requests))
	}
}

// B-63 on the annotator's side: if the annotation pass drags source characters
// back into the text, that IS repairable — it is the markup pass's own damage.
func TestHybrid_CJKResidueFromAnnotatorGoesToRepair(t *testing.T) {
	f := hybridFixture("Линь Фэн пришёл.",
		"<G1:0>Линь Фэн</G1> 来了.",
		"<G1:0>Линь Фэн</G1> пришёл.",
	)

	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	repair := lastItemUserText(t, f.llm.requests[2])
	if !strings.Contains(repair, "来了") {
		t.Errorf("repair turn = %q, want the CJK residue reported", repair)
	}
	if len(f.tcs.saved) != 1 {
		t.Fatalf("saved chapters = %d, want 1", len(f.tcs.saved))
	}
}

// The green path stays green: a clean MT translation plus a clean annotation
// publishes exactly the MT text, with markup.
func TestHybrid_CleanAnnotationPublishes(t *testing.T) {
	f := hybridFixture("Линь Фэн пришёл.\n\nОн осмотрелся.",
		"<G1:0>Линь Фэн</G1> пришёл.\n\nОн осмотрелся.")

	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.llm.requests) != 2 {
		t.Errorf("LLM calls = %d, want 2 (prep + one annotation)", len(f.llm.requests))
	}
	if len(f.tcs.saved) != 1 {
		t.Fatalf("saved chapters = %d, want 1", len(f.tcs.saved))
	}
	cs := decodeChunks(f.tcs.saved[0].TranslatedChunks)
	var sb strings.Builder
	for _, c := range cs {
		sb.WriteString(c.Text)
	}
	if got := sb.String(); got != "Линь Фэн пришёл.\n\nОн осмотрелся." {
		t.Errorf("published text = %q, want the MT text unchanged", got)
	}
}

// B-65: the annotation pass read the glossary with the same swallowed error as
// B-64 — the chapter would be annotated with every term of the unreadable
// glossary missing, and nothing would say so.
func TestAnnotationPass_GlossaryListErrorFailsPass(t *testing.T) {
	gl := newFakeGlossaryStore()
	g := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	gl.addEntry(g.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
	e := NewToolExecutor(gl, newFakeChapterStore(), []uuid.UUID{g.ID}, g.ID, uuid.New(), 1, "ru", nil, uuid.New())
	llm := &fakeLLM{}
	gl.listErr = errors.New("connection reset")

	_, err := runAnnotationPass(t.Context(), llm, "Линь Фэн пришёл.", gl, []uuid.UUID{g.ID}, e, 4096)
	if err == nil {
		t.Fatal("annotation pass succeeded with an unreadable glossary")
	}
	if !strings.Contains(err.Error(), "connection reset") {
		t.Errorf("err = %v, want the repo error", err)
	}
	if len(llm.requests) != 0 {
		t.Errorf("LLM called %d times despite the failed glossary read", len(llm.requests))
	}
}

// ---------------------------------------------------------------------------
// §3.16 chapter-scoped MT terms: the hybrid flow sends Qwen-MT only the
// glossary entries the prep agent actually touched this run — sending the
// whole glossary contaminated unrelated chapters (the 2026-08-19 analysis:
// `岳氏二房 → Вторая ветвь клана Юэ` produced «клана Юэ» in a chapter with no
// `岳` in it at all).
// ---------------------------------------------------------------------------

// mtTermPairs renders an MT request's terms as "source→target" strings, sorted,
// so an assertion does not depend on glossary listing order.
func mtTermPairs(req *llmclient.QwenMTRequest) []string {
	out := make([]string, 0, len(req.Terms))
	for _, t := range req.Terms {
		out = append(out, t.Source+"→"+t.Target)
	}
	sort.Strings(out)
	return out
}

// hybridGlossary installs the five-entry glossary the scoping tests share and
// returns it.
func hybridGlossary(f *fixture) *domain.Glossary {
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.gl.addEntry(g.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
	f.gl.addEntry(g.ID, "岳氏二房", "Вторая ветвь клана Юэ", decl("Вторая ветвь клана Юэ"), nil, true)
	f.gl.addEntry(g.ID, "五灵根", "Пять духовных корней", decl("Пять духовных корней"), nil, true)
	f.gl.addEntry(g.ID, "陈氏", "Клан Чэнь", decl("Клан Чэнь"), nil, true)
	f.gl.addEntry(g.ID, "青云宗", "Секта Цинъюнь", decl("Секта Цинъюнь"), nil, true)
	return g
}

func TestHybrid_TermsAreScopedToEntriesTheAgentTouched(t *testing.T) {
	f := newFixture(FlowHybrid)
	hybridGlossary(f)
	f.mt.text = "Линь Фэн пришёл."
	f.llm.turns = []scriptedTurn{
		{calls: []scriptedCall{{name: "search_glossary", args: map[string]any{"queries": []string{"林峰", "青云宗"}}}}},
		{calls: []scriptedCall{{name: "finalize", args: map[string]any{"title": "Глава 1"}}}},
		{content: "Линь Фэн пришёл."},
	}
	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.mt.requests) != 1 {
		t.Fatalf("mt requests = %d, want 1", len(f.mt.requests))
	}
	got := mtTermPairs(f.mt.requests[0])
	want := []string{"林峰→Линь Фэн", "青云宗→Секта Цинъюнь"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("mt terms = %v, want exactly the two entries the agent searched %v", got, want)
	}
}

// An entry this job created is part of the chapter's vocabulary by definition.
func TestHybrid_TermsIncludeEntriesProposedThisJob(t *testing.T) {
	f := newFixture(FlowHybrid)
	hybridGlossary(f)
	f.mt.text = "Линь Фэн пришёл."
	f.llm.turns = []scriptedTurn{
		proposeTurn("赵大", "Чжао Да"),
		{calls: []scriptedCall{{name: "finalize", args: map[string]any{"title": "Глава 1"}}}},
		{content: "Линь Фэн пришёл."},
	}
	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	got := mtTermPairs(f.mt.requests[0])
	want := []string{"赵大→Чжао Да"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("mt terms = %v, want the entry created this job %v", got, want)
	}
}

// A prep pass that looked nothing up sends no terms. That is the correct
// payload, not a fallback: the chapter has no known vocabulary yet.
func TestHybrid_NoTouchedEntriesSendsNoTerms(t *testing.T) {
	f := newFixture(FlowHybrid)
	hybridGlossary(f)
	f.mt.text = "Линь Фэн пришёл."
	f.llm.turns = []scriptedTurn{
		{calls: []scriptedCall{{name: "finalize", args: map[string]any{"title": "Глава 1"}}}},
		{content: "Линь Фэн пришёл."},
	}
	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := mtTermPairs(f.mt.requests[0]); len(got) != 0 {
		t.Errorf("mt terms = %v, want none (the agent touched no entry)", got)
	}
}

// §3.16: the domain hint is a reviewable named constant, not a hardcoded
// three-word string.
func TestHybrid_SendsDomainsPrompt(t *testing.T) {
	f := newFixture(FlowHybrid)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.mt.text = "Линь Фэн пришёл."
	f.llm.turns = []scriptedTurn{
		{calls: []scriptedCall{{name: "finalize", args: map[string]any{"title": "Глава 1"}}}},
	}
	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := f.mt.requests[0].Domains; got != QwenMTDomains {
		t.Errorf("mt domains = %q, want QwenMTDomains", got)
	}
}
