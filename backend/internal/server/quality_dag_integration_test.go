//go:build integration

// §3.14, live: the DAG shape the translate start enqueues, driven through the
// real jobs repo against a real Postgres. The unit tests
// (TestStartTranslationChainsQualityCheck) assert the *declared* shape; this
// one asserts what the shape MEANS when Claim/Complete/promoteDependents run
// it: a chapter's quality check never sits on the critical path of the next
// chapter's translation.
package server_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/server"
	"github.com/forsen/llm_translator/internal/service"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/testdb"
	"github.com/google/uuid"
)

func TestTranslateBatchRunsQualityChecksOffTheCriticalPath(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)
	jobRepo := storage.NewJobRepo(db)
	jobsSvc := service.NewJobService(db, jobRepo, storage.NewBatchRepo(db))

	bookID := uuid.New()
	chapters := []*domain.OriginalChapter{
		{ID: uuid.New(), Ordinal: 1},
		{ID: uuid.New(), Ordinal: 2},
		{ID: uuid.New(), Ordinal: 3},
	}

	// The SAME builder the HTTP handler uses — the shape under test must not
	// be re-implemented here.
	params := server.TranslateBatch("Translate: e2e ch.1-3", bookID, chapters, server.TranslateOptions{})
	_, jobs, err := jobsSvc.EnqueueBatch(ctx, params)
	if err != nil {
		t.Fatalf("enqueue batch: %v", err)
	}
	if len(jobs) != 6 {
		t.Fatalf("batch has %d jobs, want 6 (3 translate + 3 check)", len(jobs))
	}
	translate := map[int]*domain.Job{}
	check := map[int]*domain.Job{}
	for i, j := range jobs {
		ordinal := (i / 2) + 1
		switch j.JobType {
		case "translate_chapter":
			translate[ordinal] = j
		case "check_quality":
			check[ordinal] = j
		default:
			t.Fatalf("job %d has type %q, want translate_chapter or check_quality", i, j.JobType)
		}
	}
	if len(translate) != 3 || len(check) != 3 {
		t.Fatalf("got %d translate and %d check jobs, want 3 and 3", len(translate), len(check))
	}

	status := func(what string, id uuid.UUID) string {
		t.Helper()
		s, err := jobRepo.GetStatus(ctx, id)
		if err != nil {
			t.Fatalf("status of %s: %v", what, err)
		}
		return s
	}
	wantStatus := func(what string, id uuid.UUID, want string) {
		t.Helper()
		if got := status(what, id); got != want {
			t.Errorf("%s is %q, want %q", what, got, want)
		}
	}
	claim := func(what string) *domain.Job {
		t.Helper()
		j, err := jobRepo.Claim(ctx, "worker-"+what)
		if err != nil {
			t.Fatalf("claim (%s): %v", what, err)
		}
		return j
	}
	complete := func(what string, id uuid.UUID) {
		t.Helper()
		ok, err := jobRepo.Complete(ctx, id)
		if err != nil {
			t.Fatalf("complete %s: %v", what, err)
		}
		if !ok {
			t.Fatalf("complete %s: the job was not running", what)
		}
	}

	// 1. Only ch.1's translate is runnable at the start.
	wantStatus("translate ch.1", translate[1].ID, domain.JobPending)
	for _, ord := range []int{2, 3} {
		wantStatus(fmt.Sprintf("translate ch.%d", ord), translate[ord].ID, domain.JobBlocked)
	}
	for ord := 1; ord <= 3; ord++ {
		wantStatus(fmt.Sprintf("check ch.%d", ord), check[ord].ID, domain.JobBlocked)
	}
	first := claim("first")
	if first == nil || first.ID != translate[1].ID {
		t.Fatalf("first claimable job = %v, want translate ch.1 (%s)", first, translate[1].ID)
	}
	if extra := claim("second"); extra != nil {
		t.Fatalf("a second job (%s %s) was claimable before ch.1 finished", extra.JobType, extra.ID)
	}

	// 2. Finishing translate ch.1 releases BOTH its check AND translate ch.2 —
	// they are siblings, not a chain.
	complete("translate ch.1", translate[1].ID)
	wantStatus("check ch.1", check[1].ID, domain.JobPending)
	wantStatus("translate ch.2", translate[2].ID, domain.JobPending)

	claimed := map[uuid.UUID]string{}
	for i := 0; i < 2; i++ {
		j := claim("round2")
		if j == nil {
			t.Fatalf("only %d job(s) claimable after ch.1; want check ch.1 and translate ch.2 together", i)
		}
		claimed[j.ID] = j.JobType
	}
	if claimed[check[1].ID] != "check_quality" || claimed[translate[2].ID] != "translate_chapter" {
		t.Fatalf("claimed %v, want check ch.1 (%s) and translate ch.2 (%s) running concurrently",
			claimed, check[1].ID, translate[2].ID)
	}

	// 3. Completing translate ch.2 while check ch.1 is STILL running is
	// allowed, and it releases translate ch.3 — a check never gates the next
	// chapter.
	complete("translate ch.2", translate[2].ID)
	wantStatus("check ch.1", check[1].ID, domain.JobRunning)
	wantStatus("check ch.2", check[2].ID, domain.JobPending)
	wantStatus("translate ch.3", translate[3].ID, domain.JobPending)

	for i := 0; i < 2; i++ {
		j := claim("round3")
		if j == nil {
			t.Fatalf("only %d job(s) claimable after ch.2; want check ch.2 and translate ch.3", i)
		}
		claimed[j.ID] = j.JobType
	}
	if claimed[translate[3].ID] != "translate_chapter" {
		t.Fatalf("translate ch.3 was not claimable while checks ch.1/ch.2 are running (claimed %v)", claimed)
	}

	// 4. And the last translate can finish with every check still in flight.
	complete("translate ch.3", translate[3].ID)
	wantStatus("check ch.1", check[1].ID, domain.JobRunning)
	wantStatus("check ch.2", check[2].ID, domain.JobRunning)
	wantStatus("check ch.3", check[3].ID, domain.JobPending)

	// 5. B-23's other half: a check_quality job does NOT hold its ordinal, so
	// the chapter can be re-translated while the check is still running.
	active, err := jobRepo.ActiveOrdinalsForBook(ctx, bookID)
	if err != nil {
		t.Fatalf("active ordinals: %v", err)
	}
	if len(active) != 0 {
		t.Errorf("check_quality jobs hold ordinals %v — a check must never block a re-translate", active)
	}
}
