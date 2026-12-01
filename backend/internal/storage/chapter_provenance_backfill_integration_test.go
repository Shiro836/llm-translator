//go:build integration

package storage_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/testdb"
	"github.com/google/uuid"
)

// backfillStatement returns the UP statement of migration 00003 as it will run
// against the live database — read from the migration file itself, so the test
// can never drift from what ships.
func backfillStatement(t *testing.T) string {
	t.Helper()
	_, thisFile, _, _ := runtime.Caller(0)
	path := filepath.Join(filepath.Dir(thisFile), "..", "..", "migrations", "00003_backfill_chapter_provenance.sql")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	body := string(raw)
	start := strings.Index(body, "-- +goose StatementBegin")
	end := strings.Index(body, "-- +goose StatementEnd")
	if start < 0 || end < 0 || end < start {
		t.Fatalf("migration 00003 has no StatementBegin/StatementEnd block")
	}
	stmt := strings.TrimSpace(body[start+len("-- +goose StatementBegin") : end])
	if stmt == "" {
		t.Fatalf("migration 00003 has an empty UP statement")
	}
	return stmt
}

// seedCompletedJob inserts one finished job row. Raw SQL on purpose: the test
// is fabricating HISTORY (a completed job with a chosen completion time), which
// the job repository deliberately does not offer.
func seedCompletedJob(t *testing.T, db *storage.DB, jobType string, bookID, chapterID uuid.UUID, ordinal int, status string, completedAt time.Time) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"translated_book_id": bookID,
		"chapter_id":         chapterID,
		"ordinal":            ordinal,
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	_, err = db.Exec(context.Background(),
		`INSERT INTO jobs (job_type, payload, status, completed_at) VALUES ($1, $2, $3, $4)`,
		jobType, payload, status, completedAt)
	if err != nil {
		t.Fatalf("seed %s job: %v", jobType, err)
	}
}

// §3.21 backfill: the provenance of chapters written before the columns existed
// is DERIVED from the job history — the last completed chapter-writing job of
// each (book, original chapter) pair decides. The endpoint has never been
// switchable, so the book's endpoint is the true historical one; the flow is
// not derivable from the book alone, because one book mixes imported and
// agent-translated chapters and some imports were re-translated later.
func TestBackfillChapterProvenanceFromJobHistory(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)

	origRepo := storage.NewOriginalRepo(db)
	origChapterRepo := storage.NewOriginalChapterRepo(db)
	bookRepo := storage.NewTranslatedBookRepo(db)
	epRepo := storage.NewEndpointRepo(db)
	repo := storage.NewTranslatedChapterRepo(db)

	o, err := origRepo.Create(ctx, &domain.CreateOriginalParams{Title: "o-" + uuid.NewString(), SourceLang: "zh"})
	if err != nil {
		t.Fatalf("create original: %v", err)
	}
	ep, err := epRepo.Create(ctx, &domain.CreateEndpointParams{
		Name: "ep-" + uuid.NewString(), BaseURL: "https://example.invalid/v1", APIKey: "k",
		APIType: "openai", ModelName: "deepseek-v4-flash", MaxOutputTokens: 8192,
	})
	if err != nil {
		t.Fatalf("create endpoint: %v", err)
	}
	book, err := bookRepo.Create(ctx, &domain.CreateTranslatedBookParams{
		OriginalID: o.ID, Title: "b", TargetLang: "ru",
		Flow: domain.FlowHybrid, AgentEndpointID: &ep.ID,
	})
	if err != nil {
		t.Fatalf("create book: %v", err)
	}

	origs := make([]*domain.OriginalChapter, 0, 5)
	for i := 1; i <= 5; i++ {
		oc, err := origChapterRepo.Upsert(ctx, &domain.CreateOriginalChapterParams{
			OriginalID: o.ID, Ordinal: i, RawText: "原文",
		})
		if err != nil {
			t.Fatalf("create original chapter %d: %v", i, err)
		}
		origs = append(origs, oc)
	}

	// Chapters exactly as they exist today: no provenance at all.
	title := "Глава"
	stored := make([]*domain.TranslatedChapter, 0, 5)
	for i, oc := range origs {
		src := domain.ChapterSourceAgent
		if i == 0 || i == 2 {
			src = domain.ChapterSourceImport
		}
		tc, err := repo.Upsert(ctx, &domain.CreateTranslatedChapterParams{
			TranslatedBookID: book.ID, ChapterID: oc.ID, Ordinal: oc.Ordinal,
			TranslatedTitle: &title, TranslatedChunks: []byte(`[{"text":"Текст."}]`),
			Source: src,
		})
		if err != nil {
			t.Fatalf("seed translated chapter %d: %v", oc.Ordinal, err)
		}
		stored = append(stored, tc)
	}

	early := time.Now().Add(-48 * time.Hour)
	late := time.Now().Add(-1 * time.Hour)

	// ch.1 — imported, and a LATER translate attempt that failed: a job that
	// never completed wrote nothing, so it must not decide the provenance.
	seedCompletedJob(t, db, "import_chapter", book.ID, origs[0].ID, 1, domain.JobCompleted, early)
	seedCompletedJob(t, db, "translate_chapter", book.ID, origs[0].ID, 1, "failed", late)
	// ch.2 — translated by the agent stack.
	seedCompletedJob(t, db, "translate_chapter", book.ID, origs[1].ID, 2, domain.JobCompleted, early)
	// ch.3 — imported first, re-translated later: the LAST write wins.
	seedCompletedJob(t, db, "import_chapter", book.ID, origs[2].ID, 3, domain.JobCompleted, early)
	seedCompletedJob(t, db, "translate_chapter", book.ID, origs[2].ID, 3, domain.JobCompleted, late)
	// ch.4 — refactored after a translation.
	seedCompletedJob(t, db, "translate_chapter", book.ID, origs[3].ID, 4, domain.JobCompleted, early)
	seedCompletedJob(t, db, "refactor_chapter", book.ID, origs[3].ID, 4, domain.JobCompleted, late)
	// ch.5 — no job history at all (the file-upload import runs no job).

	if _, err := db.Exec(ctx, backfillStatement(t)); err != nil {
		t.Fatalf("run backfill: %v", err)
	}

	model := ep.ModelName
	hybrid, refactor, imported := domain.ChapterFlowHybrid, domain.ChapterFlowRefactor, domain.ChapterFlowImport

	got, err := repo.GetByBookAndChapter(ctx, book.ID, origs[0].ID)
	if err != nil || got == nil {
		t.Fatalf("reload ch.1: %+v, %v", got, err)
	}
	assertProvenance(t, "ch.1 (imported)", got, nil, nil, &imported)
	// The invariant: the backfill touched the three new columns and nothing else.
	if got.TranslatedTitle == nil || *got.TranslatedTitle != title {
		t.Errorf("ch.1 title = %v, want %q untouched", got.TranslatedTitle, title)
	}
	if got.Source != domain.ChapterSourceImport {
		t.Errorf("ch.1 source = %q, want %q untouched", got.Source, domain.ChapterSourceImport)
	}
	if string(got.TranslatedChunks) != `[{"text": "Текст."}]` && !strings.Contains(string(got.TranslatedChunks), "Текст.") {
		t.Errorf("ch.1 chunks = %s, want them untouched", got.TranslatedChunks)
	}
	if !got.TranslatedAt.Equal(stored[0].TranslatedAt) {
		t.Errorf("ch.1 translated_at = %v, want %v untouched", got.TranslatedAt, stored[0].TranslatedAt)
	}

	got, err = repo.GetByBookAndChapter(ctx, book.ID, origs[1].ID)
	if err != nil || got == nil {
		t.Fatalf("reload ch.2: %+v, %v", got, err)
	}
	assertProvenance(t, "ch.2 (translated)", got, &ep.ID, &model, &hybrid)

	got, err = repo.GetByBookAndChapter(ctx, book.ID, origs[2].ID)
	if err != nil || got == nil {
		t.Fatalf("reload ch.3: %+v, %v", got, err)
	}
	assertProvenance(t, "ch.3 (imported then retranslated)", got, &ep.ID, &model, &hybrid)

	got, err = repo.GetByBookAndChapter(ctx, book.ID, origs[3].ID)
	if err != nil || got == nil {
		t.Fatalf("reload ch.4: %+v, %v", got, err)
	}
	assertProvenance(t, "ch.4 (refactored)", got, &ep.ID, &model, &refactor)

	got, err = repo.GetByBookAndChapter(ctx, book.ID, origs[4].ID)
	if err != nil || got == nil {
		t.Fatalf("reload ch.5: %+v, %v", got, err)
	}
	assertProvenance(t, "ch.5 (no job history)", got, nil, nil, nil)

	// A row that already carries provenance is never re-derived: a second run
	// of the backfill (goose re-runs nothing, but a stamped row must be inert
	// anyway) leaves the explicit stamp alone.
	stampModel := "glm-5.3-flash"
	if _, err := repo.Upsert(ctx, &domain.CreateTranslatedChapterParams{
		TranslatedBookID: book.ID, ChapterID: origs[0].ID, Ordinal: 1,
		TranslatedTitle: &title, TranslatedChunks: []byte(`[{"text":"Текст."}]`),
		Source:                 domain.ChapterSourceAgent,
		TranslatedByEndpointID: &ep.ID, TranslatedByModel: &stampModel, TranslatedByFlow: &refactor,
	}); err != nil {
		t.Fatalf("stamp ch.1: %v", err)
	}
	if _, err := db.Exec(ctx, backfillStatement(t)); err != nil {
		t.Fatalf("re-run backfill: %v", err)
	}
	got, err = repo.GetByBookAndChapter(ctx, book.ID, origs[0].ID)
	if err != nil || got == nil {
		t.Fatalf("reload stamped ch.1: %+v, %v", got, err)
	}
	assertProvenance(t, "ch.1 (already stamped)", got, &ep.ID, &stampModel, &refactor)
}
