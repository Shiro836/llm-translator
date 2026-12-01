//go:build integration

package jobs

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/forsen/llm_translator/internal/queue"
	"github.com/forsen/llm_translator/internal/service"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/testdb"
	"github.com/forsen/llm_translator/internal/transfetcher"
	"github.com/google/uuid"
)

// translationsByChapter answers only for the original chapter the translation
// is really attached to — so a check aimed at the wrong ordinal cannot pass by
// accident.
type translationsByChapter struct {
	byChapter map[uuid.UUID]*domain.TranslatedChapter
	flagged   []uuid.UUID
}

func (f *translationsByChapter) GetByBookAndChapter(_ context.Context, _, chapterID uuid.UUID) (*domain.TranslatedChapter, error) {
	return f.byChapter[chapterID], nil
}

func (f *translationsByChapter) SetQualityFlags(_ context.Context, id uuid.UUID, _ []domain.QualityFlag) error {
	f.flagged = append(f.flagged, id)
	return nil
}

// originalsByID serves the original chapters of the book by id.
type originalsByID struct {
	byID map[uuid.UUID]*domain.OriginalChapter
}

func (f *originalsByID) GetByID(_ context.Context, id uuid.UUID) (*domain.OriginalChapter, error) {
	return f.byID[id], nil
}

// B-56, end to end over a real batch: an import batch is enqueued with the
// ordinal the preview guessed (7), the import job aligns the chapter to 8 and
// stores it there, and the `check_quality` sibling — whose payload was written
// before any of that — must end up checking ordinal 8, not fail with "ch.7 has
// no translation to check".
func TestImportChapterRetargetsQualityCheckOverRealBatch(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)

	jobRepo := storage.NewJobRepo(db)
	batchRepo := storage.NewBatchRepo(db)
	jobsSvc := service.NewJobService(db, jobRepo, batchRepo)

	bookID := uuid.New()
	originalID := uuid.New()
	endpointID := uuid.New()

	// Original chapters 5..10; the preview guessed ordinal 7, the aligner will
	// pick 8.
	originals := newOrdinalOriginals(5, 6, 7, 8, 9, 10)
	guessed := originals.byOrdinal[7]
	aligned := originals.byOrdinal[8]

	// The batch the site import builds: one import_chapter, one check_quality
	// hanging off it (§3.14).
	b := queue.NewBatch("Import: test ch.7-7")
	imp := b.Add("import_chapter", "Import ch.7", ImportChapterPayload{
		TranslatedBookID: bookID,
		ChapterID:        guessed.ID,
		Ordinal:          7,
		SiteNumber:       7,
		URL:              "https://ifreedom.su/book/glava-7-x/",
		SiteID:           "ifreedom",
		Align:            true,
	})
	b.Add("check_quality", "Check ch.7", map[string]any{
		"translated_book_id": bookID,
		"chapter_id":         guessed.ID,
		"ordinal":            7,
	}).After(imp)

	_, created, err := jobsSvc.EnqueueBatch(ctx, b.Params())
	if err != nil {
		t.Fatalf("enqueue batch: %v", err)
	}
	if len(created) != 2 {
		t.Fatalf("created %d jobs, want 2", len(created))
	}
	importJob, checkJob := created[0], created[1]

	// ---- run the import, which aligns 7 → 8 ----

	site := &fakeTransSite{chapter: &transfetcher.Chapter{
		Title: "Глава 7. Наследие", Text: "Первый абзац перевода.\n\nПоследний абзац перевода.",
	}}
	registry := transfetcher.NewRegistry()
	registry.Register(site)

	stored := &fakeImporter{}
	alignLLM := &fakeSeqLLM{answers: []string{`[{"ru":7,"cn":8,"quality":"ok","cut":false,"note":""}]`}}

	importHandler := ImportChapterHandler(ImportChapterDeps{
		Sites:     registry,
		Cookies:   SiteCookies{"ifreedom": "session=abc"},
		Chapters:  stored,
		Quality:   &fakeQualityWriter{},
		Originals: originals,
		Books: &fakeBooks{book: &domain.TranslatedBook{
			ID: bookID, OriginalID: originalID, AgentEndpointID: &endpointID,
		}},
		Endpoints:  &fakeEndpoints{ep: &domain.LLMEndpoint{ID: endpointID, MaxOutputTokens: 2048}},
		NewLLM:     func(*domain.LLMEndpoint) (llmclient.Client, error) { return alignLLM, nil },
		Dependents: jobRepo,
		Bus:        &fakeBus{},
	})
	if err := importHandler(ctx, importJob); err != nil {
		t.Fatalf("import job: %v", err)
	}
	if len(stored.got) != 1 || stored.got[0].Ordinal != 8 || stored.got[0].ChapterID != aligned.ID {
		t.Fatalf("stored %+v, want the chapter at ordinal 8", stored.got)
	}

	// ---- the sibling's payload must now point at ordinal 8 ----

	reloaded, err := jobRepo.GetByID(ctx, checkJob.ID)
	if err != nil {
		t.Fatalf("reload check job: %v", err)
	}
	var checkPayload CheckQualityPayload
	if err := json.Unmarshal(reloaded.Payload, &checkPayload); err != nil {
		t.Fatalf("check payload: %v (raw %s)", err, reloaded.Payload)
	}
	if checkPayload.Ordinal != 8 {
		t.Fatalf("check_quality ordinal = %d, want the ordinal the import stored (8)", checkPayload.Ordinal)
	}
	if checkPayload.ChapterID != aligned.ID {
		t.Fatalf("check_quality chapter_id = %v, want the aligned original chapter %v", checkPayload.ChapterID, aligned.ID)
	}
	if checkPayload.TranslatedBookID != bookID {
		t.Fatalf("check_quality book = %v, want %v (the merge must not touch the rest)", checkPayload.TranslatedBookID, bookID)
	}

	// ---- and running it really checks ordinal 8 ----

	translatedID := uuid.New()
	trans := &translationsByChapter{byChapter: map[uuid.UUID]*domain.TranslatedChapter{
		aligned.ID: {
			ID: translatedID, TranslatedBookID: bookID, ChapterID: aligned.ID, Ordinal: 8,
			TranslatedChunks: mustChunks(t, "Первый абзац перевода.\n\nПоследний абзац перевода."),
			Source:           domain.ChapterSourceImport,
		},
	}}
	checkLLM := &fakeSeqLLM{answers: []string{`{"cut":false,"note":""}`}}
	bus := &fakeBus{}

	checkHandler := CheckQualityHandler(CheckQualityDeps{
		Translations: trans,
		Originals:    &originalsByID{byID: map[uuid.UUID]*domain.OriginalChapter{aligned.ID: aligned, guessed.ID: guessed}},
		Books: &fakeBooks{book: &domain.TranslatedBook{
			ID: bookID, OriginalID: originalID, AgentEndpointID: &endpointID,
		}},
		Sources:   &fakeSources{original: &domain.Original{ID: originalID, SourceLang: "zh"}},
		Endpoints: &fakeEndpoints{ep: &domain.LLMEndpoint{ID: endpointID, MaxOutputTokens: 2048}},
		NewLLM:    func(*domain.LLMEndpoint) (llmclient.Client, error) { return checkLLM, nil },
		Bus:       bus,
	})
	if err := checkHandler(ctx, reloaded); err != nil {
		t.Fatalf("check_quality job: %v", err)
	}
	if len(bus.events) == 0 {
		t.Fatal("the quality check published nothing")
	}
	data, ok := bus.events[0].Data.(map[string]any)
	if !ok {
		t.Fatalf("event data = %T", bus.events[0].Data)
	}
	if data["ordinal"] != 8 {
		t.Fatalf("the quality check ran on ordinal %v, want 8", data["ordinal"])
	}
}

// Only the dependents of THAT job, and only of the named type, are re-pointed.
func TestRetargetChapterDependentsScope(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)

	jobRepo := storage.NewJobRepo(db)
	batchRepo := storage.NewBatchRepo(db)
	jobsSvc := service.NewJobService(db, jobRepo, batchRepo)

	bookID := uuid.New()
	oldChapter := uuid.New()
	newChapter := uuid.New()

	b := queue.NewBatch("two imports")
	first := b.Add("import_chapter", "Import ch.7", map[string]any{"ordinal": 7})
	b.Add("check_quality", "Check ch.7", map[string]any{
		"translated_book_id": bookID, "chapter_id": oldChapter, "ordinal": 7,
	}).After(first)
	second := b.Add("import_chapter", "Import ch.8", map[string]any{"ordinal": 8})
	b.Add("check_quality", "Check ch.8", map[string]any{
		"translated_book_id": bookID, "chapter_id": oldChapter, "ordinal": 8,
	}).After(second)
	// A dependent of another type must not be touched.
	b.Add("translate_chapter", "Translate ch.9", map[string]any{
		"translated_book_id": bookID, "chapter_id": oldChapter, "ordinal": 9,
	}).After(first)

	_, created, err := jobsSvc.EnqueueBatch(ctx, b.Params())
	if err != nil {
		t.Fatalf("enqueue batch: %v", err)
	}

	n, err := jobRepo.RetargetChapterDependents(ctx, created[0].ID, "check_quality", newChapter, 42)
	if err != nil {
		t.Fatalf("retarget: %v", err)
	}
	if n != 1 {
		t.Fatalf("retargeted %d jobs, want 1", n)
	}

	want := map[int]struct {
		chapter uuid.UUID
		ordinal int
	}{
		1: {newChapter, 42}, // the check of the first import
		3: {oldChapter, 8},  // the check of the second import
		4: {oldChapter, 9},  // a dependent of another type
	}
	for idx, w := range want {
		job, err := jobRepo.GetByID(ctx, created[idx].ID)
		if err != nil {
			t.Fatalf("reload job %d: %v", idx, err)
		}
		var got CheckQualityPayload
		if err := json.Unmarshal(job.Payload, &got); err != nil {
			t.Fatalf("payload of job %d: %v (%s)", idx, err, job.Payload)
		}
		if got.ChapterID != w.chapter || got.Ordinal != w.ordinal {
			t.Errorf("job %d (%s) = chapter %v ordinal %d, want chapter %v ordinal %d",
				idx, created[idx].JobType, got.ChapterID, got.Ordinal, w.chapter, w.ordinal)
		}
		if got.TranslatedBookID != bookID {
			t.Errorf("job %d lost its book id", idx)
		}
	}

	// A job nothing depends on is a no-op, not an error.
	n, err = jobRepo.RetargetChapterDependents(ctx, created[1].ID, "check_quality", newChapter, 42)
	if err != nil {
		t.Fatalf("retarget (no dependents): %v", err)
	}
	if n != 0 {
		t.Fatalf("retargeted %d jobs for a job with no dependents", n)
	}
}

func mustChunks(t *testing.T, text string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal([]domain.Chunk{{Text: text}})
	if err != nil {
		t.Fatalf("marshal chunks: %v", err)
	}
	return b
}
