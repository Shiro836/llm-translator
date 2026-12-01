//go:build integration

package storage_test

import (
	"context"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/testdb"
	"github.com/google/uuid"
)

// qualityFixture creates a book with two translated chapters.
func qualityFixture(t *testing.T, db *storage.DB) (*storage.TranslatedChapterRepo, uuid.UUID, []*domain.TranslatedChapter) {
	t.Helper()
	ctx := context.Background()

	origRepo := storage.NewOriginalRepo(db)
	origChapterRepo := storage.NewOriginalChapterRepo(db)
	bookRepo := storage.NewTranslatedBookRepo(db)
	repo := storage.NewTranslatedChapterRepo(db)

	o, err := origRepo.Create(ctx, &domain.CreateOriginalParams{Title: "o-" + uuid.NewString(), SourceLang: "zh"})
	if err != nil {
		t.Fatalf("create original: %v", err)
	}
	book, err := bookRepo.Create(ctx, &domain.CreateTranslatedBookParams{OriginalID: o.ID, Title: "b", TargetLang: "ru", Flow: "agent"})
	if err != nil {
		t.Fatalf("create book: %v", err)
	}

	var saved []*domain.TranslatedChapter
	for ord := 1; ord <= 2; ord++ {
		oc, err := origChapterRepo.Upsert(ctx, &domain.CreateOriginalChapterParams{
			OriginalID: o.ID, Ordinal: ord, RawText: "原文。",
		})
		if err != nil {
			t.Fatalf("create original chapter %d: %v", ord, err)
		}
		tc, err := repo.Upsert(ctx, &domain.CreateTranslatedChapterParams{
			TranslatedBookID: book.ID, ChapterID: oc.ID, Ordinal: ord,
			TranslatedChunks: []byte(`[{"text":"Перевод."}]`),
			Source:           domain.ChapterSourceAgent,
		})
		if err != nil {
			t.Fatalf("upsert translated chapter %d: %v", ord, err)
		}
		saved = append(saved, tc)
	}
	return repo, book.ID, saved
}

// §3.14: a fresh row is "never checked" — empty flags, NULL timestamp — and
// SetQualityFlags stores the whole array with its evidence.
func TestQualityFlagsRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)
	repo, _, chapters := qualityFixture(t, db)

	if len(chapters[0].QualityFlags) != 0 {
		t.Fatalf("new row has flags %+v, want none", chapters[0].QualityFlags)
	}
	if chapters[0].QualityCheckedAt != nil {
		t.Fatalf("new row has quality_checked_at %v, want NULL", chapters[0].QualityCheckedAt)
	}

	flags := []domain.QualityFlag{
		{Flag: domain.QualityFlagSummarised, Detail: "the original has 84 paragraphs, you published 23"},
		{Flag: domain.QualityFlagUnfinished, Detail: "перевод обрывается раньше оригинала"},
	}
	if err := repo.SetQualityFlags(ctx, chapters[0].ID, flags); err != nil {
		t.Fatalf("set quality flags: %v", err)
	}

	got, err := repo.GetByID(ctx, chapters[0].ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(got.QualityFlags) != 2 {
		t.Fatalf("flags = %+v, want 2", got.QualityFlags)
	}
	if got.QualityFlags[0].Flag != domain.QualityFlagSummarised || got.QualityFlags[0].Detail != flags[0].Detail {
		t.Errorf("flag[0] = %+v, want %+v", got.QualityFlags[0], flags[0])
	}
	if got.QualityCheckedAt == nil {
		t.Fatal("quality_checked_at is still NULL after a check")
	}

	// A clean re-check replaces the array wholesale.
	if err := repo.SetQualityFlags(ctx, chapters[0].ID, nil); err != nil {
		t.Fatalf("clear via set: %v", err)
	}
	got, err = repo.GetByID(ctx, chapters[0].ID)
	if err != nil {
		t.Fatalf("get after clean re-check: %v", err)
	}
	if len(got.QualityFlags) != 0 {
		t.Fatalf("flags = %+v, want none after a clean re-check", got.QualityFlags)
	}
	if got.QualityCheckedAt == nil {
		t.Fatal("a clean re-check must still stamp quality_checked_at")
	}

	// ClearQualityFlags resets the row to "never checked".
	if err := repo.SetQualityFlags(ctx, chapters[0].ID, flags); err != nil {
		t.Fatalf("set again: %v", err)
	}
	if err := repo.ClearQualityFlags(ctx, chapters[0].ID); err != nil {
		t.Fatalf("clear: %v", err)
	}
	got, err = repo.GetByID(ctx, chapters[0].ID)
	if err != nil {
		t.Fatalf("get after clear: %v", err)
	}
	if len(got.QualityFlags) != 0 || got.QualityCheckedAt != nil {
		t.Fatalf("after clear: flags %+v, checked_at %v — want none/NULL", got.QualityFlags, got.QualityCheckedAt)
	}
}

// A new successful publish (translate/refactor/import all go through Upsert)
// must reset the verdict: the flags described the OLD text.
func TestUpsertResetsQualityFlags(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)
	repo, bookID, chapters := qualityFixture(t, db)

	if err := repo.SetQualityFlags(ctx, chapters[0].ID, []domain.QualityFlag{
		{Flag: domain.QualityFlagSummarised, Detail: "84 vs 23"},
	}); err != nil {
		t.Fatalf("set quality flags: %v", err)
	}

	again, err := repo.Upsert(ctx, &domain.CreateTranslatedChapterParams{
		TranslatedBookID: bookID, ChapterID: chapters[0].ChapterID, Ordinal: chapters[0].Ordinal,
		TranslatedChunks: []byte(`[{"text":"Полный перевод."}]`),
		Source:           domain.ChapterSourceAgent,
	})
	if err != nil {
		t.Fatalf("re-upsert: %v", err)
	}
	if len(again.QualityFlags) != 0 || again.QualityCheckedAt != nil {
		t.Fatalf("re-publish returned flags %+v / checked_at %v, want a reset row", again.QualityFlags, again.QualityCheckedAt)
	}

	got, err := repo.GetByID(ctx, chapters[0].ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if len(got.QualityFlags) != 0 || got.QualityCheckedAt != nil {
		t.Fatalf("stored row keeps flags %+v / checked_at %v after a re-publish", got.QualityFlags, got.QualityCheckedAt)
	}
}

// The "flagged only" filter is server-side: it must list and count exactly the
// chapters that carry at least one flag.
func TestListFlaggedByBook(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)
	repo, bookID, chapters := qualityFixture(t, db)

	if err := repo.SetQualityFlags(ctx, chapters[1].ID, []domain.QualityFlag{
		{Flag: domain.QualityFlagUnfinished, Detail: "обрыв"},
	}); err != nil {
		t.Fatalf("set quality flags: %v", err)
	}
	// A clean check (empty array, stamped) must NOT count as flagged.
	if err := repo.SetQualityFlags(ctx, chapters[0].ID, nil); err != nil {
		t.Fatalf("clean check: %v", err)
	}

	got, err := repo.ListFlaggedByBook(ctx, bookID, domain.SortAsc, 0, 0)
	if err != nil {
		t.Fatalf("list flagged: %v", err)
	}
	if len(got) != 1 || got[0].ID != chapters[1].ID {
		t.Fatalf("flagged = %+v, want only chapter %s", got, chapters[1].ID)
	}
	if len(got[0].QualityFlags) != 1 || got[0].QualityFlags[0].Flag != domain.QualityFlagUnfinished {
		t.Fatalf("flagged chapter carries %+v", got[0].QualityFlags)
	}

	n, err := repo.CountFlaggedByBook(ctx, bookID)
	if err != nil {
		t.Fatalf("count flagged: %v", err)
	}
	if n != 1 {
		t.Fatalf("count flagged = %d, want 1", n)
	}

	none, err := repo.CountFlaggedByBook(ctx, uuid.New())
	if err != nil {
		t.Fatalf("count flagged (unknown book): %v", err)
	}
	if none != 0 {
		t.Fatalf("unknown book has %d flagged chapters", none)
	}
}
