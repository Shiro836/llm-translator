package translator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
)

// §3.15 "Publish as a unit": glossary writes of a run are staged under its job
// id, promoted with the chapter and thrown away otherwise. These tests use the
// hand-written fakes, which mirror the storage rules (partial unique indexes,
// guarded updates); the transactional guarantees themselves are covered by the
// integration tests against a real database.

func proposeTurn(orig, translated string) scriptedTurn {
	return scriptedTurn{calls: []scriptedCall{{name: "propose_glossary_entry", args: map[string]any{
		"term_original": orig, "term_translated": translated, "category": "character",
		"number": "sg", "singular": declArg(decl(translated)),
	}}}}
}

// A run only sees its own drafts: another job's staging area is invisible, and
// the entries it creates are invisible to everyone else until the commit.
func TestGlossaryDrafts_ExecutorSeesOwnDraftsOnly(t *testing.T) {
	gl := newFakeGlossaryStore()
	g := gl.addGlossary("Auto", "auto", uuid.Nil, true)

	mine := NewToolExecutor(gl, newFakeChapterStore(), []uuid.UUID{g.ID}, g.ID, uuid.New(), 5, "ru", nil, uuid.New())
	other := NewToolExecutor(gl, newFakeChapterStore(), []uuid.UUID{g.ID}, g.ID, uuid.New(), 5, "ru", nil, uuid.New())

	// Another job is mid-run with a draft for 楚枫.
	gl.addDraft(g.ID, *other.Scope().DraftJobID, "楚枫", "Чу Фэн")

	if out := call(t, mine, "search_glossary", map[string]any{"queries": []any{"楚枫"}}); !strings.Contains(out, "No entries found") {
		t.Errorf("another job's draft is visible to this run: %q", out)
	}

	out := call(t, mine, "propose_glossary_entry", map[string]any{
		"term_original": "林峰", "term_translated": "Линь Фэн", "category": "character", "number": "sg", "singular": declArg(decl("Линь Фэн")),
	})
	if !strings.Contains(out, "CREATED") {
		t.Fatalf("propose = %q, want CREATED", out)
	}
	if got := gl.committed(g.ID); len(got) != 0 {
		t.Errorf("committed entries = %d, want 0 — a proposal during a run is a draft", len(got))
	}
	if got := gl.draftsOf(*mine.Scope().DraftJobID); len(got) != 1 || got[0].TermOriginal != "林峰" {
		t.Fatalf("drafts of this job = %+v, want one 林峰", got)
	}

	// This run sees its own draft...
	if out := call(t, mine, "search_glossary", map[string]any{"queries": []any{"林峰"}}); !strings.Contains(out, "Линь Фэн") {
		t.Errorf("run does not see its own draft: %q", out)
	}
	// ...the other run does not, so it proposes the term itself.
	if out := call(t, other, "search_glossary", map[string]any{"queries": []any{"林峰"}}); strings.Contains(out, "Линь Фэн") {
		t.Errorf("another job sees this run's draft: %q", out)
	}
}

// An update to an ALREADY COMMITTED entry is staged: the run reads back its own
// change, the committed row keeps the old value until the commit.
func TestGlossaryDrafts_UpdateOfCommittedEntryIsStaged(t *testing.T) {
	gl := newFakeGlossaryStore()
	g := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	entry := gl.addEntry(g.ID, "林峰", "Лин Фен", decl("Лин Фен"), nil, true)

	e := NewToolExecutor(gl, newFakeChapterStore(), []uuid.UUID{g.ID}, g.ID, uuid.New(), 5, "ru", nil, uuid.New())
	e.PreloadAliases(context.Background())

	out := call(t, e, "update_glossary_entry", map[string]any{
		"entry_id": e.assignAlias(entry.ID), "term_translated": "Линь Фэн", "number": "sg", "singular": declArg(decl("Линь Фэн")),
	})
	if !strings.Contains(out, "UPDATED") {
		t.Fatalf("update = %q", out)
	}

	// The run's own view.
	got, _ := gl.GetEntryByIDInScope(t.Context(), entry.ID, e.Scope())
	if got.TermTranslated != "Линь Фэн" {
		t.Errorf("run reads %q, want its staged value", got.TermTranslated)
	}
	// Everybody else's view — unchanged until the commit.
	committed, _ := gl.GetEntryByID(t.Context(), entry.ID)
	if committed.TermTranslated != "Лин Фен" {
		t.Errorf("committed entry = %q, want the pre-run value until commit", committed.TermTranslated)
	}

	if _, err := gl.PromoteDrafts(t.Context(), *e.Scope().DraftJobID); err != nil {
		t.Fatalf("promote: %v", err)
	}
	committed, _ = gl.GetEntryByID(t.Context(), entry.ID)
	if committed.TermTranslated != "Линь Фэн" {
		t.Errorf("committed entry after promote = %q, want the staged value", committed.TermTranslated)
	}
}

// The happy path: the chapter and the entries its chunks reference become
// visible together.
func TestTranslateChapter_PromotesDraftsWithTheChapter(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.llm.turns = []scriptedTurn{
		proposeTurn("林峰", "Линь Фэн"),
		publishTurn("Глава 1", "<G1:0>Линь Фэн</G1> пришёл."),
	}
	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	committed := f.gl.committed(g.ID)
	if len(committed) != 1 || committed[0].TermOriginal != "林峰" {
		t.Fatalf("committed entries = %+v, want the run's entry promoted", committed)
	}
	cs := decodeChunks(f.tcs.saved[0].TranslatedChunks)
	if !refersTo(cs, committed[0].ID) {
		t.Errorf("published chunks do not reference the promoted entry: %+v", cs)
	}
}

// Any failure after entries were created leaves the glossary as it was.
func TestTranslateChapter_DiscardsDraftsWhenAgentFails(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.llm.turns = []scriptedTurn{
		proposeTurn("林峰", "Линь Фэн"),
		{calls: []scriptedCall{{name: "fail_chapter", args: map[string]any{"reason": "мусор в тексте"}}}},
	}
	err := f.run()
	if err == nil {
		t.Fatal("expected the run to fail")
	}
	if got := f.gl.committed(g.ID); len(got) != 0 {
		t.Errorf("committed entries = %+v, want none after a failed run", got)
	}
	if got := f.gl.draftsOf(f.lastJobID); len(got) != 0 {
		t.Errorf("drafts left behind = %+v", got)
	}
}

// The chapter write failing is a failure like any other: the glossary work of
// the run does not survive it.
func TestTranslateChapter_DiscardsDraftsWhenChapterSaveFails(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.tcs.upsertErr = errors.New("db down")
	f.llm.turns = []scriptedTurn{
		proposeTurn("林峰", "Линь Фэн"),
		publishTurn("Глава 1", "<G1:0>Линь Фэн</G1> пришёл."),
	}
	if err := f.run(); err == nil {
		t.Fatal("expected the run to fail")
	}
	if got := f.gl.committed(g.ID); len(got) != 0 {
		t.Errorf("committed entries = %+v, want none when the chapter was not saved", got)
	}
	if got := f.gl.draftsOf(f.lastJobID); len(got) != 0 {
		t.Errorf("drafts left behind = %+v", got)
	}
}

// Concurrency rule: another job committed the same term while this one was
// running. The committed row is kept, the draft is dropped and the chapter's
// chunk references are remapped onto the survivor — never a second entry,
// never a dropped chunk.
func TestTranslateChapter_RemapsChunkRefsWhenDraftLosesTheRace(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)

	var winner *domain.GlossaryEntry
	f.gl.onPromote = func(uuid.UUID) {
		// Another job on the same glossary commits 林峰 first.
		winner = f.gl.addEntry(g.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
		f.gl.onPromote = nil
	}
	f.llm.turns = []scriptedTurn{
		proposeTurn("林峰", "Лин Фен"),
		publishTurn("Глава 1", "<G1:0>Лин Фен</G1> пришёл."),
	}
	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := f.gl.committed(g.ID); len(got) != 1 {
		t.Fatalf("committed entries = %d, want exactly 1 (no duplicate)", len(got))
	}
	cs := decodeChunks(f.tcs.saved[0].TranslatedChunks)
	if !refersTo(cs, winner.ID) {
		t.Errorf("chunks were not remapped onto the committed entry: %+v", cs)
	}
	if plain := plainOf(cs); !strings.Contains(plain, "Лин Фен") {
		t.Errorf("published text changed: %q — the snapshot text must survive the remap", plain)
	}
}

// Leftovers of a killed previous attempt of the SAME job id are removed before
// the new attempt stages anything — otherwise they would ride along on the
// next commit.
func TestTranslateChapter_DiscardsLeftoverDraftsAtJobStart(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	job := f.job()
	f.gl.addDraft(g.ID, job.ID, "楚枫", "Чу Фэн") // leftover of a crashed attempt
	f.llm.turns = []scriptedTurn{publishTurn("Глава 1", "Линь Фэн пришёл.")}

	if err := TranslateChapterHandler(f.deps)(context.Background(), job); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := f.gl.committed(g.ID); len(got) != 0 {
		t.Errorf("committed entries = %+v, want none — the leftover draft must not be promoted", got)
	}
}

// Wiring is not optional (§3.15): without a transaction runner the handler
// cannot publish atomically, and without a job id nothing can be staged.
func TestTranslateChapter_RequiresTxAndJobID(t *testing.T) {
	f := newFixture(FlowAgent)
	f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.llm.turns = []scriptedTurn{publishTurn("Глава 1", "Линь Фэн пришёл.")}

	deps := f.deps
	deps.Tx = nil
	var perm *domain.PermanentError
	if err := TranslateChapterHandler(deps)(context.Background(), f.job()); !errors.As(err, &perm) {
		t.Errorf("error without Deps.Tx = %v, want PermanentError", err)
	}

	job := f.job()
	job.ID = uuid.Nil
	if err := TranslateChapterHandler(f.deps)(context.Background(), job); !errors.As(err, &perm) {
		t.Errorf("error without a job id = %v, want PermanentError", err)
	}
}

// Hybrid: the prep agent's entries are drafts too, the annotation pass sees
// them, and they commit with the annotated chapter.
func TestTranslateChapter_HybridPromotesDraftsWithTheChapter(t *testing.T) {
	f := newFixture(FlowHybrid)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.mt.text = "Линь Фэн пришёл."
	f.llm.turns = []scriptedTurn{
		proposeTurn("林峰", "Линь Фэн"),
		{calls: []scriptedCall{{name: "finalize", args: map[string]any{"title": "Глава 1"}}}},
		{content: "<G1:0>Линь Фэн</G1> пришёл."}, // annotation pass
	}
	if err := f.run(); err != nil {
		t.Fatalf("run: %v", err)
	}
	committed := f.gl.committed(g.ID)
	if len(committed) != 1 {
		t.Fatalf("committed entries = %+v, want the prep entry promoted", committed)
	}
	cs := decodeChunks(f.tcs.saved[0].TranslatedChunks)
	if !refersTo(cs, committed[0].ID) {
		t.Errorf("annotated chunks do not reference the promoted entry: %+v", cs)
	}
}

// populate_glossary publishes no chapter: its commit point is the terminal
// `done` tool.
func TestPopulateGlossary_CommitsAtDone(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.seedTranslation("Глава 1", []domain.Chunk{{Text: "Линь Фэн пришёл."}})
	f.llm.turns = []scriptedTurn{
		proposeTurn("林峰", "Линь Фэн"),
		{calls: []scriptedCall{{name: "done", args: map[string]any{"summary": "ок"}}}},
		{content: "<G1:0>Линь Фэн</G1> пришёл."}, // B-61: annotation pass
	}
	if err := f.runPopulate(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := f.gl.committed(g.ID); len(got) != 1 {
		t.Errorf("committed entries = %+v, want the pass committed at done", got)
	}
}

// A pass that never reached `done` is partial — it leaves nothing behind.
func TestPopulateGlossary_DiscardsWhenDoneNeverFires(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.seedTranslation("Глава 1", []domain.Chunk{{Text: "Линь Фэн пришёл."}})
	f.llm.turns = []scriptedTurn{
		proposeTurn("林峰", "Линь Фэн"),
		{content: "готово"}, // natural stop → nudges → still no `done`
		{content: "готово"},
		{content: "готово"},
	}
	if err := f.runPopulate(); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := f.gl.committed(g.ID); len(got) != 0 {
		t.Errorf("committed entries = %+v, want none from a pass that never called done", got)
	}
	if got := f.gl.draftsOf(f.lastJobID); len(got) != 0 {
		t.Errorf("drafts left behind = %+v", got)
	}
}

// A refactor that republished the chapter unchanged writes nothing — including
// the glossary work it did along the way (B-34 + §3.15).
func TestRefactorChapter_DiscardsDraftsWhenNothingChanged(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.seedTranslation("Глава 1", []domain.Chunk{{Text: "Линь Фэн пришёл."}})
	f.llm.turns = []scriptedTurn{
		proposeTurn("林峰", "Линь Фэн"),
		publishTurn("Глава 1", "Линь Фэн пришёл."),
	}
	if err := f.runRefactor("сделай живее"); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := f.gl.committed(g.ID); len(got) != 0 {
		t.Errorf("committed entries = %+v, want none — the chapter was not republished", got)
	}
	if got := f.gl.draftsOf(f.lastJobID); len(got) != 0 {
		t.Errorf("drafts left behind = %+v", got)
	}
}

// A refactor that did change the chapter commits its glossary work with it.
func TestRefactorChapter_PromotesDraftsWithTheRepublishedChapter(t *testing.T) {
	f := newFixture(FlowAgent)
	g := f.gl.addGlossary("Auto", "auto", f.book.ID, true)
	f.seedTranslation("Глава 1", []domain.Chunk{{Text: "Лин Фен пришёл."}})
	f.llm.turns = []scriptedTurn{
		proposeTurn("林峰", "Линь Фэн"),
		publishTurn("Глава 1", "<G1:0>Линь Фэн</G1> пришёл."),
	}
	if err := f.runRefactor("исправь имя"); err != nil {
		t.Fatalf("run: %v", err)
	}
	committed := f.gl.committed(g.ID)
	if len(committed) != 1 {
		t.Fatalf("committed entries = %+v, want the entry promoted with the republished chapter", committed)
	}
	cs := decodeChunks(f.tcs.saved[0].TranslatedChunks)
	if !refersTo(cs, committed[0].ID) {
		t.Errorf("republished chunks do not reference the promoted entry: %+v", cs)
	}
}

// remapChunkRefs never drops or rewrites text, only references.
func TestRemapChunkRefs(t *testing.T) {
	draft, committed := uuid.New(), uuid.New()
	other := uuid.New().String()
	draftStr := draft.String()
	raw, _ := json.Marshal([]domain.Chunk{
		{Text: "Меч "},
		{Text: "Лин Фена", GlossaryEntryID: &draftStr, FormIndex: intPtr(1)},
		{Text: " сверкнул.", GlossaryEntryID: &other},
	})
	out, n, err := remapChunkRefs(raw, map[uuid.UUID]uuid.UUID{draft: committed})
	if err != nil {
		t.Fatalf("remap: %v", err)
	}
	if n != 1 {
		t.Errorf("remapped = %d, want 1", n)
	}
	cs := decodeChunks(out)
	if len(cs) != 3 {
		t.Fatalf("chunks = %d, want 3 — no chunk may be dropped", len(cs))
	}
	if cs[1].Text != "Лин Фена" || *cs[1].GlossaryEntryID != committed.String() || *cs[1].FormIndex != 1 {
		t.Errorf("chunk = %+v, want the text and form kept and the ref remapped", cs[1])
	}
	if *cs[2].GlossaryEntryID != other {
		t.Errorf("unrelated reference was rewritten: %+v", cs[2])
	}
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func refersTo(cs []domain.Chunk, id uuid.UUID) bool {
	for _, c := range cs {
		if c.GlossaryEntryID != nil && *c.GlossaryEntryID == id.String() {
			return true
		}
	}
	return false
}

func plainOf(cs []domain.Chunk) string {
	var sb strings.Builder
	for _, c := range cs {
		sb.WriteString(c.Text)
	}
	return sb.String()
}

func intPtr(i int) *int { return &i }
