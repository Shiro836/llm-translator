//go:build integration

package storage_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/testdb"
	"github.com/google/uuid"
)

// GetByBookAndChapter is what populate_glossary / refactor_chapter use to find
// the translation they must operate on: it must return the row for the
// (book, original chapter) pair and (nil, nil) when there is none.
func TestGetByBookAndChapter(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)

	origRepo := storage.NewOriginalRepo(db)
	origChapterRepo := storage.NewOriginalChapterRepo(db)
	bookRepo := storage.NewTranslatedBookRepo(db)
	repo := storage.NewTranslatedChapterRepo(db)

	o, err := origRepo.Create(ctx, &domain.CreateOriginalParams{Title: "o-" + uuid.NewString(), SourceLang: "zh"})
	if err != nil {
		t.Fatalf("create original: %v", err)
	}
	ch1, err := origChapterRepo.Upsert(ctx, &domain.CreateOriginalChapterParams{OriginalID: o.ID, Ordinal: 1, RawText: "林峰来了。"})
	if err != nil {
		t.Fatalf("create original chapter 1: %v", err)
	}
	ch2, err := origChapterRepo.Upsert(ctx, &domain.CreateOriginalChapterParams{OriginalID: o.ID, Ordinal: 2, RawText: "第二章。"})
	if err != nil {
		t.Fatalf("create original chapter 2: %v", err)
	}
	book, err := bookRepo.Create(ctx, &domain.CreateTranslatedBookParams{OriginalID: o.ID, Title: "b", TargetLang: "ru", Flow: "agent"})
	if err != nil {
		t.Fatalf("create book: %v", err)
	}

	// Nothing translated yet.
	got, err := repo.GetByBookAndChapter(ctx, book.ID, ch1.ID)
	if err != nil {
		t.Fatalf("get (empty): %v", err)
	}
	if got != nil {
		t.Fatalf("got %+v, want nil for an untranslated chapter", got)
	}

	title := "Глава 1"
	saved, err := repo.Upsert(ctx, &domain.CreateTranslatedChapterParams{
		TranslatedBookID: book.ID, ChapterID: ch1.ID, Ordinal: 1,
		TranslatedTitle: &title, TranslatedChunks: []byte(`[{"text":"Линь Фэн пришёл."}]`),
		Source: domain.ChapterSourceAgent,
	})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}

	got, err = repo.GetByBookAndChapter(ctx, book.ID, ch1.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got == nil || got.ID != saved.ID {
		t.Fatalf("got %+v, want row %s", got, saved.ID)
	}
	if got.TranslatedTitle == nil || *got.TranslatedTitle != title {
		t.Errorf("title = %v, want %q", got.TranslatedTitle, title)
	}
	var cs []domain.Chunk
	if err := json.Unmarshal(got.TranslatedChunks, &cs); err != nil {
		t.Fatalf("unmarshal chunks %s: %v", got.TranslatedChunks, err)
	}
	if len(cs) != 1 || cs[0].Text != "Линь Фэн пришёл." {
		t.Errorf("chunks = %+v", cs)
	}

	// Another chapter of the same book is not a match.
	if other, err := repo.GetByBookAndChapter(ctx, book.ID, ch2.ID); err != nil || other != nil {
		t.Errorf("got %+v (err %v), want nil for chapter 2", other, err)
	}
	// Another book is not a match either.
	if other, err := repo.GetByBookAndChapter(ctx, uuid.New(), ch1.ID); err != nil || other != nil {
		t.Errorf("got %+v (err %v), want nil for an unknown book", other, err)
	}
}

// §3.6: translated_chapters.source records provenance. It is written on insert
// and updated on conflict — re-translating an imported chapter turns it back
// into an agent translation, and importing over an agent translation marks it
// as imported.
func TestUpsertChapterSource(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)

	origRepo := storage.NewOriginalRepo(db)
	origChapterRepo := storage.NewOriginalChapterRepo(db)
	bookRepo := storage.NewTranslatedBookRepo(db)
	repo := storage.NewTranslatedChapterRepo(db)

	o, err := origRepo.Create(ctx, &domain.CreateOriginalParams{Title: "o-" + uuid.NewString(), SourceLang: "zh"})
	if err != nil {
		t.Fatalf("create original: %v", err)
	}
	ch, err := origChapterRepo.Upsert(ctx, &domain.CreateOriginalChapterParams{OriginalID: o.ID, Ordinal: 1, RawText: "第一章。"})
	if err != nil {
		t.Fatalf("create original chapter: %v", err)
	}
	book, err := bookRepo.Create(ctx, &domain.CreateTranslatedBookParams{OriginalID: o.ID, Title: "b", TargetLang: "ru", Flow: "agent"})
	if err != nil {
		t.Fatalf("create book: %v", err)
	}

	imported, err := repo.Upsert(ctx, &domain.CreateTranslatedChapterParams{
		TranslatedBookID: book.ID, ChapterID: ch.ID, Ordinal: 1,
		TranslatedChunks: []byte(`[{"text":"Импортированный текст."}]`),
		Source:           domain.ChapterSourceImport,
	})
	if err != nil {
		t.Fatalf("upsert (import): %v", err)
	}
	if imported.Source != domain.ChapterSourceImport {
		t.Fatalf("source = %q, want %q", imported.Source, domain.ChapterSourceImport)
	}

	// Every read path returns the column.
	got, err := repo.GetByID(ctx, imported.ID)
	if err != nil || got == nil {
		t.Fatalf("get by id: %+v, %v", got, err)
	}
	if got.Source != domain.ChapterSourceImport {
		t.Errorf("GetByID source = %q", got.Source)
	}
	list, err := repo.ListByBook(ctx, book.ID, domain.SortAsc, 0, 0)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %+v, %v", list, err)
	}
	if list[0].Source != domain.ChapterSourceImport {
		t.Errorf("ListByBook source = %q", list[0].Source)
	}

	// The agent re-translates the same chapter: the conflict path rewrites it.
	again, err := repo.Upsert(ctx, &domain.CreateTranslatedChapterParams{
		TranslatedBookID: book.ID, ChapterID: ch.ID, Ordinal: 1,
		TranslatedChunks: []byte(`[{"text":"Перевод агента."}]`),
		Source:           domain.ChapterSourceAgent,
	})
	if err != nil {
		t.Fatalf("upsert (agent): %v", err)
	}
	if again.ID != imported.ID {
		t.Fatalf("upsert created a second row (%s vs %s)", again.ID, imported.ID)
	}
	if again.Source != domain.ChapterSourceAgent {
		t.Errorf("source after re-translation = %q, want %q", again.Source, domain.ChapterSourceAgent)
	}

	// The CHECK constraint rejects anything else (no silent third provenance).
	if _, err := repo.Upsert(ctx, &domain.CreateTranslatedChapterParams{
		TranslatedBookID: book.ID, ChapterID: ch.ID, Ordinal: 1,
		TranslatedChunks: []byte(`[{"text":"x"}]`),
		Source:           "human",
	}); err == nil {
		t.Error("upsert accepted an unknown source value")
	}
}

// B-61: populate_glossary re-annotates the chapter it mined, so it needs a
// write that replaces ONLY translated_chunks. Upsert cannot do it — it
// overwrites the source and resets the quality verdict (§3.14).
func TestTranslatedChapterRepoUpdateChunksKeepsFlags(t *testing.T) {
	ctx := context.Background()
	db := testdb.New(t)

	origRepo := storage.NewOriginalRepo(db)
	origChapterRepo := storage.NewOriginalChapterRepo(db)
	bookRepo := storage.NewTranslatedBookRepo(db)
	repo := storage.NewTranslatedChapterRepo(db)

	o, err := origRepo.Create(ctx, &domain.CreateOriginalParams{Title: "o-" + uuid.NewString(), SourceLang: "zh"})
	if err != nil {
		t.Fatalf("create original: %v", err)
	}
	oc, err := origChapterRepo.Upsert(ctx, &domain.CreateOriginalChapterParams{OriginalID: o.ID, Ordinal: 1, RawText: "林峰来了。"})
	if err != nil {
		t.Fatalf("create original chapter: %v", err)
	}
	book, err := bookRepo.Create(ctx, &domain.CreateTranslatedBookParams{OriginalID: o.ID, Title: "b", TargetLang: "ru", Flow: "agent"})
	if err != nil {
		t.Fatalf("create book: %v", err)
	}

	title := "Глава 1"
	saved, err := repo.Upsert(ctx, &domain.CreateTranslatedChapterParams{
		TranslatedBookID: book.ID, ChapterID: oc.ID, Ordinal: 1,
		TranslatedTitle: &title, TranslatedChunks: []byte(`[{"text":"Линь Фэн пришёл."}]`),
		Source: domain.ChapterSourceImport,
	})
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	flags := []domain.QualityFlag{{Flag: domain.QualityFlagCut, Detail: "обрыв в конце"}}
	if err := repo.SetQualityFlags(ctx, saved.ID, flags); err != nil {
		t.Fatalf("set quality flags: %v", err)
	}
	before, err := repo.GetByID(ctx, saved.ID)
	if err != nil || before == nil {
		t.Fatalf("reload before: %+v, %v", before, err)
	}

	annotated := json.RawMessage(`[{"text":"Линь Фэн","glossary_entry_id":null},{"text":" пришёл."}]`)
	if err := repo.UpdateChunks(ctx, saved.ID, annotated); err != nil {
		t.Fatalf("update chunks: %v", err)
	}

	after, err := repo.GetByID(ctx, saved.ID)
	if err != nil || after == nil {
		t.Fatalf("reload after: %+v, %v", after, err)
	}
	var cs []domain.Chunk
	if err := json.Unmarshal(after.TranslatedChunks, &cs); err != nil {
		t.Fatalf("unmarshal chunks %s: %v", after.TranslatedChunks, err)
	}
	if len(cs) != 2 || cs[0].Text != "Линь Фэн" || cs[1].Text != " пришёл." {
		t.Errorf("chunks = %+v, want the annotated ones", cs)
	}
	if after.TranslatedTitle == nil || *after.TranslatedTitle != title {
		t.Errorf("title = %v, want %q untouched", after.TranslatedTitle, title)
	}
	if after.Source != domain.ChapterSourceImport {
		t.Errorf("source = %q, want %q untouched", after.Source, domain.ChapterSourceImport)
	}
	if len(after.QualityFlags) != 1 || after.QualityFlags[0].Flag != domain.QualityFlagCut {
		t.Errorf("quality flags = %+v, want them untouched", after.QualityFlags)
	}
	if after.QualityCheckedAt == nil || before.QualityCheckedAt == nil || !after.QualityCheckedAt.Equal(*before.QualityCheckedAt) {
		t.Errorf("quality_checked_at = %v, want %v untouched", after.QualityCheckedAt, before.QualityCheckedAt)
	}
	if !after.TranslatedAt.Equal(before.TranslatedAt) {
		t.Errorf("translated_at = %v, want %v untouched", after.TranslatedAt, before.TranslatedAt)
	}

	// An unknown row is an error, never a silent no-op.
	if err := repo.UpdateChunks(ctx, uuid.New(), annotated); err == nil {
		t.Error("UpdateChunks on an unknown id returned no error")
	}
}

// §3.21: the Upsert carries the provenance of the write — which endpoint row
// wrote the text, the model that endpoint pointed at at that moment, and the
// flow. A writer that leaves them unset stores NULLs (an honest "unknown",
// which is what every row written before §3.21 holds).
func TestTranslatedChapterProvenanceRoundTrip(t *testing.T) {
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
	ch1, err := origChapterRepo.Upsert(ctx, &domain.CreateOriginalChapterParams{OriginalID: o.ID, Ordinal: 1, RawText: "林峰来了。"})
	if err != nil {
		t.Fatalf("create original chapter 1: %v", err)
	}
	ch2, err := origChapterRepo.Upsert(ctx, &domain.CreateOriginalChapterParams{OriginalID: o.ID, Ordinal: 2, RawText: "第二章。"})
	if err != nil {
		t.Fatalf("create original chapter 2: %v", err)
	}
	book, err := bookRepo.Create(ctx, &domain.CreateTranslatedBookParams{OriginalID: o.ID, Title: "b", TargetLang: "ru", Flow: "agent"})
	if err != nil {
		t.Fatalf("create book: %v", err)
	}
	ep, err := epRepo.Create(ctx, &domain.CreateEndpointParams{
		Name: "ep-" + uuid.NewString(), BaseURL: "https://example.invalid/v1", APIKey: "k",
		APIType: "openai", ModelName: "deepseek-v4-flash", MaxOutputTokens: 8192,
	})
	if err != nil {
		t.Fatalf("create endpoint: %v", err)
	}

	model := "deepseek-v4-flash + qwen-mt-flash"
	flow := domain.ChapterFlowHybrid
	saved, err := repo.Upsert(ctx, &domain.CreateTranslatedChapterParams{
		TranslatedBookID: book.ID, ChapterID: ch1.ID, Ordinal: 1,
		TranslatedChunks:       []byte(`[{"text":"Линь Фэн пришёл."}]`),
		Source:                 domain.ChapterSourceAgent,
		TranslatedByEndpointID: &ep.ID, TranslatedByModel: &model, TranslatedByFlow: &flow,
	})
	if err != nil {
		t.Fatalf("upsert with provenance: %v", err)
	}
	assertProvenance(t, "upsert returned", saved, &ep.ID, &model, &flow)

	got, err := repo.GetByBookAndChapter(ctx, book.ID, ch1.ID)
	if err != nil || got == nil {
		t.Fatalf("reload: %+v, %v", got, err)
	}
	assertProvenance(t, "reload", got, &ep.ID, &model, &flow)

	// A second write with a different provenance replaces it: provenance is
	// always the LAST writer.
	refactorModel := "deepseek-v4-flash"
	refactorFlow := domain.ChapterFlowRefactor
	if _, err := repo.Upsert(ctx, &domain.CreateTranslatedChapterParams{
		TranslatedBookID: book.ID, ChapterID: ch1.ID, Ordinal: 1,
		TranslatedChunks:       []byte(`[{"text":"Линь Фэн явился."}]`),
		Source:                 domain.ChapterSourceAgent,
		TranslatedByEndpointID: &ep.ID, TranslatedByModel: &refactorModel, TranslatedByFlow: &refactorFlow,
	}); err != nil {
		t.Fatalf("re-upsert: %v", err)
	}
	got, err = repo.GetByBookAndChapter(ctx, book.ID, ch1.ID)
	if err != nil || got == nil {
		t.Fatalf("reload after re-upsert: %+v, %v", got, err)
	}
	assertProvenance(t, "after re-upsert", got, &ep.ID, &refactorModel, &refactorFlow)

	// A writer with nothing to say stores NULLs, exactly like a legacy row.
	importFlow := domain.ChapterFlowImport
	if _, err := repo.Upsert(ctx, &domain.CreateTranslatedChapterParams{
		TranslatedBookID: book.ID, ChapterID: ch2.ID, Ordinal: 2,
		TranslatedChunks: []byte(`[{"text":"Вторая глава."}]`),
		Source:           domain.ChapterSourceImport,
		TranslatedByFlow: &importFlow,
	}); err != nil {
		t.Fatalf("upsert import: %v", err)
	}
	got, err = repo.GetByBookAndChapter(ctx, book.ID, ch2.ID)
	if err != nil || got == nil {
		t.Fatalf("reload import: %+v, %v", got, err)
	}
	assertProvenance(t, "import", got, nil, nil, &importFlow)

	// Create (not Upsert) carries it too — the same columns, one code path.
	ch3, err := origChapterRepo.Upsert(ctx, &domain.CreateOriginalChapterParams{OriginalID: o.ID, Ordinal: 3, RawText: "第三章。"})
	if err != nil {
		t.Fatalf("create original chapter 3: %v", err)
	}
	agentFlow := domain.ChapterFlowAgent
	created, err := repo.Create(ctx, &domain.CreateTranslatedChapterParams{
		TranslatedBookID: book.ID, ChapterID: ch3.ID, Ordinal: 3,
		TranslatedChunks:       []byte(`[{"text":"Третья глава."}]`),
		Source:                 domain.ChapterSourceAgent,
		TranslatedByEndpointID: &ep.ID, TranslatedByModel: &refactorModel, TranslatedByFlow: &agentFlow,
	})
	if err != nil {
		t.Fatalf("create with provenance: %v", err)
	}
	assertProvenance(t, "create", created, &ep.ID, &refactorModel, &agentFlow)

	// ON DELETE SET NULL: deleting the endpoint must never delete a chapter
	// the user reads — the model snapshot is what survives it.
	if err := epRepo.Delete(ctx, ep.ID); err != nil {
		t.Fatalf("delete endpoint: %v", err)
	}
	got, err = repo.GetByBookAndChapter(ctx, book.ID, ch3.ID)
	if err != nil || got == nil {
		t.Fatalf("reload after endpoint delete: %+v, %v", got, err)
	}
	if got.TranslatedByEndpointID != nil {
		t.Errorf("endpoint id = %v, want nil after the endpoint row was deleted", got.TranslatedByEndpointID)
	}
	if got.TranslatedByModel == nil || *got.TranslatedByModel != refactorModel {
		t.Errorf("model snapshot = %v, want %q to survive the endpoint deletion", got.TranslatedByModel, refactorModel)
	}
}

func assertProvenance(t *testing.T, what string, c *domain.TranslatedChapter, epID *uuid.UUID, model, flow *string) {
	t.Helper()
	switch {
	case epID == nil && c.TranslatedByEndpointID != nil:
		t.Errorf("%s: endpoint id = %v, want nil", what, c.TranslatedByEndpointID)
	case epID != nil && (c.TranslatedByEndpointID == nil || *c.TranslatedByEndpointID != *epID):
		t.Errorf("%s: endpoint id = %v, want %v", what, c.TranslatedByEndpointID, *epID)
	}
	switch {
	case model == nil && c.TranslatedByModel != nil:
		t.Errorf("%s: model = %v, want nil", what, c.TranslatedByModel)
	case model != nil && (c.TranslatedByModel == nil || *c.TranslatedByModel != *model):
		t.Errorf("%s: model = %v, want %q", what, c.TranslatedByModel, *model)
	}
	switch {
	case flow == nil && c.TranslatedByFlow != nil:
		t.Errorf("%s: flow = %v, want nil", what, c.TranslatedByFlow)
	case flow != nil && (c.TranslatedByFlow == nil || *c.TranslatedByFlow != *flow):
		t.Errorf("%s: flow = %v, want %q", what, c.TranslatedByFlow, *flow)
	}
}
