package translator

import (
	"errors"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
)

func doneTurn() scriptedTurn {
	return scriptedTurn{calls: []scriptedCall{{name: "done", args: map[string]any{"summary": "готово"}}}}
}

// ---------------------------------------------------------------------------
// populate_glossary
// ---------------------------------------------------------------------------

// The populator registers new terms in the book's auto glossary and never
// upserts the translated chapter — B-61 lets it replace that chapter's chunks
// with the annotated ones, nothing else about the row.
func TestPopulateGlossary_ProposesIntoAutoGlossary_NeverUpserts(t *testing.T) {
	f := newFixture(FlowAgent)
	base := f.gl.addGlossary("Shared base", "base", f.book.ID, false)
	auto := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.seedTranslation("Глава 1", []domain.Chunk{{Text: "Линь Фэн пришёл."}})

	f.llm.turns = []scriptedTurn{
		{calls: []scriptedCall{{name: "propose_glossary_entry", args: map[string]any{
			"term_original": "林峰", "term_translated": "Линь Фэн", "category": "character",
			"number": "sg", "singular": declArg(decl("Линь Фэн")),
		}}}},
		doneTurn(),
		{content: "<G1:0>Линь Фэн</G1> пришёл."}, // B-61: annotation pass
	}

	if err := f.runPopulate(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if e, _ := f.gl.FindByOriginalTerm(t.Context(), auto.ID, "林峰"); e == nil {
		t.Errorf("entry not written to auto glossary %s", auto.ID)
	}
	if e, _ := f.gl.FindByOriginalTerm(t.Context(), base.ID, "林峰"); e != nil {
		t.Errorf("entry wrongly written to base glossary")
	}
	if len(f.tcs.saved) != 0 {
		t.Errorf("populate_glossary must never write chapters, got %d upserts", len(f.tcs.saved))
	}
}

func TestPopulateGlossary_MissingTranslation_IsPermanentError(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.llm.turns = []scriptedTurn{doneTurn()}

	err := f.runPopulate()
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v (%T), want PermanentError", err, err)
	}
}

func TestPopulateGlossary_SavesLogAndPublishesEvent(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	tc := f.seedTranslation("Глава 1", []domain.Chunk{{Text: "Линь Фэн пришёл."}})
	f.llm.turns = []scriptedTurn{doneTurn()}

	if err := f.runPopulate(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.logs.logs) != 1 {
		t.Fatalf("logs = %d, want 1", len(f.logs.logs))
	}
	if got := f.logs.logs[0].TranslatedChapterID; got != tc.ID {
		t.Errorf("log.TranslatedChapterID = %s, want existing translated chapter %s", got, tc.ID)
	}
	if len(f.bus.events) != 1 || f.bus.events[0].Type != "glossary.populated" {
		t.Fatalf("events = %+v, want one glossary.populated", f.bus.events)
	}
	data, ok := f.bus.events[0].Data.(map[string]any)
	if !ok || data["ordinal"] != 1 {
		t.Errorf("event data = %+v, want ordinal 1", f.bus.events[0].Data)
	}
}

// done is terminal: the loop stops, later scripted turns are never consumed.
func TestPopulateGlossary_DoneTerminates(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.seedTranslation("Глава 1", []domain.Chunk{{Text: "Линь Фэн пришёл."}})
	f.llm.turns = []scriptedTurn{
		doneTurn(),
		{calls: []scriptedCall{{name: "propose_glossary_entry", args: map[string]any{
			"term_original": "не должно", "term_translated": "быть", "category": "other", "number": "sg", "singular": declArg(decl("быть")),
		}}}},
	}

	if err := f.runPopulate(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.llm.requests) != 1 {
		t.Errorf("llm requests = %d, want 1 (done must terminate the loop)", len(f.llm.requests))
	}
	if len(f.llm.turns) != 1 {
		t.Errorf("scripted turns left = %d, want 1 unconsumed", len(f.llm.turns))
	}
}

func TestPopulateGlossary_UserMessageHasOriginalAndTranslation(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	e := f.gl.addEntry(g.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
	id := e.ID.String()
	zero := 0
	f.seedTranslation("Глава 1", []domain.Chunk{
		{Text: "Линь Фэн", GlossaryEntryID: &id, FormIndex: &zero},
		{Text: " пришёл."},
	})

	f.llm.turns = []scriptedTurn{
		doneTurn(),
		{content: "<G1:0>Линь Фэн</G1> пришёл."}, // B-61: annotation pass
	}
	if err := f.runPopulate(); err != nil {
		t.Fatalf("run: %v", err)
	}
	user := lastUserText(t, f.llm.requests[0])
	if !strings.Contains(user, f.chapter.RawText) {
		t.Errorf("user message missing original text:\n%s", user)
	}
	if !strings.Contains(user, "Линь Фэн пришёл.") {
		t.Errorf("user message missing current translation as plain text:\n%s", user)
	}
}

// The populator must not be able to publish a chapter.
func TestPopulateGlossary_HasNoPublishTool(t *testing.T) {
	e := NewToolExecutor(newFakeGlossaryStore(), newFakeChapterStore(), nil, uuid.New(), uuid.New(), 1, "ru", nil, uuid.New())
	ts := e.Tools(ModePopulate)
	for _, name := range []string{"publish_chapter", "finalize"} {
		if _, ok := ts.Get(name); ok {
			t.Errorf("ModePopulate exposes %s", name)
		}
	}
	for _, name := range []string{"search_glossary", "search_glossary_semantic", "search_chapters",
		"get_chapter_text", "propose_glossary_entry", "update_glossary_entry", "done"} {
		if _, ok := ts.Get(name); !ok {
			t.Errorf("ModePopulate missing %s", name)
		}
	}
}

// B-61: mining a chapter for terms is only half the job — the chapter it came
// from must end up linking them. After `done` the handler re-annotates the
// SAME text with the job-scoped glossary and stores the chunks on the existing
// row: the text, the title, the source and the quality verdict stay as they
// were, only the markup changes.
func TestPopulateGlossary_AnnotatesExistingTranslation(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	tc := f.seedTranslation("Глава 1", []domain.Chunk{{Text: "Линь Фэн пришёл."}})
	tc.Source = domain.ChapterSourceImport
	tc.QualityFlags = []domain.QualityFlag{{Flag: domain.QualityFlagCut, Detail: "обрыв"}}
	checkedAt := tc.TranslatedAt
	tc.QualityCheckedAt = &checkedAt
	before := plainOf(decodeChunks(tc.TranslatedChunks))

	f.llm.turns = []scriptedTurn{
		proposeTurn("林峰", "Линь Фэн"),
		doneTurn(),
		{content: "<G1:0>Линь Фэн</G1> пришёл."}, // annotation pass
	}

	if err := f.runPopulate(); err != nil {
		t.Fatalf("run: %v", err)
	}

	committed := f.gl.committed(g.ID)
	if len(committed) != 1 {
		t.Fatalf("committed entries = %+v, want the mined entry", committed)
	}
	stored, err := f.tcs.GetByBookAndChapter(t.Context(), f.book.ID, f.chapter.ID)
	if err != nil || stored == nil {
		t.Fatalf("load stored chapter: %+v, %v", stored, err)
	}
	cs := decodeChunks(stored.TranslatedChunks)
	if !refersTo(cs, committed[0].ID) {
		t.Errorf("stored chunks do not reference the promoted entry %s: %+v", committed[0].ID, cs)
	}
	if got := plainOf(cs); got != before {
		t.Errorf("chapter text = %q, want it unchanged (%q)", got, before)
	}
	if len(f.tcs.saved) != 0 {
		t.Errorf("populate_glossary upserted the chapter %d times — it must only replace the chunks", len(f.tcs.saved))
	}
	if stored.TranslatedTitle == nil || *stored.TranslatedTitle != "Глава 1" {
		t.Errorf("title = %v, want it untouched", stored.TranslatedTitle)
	}
	if stored.Source != domain.ChapterSourceImport {
		t.Errorf("source = %q, want it untouched (%q)", stored.Source, domain.ChapterSourceImport)
	}
	if len(stored.QualityFlags) != 1 || stored.QualityCheckedAt == nil {
		t.Errorf("quality verdict = %+v / %v, want it untouched", stored.QualityFlags, stored.QualityCheckedAt)
	}
}

// §3.15 as a unit: a broken annotation means the glossary work of this run is
// dropped too — a chapter annotated with entries that were never committed and
// entries committed without the annotation are equally wrong.
func TestPopulateGlossary_AnnotationFailureIsTransientAndDiscardsDrafts(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	tc := f.seedTranslation("Глава 1", []domain.Chunk{{Text: "Линь Фэн пришёл."}})
	beforeChunks := string(tc.TranslatedChunks)

	f.llm.turns = []scriptedTurn{
		proposeTurn("林峰", "Линь Фэн"),
		doneTurn(),
		// B-38/B-51: an unterminated tag is residue, not markup. The model is
		// given the error back twice (maxAnnotationRepairs) and stays broken.
		{content: "<G1:0 Линь Фэн пришёл."},
		{content: "<G1:0 Линь Фэн пришёл."},
		{content: "<G1:0 Линь Фэн пришёл."},
	}

	err := f.runPopulate()
	var trans *domain.TransientError
	if !errors.As(err, &trans) {
		t.Fatalf("err = %v (%T), want TransientError", err, err)
	}
	// B-51: three annotation attempts (the first plus two repairs), no more.
	if got, want := len(f.llm.requests), 2+maxAnnotationRepairs+1; got != want {
		t.Errorf("LLM calls = %d, want %d (2 agent turns + %d annotation attempts)", got, want, maxAnnotationRepairs+1)
	}
	if got := f.gl.committed(g.ID); len(got) != 0 {
		t.Errorf("committed entries = %+v, want none after a failed annotation", got)
	}
	if got := f.gl.draftsOf(f.lastJobID); len(got) != 0 {
		t.Errorf("drafts left behind = %+v", got)
	}
	stored, err := f.tcs.GetByBookAndChapter(t.Context(), f.book.ID, f.chapter.ID)
	if err != nil || stored == nil {
		t.Fatalf("load stored chapter: %+v, %v", stored, err)
	}
	if string(stored.TranslatedChunks) != beforeChunks {
		t.Errorf("chunks = %s, want them untouched (%s)", stored.TranslatedChunks, beforeChunks)
	}
}

// ---------------------------------------------------------------------------
// refactor_chapter
// ---------------------------------------------------------------------------

func TestRefactorChapter_EmptyInstructions_IsPermanentError(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.seedTranslation("Глава 1", []domain.Chunk{{Text: "Линь Фэн пришёл."}})

	err := f.runRefactor("")
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v (%T), want PermanentError", err, err)
	}
}

func TestRefactorChapter_MissingTranslation_IsPermanentError(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.llm.turns = []scriptedTurn{publishTurn("x", "y")}

	err := f.runRefactor("Сделай диалоги живее")
	var perm *domain.PermanentError
	if !errors.As(err, &perm) {
		t.Fatalf("err = %v (%T), want PermanentError", err, err)
	}
	if len(f.tcs.saved) != 0 {
		t.Errorf("chapter written despite missing translation")
	}
}

// TaggedText renders chunks back into <Gk:idx> form; parseChunks must recover
// exactly the same chunks (round trip).
func TestTaggedText_RoundTrip(t *testing.T) {
	gl := newFakeGlossaryStore()
	g := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	e1 := gl.addEntry(g.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
	e2 := gl.addEntry(g.ID, "火焰狮", "Огненный Лев", decl("Огненный Лев"), decl("Огненные Львы"), true)

	e := NewToolExecutor(gl, newFakeChapterStore(), []uuid.UUID{g.ID}, g.ID, uuid.New(), 2, "ru", nil, uuid.New())

	id1, id2 := e1.ID.String(), e2.ID.String()
	one, zero := 1, 0
	in := []domain.Chunk{
		{Text: "Меч "},
		{Text: "Линь Фэна", GlossaryEntryID: &id1, FormIndex: &one},
		{Text: " сверкнул, и стая "},
		{Text: "Огненных Львов", GlossaryEntryID: &id2, FormIndex: &one, Plural: true},
		{Text: " разбежалась.\n\nВторой абзац."},
		{Text: "Линь Фэн", GlossaryEntryID: &id1, FormIndex: &zero},
	}

	tagged := e.TaggedText(in)
	if !strings.Contains(tagged, ":p1>") {
		t.Errorf("plural form must render as :p1, got %q", tagged)
	}
	out := e.parseChunks(tagged)
	if len(out) != len(in) {
		t.Fatalf("round trip chunks = %d, want %d: %+v", len(out), len(in), out)
	}
	for i := range in {
		a, b := in[i], out[i]
		if a.Text != b.Text {
			t.Errorf("chunk %d text = %q, want %q", i, b.Text, a.Text)
		}
		if (a.GlossaryEntryID == nil) != (b.GlossaryEntryID == nil) ||
			(a.GlossaryEntryID != nil && *a.GlossaryEntryID != *b.GlossaryEntryID) {
			t.Errorf("chunk %d entry = %v, want %v", i, b.GlossaryEntryID, a.GlossaryEntryID)
		}
		if a.GlossaryEntryID != nil {
			if b.FormIndex == nil || *b.FormIndex != *a.FormIndex {
				t.Errorf("chunk %d form index = %v, want %v", i, b.FormIndex, a.FormIndex)
			}
			if a.Plural != b.Plural {
				t.Errorf("chunk %d plural = %v, want %v", i, b.Plural, a.Plural)
			}
		}
	}
}

func TestRefactorChapter_PublishUpsertsValidatedChunks(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	e := f.gl.addEntry(g.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
	id := e.ID.String()
	zero := 0
	f.seedTranslation("Глава 1", []domain.Chunk{
		{Text: "Линь Фэн", GlossaryEntryID: &id, FormIndex: &zero},
		{Text: " пришёл."},
	})

	f.llm.turns = []scriptedTurn{
		publishTurn("Глава 1. Начало", "Меч <G1:1>Линь Фэна</G1> сверкнул."),
	}
	if err := f.runRefactor("Сделай текст живее"); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.tcs.saved) != 1 {
		t.Fatalf("upserts = %d, want 1", len(f.tcs.saved))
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
		t.Fatalf("chunks = %+v", cs)
	}
	if cs[1].GlossaryEntryID == nil || *cs[1].GlossaryEntryID != id {
		t.Errorf("chunk[1] entry = %v, want %s", cs[1].GlossaryEntryID, id)
	}
	if cs[1].FormIndex == nil || *cs[1].FormIndex != 1 || cs[1].Text != "Линь Фэна" {
		t.Errorf("chunk[1] = %+v", cs[1])
	}
	if len(f.bus.events) != 1 || f.bus.events[0].Type != "translation.done" {
		t.Errorf("events = %+v", f.bus.events)
	}
	if len(f.logs.logs) != 1 || f.logs.logs[0].TranslatedChapterID != saved.ID {
		t.Errorf("logs = %+v", f.logs.logs)
	}
}

func TestRefactorChapter_InstructionsAndTaggedTextInMessages(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	e := f.gl.addEntry(g.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
	id := e.ID.String()
	zero := 0
	f.seedTranslation("Глава 1", []domain.Chunk{
		{Text: "Линь Фэн", GlossaryEntryID: &id, FormIndex: &zero},
		{Text: " пришёл."},
	})
	f.llm.turns = []scriptedTurn{publishTurn("Глава 1", "<G1:0>Линь Фэн</G1> явился.")}

	const instr = "Замени «пришёл» на «явился»"
	if err := f.runRefactor(instr); err != nil {
		t.Fatalf("run: %v", err)
	}
	user := lastUserText(t, f.llm.requests[0])
	if !strings.Contains(user, instr) {
		t.Errorf("instructions missing from user message:\n%s", user)
	}
	if !strings.Contains(user, f.chapter.RawText) {
		t.Errorf("original text missing from user message:\n%s", user)
	}
	if !strings.Contains(user, ">Линь Фэн</G") {
		t.Errorf("current translation not rendered as tagged text:\n%s", user)
	}
}

func TestRefactorChapter_HasTranslateToolSet(t *testing.T) {
	e := NewToolExecutor(newFakeGlossaryStore(), newFakeChapterStore(), nil, uuid.New(), uuid.New(), 1, "ru", nil, uuid.New())
	if _, ok := e.Tools(ModeRefactor).Get("publish_chapter"); !ok {
		t.Error("ModeRefactor missing publish_chapter")
	}
	if _, ok := e.Tools(ModeHybridPrep).Get("finalize"); !ok {
		t.Error("ModeHybridPrep missing finalize")
	}
	if _, ok := e.Tools(ModeTranslate).Get("publish_chapter"); !ok {
		t.Error("ModeTranslate missing publish_chapter")
	}
}

// B-35 for the refactor mode: a content-only answer is nudged, not discarded.
func TestRefactorChapter_ContentInsteadOfPublish_IsNudged(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.seedTranslation("Глава 1", []domain.Chunk{{Text: "Линь Фэн пришёл."}})
	f.llm.turns = []scriptedTurn{
		{content: "Линь Фэн явился."},
		publishTurn("Глава 1", "Линь Фэн явился."),
	}

	if err := f.runRefactor("Замени «пришёл» на «явился»"); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.tcs.saved) != 1 {
		t.Fatalf("upserts = %d, want 1", len(f.tcs.saved))
	}
	if nudge := lastItemUserText(t, f.llm.requests[1]); !strings.Contains(nudge, "publish_chapter") {
		t.Errorf("nudge message = %q, want a user item naming publish_chapter", nudge)
	}
}

// B-35 for populate: the terminal tool is `done`.
func TestPopulateGlossary_ContentInsteadOfDone_IsNudged(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.seedTranslation("Глава 1", []domain.Chunk{{Text: "Линь Фэн пришёл."}})
	f.llm.turns = []scriptedTurn{
		{content: "Я записал все термины."},
		{calls: []scriptedCall{{name: "done", args: map[string]any{"summary": "3 термина"}}}},
	}

	if err := f.runPopulate(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.llm.requests) != 2 {
		t.Fatalf("LLM calls = %d, want 2", len(f.llm.requests))
	}
	if nudge := lastItemUserText(t, f.llm.requests[1]); !strings.Contains(nudge, "done") {
		t.Errorf("nudge message = %q, want a user item naming done", nudge)
	}
}

// ---------------------------------------------------------------------------
// B-34: a refactor that republishes the chapter unchanged is not a success.
// ---------------------------------------------------------------------------

func TestRefactorChapter_NoOpPublishIsNotUpserted(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	e := f.gl.addEntry(g.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
	id := e.ID.String()
	zero := 0
	f.seedTranslation("Глава 1", []domain.Chunk{
		{Text: "Линь Фэн", GlossaryEntryID: &id, FormIndex: &zero},
		{Text: " пришёл."},
	})
	// Byte-identical republish of the input (what the model did in the e2e run).
	f.llm.turns = []scriptedTurn{publishTurn("Глава 1", "<G1:0>Линь Фэн</G1> пришёл.")}

	if err := f.runRefactor("Замени все «ё» на «е»"); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.tcs.saved) != 0 {
		t.Errorf("upserts = %d, want 0 — nothing changed", len(f.tcs.saved))
	}
	if len(f.bus.events) != 1 || f.bus.events[0].Type != "refactor.noop" {
		t.Errorf("events = %+v, want one refactor.noop", f.bus.events)
	}
}

func TestRefactorChapter_ChangedTitleIsUpserted(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.seedTranslation("Глава 1", []domain.Chunk{{Text: "Линь Фэн пришёл."}})
	f.llm.turns = []scriptedTurn{publishTurn("Глава 1. Начало", "Линь Фэн пришёл.")}

	if err := f.runRefactor("Уточни заголовок"); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(f.tcs.saved) != 1 {
		t.Fatalf("upserts = %d, want 1 — the title changed", len(f.tcs.saved))
	}
	if len(f.bus.events) != 1 || f.bus.events[0].Type != "translation.done" {
		t.Errorf("events = %+v, want translation.done", f.bus.events)
	}
}

// B-61: the annotation pass is markup only. A human-translated (imported)
// chapter must never be silently rewritten by the annotating model — if the
// plain text comes back different, the job fails transient and the glossary
// work of the run is discarded with it (§3.15 unit).
func TestPopulateGlossary_AnnotationThatChangesTextIsRejected(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	tc := f.seedTranslation("Глава 1", []domain.Chunk{{Text: "Линь Фэн пришёл."}})
	beforeChunks := string(tc.TranslatedChunks)

	f.llm.turns = []scriptedTurn{
		proposeTurn("林峰", "Линь Фэн"),
		doneTurn(),
		{content: "<G1:0>Линь Фэн</G1> ушёл."}, // "пришёл" → "ушёл": a rewrite, not markup
	}

	err := f.runPopulate()
	var trans *domain.TransientError
	if !errors.As(err, &trans) {
		t.Fatalf("err = %v (%T), want TransientError", err, err)
	}
	if !strings.Contains(err.Error(), "changed the text") {
		t.Errorf("err = %v, want it to say the text was changed", err)
	}
	if got := f.gl.committed(g.ID); len(got) != 0 {
		t.Errorf("committed entries = %+v, want none", got)
	}
	if got := f.gl.draftsOf(f.lastJobID); len(got) != 0 {
		t.Errorf("drafts left behind = %+v", got)
	}
	stored, _ := f.tcs.GetByBookAndChapter(t.Context(), f.book.ID, f.chapter.ID)
	if string(stored.TranslatedChunks) != beforeChunks {
		t.Errorf("chunks were replaced: %s", stored.TranslatedChunks)
	}
}
