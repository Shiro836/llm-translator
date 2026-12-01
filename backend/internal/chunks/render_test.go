package chunks

import (
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
)

func ref(text string, id uuid.UUID, idx int, plural bool) domain.Chunk {
	s := id.String()
	return domain.Chunk{Text: text, GlossaryEntryID: &s, FormIndex: &idx, Plural: plural}
}

func entry(forms, plural domain.Declension) *domain.GlossaryEntry {
	return &domain.GlossaryEntry{ID: uuid.New(), TermOriginal: "林峰", TermTranslated: "Линь Фэн", Singular: forms, Plural: plural}
}

// decl builds a §3.18 declension: six case forms whose nominative is the term.
func decl(nominative string) domain.Declension {
	d := make(domain.Declension, domain.CaseCount)
	d[domain.CaseNom] = nominative
	for i := 1; i < domain.CaseCount; i++ {
		d[i] = nominative + "-" + domain.CaseLabels[i]
	}
	return d
}

// B-2: never drop a chunk. Missing entry → render the snapshot text.
func TestHTML_MissingEntryFallsBackToSnapshotText(t *testing.T) {
	id := uuid.New()
	cs := []domain.Chunk{{Text: "Меч "}, ref("Линь Фэна", id, 1, false), {Text: " сверкнул."}}
	got := string(HTML(cs, map[uuid.UUID]*domain.GlossaryEntry{}))
	if !strings.Contains(got, "Меч Линь Фэна сверкнул.") && !strings.Contains(got, "Линь Фэна") {
		t.Errorf("html = %q, want the snapshot text rendered", got)
	}
}

// B-2 / B-3: out-of-range index → snapshot text, not empty.
func TestHTML_OutOfRangeIndexFallsBack(t *testing.T) {
	e := entry(decl("Линь Фэн"), nil)
	cs := []domain.Chunk{ref("Линь Фэна", e.ID, 7, false)}
	got := string(HTML(cs, map[uuid.UUID]*domain.GlossaryEntry{e.ID: e}))
	if !strings.Contains(got, "Линь Фэна") {
		t.Errorf("html = %q", got)
	}
}

// Snapshot text wins over the current glossary form: renders exactly what was
// published (re-rendering with new forms is an explicit job, not the reader).
func TestHTML_RendersSnapshotNotCurrentForm(t *testing.T) {
	e := entry(decl("Лин Фен"), nil) // glossary since renamed
	cs := []domain.Chunk{ref("Линь Фэна", e.ID, 1, false)}
	got := string(HTML(cs, map[uuid.UUID]*domain.GlossaryEntry{e.ID: e}))
	if !strings.Contains(got, "Линь Фэна") || strings.Contains(got, "Лин Фен-Р") {
		t.Errorf("html = %q", got)
	}
}

// Legacy chunks (no snapshot text) still resolve from the glossary, honouring
// the plural flag (B-3).
func TestHTML_LegacyChunkResolvesFromGlossary(t *testing.T) {
	e := entry(decl("Огненный Лев"), decl("Огненные Львы"))
	cs := []domain.Chunk{ref("", e.ID, 1, true), {Text: " и "}, ref("", e.ID, 0, false)}
	got := string(HTML(cs, map[uuid.UUID]*domain.GlossaryEntry{e.ID: e}))
	if !strings.Contains(got, "Огненные Львы-Р") || !strings.Contains(got, "Огненный Лев") {
		t.Errorf("html = %q", got)
	}
}

// §3.18: a plural-only entry has no singular declension at all. A legacy chunk
// asking for the plural resolves from Plural; one asking for the singular has
// nothing to resolve and falls back to the translated term (never empty).
func TestHTML_PluralOnlyEntry(t *testing.T) {
	e := &domain.GlossaryEntry{
		ID: uuid.New(), TermOriginal: "天门", TermTranslated: "Небесные Врата",
		Plural: decl("Небесные Врата"),
	}
	cs := []domain.Chunk{ref("", e.ID, 2, true)}
	got := string(HTML(cs, map[uuid.UUID]*domain.GlossaryEntry{e.ID: e}))
	if !strings.Contains(got, "Небесные Врата-Д") {
		t.Errorf("plural-only entry did not render from Plural: %q", got)
	}
	cs = []domain.Chunk{ref("", e.ID, 0, false)}
	got = string(HTML(cs, map[uuid.UUID]*domain.GlossaryEntry{e.ID: e}))
	if !strings.Contains(got, "Небесные Врата") {
		t.Errorf("singular ref on a plural-only entry dropped the chunk: %q", got)
	}
}

// Reader glossary support: glossary chunks become clickable spans carrying the
// entry id, and text is escaped.
func TestHTML_GlossarySpans(t *testing.T) {
	e := entry(decl("Линь Фэн"), nil)
	cs := []domain.Chunk{{Text: "<b> "}, ref("Линь Фэн", e.ID, 0, false), {Text: " пришёл."}}
	got := string(HTML(cs, map[uuid.UUID]*domain.GlossaryEntry{e.ID: e}))
	want := `<span class="gl" data-entry-id="` + e.ID.String() + `">Линь Фэн</span>`
	if !strings.Contains(got, want) {
		t.Errorf("html = %q\nwant substring %q", got, want)
	}
	if strings.Contains(got, "<b>") || !strings.Contains(got, "&lt;b&gt;") {
		t.Errorf("text not escaped: %q", got)
	}
}

// Paragraph splitting must be chunk-aware: a glossary span in the middle of a
// paragraph, and paragraph breaks inside text chunks.
func TestHTML_ParagraphsAcrossChunks(t *testing.T) {
	e := entry(decl("Линь Фэн"), nil)
	cs := []domain.Chunk{{Text: "Первый абзац.\n\nВторой: "}, ref("Линь Фэн", e.ID, 0, false), {Text: " пришёл.\n\nТретий."}}
	got := string(HTML(cs, map[uuid.UUID]*domain.GlossaryEntry{e.ID: e}))
	if strings.Count(got, "<p>") != 3 {
		t.Errorf("paragraphs = %d, want 3: %q", strings.Count(got, "<p>"), got)
	}
	if !strings.Contains(got, `<p>Второй: <span class="gl" data-entry-id="`+e.ID.String()+`">Линь Фэн</span> пришёл.</p>`) {
		t.Errorf("html = %q", got)
	}
}

func TestEntryIDs_DistinctAndValid(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	bad := "not-a-uuid"
	cs := []domain.Chunk{ref("x", a, 0, false), ref("y", a, 1, false), ref("z", b, 0, false), {GlossaryEntryID: &bad, Text: "w"}, {Text: "plain"}}
	ids := EntryIDs(cs)
	if len(ids) != 2 {
		t.Errorf("ids = %v", ids)
	}
}

func TestPlainText(t *testing.T) {
	e := entry(decl("Линь Фэн"), nil)
	cs := []domain.Chunk{{Text: "Меч "}, ref("Линь Фэна", e.ID, 1, false), {Text: "."}}
	if got := PlainText(cs, map[uuid.UUID]*domain.GlossaryEntry{e.ID: e}); got != "Меч Линь Фэна." {
		t.Errorf("plain = %q", got)
	}
}
