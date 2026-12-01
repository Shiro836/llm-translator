// Package glossarylint holds the pure rules that decide whether a glossary
// entry is healthy. The same predicates back the deterministic guards in
// propose_glossary_entry (internal/translator) and the offline lint report, so
// "what the tool rejects" and "what the lint counts" can never drift apart.
//
// Evidence behind the rules (old translator DB, 6043 entries over 2331
// chapters of «Become a Martial Arts God»): 364 compositional cultivation-level
// entries (淬体三重 … 淬体十三重, 五品资质), 129 long compositional names
// (天府内力凝练法), 51 enumerations carrying digits (壬95院, 19号魔窟),
// 10 pure numbers (1261), 830 contexts containing Chinese and 547 English-only,
// 248 entries sharing a translation with another entry.
package glossarylint

import (
	"strings"
	"unicode"
)

// LongCJKThreshold — an original of this many CJK characters or more is a
// compositional name (a phrase), not a single proper noun.
const LongCJKThreshold = 7

// chineseNumerals are the numeral characters used in cultivation levels/grades.
const chineseNumerals = "一二三四五六七八九十百千零两〇廿卅"

// levelSuffixUnits are counters that turn a numeral into a level/step/grade.
// Matched only at the END of the original (淬体三重, 九阶, 十三重).
const levelSuffixUnits = "重层層级級阶階段品星"

// levelPrefixUnits are counters that form a grade in front of the noun
// (五品资质 = "grade-5 aptitude"). 星/段 are deliberately absent: 七星剑
// ("Seven Star Sword") is a real item name, not a graded noun.
const levelPrefixUnits = "品级級阶階重层層"

// IsCJK reports whether r is a CJK ideograph (the two blocks sanitizeCJK strips).
func IsCJK(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF)
}

// CountCJK returns the number of CJK ideographs in s.
func CountCJK(s string) int {
	n := 0
	for _, r := range s {
		if IsCJK(r) {
			n++
		}
	}
	return n
}

// HasCJK reports whether s contains any CJK ideograph.
func HasCJK(s string) bool { return CountCJK(s) > 0 }

// IsDigit reports whether r is an Arabic (0-9) or full-width (０-９) digit.
func IsDigit(r rune) bool {
	return (r >= '0' && r <= '9') || (r >= 0xFF10 && r <= 0xFF19)
}

// HasDigits reports whether s contains an Arabic or full-width digit.
// Enumerations (壬95院, 19号魔窟, 1500道主宰威权) all trip this.
func HasDigits(s string) bool {
	return strings.ContainsFunc(s, IsDigit)
}

func isChineseNumeral(r rune) bool { return strings.ContainsRune(chineseNumerals, r) }

// IsArabicDigitsOnly reports whether s is nothing but Arabic/full-width digits
// and punctuation (1261, 2000, «19-20»). Such a string is a count, never a
// name — it is the ONLY class the propose tool rejects outright. Chinese
// numerals are excluded on purpose: 九 and 三千 live inside real proper nouns
// (九阳神功, 三千大道).
func IsArabicDigitsOnly(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	seen := false
	for _, r := range s {
		switch {
		case IsDigit(r):
			seen = true
		case unicode.IsSpace(r), unicode.IsPunct(r), unicode.IsSymbol(r):
			// separators carry no meaning
		default:
			return false
		}
	}
	return seen
}

// IsNumericOnly reports whether s carries no lexical content at all: only
// digits, Chinese numerals, separators and spaces (1261, 一千二百, 3 号 → false
// because of 号). Such an original must be translated in the text, never
// registered.
func IsNumericOnly(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	seen := false
	for _, r := range s {
		switch {
		case IsDigit(r) || isChineseNumeral(r):
			seen = true
		case unicode.IsSpace(r), r == '.', r == ',', r == '-', r == '_', r == '/', r == '、', r == '·':
			// separators carry no meaning
		default:
			return false
		}
	}
	return seen
}

// StripDigits removes digits and the enumeration marker 号 from s, which turns
// an enumeration into the base noun worth registering (壬95院 → 壬院,
// 19号魔窟 → 魔窟, 1500道主宰威权 → 道主宰威权).
func StripDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if IsDigit(r) || r == '号' || r == '號' {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// LevelComposition reports whether the original is "<base> + <numeral><counter>"
// — a single step of a realm or a single grade of an attribute — and returns
// the base noun that should be registered instead. base may be empty when the
// original is nothing but the level (三重, 九阶); level is the matched
// numeral+counter run.
//
// Matched shapes: numeral+counter at the END (淬体三重, 十三重, 9重) and
// numeral+counter at the START followed by a noun (五品资质, 一品资质).
func LevelComposition(s string) (base, level string, ok bool) {
	rs := []rune(strings.TrimSpace(s))
	if len(rs) < 2 {
		return "", "", false
	}

	// Suffix shape: <base><numerals><unit> at end of string.
	if last := rs[len(rs)-1]; strings.ContainsRune(levelSuffixUnits, last) {
		i := len(rs) - 1
		for i > 0 && (isChineseNumeral(rs[i-1]) || IsDigit(rs[i-1])) {
			i--
		}
		if i < len(rs)-1 { // at least one numeral before the unit
			return strings.TrimSpace(string(rs[:i])), string(rs[i:]), true
		}
	}

	// Prefix shape: <numerals><unit><noun>.
	i := 0
	for i < len(rs) && (isChineseNumeral(rs[i]) || IsDigit(rs[i])) {
		i++
	}
	if i > 0 && i < len(rs) && strings.ContainsRune(levelPrefixUnits, rs[i]) && i+1 < len(rs) {
		return strings.TrimSpace(string(rs[i+1:])), string(rs[:i+1]), true
	}

	return "", "", false
}

// IsLongCompositional reports whether the original is a long compositional name
// (≥ LongCJKThreshold ideographs), e.g. 天府内力凝练法 or 大五行颠倒阴阳幻阵.
// Such entries are allowed but suspicious: their parts are usually registered
// already and the whole rarely recurs as a unit.
func IsLongCompositional(s string) bool { return CountCJK(s) >= LongCJKThreshold }

// ContextKind classifies the `context` field of an entry against the target
// language. The standard is: one short sentence in the target language.
type ContextKind string

const (
	// ContextEmpty — no context at all (allowed, discouraged).
	ContextEmpty ContextKind = "empty"
	// ContextTarget — written in the target language, no source script.
	ContextTarget ContextKind = "target"
	// ContextCJK — contains ideographs (usually the source term pasted in).
	ContextCJK ContextKind = "cjk"
	// ContextOther — has letters, but none of the target script (English notes).
	ContextOther ContextKind = "other"
)

// targetScript maps a target language to the script its prose must use.
// An unknown language yields "" — only the CJK check applies then.
func targetScript(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "ru", "uk", "be", "bg", "sr", "mk", "kk":
		return "cyrillic"
	case "en", "de", "fr", "es", "it", "pt", "pl", "cs", "tr", "id", "vi":
		return "latin"
	default:
		return ""
	}
}

func hasScript(s, script string) bool {
	switch script {
	case "cyrillic":
		return strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Cyrillic, r) })
	case "latin":
		return strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Latin, r) })
	default:
		return true
	}
}

// ContextKindOf classifies an entry context for a target language.
func ContextKindOf(context, targetLang string) ContextKind {
	c := strings.TrimSpace(context)
	if c == "" || c == "-" || c == "—" {
		return ContextEmpty
	}
	if HasCJK(c) {
		return ContextCJK
	}
	if !hasScript(c, targetScript(targetLang)) {
		return ContextOther
	}
	return ContextTarget
}

// MaxContextRunes is the length budget for the context standard: one short
// sentence. Longer contexts are counted by the lint, not rejected by the tool.
const MaxContextRunes = 100
