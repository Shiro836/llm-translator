// Package quality holds the deterministic "is this a translation at all"
// checks (§3.14). The same code runs in two places: the publish gate inside
// publish_chapter (B-47), which refuses the text and tells the model what to
// go back and translate, and the post-translation check_quality job, which
// records the verdict as a flag on the stored chapter. One implementation, so
// the two layers can never disagree.
package quality

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MinParagraphCoverage is the share of the original's paragraphs a published
// translation must at least contain (B-47). The translator prompt makes 1:1
// paragraphs the contract ("Каждый абзац оригинала = абзац в переводе. НЕ
// объединяй абзацы"), so a real translation lands at ~1.0; the human mga
// fixture (a 1:1 translator) runs 0.98–1.11. 0.7 leaves room for a few
// legitimately merged dialogue lines while still catching the case that
// motivated this check — fcia ch.16, published at ~28% of the honest length.
//
// This is deliberately a COVERAGE check, not a length ratio: a length gate is
// a proxy the model can satisfy by padding, and it says nothing about what was
// dropped. Paragraph counts are evidence — "84 paragraphs vs 23" tells the
// model exactly what to go back and translate.
const MinParagraphCoverage = 0.7

// MinRunesPerCJKChar is a secondary sanity FLOOR, never the primary signal:
// the same paragraph count made of one-line stubs is still a summary. Human
// fixtures run 3.67–4.77 Russian runes per Han char (fcia 3.67–4.24, mga
// 4.25–4.77), so 1.0 for zh/ja is roughly a quarter of the honest figure and
// only a gross under-translation reaches it. Korean has no fixture: hangul is
// syllabic (a Han char is worth ~2–3 syllables), so its honest ratio is about
// a third of Chinese and the floor is set proportionally lower at 0.6.
//
// A source language with no CJK characters (Latin, Cyrillic, …) has no
// meaningful runes-per-source-char figure, so the floor is explicitly NOT
// APPLICABLE there — the paragraph-coverage check, which is language-neutral,
// still applies. That is non-applicability, not a fallback.
var MinRunesPerCJKChar = map[string]float64{
	"zh": 1.0,
	"ja": 1.0,
	"ko": 0.6,
}

// Report is the measured evidence behind a coverage verdict. It is logged by
// both callers, so the numbers behind a flag are always recoverable.
type Report struct {
	SourceLang          string
	OriginalParagraphs  int
	PublishedParagraphs int
	SourceCJKChars      int
	PublishedRunes      int
	RunesPerCJKChar     float64
	// FloorApplicable reports whether the runes-per-CJK-char floor means
	// anything for this source language and text (see MinRunesPerCJKChar).
	FloorApplicable bool
	Floor           float64
}

// CJKChars counts Han ideographs, hangul syllables and kana — the characters
// that carry a morpheme each in the source scripts we translate from.
func CJKChars(s string) int {
	n := 0
	for _, r := range s {
		if unicode.Is(unicode.Han, r) ||
			unicode.Is(unicode.Hangul, r) ||
			unicode.Is(unicode.Hiragana, r) ||
			unicode.Is(unicode.Katakana, r) {
			n++
		}
	}
	return n
}

// CountParagraphs counts non-empty lines. Fetchers join paragraphs with "\n\n"
// (see internal/fetcher/*.go) and the published text uses the same separator,
// so counting non-empty lines works for both without caring how many blank
// lines separate them. The chapter TITLE is a separate column
// (original_chapters.title) and is never part of RawText, so there is no title
// line to strip here.
func CountParagraphs(s string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

// Coverage measures a translated text against its original and returns the
// evidence plus a human-readable shortfall. An empty shortfall means the text
// passes; the string is written both to the model (publish gate) and to the
// chapter's quality flag detail, so it names the numbers it judged on.
//
// An original with no paragraphs is not a verdict — there is nothing to
// compare with — so it yields an empty shortfall; callers that require an
// original must check for it themselves.
func Coverage(sourceLang, original, translated string) (Report, string) {
	rep := Report{
		SourceLang:          sourceLang,
		OriginalParagraphs:  CountParagraphs(original),
		PublishedParagraphs: CountParagraphs(translated),
		SourceCJKChars:      CJKChars(original),
		PublishedRunes:      utf8.RuneCountInString(translated),
	}
	if rep.SourceCJKChars > 0 {
		rep.RunesPerCJKChar = float64(rep.PublishedRunes) / float64(rep.SourceCJKChars)
	}
	floor, known := MinRunesPerCJKChar[strings.ToLower(sourceLang)]
	rep.FloorApplicable = known && rep.SourceCJKChars > 0
	if rep.FloorApplicable {
		rep.Floor = floor
	}

	var msgs []string
	if rep.OriginalParagraphs > 0 && float64(rep.PublishedParagraphs) < MinParagraphCoverage*float64(rep.OriginalParagraphs) {
		msgs = append(msgs, fmt.Sprintf(
			"the original has %d paragraphs, you published %d — this looks like a summary, not a translation. Translate EVERY paragraph of the original 1:1 (do not merge or skip paragraphs), then call publish_chapter again",
			rep.OriginalParagraphs, rep.PublishedParagraphs))
	}
	if rep.FloorApplicable && rep.RunesPerCJKChar < floor {
		msgs = append(msgs, fmt.Sprintf(
			"the published text is %d characters for %d source characters (%.2f per source character; a faithful translation runs 2.5–3.5) — nothing may be shortened, compressed or left out",
			rep.PublishedRunes, rep.SourceCJKChars, rep.RunesPerCJKChar))
	}
	if len(msgs) == 0 {
		return rep, ""
	}
	return rep, strings.Join(msgs, ". Also: ")
}
