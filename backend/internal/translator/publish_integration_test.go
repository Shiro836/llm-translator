//go:build integration

package translator

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/testdb"
	"github.com/google/uuid"
)

// §3.15 against a real database: the chapter and the glossary entries its
// chunks reference must become visible in ONE transaction, and nothing may
// survive a failure. The fakes cannot prove that — only Postgres can.

type dbFixture struct {
	db        *storage.DB
	deps      Deps
	glossary  *storage.GlossaryRepo
	chapters  *storage.TranslatedChapterRepo
	llm       *fakeLLM
	book      *domain.TranslatedBook
	chapter   *domain.OriginalChapter
	autoGloss *domain.Glossary
}

// failingChapterStore wraps the real repo and fails the write, to make the
// transaction roll back after the glossary was promoted inside it.
type failingChapterStore struct {
	TranslatedChapterStore
	err error
}

func (f *failingChapterStore) Upsert(context.Context, *domain.CreateTranslatedChapterParams) (*domain.TranslatedChapter, error) {
	return nil, f.err
}

func newDBFixture(t *testing.T) *dbFixture {
	t.Helper()
	ctx := context.Background()
	db := testdb.New(t)

	originals := storage.NewOriginalRepo(db)
	chapters := storage.NewOriginalChapterRepo(db)
	books := storage.NewTranslatedBookRepo(db)
	glossaries := storage.NewGlossaryRepo(db)
	endpoints := storage.NewEndpointRepo(db)
	translated := storage.NewTranslatedChapterRepo(db)

	orig, err := originals.Create(ctx, &domain.CreateOriginalParams{Title: "o-" + uuid.NewString(), SourceLang: "zh"})
	if err != nil {
		t.Fatalf("create original: %v", err)
	}
	title := "第1章"
	ch, err := chapters.Upsert(ctx, &domain.CreateOriginalChapterParams{
		OriginalID: orig.ID, Ordinal: 1, Title: &title, RawText: "林峰来了。",
	})
	if err != nil {
		t.Fatalf("create chapter: %v", err)
	}
	ep, err := endpoints.Create(ctx, &domain.CreateEndpointParams{
		Name: "agent-" + uuid.NewString(), BaseURL: "http://localhost", APIKey: "x",
		APIType: "openai", ModelName: "m", MaxOutputTokens: 4096, MaxConcurrent: 1,
	})
	if err != nil {
		t.Fatalf("create endpoint: %v", err)
	}
	book, err := books.Create(ctx, &domain.CreateTranslatedBookParams{
		OriginalID: orig.ID, Title: "b", TargetLang: "ru", Flow: FlowAgent, AgentEndpointID: &ep.ID,
	})
	if err != nil {
		t.Fatalf("create book: %v", err)
	}
	g, err := glossaries.Create(ctx, &domain.CreateGlossaryParams{
		Name: "auto-" + uuid.NewString(), SourceLang: "zh", TargetLang: "ru", IsAuto: true,
	})
	if err != nil {
		t.Fatalf("create glossary: %v", err)
	}
	if err := glossaries.AttachToBook(ctx, g.ID, book.ID, domain.GlossaryRoleAuto); err != nil {
		t.Fatalf("attach glossary: %v", err)
	}

	f := &dbFixture{
		db: db, glossary: glossaries, chapters: translated,
		llm: &fakeLLM{}, book: book, chapter: ch, autoGloss: g,
	}
	f.deps = Deps{
		Endpoints:          endpoints,
		Books:              books,
		Originals:          originals,
		Chapters:           chapters,
		TranslatedChapters: translated,
		Glossaries:         glossaries,
		Logs:               storage.NewTranslationLogRepo(db),
		Bus:                events.NewBus(),
		NewLLM:             func(*domain.LLMEndpoint) (llmclient.Client, error) { return f.llm, nil },
		NewMT:              func(*domain.LLMEndpoint) MTClient { return &fakeMT{} },
		Tx: func(ctx context.Context, fn func(context.Context) error) error {
			return storage.Tx(ctx, db, fn)
		},
	}
	return f
}

func (f *dbFixture) job(t *testing.T) *domain.Job {
	t.Helper()
	payload, err := json.Marshal(TranslateChapterPayload{
		TranslatedBookID: f.book.ID, ChapterID: f.chapter.ID, Ordinal: 1,
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return &domain.Job{ID: uuid.New(), JobType: "translate_chapter", Payload: payload}
}

// The happy path: after the run the chapter is there AND the entry it
// references is committed — no window in which the chapter points at an
// invisible entry.
func TestPublishUnit_ChapterAndGlossaryLandTogether(t *testing.T) {
	f := newDBFixture(t)
	ctx := context.Background()
	f.llm.turns = []scriptedTurn{
		proposeTurn("林峰", "Линь Фэн"),
		publishTurn("Глава 1", "<G1:0>Линь Фэн</G1> пришёл."),
	}
	job := f.job(t)
	if err := TranslateChapterHandler(f.deps)(ctx, job); err != nil {
		t.Fatalf("run: %v", err)
	}

	entries, err := f.glossary.ListEntries(ctx, f.autoGloss.ID)
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}
	if len(entries) != 1 || entries[0].DraftJobID != nil {
		t.Fatalf("committed entries = %+v, want exactly one promoted entry", entries)
	}
	saved, err := f.chapters.GetByBookAndChapter(ctx, f.book.ID, f.chapter.ID)
	if err != nil || saved == nil {
		t.Fatalf("chapter not saved: %v", err)
	}
	if !refersTo(decodeChunks(saved.TranslatedChunks), entries[0].ID) {
		t.Errorf("chunks do not reference the committed entry")
	}
	if n, _ := f.glossary.CountDrafts(ctx, job.ID); n != 0 {
		t.Errorf("drafts left after a successful publish = %d", n)
	}
}

// A failure inside the publish transaction: neither the chapter nor the
// entries exist afterwards — the promote is rolled back and the handler's
// cleanup removes the drafts.
func TestPublishUnit_FailureInsideTheTransactionLeavesNeither(t *testing.T) {
	f := newDBFixture(t)
	ctx := context.Background()
	boom := errors.New("chapter write exploded")
	f.deps.TranslatedChapters = &failingChapterStore{TranslatedChapterStore: f.chapters, err: boom}
	f.llm.turns = []scriptedTurn{
		proposeTurn("林峰", "Линь Фэн"),
		publishTurn("Глава 1", "<G1:0>Линь Фэн</G1> пришёл."),
	}
	job := f.job(t)
	if err := TranslateChapterHandler(f.deps)(ctx, job); err == nil {
		t.Fatal("expected the run to fail")
	}

	entries, err := f.glossary.ListEntries(ctx, f.autoGloss.ID)
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("committed entries = %+v, want none", entries)
	}
	if n, _ := f.glossary.CountDrafts(ctx, job.ID); n != 0 {
		t.Errorf("drafts left = %d, want 0", n)
	}
	saved, err := f.chapters.GetByBookAndChapter(ctx, f.book.ID, f.chapter.ID)
	if err != nil {
		t.Fatalf("load chapter: %v", err)
	}
	if saved != nil {
		t.Errorf("chapter was saved although the transaction failed")
	}
}

// Drafts of a crashed earlier attempt of the SAME job id are removed before the
// new attempt stages anything, so they cannot ride along on its commit.
func TestPublishUnit_StartOfJobCleanupRemovesLeftovers(t *testing.T) {
	f := newDBFixture(t)
	ctx := context.Background()
	job := f.job(t)

	// Leftover from a process that died mid-run.
	cat := domain.CategoryCharacter
	if _, err := f.glossary.CreateEntry(ctx, &domain.CreateGlossaryEntryParams{
		GlossaryID: f.autoGloss.ID, TermOriginal: "楚枫", TermTranslated: "Чу Фэн", Category: &cat,
		Singular: decl("Чу Фэн"), AutoGenerated: true, DraftJobID: &job.ID,
	}); err != nil {
		t.Fatalf("seed leftover draft: %v", err)
	}

	f.llm.turns = []scriptedTurn{publishTurn("Глава 1", "Линь Фэн пришёл.")}
	if err := TranslateChapterHandler(f.deps)(ctx, job); err != nil {
		t.Fatalf("run: %v", err)
	}
	entries, err := f.glossary.ListEntries(ctx, f.autoGloss.ID)
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("committed entries = %+v, want none — the leftover draft must not be promoted", entries)
	}
}

// The conflict rule end to end: another job commits the term while this one is
// running, so the chapter's chunk reference is remapped onto the committed row
// and no duplicate entry appears.
func TestPublishUnit_ConflictingDraftIsRemappedOntoTheCommittedEntry(t *testing.T) {
	f := newDBFixture(t)
	ctx := context.Background()
	f.llm.turns = []scriptedTurn{
		proposeTurn("林峰", "Лин Фен"),
		publishTurn("Глава 1", "<G1:0>Лин Фен</G1> пришёл."),
	}
	job := f.job(t)

	// The other job commits 林峰 after this run proposed it (its own draft is
	// invisible to that job) but before this run publishes.
	f.llm.beforeTurn = func(n int) {
		if n != 2 {
			return
		}
		cat := domain.CategoryCharacter
		if _, err := f.glossary.CreateEntry(ctx, &domain.CreateGlossaryEntryParams{
			GlossaryID: f.autoGloss.ID, TermOriginal: "林峰", TermTranslated: "Линь Фэн", Category: &cat,
			Singular: decl("Линь Фэн"), AutoGenerated: true,
		}); err != nil {
			t.Errorf("competing commit: %v", err)
		}
	}

	if err := TranslateChapterHandler(f.deps)(ctx, job); err != nil {
		t.Fatalf("run: %v", err)
	}
	entries, err := f.glossary.ListEntries(ctx, f.autoGloss.ID)
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("committed entries = %+v, want exactly one (no duplicate)", entries)
	}
	if entries[0].TermTranslated != "Линь Фэн" {
		t.Errorf("entry = %q, want the row that was committed first", entries[0].TermTranslated)
	}
	saved, err := f.chapters.GetByBookAndChapter(ctx, f.book.ID, f.chapter.ID)
	if err != nil || saved == nil {
		t.Fatalf("chapter not saved: %v", err)
	}
	cs := decodeChunks(saved.TranslatedChunks)
	if !refersTo(cs, entries[0].ID) {
		t.Errorf("chunk reference was not remapped: %+v", cs)
	}
	if plain := plainOf(cs); plain != "Лин Фен пришёл." {
		t.Errorf("published text = %q, want the snapshot text untouched by the remap", plain)
	}
	if n, _ := f.glossary.CountDrafts(ctx, job.ID); n != 0 {
		t.Errorf("drafts left = %d", n)
	}
}
