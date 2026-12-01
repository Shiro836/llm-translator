package glossarylint

import (
	"fmt"
	"sort"
	"strings"

	"github.com/forsen/llm_translator/internal/domain"
)

// Kind identifies a class of glossary-entry problem the lint flags.
type Kind string

const (
	KindNumericOnly          Kind = "numeric_only" // IsArabicDigitsOnly or IsNumericOnly
	KindWithDigits           Kind = "with_digits"  // HasDigits (enumerations)
	KindLevelComposition     Kind = "level_composition"
	KindLongCompositional    Kind = "long_compositional"
	KindContextCJK           Kind = "context_cjk"
	KindContextOther         Kind = "context_other"
	KindContextEmpty         Kind = "context_empty"
	KindContextTooLong       Kind = "context_too_long" // > MaxContextRunes runes
	KindDuplicateTranslation Kind = "duplicate_translation"
	KindNoForms              Kind = "no_forms"
	// §3.18: term_translated must be the nominative of the entry's leading
	// number, and a character (one person) has no plural.
	KindNomMismatch         Kind = "nom_mismatch"
	KindCharacterWithPlural Kind = "character_with_plural"
)

// kindOrder fixes the deterministic order in which multiple problems for the
// same entry are emitted.
var kindOrder = []Kind{
	KindNumericOnly,
	KindWithDigits,
	KindLevelComposition,
	KindLongCompositional,
	KindContextEmpty,
	KindContextCJK,
	KindContextOther,
	KindContextTooLong,
	KindNoForms,
	KindNomMismatch,
	KindCharacterWithPlural,
	KindDuplicateTranslation,
}

// Problem is a single finding attached to one glossary entry.
type Problem struct {
	Kind  Kind
	Entry domain.GlossaryEntry
	Note  string // short, human readable, e.g. "base: 淬体 (level 三重)"
}

// DupGroup is a set of entries that all translate to the same term.
type DupGroup struct {
	Translated string   // lower-cased translated term
	Originals  []string // sorted term_original list sharing it
}

// Report is the aggregate result of linting a glossary.
type Report struct {
	Total             int
	Chapters          int
	EntriesPerChapter float64 // 0 when Chapters == 0
	TargetLang        string

	PerCategory map[string]int // "" category counted as "unset"

	NumericOnly       int
	WithDigits        int
	LevelCompositions int
	Long              int

	ContextTarget  int
	ContextOther   int
	ContextCJK     int
	ContextEmpty   int
	ContextTooLong int

	NoForms             int
	NomMismatch         int
	CharacterWithPlural int

	DuplicateGroups  int        // groups with >1 entry
	DuplicateEntries int        // total entries inside those groups
	TopDuplicates    []DupGroup // up to 10, biggest groups first, deterministic tie-break by Translated

	Problems []Problem
}

// Lint runs every rule in rules.go over entries and aggregates the result.
// entries may be in any order; the output is fully deterministic.
func Lint(entries []domain.GlossaryEntry, targetLang string, chapters int) Report {
	r := Report{
		Total:       len(entries),
		Chapters:    chapters,
		TargetLang:  targetLang,
		PerCategory: map[string]int{},
	}
	if chapters > 0 {
		r.EntriesPerChapter = float64(len(entries)) / float64(chapters)
	}

	// Group by lower-cased trimmed translated term to find duplicates, while
	// preserving the original entry order for the Problems slice.
	dupKey := func(e domain.GlossaryEntry) string {
		return strings.ToLower(strings.TrimSpace(e.TermTranslated))
	}
	groups := map[string][]domain.GlossaryEntry{}

	for _, e := range entries {
		cat := ""
		if e.Category != nil {
			cat = string(*e.Category)
		}
		if cat == "" {
			r.PerCategory["unset"]++
		} else {
			r.PerCategory[cat]++
		}

		if e.Number() == "" {
			r.NoForms++
		}

		groups[dupKey(e)] = append(groups[dupKey(e)], e)
	}

	// Determine duplicate groups (size > 1) and precompute, per dup key, the
	// sorted list of originals — needed both for TopDuplicates and per-entry
	// Notes.
	type dupInfo struct {
		key       string
		originals []string
	}
	var dupList []dupInfo
	for key, es := range groups {
		if len(es) <= 1 {
			continue
		}
		originals := make([]string, 0, len(es))
		for _, e := range es {
			originals = append(originals, e.TermOriginal)
		}
		sort.Strings(originals)
		dupList = append(dupList, dupInfo{key: key, originals: originals})
		r.DuplicateGroups++
		r.DuplicateEntries += len(es)
	}
	sort.Slice(dupList, func(i, j int) bool {
		if len(dupList[i].originals) != len(dupList[j].originals) {
			return len(dupList[i].originals) > len(dupList[j].originals)
		}
		return dupList[i].key < dupList[j].key
	})
	top := dupList
	if len(top) > 10 {
		top = top[:10]
	}
	for _, d := range top {
		r.TopDuplicates = append(r.TopDuplicates, DupGroup{
			Translated: d.key,
			Originals:  d.originals,
		})
	}

	dupOriginalsByKey := map[string][]string{}
	for _, d := range dupList {
		dupOriginalsByKey[d.key] = d.originals
	}

	for _, e := range entries {
		var problems []Problem

		if IsArabicDigitsOnly(e.TermOriginal) || IsNumericOnly(e.TermOriginal) {
			r.NumericOnly++
			problems = append(problems, Problem{Kind: KindNumericOnly, Entry: e})
		}
		if HasDigits(e.TermOriginal) {
			r.WithDigits++
			problems = append(problems, Problem{Kind: KindWithDigits, Entry: e})
		}
		if base, level, ok := LevelComposition(e.TermOriginal); ok {
			r.LevelCompositions++
			note := fmt.Sprintf("base: %s (level %s)", base, level)
			problems = append(problems, Problem{Kind: KindLevelComposition, Entry: e, Note: note})
		}
		if IsLongCompositional(e.TermOriginal) {
			r.Long++
			problems = append(problems, Problem{Kind: KindLongCompositional, Entry: e})
		}

		context := ""
		if e.Context != nil {
			context = *e.Context
		}
		switch ContextKindOf(context, targetLang) {
		case ContextEmpty:
			r.ContextEmpty++
			problems = append(problems, Problem{Kind: KindContextEmpty, Entry: e})
		case ContextCJK:
			r.ContextCJK++
			problems = append(problems, Problem{Kind: KindContextCJK, Entry: e})
		case ContextOther:
			r.ContextOther++
			problems = append(problems, Problem{Kind: KindContextOther, Entry: e})
		case ContextTarget:
			r.ContextTarget++
		}
		if rc := []rune(strings.TrimSpace(context)); len(rc) > MaxContextRunes {
			r.ContextTooLong++
			problems = append(problems, Problem{Kind: KindContextTooLong, Entry: e})
		}

		// §3.18 form rules: an entry with no declension at all, a
		// term_translated that is not the nominative of its leading number,
		// and a character that carries a plural (informational: one person is
		// not a countable class).
		if e.Number() == "" {
			problems = append(problems, Problem{Kind: KindNoForms, Entry: e})
		} else {
			lead, field := e.Singular, "singular"
			if len(lead) == 0 {
				lead, field = e.Plural, "plural"
			}
			if strings.TrimSpace(e.TermTranslated) != strings.TrimSpace(lead.Nominative()) {
				r.NomMismatch++
				note := fmt.Sprintf("%s.nom = %q", field, lead.Nominative())
				problems = append(problems, Problem{Kind: KindNomMismatch, Entry: e, Note: note})
			}
		}
		if e.Category != nil && *e.Category == domain.CategoryCharacter && len(e.Plural) > 0 {
			r.CharacterWithPlural++
			problems = append(problems, Problem{Kind: KindCharacterWithPlural, Entry: e})
		}

		if originals, ok := dupOriginalsByKey[dupKey(e)]; ok {
			others := make([]string, 0, len(originals)-1)
			for _, o := range originals {
				if o != e.TermOriginal {
					others = append(others, o)
				}
			}
			note := "shares translation with: " + strings.Join(others, ", ")
			problems = append(problems, Problem{Kind: KindDuplicateTranslation, Entry: e, Note: note})
		}

		// Enforce the deterministic Kind order within this entry.
		sort.SliceStable(problems, func(i, j int) bool {
			return kindIndex(problems[i].Kind) < kindIndex(problems[j].Kind)
		})
		r.Problems = append(r.Problems, problems...)
	}

	return r
}

func kindIndex(k Kind) int {
	for i, kk := range kindOrder {
		if kk == k {
			return i
		}
	}
	return len(kindOrder)
}

// String renders a compact multi-line report suitable for a log or lint.txt.
func (r Report) String() string {
	var b strings.Builder

	fmt.Fprintf(&b, "glossary lint: %d entries, %d chapters, %.2f entries/chapter, target=%s\n",
		r.Total, r.Chapters, r.EntriesPerChapter, r.TargetLang)

	b.WriteString("\ncategories:\n")
	type kv struct {
		name  string
		count int
	}
	cats := make([]kv, 0, len(r.PerCategory))
	for name, count := range r.PerCategory {
		cats = append(cats, kv{name, count})
	}
	sort.Slice(cats, func(i, j int) bool {
		if cats[i].count != cats[j].count {
			return cats[i].count > cats[j].count
		}
		return cats[i].name < cats[j].name
	})
	for _, c := range cats {
		fmt.Fprintf(&b, "  %-14s %d\n", c.name, c.count)
	}

	rate := func(n int) string {
		if r.Chapters <= 0 {
			return "n/a"
		}
		return fmt.Sprintf("%.2f/100ch", float64(n)*100/float64(r.Chapters))
	}

	b.WriteString("\nclasses:\n")
	classRows := []struct {
		name  string
		count int
	}{
		{"numeric_only", r.NumericOnly},
		{"with_digits", r.WithDigits},
		{"level_composition", r.LevelCompositions},
		{"long_compositional", r.Long},
		{"no_forms", r.NoForms},
		{"nom_mismatch", r.NomMismatch},
		{"character_with_plural", r.CharacterWithPlural},
		{"duplicate_groups", r.DuplicateGroups},
		{"duplicate_entries", r.DuplicateEntries},
	}
	for _, c := range classRows {
		fmt.Fprintf(&b, "  %-20s %6d  (%s)\n", c.name, c.count, rate(c.count))
	}

	fmt.Fprintf(&b, "\ncontext:\n")
	ctxRows := []struct {
		name  string
		count int
	}{
		{"target", r.ContextTarget},
		{"cjk", r.ContextCJK},
		{"other", r.ContextOther},
		{"empty", r.ContextEmpty},
		{"too_long", r.ContextTooLong},
	}
	for _, c := range ctxRows {
		fmt.Fprintf(&b, "  %-10s %6d  (%s)\n", c.name, c.count, rate(c.count))
	}

	fmt.Fprintf(&b, "\nduplicate translations: %d groups, %d entries (top %d shown)\n",
		r.DuplicateGroups, r.DuplicateEntries, len(r.TopDuplicates))
	for _, d := range r.TopDuplicates {
		fmt.Fprintf(&b, "  %-30s %s\n", d.Translated, strings.Join(d.Originals, ", "))
	}

	fmt.Fprintf(&b, "\nproblems: %d\n", len(r.Problems))

	return strings.TrimRight(b.String(), "\n")
}
