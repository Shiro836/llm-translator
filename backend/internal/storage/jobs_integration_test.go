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

// B-23: the guard against a second job for the same chapter is not per job
// type — a translate, a refactor, a glossary population and a site import all
// write the same (translated_book_id, ordinal), so one active job of ANY
// chapter-scoped type must block the others.
func TestJobRepoActiveOrdinalsForBook(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)
	repo := storage.NewJobRepo(db)

	bookID := uuid.New()
	otherBook := uuid.New()

	create := func(jobType string, bookID uuid.UUID, ordinal int) *domain.Job {
		t.Helper()
		j, err := repo.Create(ctx, &domain.CreateJobParams{
			JobType: jobType,
			Label:   jobType,
			Payload: map[string]any{"translated_book_id": bookID.String(), "ordinal": ordinal},
		}, nil)
		if err != nil {
			t.Fatalf("create %s ch.%d: %v", jobType, ordinal, err)
		}
		return j
	}

	claim := func(what string) *domain.Job {
		t.Helper()
		j, err := repo.Claim(ctx, "worker-1")
		if err != nil {
			t.Fatalf("claim %s: %v", what, err)
		}
		if j == nil || j.Status != domain.JobRunning {
			t.Fatalf("claimed job for %s = %+v, want a running one", what, j)
		}
		return j
	}

	// Terminal jobs never block anything (claimed first, one at a time, so
	// Claim can only pick the job just created).
	done := create("translate_chapter", bookID, 6)
	if got := claim("completed"); got.ID != done.ID {
		t.Fatalf("claimed %s, want the completed candidate", got.ID)
	}
	if _, err := repo.Complete(ctx, done.ID); err != nil {
		t.Fatalf("complete: %v", err)
	}
	failed := create("refactor_chapter", bookID, 7)
	if got := claim("failed"); got.ID != failed.ID {
		t.Fatalf("claimed %s, want the failed candidate", got.ID)
	}
	if err := repo.Fail(ctx, failed.ID, "permanent", "nope"); err != nil {
		t.Fatalf("fail: %v", err)
	}
	cancelled := create("import_chapter", bookID, 8)
	if err := repo.Cancel(ctx, cancelled.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	// ch.1 is being translated right now (claimed → running).
	runningJob := create("translate_chapter", bookID, 1)
	if got := claim("running"); got.ID != runningJob.ID {
		t.Fatalf("claimed %s, want the running candidate", got.ID)
	}

	// Pending / blocked jobs of the other chapter-scoped types.
	create("refactor_chapter", bookID, 2)
	create("populate_glossary", bookID, 3)
	create("import_chapter", bookID, 4)

	blocked, err := repo.Create(ctx, &domain.CreateJobParams{
		JobType: "translate_chapter",
		Label:   "blocked",
		Payload: map[string]any{"translated_book_id": bookID.String(), "ordinal": 5},
		HasDeps: true,
	}, nil)
	if err != nil {
		t.Fatalf("create blocked: %v", err)
	}
	if blocked.Status != domain.JobBlocked {
		t.Fatalf("blocked job status = %q", blocked.Status)
	}

	// A job type that is not chapter-scoped must not be counted…
	create("fetch_chapter", bookID, 9)
	// …and neither must another book's jobs.
	create("translate_chapter", otherBook, 1)

	got, err := repo.ActiveOrdinalsForBook(ctx, bookID)
	if err != nil {
		t.Fatalf("active ordinals: %v", err)
	}
	want := map[int]bool{1: true, 2: true, 3: true, 4: true, 5: true}
	if len(got) != len(want) {
		t.Fatalf("active ordinals = %v, want %v", got, want)
	}
	for ord := range want {
		if !got[ord] {
			t.Errorf("ordinal %d missing from %v", ord, got)
		}
	}

	other, err := repo.ActiveOrdinalsForBook(ctx, otherBook)
	if err != nil {
		t.Fatalf("active ordinals (other book): %v", err)
	}
	if len(other) != 1 || !other[1] {
		t.Fatalf("other book's active ordinals = %v, want {1}", other)
	}

	empty, err := repo.ActiveOrdinalsForBook(ctx, uuid.New())
	if err != nil {
		t.Fatalf("active ordinals (unknown book): %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("unknown book has active ordinals %v", empty)
	}
}

// §3.14: check_quality is read-only — it judges what already landed and never
// writes the chapter — so it must NOT hold the ordinal. A quality check
// running on ch.1 may not stop the user from re-translating ch.1.
func TestJobRepoActiveOrdinalsIgnoresCheckQuality(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)
	repo := storage.NewJobRepo(db)

	bookID := uuid.New()
	if _, err := repo.Create(ctx, &domain.CreateJobParams{
		JobType: "check_quality",
		Label:   "Check ch.1",
		Payload: map[string]any{"translated_book_id": bookID.String(), "ordinal": 1},
	}, nil); err != nil {
		t.Fatalf("create check_quality: %v", err)
	}
	if _, err := repo.Create(ctx, &domain.CreateJobParams{
		JobType: "translate_chapter",
		Label:   "Ch.2",
		Payload: map[string]any{"translated_book_id": bookID.String(), "ordinal": 2},
	}, nil); err != nil {
		t.Fatalf("create translate_chapter: %v", err)
	}

	got, err := repo.ActiveOrdinalsForBook(ctx, bookID)
	if err != nil {
		t.Fatalf("active ordinals: %v", err)
	}
	if got[1] {
		t.Errorf("ch.1 counts as busy because of a check_quality job: %v", got)
	}
	if !got[2] {
		t.Errorf("ch.2 (translate_chapter) is not busy: %v", got)
	}
}
