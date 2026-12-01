package server

import (
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/importer"
	"github.com/google/uuid"
)

func origChapters(t *testing.T, ordinals ...int) map[int]*domain.OriginalChapter {
	t.Helper()
	m := map[int]*domain.OriginalChapter{}
	for _, o := range ordinals {
		title := "原第" + string(rune('０'+o)) + "章"
		m[o] = &domain.OriginalChapter{ID: uuid.New(), Ordinal: o, Title: &title}
	}
	return m
}

func uploaded(numbers ...int) []importer.Chapter {
	var cs []importer.Chapter
	for _, n := range numbers {
		cs = append(cs, importer.Chapter{Number: n, Title: "Глава", Text: "текст", File: "ch.txt"})
	}
	return cs
}

// The offset shifts every imported chapter onto its target ordinal; the row
// carries the original chapter it will be attached to.
func TestPlanImportOffset(t *testing.T) {
	originals := origChapters(t, 1, 2, 3, 4)
	plan := planImport(uploaded(1, 2), 2, originals, map[int]bool{}, false, false)

	if len(plan.Rows) != 2 {
		t.Fatalf("rows = %+v", plan.Rows)
	}
	for i, want := range []struct{ number, ordinal int }{{1, 3}, {2, 4}} {
		row := plan.Rows[i]
		if row.Number != want.number || row.Ordinal != want.ordinal {
			t.Errorf("row %d = ch.%d → ordinal %d, want ch.%d → %d", i, row.Number, row.Ordinal, want.number, want.ordinal)
		}
		if row.Status != ImportStatusOK {
			t.Errorf("row %d status = %q, want %q", i, row.Status, ImportStatusOK)
		}
		if row.ChapterID != originals[want.ordinal].ID {
			t.Errorf("row %d points at the wrong original chapter", i)
		}
		if row.OriginalTitle != *originals[want.ordinal].Title {
			t.Errorf("row %d original title = %q", i, row.OriginalTitle)
		}
	}
	if len(plan.Importable()) != 2 || len(plan.Blocked()) != 0 {
		t.Errorf("importable = %d, blocked = %d", len(plan.Importable()), len(plan.Blocked()))
	}
}

// A negative offset is legal too (the upload starts at chapter 0 or includes a
// prologue the original does not have).
func TestPlanImportNegativeOffset(t *testing.T) {
	plan := planImport(uploaded(2, 3), -1, origChapters(t, 1, 2), map[int]bool{}, false, false)
	if plan.Rows[0].Ordinal != 1 || plan.Rows[1].Ordinal != 2 {
		t.Fatalf("rows = %+v", plan.Rows)
	}
}

// A chapter with no original cannot be stored (FK translated_chapters.chapter_id):
// it blocks the whole import unless the user asked to skip missing chapters.
func TestPlanImportNoOriginal(t *testing.T) {
	originals := origChapters(t, 1)
	plan := planImport(uploaded(1, 2), 0, originals, map[int]bool{}, false, false)

	if plan.Rows[1].Status != ImportStatusNoOriginal {
		t.Fatalf("row 2 status = %q, want %q", plan.Rows[1].Status, ImportStatusNoOriginal)
	}
	if got := plan.Blocked(); len(got) != 1 || got[0].Number != 2 {
		t.Fatalf("blocked = %+v", got)
	}
	if got := plan.Importable(); len(got) != 1 || got[0].Number != 1 {
		t.Fatalf("importable = %+v", got)
	}
	if !plan.Refused() {
		t.Error("a plan with a no_original row must be refused")
	}

	// Same input, skip_missing checked: the row is skipped, nothing blocks.
	skip := planImport(uploaded(1, 2), 0, originals, map[int]bool{}, false, true)
	if skip.Rows[1].Status != ImportStatusSkipped {
		t.Fatalf("row 2 status = %q, want %q", skip.Rows[1].Status, ImportStatusSkipped)
	}
	if len(skip.Blocked()) != 0 || skip.Refused() {
		t.Fatalf("blocked = %+v, refused = %v", skip.Blocked(), skip.Refused())
	}
	if got := skip.Importable(); len(got) != 1 || got[0].Number != 1 {
		t.Fatalf("importable = %+v", got)
	}
}

// An ordinal that already has a translation is skipped unless the user asked to
// overwrite it — importing over an agent translation must be deliberate.
func TestPlanImportExistingTranslation(t *testing.T) {
	originals := origChapters(t, 1, 2)
	existing := map[int]bool{1: true}

	plan := planImport(uploaded(1, 2), 0, originals, existing, false, false)
	if plan.Rows[0].Status != ImportStatusExists {
		t.Fatalf("row 1 status = %q, want %q", plan.Rows[0].Status, ImportStatusExists)
	}
	if got := plan.Importable(); len(got) != 1 || got[0].Number != 2 {
		t.Fatalf("importable = %+v", got)
	}
	if plan.Refused() {
		t.Error("existing translations only skip rows, they must not refuse the import")
	}

	over := planImport(uploaded(1, 2), 0, originals, existing, true, false)
	if over.Rows[0].Status != ImportStatusOverwrite {
		t.Fatalf("row 1 status = %q, want %q", over.Rows[0].Status, ImportStatusOverwrite)
	}
	if len(over.Importable()) != 2 {
		t.Fatalf("importable = %+v", over.Importable())
	}
}

// Counts drive the preview summary.
func TestPlanImportCounts(t *testing.T) {
	plan := planImport(uploaded(1, 2, 3, 4), 0, origChapters(t, 1, 2, 3), map[int]bool{2: true}, false, true)
	if plan.OKCount != 2 || plan.ExistsCount != 1 || plan.SkippedCount != 1 || plan.OverwriteCount != 0 {
		t.Fatalf("counts = %+v", plan)
	}
	if plan.Total != 4 {
		t.Errorf("total = %d, want 4", plan.Total)
	}
}

// An original chapter without a title still renders a row (empty original title).
func TestPlanImportOriginalWithoutTitle(t *testing.T) {
	originals := map[int]*domain.OriginalChapter{1: {ID: uuid.New(), Ordinal: 1}}
	plan := planImport(uploaded(1), 0, originals, map[int]bool{}, false, false)
	if plan.Rows[0].OriginalTitle != "" {
		t.Fatalf("original title = %q, want empty", plan.Rows[0].OriginalTitle)
	}
}
