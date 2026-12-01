package quality_test

import (
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/quality"
)

// paras builds a text of n non-empty paragraphs made of body.
func paras(n int, body string) string {
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, body)
	}
	return strings.Join(out, "\n\n")
}

func TestCountParagraphs_IgnoresBlankLines(t *testing.T) {
	if got := quality.CountParagraphs("a\n\n\nb\n   \nc\n"); got != 3 {
		t.Fatalf("CountParagraphs = %d, want 3", got)
	}
	if got := quality.CountParagraphs(""); got != 0 {
		t.Fatalf("CountParagraphs(\"\") = %d, want 0", got)
	}
}

func TestCJKChars_CountsHanHangulKana(t *testing.T) {
	if got := quality.CJKChars("修罗武神, привет! 한글 ひらがな"); got != 4+2+4 {
		t.Fatalf("CJKChars = %d, want 10", got)
	}
}

// The fcia ch.16 shape: 84 original paragraphs, 23 published.
func TestCoverage_FlagsSummary(t *testing.T) {
	original := paras(84, "原文段落，长度足够长以便计算。")
	translated := paras(23, "Русский абзац перевода, достаточно длинный для подсчёта символов.")

	rep, shortfall := quality.Coverage("zh", original, translated)
	if shortfall == "" {
		t.Fatalf("no shortfall for 23/84 paragraphs; report = %+v", rep)
	}
	if !strings.Contains(shortfall, "84") || !strings.Contains(shortfall, "23") {
		t.Fatalf("shortfall must carry the paragraph evidence, got %q", shortfall)
	}
	if rep.OriginalParagraphs != 84 || rep.PublishedParagraphs != 23 {
		t.Fatalf("report = %+v, want 84/23 paragraphs", rep)
	}
}

func TestCoverage_AcceptsFullCoverage(t *testing.T) {
	original := paras(40, "原文段落，长度足够长以便计算。")
	translated := paras(40, "Русский абзац перевода, достаточно длинный для подсчёта символов.")

	rep, shortfall := quality.Coverage("zh", original, translated)
	if shortfall != "" {
		t.Fatalf("full coverage reported a shortfall: %q (report %+v)", shortfall, rep)
	}
	if !rep.FloorApplicable {
		t.Fatalf("zh source must have an applicable runes-per-CJK floor: %+v", rep)
	}
}

// Right number of paragraphs, each a stub → the secondary length floor.
func TestCoverage_LengthFloorCatchesStubParagraphs(t *testing.T) {
	original := paras(30, "原文段落，长度足够长以便计算。")
	translated := paras(30, "и")

	_, shortfall := quality.Coverage("zh", original, translated)
	if shortfall == "" {
		t.Fatal("stub paragraphs passed the length floor")
	}
	if !strings.Contains(shortfall, "source character") {
		t.Fatalf("shortfall %q does not look like the length-floor message", shortfall)
	}
}

// A source with no CJK characters has no meaningful ratio: the floor is not
// applicable, the language-neutral coverage check still is.
func TestCoverage_NonCJKSourceFloorOffCoverageOn(t *testing.T) {
	original := paras(30, "An English paragraph of the source text.")
	translated := paras(30, "и")

	rep, shortfall := quality.Coverage("en", original, translated)
	if shortfall != "" {
		t.Fatalf("non-CJK source tripped the floor: %q", shortfall)
	}
	if rep.FloorApplicable {
		t.Fatalf("floor must not be applicable for en: %+v", rep)
	}

	_, shortfall = quality.Coverage("en", paras(30, "An English paragraph."), paras(5, "Русский абзац."))
	if shortfall == "" {
		t.Fatal("coverage check must still apply to a non-CJK source")
	}
}

// The empty original is a caller bug, not a verdict: Coverage says so.
func TestCoverage_EmptyOriginalIsNotAVerdict(t *testing.T) {
	rep, shortfall := quality.Coverage("zh", "", paras(3, "Русский абзац."))
	if shortfall != "" {
		t.Fatalf("empty original produced a verdict %q (report %+v)", shortfall, rep)
	}
}
