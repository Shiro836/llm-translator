package translator

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/agent"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
)

func TestParseChunks_PlainText(t *testing.T) {
	e := &ToolExecutor{aliasMap: make(map[string]uuid.UUID)}
	chunks := e.parseChunks("Hello, world!")

	if len(chunks) != 1 {
		t.Fatalf("chunks = %d, want 1", len(chunks))
	}
	if chunks[0].Text != "Hello, world!" {
		t.Errorf("text = %q", chunks[0].Text)
	}
}

func TestParseChunks_WithTags(t *testing.T) {
	e := &ToolExecutor{aliasMap: make(map[string]uuid.UUID)}
	id := uuid.New()
	e.aliasMap["G1"] = id

	chunks := e.parseChunks("Меч <G1>Чжан Вэя</G1> сверкнул.")

	if len(chunks) != 3 {
		t.Fatalf("chunks = %d, want 3", len(chunks))
	}
	// "Меч "
	if chunks[0].Text != "Меч " {
		t.Errorf("chunk[0].text = %q", chunks[0].Text)
	}
	// Glossary ref
	if chunks[1].GlossaryEntryID == nil {
		t.Fatal("chunk[1] should be glossary ref")
	}
	if *chunks[1].GlossaryEntryID != id.String() {
		t.Errorf("chunk[1].entry_id = %q, want %q", *chunks[1].GlossaryEntryID, id.String())
	}
	// " сверкнул."
	if chunks[2].Text != " сверкнул." {
		t.Errorf("chunk[2].text = %q", chunks[2].Text)
	}
}

func TestParseChunks_MultipleTags(t *testing.T) {
	e := &ToolExecutor{aliasMap: make(map[string]uuid.UUID)}
	e.aliasMap["G1"] = uuid.New()
	e.aliasMap["G2"] = uuid.New()

	chunks := e.parseChunks("<G1>Чжан Вэй</G1> вошёл в <G2>Орден</G2>.")

	glossaryRefs := 0
	for _, c := range chunks {
		if c.GlossaryEntryID != nil {
			glossaryRefs++
		}
	}
	if glossaryRefs != 2 {
		t.Errorf("glossary refs = %d, want 2", glossaryRefs)
	}
}

func TestParseChunks_UnresolvedAlias(t *testing.T) {
	e := &ToolExecutor{aliasMap: make(map[string]uuid.UUID)}
	// G1 not in alias map — should become plain text.

	chunks := e.parseChunks("He saw <G1>Unknown</G1> there.")

	for _, c := range chunks {
		if c.GlossaryEntryID != nil {
			t.Error("unresolved alias should become plain text, not glossary ref")
		}
	}
	// Should contain "Unknown" as plain text somewhere.
	fullText := ""
	for _, c := range chunks {
		fullText += c.Text
	}
	if fullText != "He saw Unknown there." {
		t.Errorf("full text = %q", fullText)
	}
}

func TestParseChunks_StripUnmatchedTags(t *testing.T) {
	e := &ToolExecutor{aliasMap: make(map[string]uuid.UUID)}
	// Unmatched closing tag should be stripped.
	chunks := e.parseChunks("Some text </G5> here.")

	fullText := ""
	for _, c := range chunks {
		fullText += c.Text
	}
	if fullText != "Some text  here." {
		t.Errorf("full text = %q, expected stripped tag", fullText)
	}
}

// B-63: leftover source characters are REPORTED, never deleted — deleting
// them left a hole in the sentence and hid the failure.
func TestCJKResidue(t *testing.T) {
	e := &ToolExecutor{targetLang: "ru"}
	for _, clean := range []string{"", "Линь Фэн", "Он сказал: «Иди»."} {
		if msg := e.cjkResidue(clean); msg != "" {
			t.Errorf("cjkResidue(%q) = %q, want clean", clean, msg)
		}
	}
	for _, dirty := range []string{"Линь Фэн洞", "林峰", "Он вошёл в 洞府 клана."} {
		if msg := e.cjkResidue(dirty); msg == "" {
			t.Errorf("cjkResidue(%q) = \"\", want a residue report", dirty)
		}
	}
	// The report names the characters it found, so the model knows what to fix.
	if msg := e.cjkResidue("Он вошёл в 洞府 клана."); !strings.Contains(msg, "洞府") {
		t.Errorf("cjkResidue = %q, want it to name 洞府", msg)
	}
	// A CJK target language: there Han characters ARE the translation.
	zh := &ToolExecutor{targetLang: "zh"}
	if msg := zh.cjkResidue("林峰来了。"); msg != "" {
		t.Errorf("cjkResidue for a zh target = %q, want no check", msg)
	}
}

func TestAppendOverride(t *testing.T) {
	base := "Base prompt."

	// nil override
	result := AppendOverride(base, nil)
	if result != base {
		t.Errorf("nil override should return base")
	}

	// empty override
	empty := ""
	result = AppendOverride(base, &empty)
	if result != base {
		t.Errorf("empty override should return base")
	}

	// actual override
	override := "Extra instructions"
	result = AppendOverride(base, &override)
	if result != "Base prompt.\n\n## Additional Instructions\n\nExtra instructions" {
		t.Errorf("result = %q", result)
	}
}

func TestParseStringArray(t *testing.T) {
	// Array of strings
	arr := parseStringArray([]any{"a", "b", "c"})
	if len(arr) != 3 {
		t.Errorf("len = %d, want 3", len(arr))
	}

	// Single string fallback
	arr = parseStringArray("single")
	if len(arr) != 1 || arr[0] != "single" {
		t.Errorf("single string: %v", arr)
	}

	// Nil
	arr = parseStringArray(nil)
	if len(arr) != 0 {
		t.Errorf("nil: %v", arr)
	}
}

// ---------------------------------------------------------------------------
// Tool behaviour against the fake store (bugs B-2, B-3, B-5, B-6 + core paths)
// ---------------------------------------------------------------------------

func newExecutorWithGlossaries(t *testing.T, gl *fakeGlossaryStore, writeGID uuid.UUID, allGIDs ...uuid.UUID) *ToolExecutor {
	t.Helper()
	e := NewToolExecutor(gl, newFakeChapterStore(), allGIDs, writeGID, uuid.New(), 5, "ru", nil, uuid.New())
	// publish_chapter needs an original to compare against (B-47). These tests
	// are not about coverage, so the fixture original is a single one-character
	// paragraph — every single-paragraph text they publish covers it. The
	// coverage check itself is exercised by TestPublishChapter_RejectsSummary
	// and friends.
	e.SetSourceChapter("zh", "", "章")
	e.PreloadAliases(t.Context())
	return e
}

func call(t *testing.T, e *ToolExecutor, name string, args map[string]any) string {
	t.Helper()
	tool, ok := e.Tools(ModeTranslate).Get(name)
	if !ok {
		t.Fatalf("tool %s not found", name)
	}
	b, _ := json.Marshal(args)
	out, err := tool.Execute(t.Context(), string(b))
	if err != nil && !errors.Is(err, agent.ErrTerminal) {
		t.Fatalf("%s: unexpected infra error: %v", name, err)
	}
	return out
}

// Snapshot text: a resolved glossary chunk keeps the text the agent wrote.
func TestParseChunks_KeepsSnapshotText(t *testing.T) {
	e := &ToolExecutor{aliasMap: make(map[string]uuid.UUID)}
	e.aliasMap["G1"] = uuid.New()
	chunks := e.parseChunks("Меч <G1:1>Чжан Вэя</G1> сверкнул.")
	if len(chunks) != 3 || chunks[1].GlossaryEntryID == nil {
		t.Fatalf("chunks = %+v", chunks)
	}
	if chunks[1].Text != "Чжан Вэя" {
		t.Errorf("snapshot text = %q, want %q", chunks[1].Text, "Чжан Вэя")
	}
}

// B-3: plural forms are addressed with a plural flag, not by index into the
// concatenation of Forms ++ FormsPlural. Tag syntax: <G1:p2> = plural form 2.
func TestParseChunks_PluralFlag(t *testing.T) {
	e := &ToolExecutor{aliasMap: make(map[string]uuid.UUID)}
	e.aliasMap["G1"] = uuid.New()
	chunks := e.parseChunks("Стая <G1:p1>огненных львов</G1> напала.")
	if len(chunks) != 3 || chunks[1].GlossaryEntryID == nil {
		t.Fatalf("chunks = %+v", chunks)
	}
	if !chunks[1].Plural || chunks[1].FormIndex == nil || *chunks[1].FormIndex != 1 {
		t.Errorf("chunk = %+v, want plural=true form_index=1", chunks[1])
	}
	if chunks[1].Text != "огненных львов" {
		t.Errorf("snapshot text = %q", chunks[1].Text)
	}
}

// §3.18: every declension has exactly six cases, so index 5 is always valid
// and 6 never is; and a tag must ask for a number the entry actually has — the
// error names that number, not a form count. Aliases are resolved through
// assignAlias because PreloadAliases numbers the store's entries in map order.
func TestPublishChapter_FormIndexAndNumberRules(t *testing.T) {
	newCase := func(t *testing.T) (*ToolExecutor, string, string) {
		t.Helper()
		gl := newFakeGlossaryStore()
		g := gl.addGlossary("Auto", "auto", uuid.Nil, true)
		sgOnly := gl.addEntry(g.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
		plOnly := gl.addEntry(g.ID, "天门", "Небесные Врата", nil, decl("Небесные Врата"), true)
		e := newExecutorWithGlossaries(t, gl, g.ID, g.ID)
		return e, e.assignAlias(sgOnly.ID), e.assignAlias(plOnly.ID)
	}

	// The last case index is in range.
	e, sg, _ := newCase(t)
	out := call(t, e, "publish_chapter", map[string]any{
		"title": "x", "text": "Все говорили о <" + sg + ":5>Линь Фэн-П</" + sg + "> вчера.",
	})
	if e.PublishResult == nil {
		t.Fatalf("index 5 rejected: %q", out)
	}

	// Index 6 is not.
	e, sg, _ = newCase(t)
	out = call(t, e, "publish_chapter", map[string]any{"title": "x", "text": "<" + sg + ":6>Линь Фэн</" + sg + "> пришёл."})
	if e.PublishResult != nil {
		t.Fatalf("PublishResult set despite form index 6; output=%q", out)
	}
	if !strings.Contains(out, sg) || !strings.Contains(out, "0..5") {
		t.Errorf("output = %q, want an error naming %s and the 0..5 range", out, sg)
	}

	// A plural tag on a singular-only entry names the entry's number.
	e, sg, _ = newCase(t)
	out = call(t, e, "publish_chapter", map[string]any{"title": "x", "text": "<" + sg + ":p0>Линь Фэны</" + sg + ">."})
	if e.PublishResult != nil || !strings.Contains(out, "singular-only (number=sg)") {
		t.Errorf("plural tag on a singular-only entry = %q", out)
	}

	// …and a singular tag on a plural-only entry.
	e, _, pl := newCase(t)
	out = call(t, e, "publish_chapter", map[string]any{"title": "x", "text": "<" + pl + ":0>Небесные Врата</" + pl + "> открылись."})
	if e.PublishResult != nil || !strings.Contains(out, "plural-only (number=pl)") {
		t.Errorf("singular tag on a plural-only entry = %q", out)
	}

	// The plural-only entry is usable with a p-tag.
	e, _, pl = newCase(t)
	out = call(t, e, "publish_chapter", map[string]any{"title": "x", "text": "<" + pl + ":p0>Небесные Врата</" + pl + "> открылись."})
	if e.PublishResult == nil {
		t.Fatalf("plural tag on a plural-only entry rejected: %q", out)
	}
}

func TestPublishChapter_ValidIndicesAccepted(t *testing.T) {
	gl := newFakeGlossaryStore()
	g := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	gl.addEntry(g.ID, "火焰狮", "Огненный Лев", decl("Огненный Лев"), decl("Огненные Львы"), true)
	e := newExecutorWithGlossaries(t, gl, g.ID, g.ID)
	out := call(t, e, "publish_chapter", map[string]any{"title": "x", "text": "Стая <G1:p1>Огненных Львов</G1> и один <G1:0>Огненный Лев</G1>."})
	if e.PublishResult == nil {
		t.Fatalf("PublishResult nil; output=%q", out)
	}
	cs := decodeChunks(e.PublishResult.Chunks)
	if len(cs) != 5 {
		t.Fatalf("chunks = %+v", cs)
	}
	if !cs[1].Plural || *cs[1].FormIndex != 1 || cs[3].Plural || *cs[3].FormIndex != 0 {
		t.Errorf("chunks = %+v", cs)
	}
}

// B-5a: propose must check every attached glossary, not just the write target.
func TestProposeGlossaryEntry_ChecksAllGlossaries(t *testing.T) {
	gl := newFakeGlossaryStore()
	base := gl.addGlossary("Base", "base", uuid.Nil, false)
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	gl.addEntry(base.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, false)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID, base.ID)

	out := call(t, e, "propose_glossary_entry", map[string]any{
		"term_original": "林峰", "term_translated": "Лин Фен", "category": "character", "number": "sg", "singular": declArg(decl("Лин Фен")),
	})
	if !strings.Contains(out, "ALREADY EXISTS") {
		t.Errorf("output = %q, want ALREADY EXISTS", out)
	}
	if !strings.Contains(out, "Линь Фэн") {
		t.Errorf("output should show the existing translation: %q", out)
	}
	if dup, _ := gl.FindByOriginalTermInScope(t.Context(), auto.ID, "林峰", e.Scope()); dup != nil {
		t.Errorf("duplicate created in auto glossary")
	}
}

// B-5b: when a concurrent job inserts the same term first, CreateEntry returns
// the *other* row; the tool must not claim CREATED with the agent's translation.
func TestProposeGlossaryEntry_ConcurrentInsertReportsExisting(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)
	gl.onCreateEntry = func(p *domain.CreateGlossaryEntryParams) {
		// Another worker wins the race with a different translation.
		gl.addEntry(auto.ID, p.TermOriginal, "Линь Фэн", decl("Линь Фэн"), nil, true)
		gl.onCreateEntry = nil
	}
	out := call(t, e, "propose_glossary_entry", map[string]any{
		"term_original": "林峰", "term_translated": "Лин Фен", "category": "character", "number": "sg", "singular": declArg(decl("Лин Фен")),
	})
	if strings.Contains(out, "CREATED") {
		t.Errorf("claimed CREATED although another translation won: %q", out)
	}
	if !strings.Contains(out, "ALREADY EXISTS") || !strings.Contains(out, "Линь Фэн") {
		t.Errorf("output = %q, want ALREADY EXISTS with the winning translation", out)
	}
}

func TestProposeGlossaryEntry_CreatesAndAssignsAlias(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)
	out := call(t, e, "propose_glossary_entry", map[string]any{
		"term_original": "林峰", "term_translated": "Линь Фэн", "category": "character",
		"number": "sg", "singular": declArg(decl("Линь Фэн")),
	})
	if !strings.Contains(out, "CREATED: [G1]") {
		t.Errorf("output = %q", out)
	}
	created, _ := gl.FindByOriginalTermInScope(t.Context(), auto.ID, "林峰", e.Scope())
	if created == nil || !created.AutoGenerated || created.Number() != domain.NumberSg {
		t.Fatalf("created = %+v", created)
	}
	if err := created.ValidateForms(); err != nil {
		t.Errorf("created entry does not satisfy the §3.18 invariant: %v", err)
	}
	if id, ok := e.resolveAlias("G1"); !ok || id != created.ID {
		t.Errorf("alias G1 not bound to created entry")
	}
}

// B-6: update conflicts (claimed by user / concurrently modified) are reported
// to the agent as CONFLICT, based on the store's guarded update.
func TestUpdateGlossaryEntry_ReportsConflict(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	entry := gl.addEntry(auto.ID, "林峰", "Лин Фен", decl("Лин Фен"), nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)
	call(t, e, "search_glossary", map[string]any{"queries": []any{"林峰"}}) // binds alias G1

	// A human claims the entry between the agent's read and its write.
	gl.updateErr = domain.ErrConflict
	out := call(t, e, "update_glossary_entry", map[string]any{"entry_id": "G1", "term_translated": "Линь Фэн", "number": "sg", "singular": declArg(decl("Линь Фэн"))})
	if !strings.HasPrefix(out, "CONFLICT") {
		t.Errorf("output = %q, want CONFLICT…", out)
	}
	if cur, _ := gl.GetEntryByIDInScope(t.Context(), entry.ID, e.Scope()); cur.TermTranslated != "Лин Фен" {
		t.Errorf("entry modified despite conflict")
	}
}

func TestUpdateGlossaryEntry_RefusesUserEntries(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	gl.addEntry(auto.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, false)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)
	call(t, e, "search_glossary", map[string]any{"queries": []any{"林峰"}})
	out := call(t, e, "update_glossary_entry", map[string]any{"entry_id": "G1", "term_translated": "X", "number": "sg", "singular": declArg(decl("X"))})
	if strings.HasPrefix(out, "UPDATED") {
		t.Errorf("user entry was updated: %q", out)
	}
}

// §3.18 (replacing the old B-2 "omitting forms_plural keeps the plurals"
// rule): an update carries the WHOLE declension set the declared number
// requires. number=sg_pl replaces both blocks; number=sg drops the plural and
// says so explicitly — there is no merge and no omit-keeps semantics left.
func TestUpdateGlossaryEntry_ReplacesBothDeclensions(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	entry := gl.addEntry(auto.ID, "火焰狮", "Огненный Лев", decl("Огненный Лев"), decl("Огненные Львы"), true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)
	call(t, e, "search_glossary", map[string]any{"queries": []any{"火焰狮"}})

	out := call(t, e, "update_glossary_entry", map[string]any{
		"entry_id": "G1", "term_translated": "Огненный лев", "number": "sg_pl",
		"singular": declArg(decl("Огненный лев")), "plural": declArg(decl("Огненные львы")),
	})
	if !strings.HasPrefix(out, "UPDATED") {
		t.Fatalf("output = %q", out)
	}
	cur, _ := gl.GetEntryByIDInScope(t.Context(), entry.ID, e.Scope())
	if cur.Number() != domain.NumberSgPl {
		t.Fatalf("number = %q, want sg_pl (%+v)", cur.Number(), cur)
	}
	if cur.Singular[domain.CaseNom] != "Огненный лев" || cur.Plural[domain.CaseNom] != "Огненные львы" {
		t.Errorf("declensions not replaced: %+v / %+v", cur.Singular, cur.Plural)
	}

	// number=sg on the same entry removes the plural: the model states the
	// number, the tool does not guess.
	out = call(t, e, "update_glossary_entry", map[string]any{
		"entry_id": "G1", "term_translated": "Огненный лев", "number": "sg",
		"singular": declArg(decl("Огненный лев")),
	})
	if !strings.HasPrefix(out, "UPDATED") {
		t.Fatalf("output = %q", out)
	}
	cur, _ = gl.GetEntryByIDInScope(t.Context(), entry.ID, e.Scope())
	if cur.Number() != domain.NumberSg || len(cur.Plural) != 0 {
		t.Errorf("number = %q, plural = %+v; want sg with no plural", cur.Number(), cur.Plural)
	}
}

func TestSearchGlossary_SearchesAllAttachedGlossaries(t *testing.T) {
	gl := newFakeGlossaryStore()
	base := gl.addGlossary("Base", "base", uuid.Nil, false)
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	gl.addEntry(base.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, false)
	gl.addEntry(auto.ID, "王强", "Ван Цян", decl("Ван Цян"), nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID, base.ID)
	out := call(t, e, "search_glossary", map[string]any{"queries": []any{"林峰", "王强"}})
	if !strings.Contains(out, "Линь Фэн") || !strings.Contains(out, "Ван Цян") {
		t.Errorf("output = %q", out)
	}
}

func TestGetChapterText_OnlyPreviousChapters(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	chs := newFakeChapterStore(
		&domain.OriginalChapter{ID: uuid.New(), Ordinal: 3, RawText: "three"},
		&domain.OriginalChapter{ID: uuid.New(), Ordinal: 5, RawText: "five"},
	)
	e := NewToolExecutor(gl, chs, []uuid.UUID{auto.ID}, auto.ID, uuid.New(), 5, "ru", nil, uuid.New())
	if out := call(t, e, "get_chapter_text", map[string]any{"ordinal": 3}); !strings.Contains(out, "three") {
		t.Errorf("out = %q", out)
	}
	if out := call(t, e, "get_chapter_text", map[string]any{"ordinal": 5}); strings.Contains(out, "five") {
		t.Errorf("current chapter leaked: %q", out)
	}
}

// ---------------------------------------------------------------------------
// Glossary hygiene (§3.11): one hard reject + confirmation gates.
//
// Numbers carry meaning in Chinese proper nouns (九阳神功, 七星剑, 三千大道),
// so only a term made of Arabic digits alone is refused outright. Everything
// else the lint flags — digits inside the term, level/grade compositions, long
// compositional names, a translation already used by another entry, the
// per-job budget — is a *gate*: the tool answers NEEDS CONFIRMATION and creates
// nothing; the model may insist with confirm=true plus a justifying context.
// ---------------------------------------------------------------------------

func proposeArgs(orig, trans string, extra map[string]any) map[string]any {
	args := map[string]any{
		"term_original": orig, "term_translated": trans,
		"category": "character", "number": "sg", "singular": declArg(decl(trans)),
	}
	for k, v := range extra {
		args[k] = v
	}
	return args
}

// Hard reject: a pure number is never a name, and confirm must not bypass it.
func TestProposeGlossaryEntry_RejectsPureNumber(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)

	for _, orig := range []string{"1261", "2000"} {
		out := call(t, e, "propose_glossary_entry", proposeArgs(orig, "Тысяча Двести Шестьдесят Один", nil))
		if !strings.HasPrefix(strings.ToLower(out), "error") {
			t.Errorf("propose(%q) = %q, want an error", orig, out)
		}
		out = call(t, e, "propose_glossary_entry", proposeArgs(orig, "Тысяча", map[string]any{
			"confirm": true, "context": "это имя собственное",
		}))
		if !strings.HasPrefix(strings.ToLower(out), "error") {
			t.Errorf("propose(%q, confirm) = %q, want an error — a number is never a name", orig, out)
		}
		if got, _ := gl.FindByOriginalTermInScope(t.Context(), auto.ID, orig, e.Scope()); got != nil {
			t.Errorf("pure number %q was created", orig)
		}
	}
}

// Proper nouns that merely CONTAIN a numeral must pass unimpeded.
func TestProposeGlossaryEntry_NumeralNamesCreatedWithoutConfirmation(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)

	names := map[string]string{
		"九阳神功": "Божественное Искусство Девяти Солнц",
		"七星剑":  "Меч Семи Звёзд",
		"三千大道": "Три Тысячи Великих Путей",
		"十二地支": "Двенадцать Земных Ветвей",
	}
	for orig, trans := range names {
		out := call(t, e, "propose_glossary_entry", proposeArgs(orig, trans, map[string]any{
			"category": "technique", "context": "Техника, известная в мире культивации",
		}))
		if !strings.Contains(out, "CREATED") {
			t.Errorf("propose(%q) = %q, want CREATED (a numeral inside a name is not a level)", orig, out)
		}
	}
}

// Enumerations (digits inside the term) are gated, not refused.
func TestProposeGlossaryEntry_EnumerationNeedsConfirmation(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)

	out := call(t, e, "propose_glossary_entry", proposeArgs("19号魔窟", "Демоническая Пещера №19", nil))
	if !strings.Contains(out, "NEEDS CONFIRMATION") {
		t.Fatalf("output = %q, want NEEDS CONFIRMATION", out)
	}
	if !strings.Contains(out, "魔窟") {
		t.Errorf("output should suggest the base noun 魔窟: %q", out)
	}
	if got, _ := gl.FindByOriginalTermInScope(t.Context(), auto.ID, "19号魔窟", e.Scope()); got != nil {
		t.Fatalf("entry created despite the gate")
	}

	out = call(t, e, "propose_glossary_entry", proposeArgs("19号魔窟", "Демоническая Пещера №19", map[string]any{
		"confirm": true, "context": "Конкретная пещера, постоянное место действия в арке",
	}))
	if !strings.Contains(out, "CREATED") {
		t.Fatalf("confirm=true did not create: %q", out)
	}
	if got, _ := gl.FindByOriginalTermInScope(t.Context(), auto.ID, "19号魔窟", e.Scope()); got == nil {
		t.Errorf("entry missing after confirmation")
	}
}

// A confirmation without a justification is refused — the context is the audit trail.
func TestProposeGlossaryEntry_ConfirmRequiresContext(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)

	out := call(t, e, "propose_glossary_entry", proposeArgs("19号魔窟", "Пещера №19", map[string]any{"confirm": true}))
	if !strings.HasPrefix(strings.ToLower(out), "error") || !strings.Contains(out, "context") {
		t.Errorf("output = %q, want an error demanding a context", out)
	}
	if got, _ := gl.FindByOriginalTermInScope(t.Context(), auto.ID, "19号魔窟", e.Scope()); got != nil {
		t.Errorf("entry created without a justification")
	}
}

// Level/grade compositions are gated and the message names the base realm —
// with its alias when the base is already registered.
func TestProposeGlossaryEntry_LevelCompositionNeedsConfirmation(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	base := gl.addEntry(auto.ID, "淬体", "Закалка Тела", decl("Закалка Тела"), nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)

	out := call(t, e, "propose_glossary_entry", proposeArgs("淬体三重", "Третья Ступень Закалки Тела", map[string]any{"category": "rank"}))
	if !strings.Contains(out, "NEEDS CONFIRMATION") {
		t.Fatalf("output = %q, want NEEDS CONFIRMATION", out)
	}
	if !strings.Contains(out, "淬体") || !strings.Contains(out, "Закалка Тела") {
		t.Errorf("output should name the registered base entry: %q", out)
	}
	if !strings.Contains(out, e.aliasFor(base.ID.String())) {
		t.Errorf("output should name the base alias: %q", out)
	}
	if got, _ := gl.FindByOriginalTermInScope(t.Context(), auto.ID, "淬体三重", e.Scope()); got != nil {
		t.Errorf("level composition created despite the gate")
	}

	// 五品资质 — the graded form with the counter in front.
	out = call(t, e, "propose_glossary_entry", proposeArgs("五品资质", "Пятый Ранг Таланта", map[string]any{"category": "rank"}))
	if !strings.Contains(out, "NEEDS CONFIRMATION") || !strings.Contains(out, "资质") {
		t.Errorf("output = %q, want NEEDS CONFIRMATION naming 资质", out)
	}
}

// Long compositional names are gated and the message lists the parts already
// registered, so the model can see the entry is a composition.
func TestProposeGlossaryEntry_LongCompositionNeedsConfirmation(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	gl.addEntry(auto.ID, "内力", "Внутренняя Сила", decl("Внутренняя Сила"), nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)

	out := call(t, e, "propose_glossary_entry", proposeArgs("天府内力凝练法", "Метод Уплотнения Внутренней Силы Небесного Дворца", map[string]any{"category": "technique"}))
	if !strings.Contains(out, "NEEDS CONFIRMATION") {
		t.Fatalf("output = %q, want NEEDS CONFIRMATION", out)
	}
	if !strings.Contains(out, "内力") {
		t.Errorf("output should list the already registered part 内力: %q", out)
	}

	out = call(t, e, "propose_glossary_entry", proposeArgs("天府内力凝练法", "Метод Уплотнения Внутренней Силы Небесного Дворца", map[string]any{
		"category": "technique", "confirm": true, "context": "Название техники, встречается во многих главах",
	}))
	if !strings.Contains(out, "CREATED") {
		t.Errorf("confirm=true did not create: %q", out)
	}
}

// Two entries with the same translation are the classic «небесный владыка» ×4
// case: the gate names the entry that already owns the translation.
func TestProposeGlossaryEntry_DuplicateTranslationNeedsConfirmation(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	gl.addEntry(auto.ID, "天帝", "Небесный Владыка", decl("Небесный Владыка"), nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)

	out := call(t, e, "propose_glossary_entry", proposeArgs("天尊", "небесный владыка", nil))
	if !strings.Contains(out, "NEEDS CONFIRMATION") {
		t.Fatalf("output = %q, want NEEDS CONFIRMATION", out)
	}
	if !strings.Contains(out, "天帝") {
		t.Errorf("output should name the entry that owns the translation: %q", out)
	}
	if got, _ := gl.FindByOriginalTermInScope(t.Context(), auto.ID, "天尊", e.Scope()); got != nil {
		t.Errorf("duplicate translation created despite the gate")
	}

	out = call(t, e, "propose_glossary_entry", proposeArgs("天尊", "Небесный Почитаемый", nil))
	if !strings.Contains(out, "CREATED") {
		t.Errorf("a distinguishable translation should be created: %q", out)
	}
}

// The context standard is a plain validation error: fixing it is mechanical,
// so there is nothing to confirm.
func TestProposeGlossaryEntry_ContextMustBeInTargetLanguage(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)

	bad := []string{"Главный герой 林峰", "Main character of the novel"}
	for _, c := range bad {
		out := call(t, e, "propose_glossary_entry", proposeArgs("林峰", "Линь Фэн", map[string]any{"context": c}))
		if !strings.HasPrefix(strings.ToLower(out), "error") {
			t.Errorf("context %q accepted: %q", c, out)
		}
		if got, _ := gl.FindByOriginalTermInScope(t.Context(), auto.ID, "林峰", e.Scope()); got != nil {
			t.Fatalf("entry created with a bad context %q", c)
		}
	}
	// confirm does not help — it is not a gate.
	out := call(t, e, "propose_glossary_entry", proposeArgs("林峰", "Линь Фэн", map[string]any{
		"context": "Main character", "confirm": true,
	}))
	if !strings.HasPrefix(strings.ToLower(out), "error") {
		t.Errorf("confirm bypassed the context validation: %q", out)
	}
	// A proper Russian context is accepted.
	out = call(t, e, "propose_glossary_entry", proposeArgs("林峰", "Линь Фэн", map[string]any{
		"context": "Главный герой, ученик Небесного Ордена",
	}))
	if !strings.Contains(out, "CREATED") {
		t.Errorf("valid context rejected: %q", out)
	}
}

// Budget: an advisory after 12 creations, a gate after 25.
func TestProposeGlossaryEntry_PerJobBudget(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)

	var last string
	for i := 0; i < softEntryBudget; i++ {
		last = call(t, e, "propose_glossary_entry", proposeArgs("人物"+string(rune('А'+i)), "Персонаж "+string(rune('А'+i)), nil))
		if !strings.Contains(last, "CREATED") {
			t.Fatalf("entry %d not created: %q", i, last)
		}
		if strings.Contains(last, "many new entries") {
			t.Fatalf("advisory at entry %d, too early: %q", i, last)
		}
	}
	last = call(t, e, "propose_glossary_entry", proposeArgs("人物Z", "Персонаж Z", nil))
	if !strings.Contains(last, "CREATED") || !strings.Contains(last, "many new entries") {
		t.Errorf("entry %d = %q, want CREATED + advisory", softEntryBudget+1, last)
	}
	for i := softEntryBudget + 1; i < hardEntryBudget; i++ {
		last = call(t, e, "propose_glossary_entry", proposeArgs("角色"+string(rune('А'+i)), fmt.Sprintf("Герой %s", string(rune('А'+i))), nil))
	}
	out := call(t, e, "propose_glossary_entry", proposeArgs("最后人物", "Последний Персонаж", nil))
	if !strings.Contains(out, "NEEDS CONFIRMATION") {
		t.Fatalf("entry past the hard budget = %q, want NEEDS CONFIRMATION", out)
	}
	out = call(t, e, "propose_glossary_entry", proposeArgs("最后人物", "Последний Персонаж", map[string]any{
		"confirm": true, "context": "Важный персонаж, появляется в этой главе впервые",
	}))
	if !strings.Contains(out, "CREATED") {
		t.Errorf("confirmed entry past the budget not created: %q", out)
	}
}

// The `context` standard applies to updates too — otherwise the model can
// launder a Chinese or English note in through the back door.
func TestUpdateGlossaryEntry_ContextMustBeInTargetLanguage(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	entry := gl.addEntry(auto.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)
	call(t, e, "search_glossary", map[string]any{"queries": []any{"林峰"}}) // binds alias G1

	out := call(t, e, "update_glossary_entry", map[string]any{
		"entry_id": "G1", "term_translated": "Линь Фэн", "number": "sg", "singular": declArg(decl("Линь Фэн")),
		"context": "Main character 林峰",
	})
	if !strings.HasPrefix(strings.ToLower(out), "error") {
		t.Errorf("output = %q, want an error about the context", out)
	}
	cur, _ := gl.GetEntryByIDInScope(t.Context(), entry.ID, e.Scope())
	if cur.Context != nil {
		t.Errorf("context stored despite the error: %q", *cur.Context)
	}

	out = call(t, e, "update_glossary_entry", map[string]any{
		"entry_id": "G1", "term_translated": "Линь Фэн", "number": "sg", "singular": declArg(decl("Линь Фэн")),
		"context": "Главный герой, ученик Небесного Ордена",
	})
	if !strings.HasPrefix(out, "UPDATED") {
		t.Fatalf("output = %q, want UPDATED", out)
	}
	if cur, _ = gl.GetEntryByIDInScope(t.Context(), entry.ID, e.Scope()); cur.Context == nil {
		t.Errorf("valid context not stored")
	}
}

// ---------------------------------------------------------------------------
// B-38 / B-41 / B-39: publish-time output hygiene
// ---------------------------------------------------------------------------

func newPublishExecutor(t *testing.T) (*ToolExecutor, *fakeGlossaryStore) {
	t.Helper()
	gl := newFakeGlossaryStore()
	g := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	gl.addEntry(g.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
	gl.addEntry(g.ID, "凶兽", "свирепый зверь", decl("свирепый зверь"), decl("свирепые звери"), true)
	e := newExecutorWithGlossaries(t, gl, g.ID, g.ID)
	// bind aliases G1 (林峰), G2 (凶兽) via a search
	call(t, e, "search_glossary", map[string]any{"queries": []any{"林峰", "凶兽"}})
	return e, gl
}

func TestPublishChapter_RejectsTagResidue(t *testing.T) {
	cases := map[string]string{
		"bracket close":      "<G1:0>Линь Фэн</G1> увидел <G2:p1]свирепых зверей.",
		"unterminated open":  "<G1:0>Линь Фэн</G1> увидел <G2:p1 зверей.",
		"space in tag":       "< G1:0>Линь Фэн</G1> пришёл.",
		"stray gt inner":     "<G1:0>Линь Фэн></G1> пришёл.",
		"stray gt after tag": "<G1:0>Линь Фэн</G1>> пришёл.",
		"unknown alias":      "<G9:0>Чу Юэ</G9> пришла.",
		"closing only":       "Линь Фэн</G1> пришёл.",
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			e, _ := newPublishExecutor(t)
			out := call(t, e, "publish_chapter", map[string]any{"title": "Глава 1", "text": text})
			if e.PublishResult != nil {
				t.Fatalf("published despite residue; out=%q", out)
			}
			if !strings.HasPrefix(out, "error") {
				t.Errorf("out = %q, want an error", out)
			}
		})
	}
}

func TestPublishChapter_TitleTagsAreParsed(t *testing.T) {
	e, _ := newPublishExecutor(t)
	out := call(t, e, "publish_chapter", map[string]any{"title": "Глава 10. <G1:0>Линь Фэн</G1> и долг", "text": "<G1:0>Линь Фэн</G1> пришёл."})
	if e.PublishResult == nil {
		t.Fatalf("not published: %q", out)
	}
	if e.PublishResult.Title == nil || *e.PublishResult.Title != "Глава 10. Линь Фэн и долг" {
		t.Errorf("title = %v", e.PublishResult.Title)
	}
	e2, _ := newPublishExecutor(t)
	out = call(t, e2, "publish_chapter", map[string]any{"title": "Глава 10. <G1:0>Линь Фэн></G1>", "text": "Текст."})
	if e2.PublishResult != nil || !strings.HasPrefix(out, "error") {
		t.Errorf("title residue accepted: %q", out)
	}
}

func TestPublishChapter_RejectsLatinWordsInCyrillicTarget(t *testing.T) {
	e, _ := newPublishExecutor(t)
	out := call(t, e, "publish_chapter", map[string]any{"title": "x", "text": "Он начал читать метод cultivation и поклялся стать сильнее."})
	if e.PublishResult != nil {
		t.Fatalf("published with English residue: %q", out)
	}
	if !strings.HasPrefix(out, "error") || !strings.Contains(out, "cultivation") {
		t.Errorf("out = %q, want error naming the word", out)
	}
	// Non-Cyrillic target: no check.
	e2, _ := newPublishExecutor(t)
	e2.targetLang = "en"
	call(t, e2, "publish_chapter", map[string]any{"title": "x", "text": "He started cultivation."})
	if e2.PublishResult == nil {
		t.Error("English target must accept Latin words")
	}
	// Roman numerals / single letters / units are not words.
	e3, _ := newPublishExecutor(t)
	call(t, e3, "publish_chapter", map[string]any{"title": "x", "text": "Глава II. Он весил 70 kg? Нет — 70 кг."})
	if e3.PublishResult == nil {
		t.Error("short Latin tokens (II, kg) must not block publishing")
	}
}

// ---------------------------------------------------------------------------
// B-47: paragraph-coverage check — a summary must not be publishable.
//
// Shapes come from the real fcia ch.16: the CN source has ~100 paragraphs and
// 1968 CJK chars, the human RU translation 8347 runes. Luna published ~28% of
// that — a handful of paragraphs of retelling. The primary signal is paragraph
// coverage (evidence the model can act on), the length floor is only a backstop
// against paragraph-shaped stubs.
// ---------------------------------------------------------------------------

// ruParagraphs builds n Cyrillic paragraphs of runesEach runes, "\n\n"-separated.
func ruParagraphs(n, runesEach int) string {
	paras := make([]string, n)
	for i := range paras {
		paras[i] = ruText(runesEach)
	}
	return strings.Join(paras, "\n\n")
}

// cjkParagraphs builds n Han paragraphs of charsEach characters.
func cjkParagraphs(n, charsEach int) string {
	paras := make([]string, n)
	for i := range paras {
		paras[i] = strings.Repeat("修", charsEach)
	}
	return strings.Join(paras, "\n\n")
}

// ruText builds a Cyrillic text of exactly n runes (no tags, no Latin).
func ruText(n int) string {
	const word = "слово "
	var sb strings.Builder
	for len([]rune(sb.String())) < n {
		sb.WriteString(word)
	}
	return string([]rune(sb.String())[:n])
}

func callMode(t *testing.T, e *ToolExecutor, mode Mode, name string, args map[string]any) string {
	t.Helper()
	tool, ok := e.Tools(mode).Get(name)
	if !ok {
		t.Fatalf("tool %s not found in mode %v", name, mode)
	}
	b, _ := json.Marshal(args)
	out, err := tool.Execute(t.Context(), string(b))
	if err != nil && !errors.Is(err, agent.ErrTerminal) {
		t.Fatalf("%s: unexpected infra error: %v", name, err)
	}
	return out
}

// fcia ch.16 shape: 84 paragraphs in, 23 out — the error must name both counts.
func TestPublishChapter_RejectsSummary(t *testing.T) {
	e, _ := newPublishExecutor(t)
	e.SetSourceChapter("zh", "", cjkParagraphs(84, 23))

	out := call(t, e, "publish_chapter", map[string]any{"title": "Глава 16", "text": ruParagraphs(23, 100)})
	if e.PublishResult != nil {
		t.Fatalf("summary published: %q", out)
	}
	if !strings.HasPrefix(out, "error") {
		t.Fatalf("out = %q, want an error", out)
	}
	for _, want := range []string{"84 paragraphs", "published 23", "1:1"} {
		if !strings.Contains(out, want) {
			t.Errorf("out = %q, want it to mention %q", out, want)
		}
	}
}

// A 1:1 translation of every paragraph publishes.
func TestPublishChapter_AcceptsFullCoverage(t *testing.T) {
	e, _ := newPublishExecutor(t)
	e.SetSourceChapter("zh", "", cjkParagraphs(84, 23))

	out := call(t, e, "publish_chapter", map[string]any{"title": "Глава 16", "text": ruParagraphs(84, 99)})
	if e.PublishResult == nil {
		t.Fatalf("full 1:1 translation rejected: %q", out)
	}
}

// Every paragraph present but the prose somewhat tighter than the human норма
// (here ~2.2 runes per Han char, below the 2.5–3.5 band, above the 1.0 floor):
// that is style, not a summary, and must publish.
func TestPublishChapter_AcceptsSomewhatShorterWithFullCoverage(t *testing.T) {
	e, _ := newPublishExecutor(t)
	e.SetSourceChapter("zh", "", cjkParagraphs(84, 23))

	out := call(t, e, "publish_chapter", map[string]any{"title": "Глава 16", "text": ruParagraphs(84, 50)})
	if e.PublishResult == nil {
		t.Fatalf("tighter but complete translation rejected: %q", out)
	}
}

// The length floor is the backstop: paragraph counts match, but every paragraph
// is a stub. Checked for zh and ko (their floors differ).
func TestPublishChapter_LengthFloorCatchesStubParagraphs(t *testing.T) {
	for _, tc := range []struct{ lang, src string }{
		{"zh", cjkParagraphs(84, 23)},
		{"ko", strings.Join(func() []string {
			paras := make([]string, 84)
			for i := range paras {
				paras[i] = strings.Repeat("무", 23)
			}
			return paras
		}(), "\n\n")},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			e, _ := newPublishExecutor(t)
			e.SetSourceChapter(tc.lang, "", tc.src)

			out := call(t, e, "publish_chapter", map[string]any{"title": "Глава 16", "text": ruParagraphs(84, 5)})
			if e.PublishResult != nil {
				t.Fatalf("stub paragraphs published: %q", out)
			}
			if !strings.Contains(out, "per source character") {
				t.Errorf("out = %q, want the length floor to report the ratio", out)
			}
		})
	}
}

// A Latin-script source has no runes-per-CJK-char figure, so the floor does not
// apply — but paragraph coverage, which is language-neutral, still does.
func TestPublishChapter_NonCJKSource_FloorOffCoverageOn(t *testing.T) {
	src := strings.Join([]string{"one two three", "four five six", "seven eight nine", "ten eleven twelve"}, "\n\n")

	// Short text, but every paragraph is there: publishes.
	e, _ := newPublishExecutor(t)
	e.SetSourceChapter("en", "", src)
	if out := call(t, e, "publish_chapter", map[string]any{"title": "Глава 1", "text": ruParagraphs(4, 8)}); e.PublishResult == nil {
		t.Fatalf("non-CJK source must not hit the length floor: %q", out)
	}

	// Paragraphs dropped: still caught.
	e2, _ := newPublishExecutor(t)
	e2.SetSourceChapter("en", "", src)
	out := callMode(t, e2, ModeTranslate, "publish_chapter", map[string]any{"title": "Глава 1", "text": ruText(40)})
	if e2.PublishResult != nil {
		t.Fatalf("dropped paragraphs published: %q", out)
	}
	if !strings.Contains(out, "4 paragraphs") {
		t.Errorf("out = %q, want the paragraph evidence", out)
	}
}

// refactor_chapter republishes through the same tool — it must be checked too.
func TestPublishChapter_GateAppliesToRefactorMode(t *testing.T) {
	e, _ := newPublishExecutor(t)
	e.SetSourceChapter("zh", "", cjkParagraphs(84, 23))

	out := callMode(t, e, ModeRefactor, "publish_chapter", map[string]any{"title": "Глава 16", "text": ruParagraphs(23, 100)})
	if e.PublishResult != nil {
		t.Fatalf("refactor published a summary: %q", out)
	}
	if !strings.Contains(out, "84 paragraphs") {
		t.Errorf("out = %q, want the check to fire in ModeRefactor too", out)
	}
}

// B-69: the original of this chapter carries a title, so the translation has to
// carry one too — an empty `title` is a model slip, not a chapter without a
// name. The message names the original title so the model does not have to look
// for it.
func TestPublishChapter_MissingTitleRejectedWhenOriginalHasOne(t *testing.T) {
	for name, title := range map[string]any{
		"empty":      "",
		"whitespace": "   ",
		"absent":     nil,
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := newPublishExecutor(t)
			e.SetSourceChapter("zh", "第2章 陈家镇", "林峰来了。")

			args := map[string]any{"text": "Линь Фэн пришёл."}
			if title != nil {
				args["title"] = title
			}
			out := call(t, e, "publish_chapter", args)
			if e.PublishResult != nil {
				t.Fatalf("titleless publish of a titled original accepted: %q", out)
			}
			if !strings.HasPrefix(out, "error") {
				t.Fatalf("out = %q, want an error", out)
			}
			if !strings.Contains(out, "第2章 陈家镇") {
				t.Errorf("out = %q, want the original title quoted in the message", out)
			}
		})
	}
}

// The other branch of the same rule (the user's requirement): many chapters have
// no name at all, and for those an empty published title is correct — it must
// still publish, with a NULL translated title.
func TestPublishChapter_EmptyTitleAllowedWhenOriginalHasNone(t *testing.T) {
	e, _ := newPublishExecutor(t)
	e.SetSourceChapter("zh", "", "林峰来了。")

	out := call(t, e, "publish_chapter", map[string]any{"title": "", "text": "Линь Фэн пришёл."})
	if e.PublishResult == nil {
		t.Fatalf("untitled original published titleless was rejected: %q", out)
	}
	if e.PublishResult.Title != nil {
		t.Errorf("title = %q, want nil", *e.PublishResult.Title)
	}
}

// refactor_chapter republishes through the same tool and can therefore DROP the
// title of an already published chapter — the gate has to fire there too.
func TestPublishChapter_TitleGateAppliesToRefactorMode(t *testing.T) {
	e, _ := newPublishExecutor(t)
	e.SetSourceChapter("zh", "第2章 陈家镇", "林峰来了。")

	out := callMode(t, e, ModeRefactor, "publish_chapter", map[string]any{"title": "", "text": "Линь Фэн пришёл."})
	if e.PublishResult != nil {
		t.Fatalf("refactor dropped the title of a titled original: %q", out)
	}
	if !strings.Contains(out, "第2章 陈家镇") {
		t.Errorf("out = %q, want the title gate to fire in ModeRefactor too", out)
	}
}

// B-69 on the hybrid path: the title of a hybrid chapter comes from `finalize`
// (the MT stage translates raw text only), so that is where the same rule lives.
func TestFinalize_MissingTitleRejectedWhenOriginalHasOne(t *testing.T) {
	e, _ := newPublishExecutor(t)
	e.SetSourceChapter("zh", "第2章 陈家镇", "林峰来了。")

	tool, ok := e.Tools(ModeHybridPrep).Get("finalize")
	if !ok {
		t.Fatal("finalize not found in ModeHybridPrep")
	}
	out, err := tool.Execute(t.Context(), `{"title":""}`)
	if errors.Is(err, agent.ErrTerminal) {
		t.Fatalf("finalize terminated the run without a title: %q", out)
	}
	if err != nil {
		t.Fatalf("finalize: unexpected infra error: %v", err)
	}
	if e.Finalized || e.FinalizeTitle != nil {
		t.Fatalf("finalize accepted an empty title: finalized=%v title=%v", e.Finalized, e.FinalizeTitle)
	}
	if !strings.HasPrefix(out, "error") || !strings.Contains(out, "第2章 陈家镇") {
		t.Errorf("out = %q, want an error quoting the original title", out)
	}
}

// And its allowed branch: an original without a title finalizes with an empty
// one, terminating the prep run exactly as it does today.
func TestFinalize_EmptyTitleAllowedWhenOriginalHasNone(t *testing.T) {
	e, _ := newPublishExecutor(t)
	e.SetSourceChapter("zh", "", "林峰来了。")

	tool, ok := e.Tools(ModeHybridPrep).Get("finalize")
	if !ok {
		t.Fatal("finalize not found in ModeHybridPrep")
	}
	out, err := tool.Execute(t.Context(), `{"title":""}`)
	if !errors.Is(err, agent.ErrTerminal) {
		t.Fatalf("finalize did not terminate the prep run: out=%q err=%v", out, err)
	}
	if !e.Finalized {
		t.Error("Finalized = false, want true — finalize was called")
	}
	if e.FinalizeTitle != nil {
		t.Errorf("FinalizeTitle = %q, want nil", *e.FinalizeTitle)
	}
}

// Without an original the check cannot run — that is a wiring bug, not a model
// error, so it must surface as a Go error and fail the job loudly.
func TestPublishChapter_RequiresSourceChapter(t *testing.T) {
	gl := newFakeGlossaryStore()
	g := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	e := NewToolExecutor(gl, newFakeChapterStore(), []uuid.UUID{g.ID}, g.ID, uuid.New(), 5, "ru", nil, uuid.New())

	tool, ok := e.Tools(ModeTranslate).Get("publish_chapter")
	if !ok {
		t.Fatal("publish_chapter not found")
	}
	b, _ := json.Marshal(map[string]any{"title": "x", "text": ruText(100)})
	out, err := tool.Execute(t.Context(), string(b))
	if err == nil || errors.Is(err, agent.ErrTerminal) {
		t.Errorf("publish_chapter without a source chapter: out=%q err=%v, want an infra error", out, err)
	}
	if e.PublishResult != nil {
		t.Error("published without an original to check against")
	}
}

// ---------------------------------------------------------------------------
// §3.18: enforced declensions on propose_glossary_entry / update_glossary_entry
// ---------------------------------------------------------------------------

// All three numbers round-trip: the entry is stored with exactly the
// declensions the call declared.
func TestProposeGlossaryEntry_AllThreeNumbers(t *testing.T) {
	cases := []struct {
		name     string
		original string
		term     string
		args     map[string]any
		wantNum  domain.Number
	}{
		{
			name: "singular only", original: "林峰", term: "Линь Фэн", wantNum: domain.NumberSg,
			args: map[string]any{"number": "sg", "singular": declArg(decl("Линь Фэн"))},
		},
		{
			name: "singular and plural", original: "火焰狮", term: "Огненный Лев", wantNum: domain.NumberSgPl,
			args: map[string]any{"number": "sg_pl", "singular": declArg(decl("Огненный Лев")), "plural": declArg(decl("Огненные Львы"))},
		},
		{
			name: "plural only", original: "天门", term: "Небесные Врата", wantNum: domain.NumberPl,
			args: map[string]any{"number": "pl", "plural": declArg(decl("Небесные Врата"))},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gl := newFakeGlossaryStore()
			auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
			e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)
			args := map[string]any{"term_original": c.original, "term_translated": c.term, "category": "creature"}
			for k, v := range c.args {
				args[k] = v
			}
			if out := call(t, e, "propose_glossary_entry", args); !strings.Contains(out, "CREATED") {
				t.Fatalf("output = %q", out)
			}
			created, _ := gl.FindByOriginalTermInScope(t.Context(), auto.ID, c.original, e.Scope())
			if created == nil {
				t.Fatal("entry not created")
			}
			if created.Number() != c.wantNum {
				t.Errorf("number = %q, want %q (sg=%v pl=%v)", created.Number(), c.wantNum, created.Singular, created.Plural)
			}
			if err := created.ValidateForms(); err != nil {
				t.Errorf("stored entry violates the invariant: %v", err)
			}
		})
	}
}

// Every violation is refused with an error naming the field, and creates
// nothing — the old parseForms silently dropped bad items and shifted indices.
func TestProposeGlossaryEntry_FormsViolations(t *testing.T) {
	full := declArg(decl("Линь Фэн"))
	missingAcc := declArg(decl("Линь Фэн"))
	delete(missingAcc, "acc")
	unknownKey := declArg(decl("Линь Фэн"))
	unknownKey["voc"] = "Линь Фэне"
	emptyCase := declArg(decl("Линь Фэн"))
	emptyCase["ins"] = "  "
	cjkCase := declArg(decl("Линь Фэн"))
	cjkCase["dat"] = "林峰"

	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"no number", map[string]any{"singular": full}, "number is required"},
		{"unknown number", map[string]any{"number": "dual", "singular": full}, "number is required"},
		{"sg with plural", map[string]any{"number": "sg", "singular": full, "plural": declArg(decl("Линь Фэны"))}, "number=sg but plural was given"},
		{"pl with singular", map[string]any{"number": "pl", "singular": full, "plural": declArg(decl("Линь Фэны"))}, "number=pl but singular was given"},
		{"sg_pl without plural", map[string]any{"number": "sg_pl", "singular": full}, "number=sg_pl requires plural"},
		{"sg without singular", map[string]any{"number": "sg"}, "number=sg requires singular"},
		{"array instead of object", map[string]any{"number": "sg", "singular": []any{"Линь Фэн", "Линь Фэна"}}, "singular must be an object"},
		{"missing case", map[string]any{"number": "sg", "singular": missingAcc}, "singular.acc is missing"},
		{"unknown key", map[string]any{"number": "sg", "singular": unknownKey}, `unknown key "voc"`},
		{"empty case", map[string]any{"number": "sg", "singular": emptyCase}, "ins is empty"},
		{"cjk case", map[string]any{"number": "sg", "singular": cjkCase}, "dat"},
		{"non-string case", map[string]any{"number": "sg", "singular": map[string]any{
			"nom": "Линь Фэн", "gen": 42, "dat": "д", "acc": "в", "ins": "т", "pre": "п",
		}}, "singular.gen must be a string"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gl := newFakeGlossaryStore()
			auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
			e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)
			args := map[string]any{"term_original": "林峰", "term_translated": "Линь Фэн", "category": "character"}
			for k, v := range c.args {
				args[k] = v
			}
			out := call(t, e, "propose_glossary_entry", args)
			if !strings.HasPrefix(out, "error:") || !strings.Contains(out, c.want) {
				t.Fatalf("output = %q, want an error naming %q", out, c.want)
			}
			if created, _ := gl.FindByOriginalTermInScope(t.Context(), auto.ID, "林峰", e.Scope()); created != nil {
				t.Errorf("entry created despite the error: %+v", created)
			}
		})
	}
}

// term_translated must be the nominative of the leading number; the error
// names both strings so the model can see which one to change.
func TestProposeGlossaryEntry_NominativeMustMatchTranslation(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)
	out := call(t, e, "propose_glossary_entry", map[string]any{
		"term_original": "林峰", "term_translated": "Линь Фэна", "category": "character",
		"number": "sg", "singular": declArg(decl("Линь Фэн")),
	})
	if !strings.Contains(out, `term_translated "Линь Фэна" must equal singular.nom "Линь Фэн"`) {
		t.Fatalf("output = %q", out)
	}
	if created, _ := gl.FindByOriginalTermInScope(t.Context(), auto.ID, "林峰", e.Scope()); created != nil {
		t.Errorf("entry created despite the mismatch: %+v", created)
	}
	// For a plural-only entry the plural nominative is the one compared.
	out = call(t, e, "propose_glossary_entry", map[string]any{
		"term_original": "天门", "term_translated": "Небесных Врат", "category": "place",
		"number": "pl", "plural": declArg(decl("Небесные Врата")),
	})
	if !strings.Contains(out, "must equal plural.nom") {
		t.Errorf("output = %q, want the plural.nom message", out)
	}
}

// update_glossary_entry runs the same rules.
func TestUpdateGlossaryEntry_FormsViolations(t *testing.T) {
	gl := newFakeGlossaryStore()
	auto := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	entry := gl.addEntry(auto.ID, "林峰", "Линь Фэн", decl("Линь Фэн"), nil, true)
	e := newExecutorWithGlossaries(t, gl, auto.ID, auto.ID)
	call(t, e, "search_glossary", map[string]any{"queries": []any{"林峰"}})

	out := call(t, e, "update_glossary_entry", map[string]any{"entry_id": "G1", "term_translated": "Линь Фэн"})
	if !strings.Contains(out, "number is required") {
		t.Errorf("update without number = %q", out)
	}
	out = call(t, e, "update_glossary_entry", map[string]any{
		"entry_id": "G1", "term_translated": "Линь Фэн", "number": "sg",
		"singular": []any{"Линь Фэн"},
	})
	if !strings.Contains(out, "singular must be an object") {
		t.Errorf("update with an array = %q", out)
	}
	cur, _ := gl.GetEntryByIDInScope(t.Context(), entry.ID, e.Scope())
	if cur.Singular[domain.CaseNom] != "Линь Фэн" || len(cur.Singular) != domain.CaseCount {
		t.Errorf("entry changed despite the error: %+v", cur.Singular)
	}
}

// search_glossary renders index + case label per form, and marks the number of
// the entry: sg{0И:…} / pl{p0И:…}. A plural-only entry shows only p-indices.
func TestFormatEntries_LabelledForms(t *testing.T) {
	gl := newFakeGlossaryStore()
	g := gl.addGlossary("Auto", "auto", uuid.Nil, true)
	gl.addEntry(g.ID, "火焰狮", "Огненный Лев", decl("Огненный Лев"), decl("Огненные Львы"), true)
	gl.addEntry(g.ID, "天门", "Небесные Врата", nil, decl("Небесные Врата"), true)
	e := newExecutorWithGlossaries(t, gl, g.ID, g.ID)

	out := call(t, e, "search_glossary", map[string]any{"queries": []any{"火焰狮", "天门"}})
	for _, want := range []string{
		"sg{0И:Огненный Лев, 1Р:Огненный Лев-Р",
		"5П:Огненный Лев-П}",
		"pl{p0И:Огненные Львы, p1Р:Огненные Львы-Р",
		"pl{p0И:Небесные Врата",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("search_glossary output missing %q:\n%s", want, out)
		}
	}
	// The plural-only entry must not advertise singular indices.
	line := ""
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "天门") {
			line = l
		}
	}
	if line == "" || strings.Contains(line, "sg{") {
		t.Errorf("plural-only entry line = %q, want no sg{…} block", line)
	}
}

// The tool schemas are built from the domain case table, so they must stay
// valid JSON and must advertise exactly the six case keys plus the number enum
// — this is the contract the model sees.
func TestGlossaryToolSchemas(t *testing.T) {
	e := NewToolExecutor(newFakeGlossaryStore(), newFakeChapterStore(), nil, uuid.New(), uuid.New(), 1, "ru", nil, uuid.New())
	for _, name := range []string{"propose_glossary_entry", "update_glossary_entry"} {
		tool, ok := e.Tools(ModeTranslate).Get(name)
		if !ok {
			t.Fatalf("tool %s not found", name)
		}
		var schema struct {
			Properties map[string]struct {
				Type                 string          `json:"type"`
				Enum                 []string        `json:"enum"`
				Required             []string        `json:"required"`
				Properties           map[string]any  `json:"properties"`
				AdditionalProperties *bool           `json:"additionalProperties"`
				Items                json.RawMessage `json:"items"`
			} `json:"properties"`
			Required []string `json:"required"`
		}
		if err := json.Unmarshal(tool.Definition().Function.Parameters, &schema); err != nil {
			t.Fatalf("%s schema is not valid JSON: %v", name, err)
		}
		number, ok := schema.Properties["number"]
		if !ok {
			t.Fatalf("%s schema has no `number`", name)
		}
		if strings.Join(number.Enum, ",") != "sg,sg_pl,pl" {
			t.Errorf("%s number enum = %v", name, number.Enum)
		}
		if !slicesContains(schema.Required, "number") {
			t.Errorf("%s does not require `number`: %v", name, schema.Required)
		}
		for _, block := range []string{"singular", "plural"} {
			b, ok := schema.Properties[block]
			if !ok {
				t.Fatalf("%s schema has no %s block", name, block)
			}
			if b.Type != "object" {
				t.Errorf("%s.%s type = %q, want object", name, block, b.Type)
			}
			if len(b.Properties) != domain.CaseCount || len(b.Required) != domain.CaseCount {
				t.Errorf("%s.%s has %d properties / %d required, want %d of each", name, block, len(b.Properties), len(b.Required), domain.CaseCount)
			}
			for _, c := range domain.CaseNames {
				if _, ok := b.Properties[c]; !ok {
					t.Errorf("%s.%s is missing the case key %q", name, block, c)
				}
			}
			if b.AdditionalProperties == nil || *b.AdditionalProperties {
				t.Errorf("%s.%s allows extra keys", name, block)
			}
		}
		// The free-array arguments are gone.
		for _, gone := range []string{"forms", "forms_plural"} {
			if _, ok := schema.Properties[gone]; ok {
				t.Errorf("%s still exposes the old %q argument", name, gone)
			}
		}
	}
}

func slicesContains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// B-63: publish_chapter used to delete leftover CJK from the text it stored.
// The model must be told instead — a deleted character is a hole in the
// sentence nobody ever sees.
func TestPublishChapter_CJKResidueIsReturnedAsError(t *testing.T) {
	e, _ := newPublishExecutor(t)
	e.SetSourceChapter("zh", "", "林峰来了。")

	out := call(t, e, "publish_chapter", map[string]any{
		"title": "Глава 1",
		"text":  "<G1:0>Линь Фэн</G1> вошёл в 洞府 клана.",
	})
	if e.PublishResult != nil {
		t.Fatalf("text with CJK residue published: %q", out)
	}
	if !strings.HasPrefix(out, "error") || !strings.Contains(out, "洞府") {
		t.Errorf("out = %q, want an error naming the untranslated characters", out)
	}

	// The title is checked too.
	e2, _ := newPublishExecutor(t)
	e2.SetSourceChapter("zh", "", "林峰来了。")
	out = call(t, e2, "publish_chapter", map[string]any{"title": "Глава 1. 开始", "text": "Линь Фэн пришёл."})
	if e2.PublishResult != nil {
		t.Fatalf("title with CJK residue published: %q", out)
	}
	if !strings.Contains(out, "开始") {
		t.Errorf("out = %q, want the title residue reported", out)
	}
}

// B-63 in the glossary tools: a term_translated that still carries source
// characters is rejected, not stripped down to its remainder.
func TestProposeGlossaryEntry_CJKResidueIsReturnedAsError(t *testing.T) {
	e, gl := newPublishExecutor(t)

	out := call(t, e, "propose_glossary_entry", map[string]any{
		"term_original":   "洞府",
		"term_translated": "пещера 洞府",
		"category":        "location",
		"context":         "Место, где живёт клан Линь.",
		"number":          "sg",
		"singular":        declArg(decl("пещера 洞府")),
	})
	if !strings.HasPrefix(out, "error") || !strings.Contains(out, "洞府") {
		t.Errorf("out = %q, want an error naming the untranslated characters", out)
	}
	if got, _ := gl.FindByOriginalTerm(t.Context(), e.writeGlossaryID, "洞府"); got != nil {
		t.Errorf("entry created from a half-translated term: %+v", got)
	}
}
