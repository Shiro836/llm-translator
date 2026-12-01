package glossarylint

import (
	"math/rand"
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
)

func cat(c domain.GlossaryCategory) *domain.GlossaryCategory { return &c }
func ctx(s string) *string                                   { return &s }

func entry(original, translated string, opts ...func(*domain.GlossaryEntry)) domain.GlossaryEntry {
	e := domain.GlossaryEntry{
		TermOriginal:   original,
		TermTranslated: translated,
	}
	for _, o := range opts {
		o(&e)
	}
	return e
}

func withCategory(c domain.GlossaryCategory) func(*domain.GlossaryEntry) {
	return func(e *domain.GlossaryEntry) { e.Category = cat(c) }
}

func withContext(s string) func(*domain.GlossaryEntry) {
	return func(e *domain.GlossaryEntry) { e.Context = ctx(s) }
}

// §3.18: an entry carries full declensions, so the helpers build a valid
// 6-case singular (nominative = the translated term) unless a test needs a
// deliberately broken one.
func decl(nominative string) domain.Declension {
	d := make(domain.Declension, domain.CaseCount)
	d[domain.CaseNom] = nominative
	for i := 1; i < domain.CaseCount; i++ {
		d[i] = nominative + "-" + domain.CaseLabels[i]
	}
	return d
}

// withForms gives the entry a valid singular declension for its translation.
func withForms() func(*domain.GlossaryEntry) {
	return func(e *domain.GlossaryEntry) { e.Singular = decl(e.TermTranslated) }
}

func withSingular(d domain.Declension) func(*domain.GlossaryEntry) {
	return func(e *domain.GlossaryEntry) { e.Singular = d }
}

func withPlural(d domain.Declension) func(*domain.GlossaryEntry) {
	return func(e *domain.GlossaryEntry) { e.Plural = d }
}

func TestLint_Classes(t *testing.T) {
	entries := []domain.GlossaryEntry{
		// numeric-only
		entry("1261", "1261", withContext("число"), withForms()),
		entry("一千二百", "тысяча двести", withContext("число"), withForms()),
		// with digits (enumeration)
		entry("壬95院", "двор Жэнь-95", withContext("контекст"), withForms()),
		// level composition
		entry("淬体三重", "Закалка Тела, третий этап", withContext("контекст"), withForms()),
		// long compositional (>=7 CJK)
		entry("天府内力凝练法", "Метод конденсации ци Небесной Обители", withContext("контекст"), withForms()),
		// plain healthy entry, target-language context
		entry("林峰", "Линь Фэн", withContext("Главный герой"), withForms()),
	}

	r := Lint(entries, "ru", 0)

	if r.Total != len(entries) {
		t.Errorf("Total = %d, want %d", r.Total, len(entries))
	}
	if r.NumericOnly != 2 {
		t.Errorf("NumericOnly = %d, want 2", r.NumericOnly)
	}
	// "1261" is both numeric-only and carries digits; "壬95院" is an
	// enumeration. Both trip HasDigits, so WithDigits = 2.
	if r.WithDigits != 2 {
		t.Errorf("WithDigits = %d, want 2", r.WithDigits)
	}
	if r.LevelCompositions != 1 {
		t.Errorf("LevelCompositions = %d, want 1", r.LevelCompositions)
	}
	if r.Long != 1 {
		t.Errorf("Long = %d, want 1", r.Long)
	}
	if r.ContextTarget != len(entries) {
		t.Errorf("ContextTarget = %d, want %d (all contexts are Russian)", r.ContextTarget, len(entries))
	}
}

func TestLint_MultipleProblemsOnOneEntry(t *testing.T) {
	// A long compositional original with a Chinese-only context and no forms
	// must yield three separate problems, in the fixed kind order.
	e := entry("大五行颠倒阴阳幻阵", "Формация", withContext("大五行"))
	r := Lint([]domain.GlossaryEntry{e}, "ru", 0)

	if len(r.Problems) != 3 {
		t.Fatalf("len(Problems) = %d, want 3: %+v", len(r.Problems), r.Problems)
	}
	wantKinds := []Kind{KindLongCompositional, KindContextCJK, KindNoForms}
	for i, want := range wantKinds {
		if r.Problems[i].Kind != want {
			t.Errorf("Problems[%d].Kind = %q, want %q", i, r.Problems[i].Kind, want)
		}
	}
}

func TestLint_ContextClasses(t *testing.T) {
	entries := []domain.GlossaryEntry{
		entry("a", "A", withContext("Главный герой"), withForms()),  // target
		entry("b", "B", withContext("Main character"), withForms()), // other
		entry("c", "C", withContext("林峰 упоминается"), withForms()), // cjk
		entry("d", "D", withForms()),                                // empty (nil context)
		entry("e", "E", withContext(""), withForms()),               // empty (blank context)
		entry("f", "F", withContext("-"), withForms()),              // empty ("-")
	}
	r := Lint(entries, "ru", 0)

	if r.ContextTarget != 1 {
		t.Errorf("ContextTarget = %d, want 1", r.ContextTarget)
	}
	if r.ContextOther != 1 {
		t.Errorf("ContextOther = %d, want 1", r.ContextOther)
	}
	if r.ContextCJK != 1 {
		t.Errorf("ContextCJK = %d, want 1", r.ContextCJK)
	}
	if r.ContextEmpty != 3 {
		t.Errorf("ContextEmpty = %d, want 3", r.ContextEmpty)
	}
}

func TestLint_ContextTooLong(t *testing.T) {
	long := ""
	for i := 0; i < MaxContextRunes+1; i++ {
		long += "а"
	}
	e := entry("term", "Термин", withContext(long), withForms())
	r := Lint([]domain.GlossaryEntry{e}, "ru", 0)
	if r.ContextTooLong != 1 {
		t.Errorf("ContextTooLong = %d, want 1", r.ContextTooLong)
	}
}

func TestLint_Duplicates(t *testing.T) {
	entries := []domain.GlossaryEntry{
		entry("a1", "Дракон", withContext("c"), withForms()),
		entry("a2", "дракон", withContext("c"), withForms()), // same, case-insensitive
		entry("a3", " Дракон ", withContext("c"), withForms()),
		entry("a4", "Дракон", withContext("c"), withForms()),
		entry("b1", "Тигр", withContext("c"), withForms()),
		entry("b2", "тигр", withContext("c"), withForms()),
		entry("solo", "Уникальный", withContext("c"), withForms()),
	}
	r := Lint(entries, "ru", 0)

	if r.DuplicateGroups != 2 {
		t.Fatalf("DuplicateGroups = %d, want 2", r.DuplicateGroups)
	}
	if r.DuplicateEntries != 6 {
		t.Fatalf("DuplicateEntries = %d, want 6", r.DuplicateEntries)
	}
	if len(r.TopDuplicates) != 2 {
		t.Fatalf("len(TopDuplicates) = %d, want 2", len(r.TopDuplicates))
	}
	// Biggest group ("дракон", 4 entries) must come first.
	if r.TopDuplicates[0].Translated != "дракон" {
		t.Errorf("TopDuplicates[0].Translated = %q, want %q", r.TopDuplicates[0].Translated, "дракон")
	}
	wantOriginals := []string{"a1", "a2", "a3", "a4"}
	if len(r.TopDuplicates[0].Originals) != len(wantOriginals) {
		t.Fatalf("TopDuplicates[0].Originals = %v, want %v", r.TopDuplicates[0].Originals, wantOriginals)
	}
	for i, want := range wantOriginals {
		if r.TopDuplicates[0].Originals[i] != want {
			t.Errorf("TopDuplicates[0].Originals[%d] = %q, want %q", i, r.TopDuplicates[0].Originals[i], want)
		}
	}
	if r.TopDuplicates[1].Translated != "тигр" {
		t.Errorf("TopDuplicates[1].Translated = %q, want %q", r.TopDuplicates[1].Translated, "тигр")
	}

	// Every entry inside a dup group carries a KindDuplicateTranslation problem.
	dupProblems := 0
	for _, p := range r.Problems {
		if p.Kind == KindDuplicateTranslation {
			dupProblems++
		}
	}
	if dupProblems != 6 {
		t.Errorf("dup problems = %d, want 6", dupProblems)
	}
}

// §3.18 replaces the forms-length histogram: term_translated must be the
// nominative of the entry's leading number, and a character carrying a plural
// is worth reporting (one person is not a countable class).
func TestLint_NomMismatch(t *testing.T) {
	entries := []domain.GlossaryEntry{
		entry("林峰", "Линь Фэн", withContext("c"), withForms()),                                    // ok
		entry("王强", "Ван Цян", withContext("c"), withSingular(decl("Ван Цяна"))),                  // sg nominative differs
		entry("天门", "Небесные Врата", withContext("c"), withPlural(decl("Небесные Врата"))),       // pl-only, ok
		entry("四大仙族", "Четыре клана", withContext("c"), withPlural(decl("Четыре великих клана"))), // pl-only mismatch
		entry("无形", "Бесформенный", withContext("c")),                                             // no declension at all
	}
	r := Lint(entries, "ru", 0)

	if r.NomMismatch != 2 {
		t.Errorf("NomMismatch = %d, want 2", r.NomMismatch)
	}
	if r.NoForms != 1 {
		t.Errorf("NoForms = %d, want 1", r.NoForms)
	}
	var notes []string
	for _, p := range r.Problems {
		if p.Kind == KindNomMismatch {
			notes = append(notes, p.Entry.TermOriginal+": "+p.Note)
		}
	}
	if len(notes) != 2 {
		t.Fatalf("nom_mismatch problems = %v", notes)
	}
	if !strings.Contains(notes[0], "singular.nom") || !strings.Contains(notes[1], "plural.nom") {
		t.Errorf("notes = %v, want them to name the offending nominative", notes)
	}
}

func TestLint_CharacterWithPlural(t *testing.T) {
	entries := []domain.GlossaryEntry{
		entry("林峰", "Линь Фэн", withCategory(domain.CategoryCharacter), withContext("c"), withForms(),
			withPlural(decl("Линь Фэны"))),
		entry("火焰狮", "Огненный Лев", withCategory(domain.CategoryCreature), withContext("c"), withForms(),
			withPlural(decl("Огненные Львы"))),
		entry("王强", "Ван Цян", withCategory(domain.CategoryCharacter), withContext("c"), withForms()),
	}
	r := Lint(entries, "ru", 0)
	if r.CharacterWithPlural != 1 {
		t.Fatalf("CharacterWithPlural = %d, want 1", r.CharacterWithPlural)
	}
	found := false
	for _, p := range r.Problems {
		if p.Kind == KindCharacterWithPlural {
			found = true
			if p.Entry.TermOriginal != "林峰" {
				t.Errorf("character_with_plural on %q", p.Entry.TermOriginal)
			}
		}
	}
	if !found {
		t.Error("no character_with_plural problem emitted")
	}
}

func TestLint_EntriesPerChapter(t *testing.T) {
	entries := make([]domain.GlossaryEntry, 26)
	for i := range entries {
		entries[i] = entry("t", "T", withContext("c"), withForms())
	}
	r := Lint(entries, "ru", 10)
	if r.EntriesPerChapter != 2.6 {
		t.Errorf("EntriesPerChapter = %v, want 2.6", r.EntriesPerChapter)
	}

	r0 := Lint(entries, "ru", 0)
	if r0.EntriesPerChapter != 0 {
		t.Errorf("EntriesPerChapter with 0 chapters = %v, want 0", r0.EntriesPerChapter)
	}
}

func TestLint_Categories(t *testing.T) {
	entries := []domain.GlossaryEntry{
		entry("a", "A", withCategory(domain.CategoryCharacter), withContext("c"), withForms()),
		entry("b", "B", withCategory(domain.CategoryCharacter), withContext("c"), withForms()),
		entry("c", "C", withCategory(domain.CategoryPlace), withContext("c"), withForms()),
		entry("d", "D", withContext("c"), withForms()), // no category
	}
	r := Lint(entries, "ru", 0)
	if r.PerCategory["character"] != 2 {
		t.Errorf("PerCategory[character] = %d, want 2", r.PerCategory["character"])
	}
	if r.PerCategory["place"] != 1 {
		t.Errorf("PerCategory[place] = %d, want 1", r.PerCategory["place"])
	}
	if r.PerCategory["unset"] != 1 {
		t.Errorf("PerCategory[unset] = %d, want 1", r.PerCategory["unset"])
	}
}

func TestLint_Determinism(t *testing.T) {
	entries := []domain.GlossaryEntry{
		entry("壬95院", "двор Жэнь-95", withContext("c"), withForms()),
		entry("淬体三重", "Закалка Тела, третий этап", withContext("大五行"), withForms()),
		entry("a1", "Дракон", withContext("c"), withForms()),
		entry("a2", "дракон", withContext("c")),
		entry("天府内力凝练法", "Метод конденсации ци", withContext("c"), withForms()),
		entry("林峰", "Линь Фэн", withContext("Главный герой"), withForms()),
		entry("1261", "1261", withContext("c"), withForms()),
		entry("solo", "Уникальный", withContext("c"), withForms()),
	}

	r1 := Lint(entries, "ru", 5)

	shuffled := make([]domain.GlossaryEntry, len(entries))
	copy(shuffled, entries)
	rnd := rand.New(rand.NewSource(42))
	rnd.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })

	r2 := Lint(shuffled, "ru", 5)

	if r1.String() != r2.String() {
		t.Errorf("Lint is not order-independent:\n--- original ---\n%s\n--- shuffled ---\n%s", r1.String(), r2.String())
	}

	// Two runs on the identical (unshuffled) input must also match exactly.
	r3 := Lint(entries, "ru", 5)
	if r1.String() != r3.String() {
		t.Error("Lint is not deterministic across repeated runs on the same input")
	}
}

func TestLint_Empty(t *testing.T) {
	r := Lint(nil, "ru", 0)
	if r.Total != 0 {
		t.Errorf("Total = %d, want 0", r.Total)
	}
	if len(r.Problems) != 0 {
		t.Errorf("Problems = %v, want empty", r.Problems)
	}
	if len(r.TopDuplicates) != 0 {
		t.Errorf("TopDuplicates = %v, want empty", r.TopDuplicates)
	}
	// Must not panic.
	s := r.String()
	if s == "" {
		t.Error("String() on empty report should not be empty")
	}
}
