package server

import (
	"strings"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/google/uuid"
)

// The quality flags and provenance badge must live OUTSIDE the ellipsized
// .chapter-title span: a long title inside a nowrap+ellipsis container pushed
// them past the cutoff, so a flagged chapter showed "…" instead of its flags
// (user report 2026-08-28).
func TestChapterItemFlagsSurviveLongTitles(t *testing.T) {
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}
	out := renderPartialString(t, renderer, "book_chapters", map[string]any{
		"BookID":       uuid.New().String(),
		"ChapterCount": 1,
		"Chapters": []ChapterLink{{
			URL:     "/reader/x",
			Ordinal: 7,
			Title:   "Глава 7. Очень длинное название главы, которое обязательно затолкает всё остальное за многоточие",
			Model:   "deepseek-ai/DeepSeek-V4-Flash-0731",
			Flow:    "agent",
			Flags:   []domain.QualityFlag{{Flag: "cut", Detail: "ending differs"}},
		}},
	})
	title := out[strings.Index(out, `class="chapter-title"`):]
	idxTitleEnd := strings.Index(title, "</span></span>") // vt span + title span close together
	if idxTitleEnd < 0 {
		t.Fatalf("could not locate the end of .chapter-title:\n%s", out)
	}
	titleSpan := title[:idxTitleEnd]
	for _, marker := range []string{"badge--model", "import-status"} {
		if strings.Contains(titleSpan, marker) {
			t.Errorf("%s is rendered inside the ellipsized .chapter-title span; it must be a sibling:\n%s", marker, out)
		}
		if !strings.Contains(out, marker) {
			t.Errorf("%s missing from the row entirely:\n%s", marker, out)
		}
	}
}

// Paging to chapter page 10 must not take 10 clicks: the pagination partial
// renders a windowed set of numbered page links (1 … around-current … last),
// each carrying the extra query (user report 2026-08-28).
func TestPaginationHasNumberedPageLinks(t *testing.T) {
	p := newPaginationWithQuery("/books/x/chapters", 5, 20, "flagged=1", "#chapters", true)
	renderer, err := NewRenderer()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}
	var sb strings.Builder
	if err := renderer.partials["pagination"].ExecuteTemplate(&sb, "partials/pagination", p); err != nil {
		t.Fatalf("render pagination: %v", err)
	}
	out := sb.String()
	for _, want := range []string{
		`href="/books/x/chapters?page=1&amp;flagged=1"`,
		`href="/books/x/chapters?page=4&amp;flagged=1"`,
		`href="/books/x/chapters?page=6&amp;flagged=1"`,
		`href="/books/x/chapters?page=20&amp;flagged=1"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("pagination missing link %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, `href="/books/x/chapters?page=5&amp;flagged=1"`) {
		t.Errorf("current page must not be a link:\n%s", out)
	}
	if strings.Contains(out, `?page=12&`) {
		t.Errorf("far pages should be elided with a gap, not listed:\n%s", out)
	}
	// jump-to-any-page input: carries the URL parts so inline JS can build
	// {base}?page=N&{extra} for pages the window elides
	for _, want := range []string{
		`input type="number" class="pagination-link pagination-link--current"`,
		`data-base="/books/x/chapters"`,
		`data-extra="flagged=1"`,
		`max="20"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("pagination missing jump input part %q:\n%s", want, out)
		}
	}
}
