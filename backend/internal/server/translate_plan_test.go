package server

import (
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
)

func chaptersUpTo(n int) []*domain.OriginalChapter {
	var out []*domain.OriginalChapter
	for i := 1; i <= n; i++ {
		out = append(out, &domain.OriginalChapter{Ordinal: i})
	}
	return out
}

func ordinals(chs []*domain.OriginalChapter) []int {
	var out []int
	for _, c := range chs {
		out = append(out, c.Ordinal)
	}
	return out
}

func TestPlanTranslation_RangeAndTranslatedSkipped(t *testing.T) {
	got := ordinals(planTranslation(chaptersUpTo(10), map[int]bool{3: true}, nil, 2, 5, false))
	want := []int{2, 4, 5}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
}

// B-11: a second click must not enqueue chapters that already have an active
// (pending/blocked/running) translate job.
func TestPlanTranslation_ActiveJobsSkipped(t *testing.T) {
	got := ordinals(planTranslation(chaptersUpTo(5), nil, map[int]bool{1: true, 2: true, 3: true}, 1, 5, false))
	want := []int{4, 5}
	if len(got) != 2 || got[0] != 4 || got[1] != 5 {
		t.Fatalf("got %v want %v", got, want)
	}
}

// B-23: the active map is now cross-type — an ordinal held by a refactor, a
// glossary population or a site import blocks a translate just as another
// translate would.
func TestPlanTranslation_CrossTypeActiveJobsSkipped(t *testing.T) {
	// 2 = refactor_chapter, 3 = populate_glossary, 5 = import_chapter.
	active := map[int]bool{2: true, 3: true, 5: true}
	got := ordinals(planTranslation(chaptersUpTo(6), nil, active, 1, 6, false))
	want := []int{1, 4, 6}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
}

// B-23, mirror image: a running translate or import blocks a refactor /
// glossary population of the same ordinal.
func TestPlanExisting_CrossTypeActiveJobsSkipped(t *testing.T) {
	all := []*domain.TranslatedChapter{{Ordinal: 1}, {Ordinal: 2}, {Ordinal: 3}, {Ordinal: 4}}
	// 1 = translate_chapter, 3 = import_chapter.
	got := translatedOrdinals(planExisting(all, map[int]bool{1: true, 3: true}, 1, 4))
	if len(got) != 2 || got[0] != 2 || got[1] != 4 {
		t.Fatalf("got %v want [2 4]", got)
	}
}

// populate_glossary / refactor_chapter are the mirror image of translate: only
// chapters that already HAVE a translation are eligible, and ordinals with an
// active job of the same type are skipped.
func TestPlanExisting_OnlyTranslatedInRange(t *testing.T) {
	all := []*domain.TranslatedChapter{
		{Ordinal: 1}, {Ordinal: 3}, {Ordinal: 4}, {Ordinal: 7},
	}
	got := translatedOrdinals(planExisting(all, nil, 3, 5))
	if len(got) != 2 || got[0] != 3 || got[1] != 4 {
		t.Fatalf("got %v want [3 4]", got)
	}
}

func TestPlanExisting_ActiveJobsSkipped(t *testing.T) {
	all := []*domain.TranslatedChapter{{Ordinal: 1}, {Ordinal: 2}, {Ordinal: 3}}
	got := translatedOrdinals(planExisting(all, map[int]bool{2: true}, 1, 3))
	if len(got) != 2 || got[0] != 1 || got[1] != 3 {
		t.Fatalf("got %v want [1 3]", got)
	}
}

func translatedOrdinals(chs []*domain.TranslatedChapter) []int {
	var out []int
	for _, c := range chs {
		out = append(out, c.Ordinal)
	}
	return out
}

// B-60: with the "retranslate already translated chapters" box ticked the
// translated set is ignored, but an ordinal held by an active chapter-scoped
// job is still skipped (B-23) — two jobs would Upsert the same chapter.
func TestPlanTranslation_Retranslate(t *testing.T) {
	translated := map[int]bool{1: true, 2: true, 4: true}
	active := map[int]bool{2: true}

	got := ordinals(planTranslation(chaptersUpTo(5), translated, active, 1, 5, true))
	want := []int{1, 3, 4, 5}
	if !sameInts(got, want) {
		t.Fatalf("retranslate=true enqueued %v, want %v", got, want)
	}

	// retranslate=false keeps the old behaviour.
	got = ordinals(planTranslation(chaptersUpTo(5), translated, active, 1, 5, false))
	want = []int{3, 5}
	if !sameInts(got, want) {
		t.Fatalf("retranslate=false enqueued %v, want %v", got, want)
	}
}
