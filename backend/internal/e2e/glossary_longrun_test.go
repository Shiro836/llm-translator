//go:build e2e

// Glossary hygiene long run (PLANS §3.11). It replays the OLD translator's
// human-visible output — the original chapters plus the translations that
// actually shipped — through the REAL populate_glossary handler, so the
// glossary that comes out is directly comparable with the old one (6043 entries
// over 2331 chapters, 2.6/chapter). Nothing is translated: populate_glossary
// only reads, so a 100-chapter run costs cents, not dollars.
//
//	E2E_OLD_DB_URL     read-only URL of the old translator DB (required)
//	E2E_LONGRUN_FROM   first chapter ordinal (required)
//	E2E_LONGRUN_TO     last chapter ordinal, inclusive (required)
//	E2E_LONGRUN_OUT    output directory (required)
//	E2E_LONGRUN_SHARDS split the range into N contiguous shards, each its own
//	                   book+glossary, run in parallel (optional, default 1).
//	                   Shards do NOT share continuity — a 4-shard run measures
//	                   four independent 125-chapter glossaries, not one 500.
//	E2E_OLD_BOOK_ID / E2E_OLD_BRANCH_ID  source book/branch in the old DB
//
// The agent endpoint comes from the same E2E_AGENT_* variables as the other
// e2e tests.
package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/glossarylint"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/forsen/llm_translator/internal/service"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/testdb"
	"github.com/forsen/llm_translator/internal/translator"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ---------------------------------------------------------------------------
// Old-DB reader
// ---------------------------------------------------------------------------

// oldChapter is one chapter as the old translator stored it: the source text
// and the translation that shipped, already flattened to plain text.
type oldChapter struct {
	Ordinal      int
	Title        string
	RawText      string
	RUTitle      string
	RUText       string
	unresolvedGl int // glossary chunks whose form could not be resolved
}

// oldGlossaryEntry is the subset of the old glossary needed to flatten chunks.
// The old chunk format carries only {glossary_entry_id, form_index} — no
// snapshot text (that is exactly what B-2/§3.1 added) — so the entry's forms
// are the only way back to the words the reader saw.
type oldGlossaryEntry struct {
	translated string
	forms      []string
}

func openOldDB(t *testing.T, url string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatalf("connect to the old DB: %v", err)
	}
	t.Cleanup(func() {
		if err := conn.Close(context.Background()); err != nil {
			t.Logf("close old DB: %v", err)
		}
	})
	return conn
}

func loadOldGlossary(t *testing.T, conn *pgx.Conn, branchID uuid.UUID) map[uuid.UUID]oldGlossaryEntry {
	t.Helper()
	ctx := context.Background()

	sql, args, err := storage.QB.
		Select("ge.id", "ge.term_translated", "ge.forms").
		From("glossary_entries ge").
		Join("branch_glossaries bg ON bg.glossary_id = ge.glossary_id").
		Where("bg.branch_id = ?", branchID).
		ToSql()
	if err != nil {
		t.Fatalf("build old glossary query: %v", err)
	}
	rows, err := conn.Query(ctx, sql, args...)
	if err != nil {
		t.Fatalf("load old glossary: %v", err)
	}
	defer rows.Close()

	out := map[uuid.UUID]oldGlossaryEntry{}
	for rows.Next() {
		var id uuid.UUID
		var e oldGlossaryEntry
		if err := rows.Scan(&id, &e.translated, &e.forms); err != nil {
			t.Fatalf("scan old glossary entry: %v", err)
		}
		out[id] = e
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read old glossary: %v", err)
	}
	if len(out) == 0 {
		t.Fatalf("branch %s has no glossary entries in the old DB", branchID)
	}
	return out
}

// oldChunk is the old on-disk chunk shape (pre-§3.1: no snapshot text).
type oldChunk struct {
	Text            string     `json:"text,omitempty"`
	GlossaryEntryID *uuid.UUID `json:"glossary_entry_id,omitempty"`
	FormIndex       *int       `json:"form_index,omitempty"`
}

// flattenOldChunks turns the old chunk array back into the text a reader saw.
func flattenOldChunks(raw []byte, gl map[uuid.UUID]oldGlossaryEntry) (string, int, error) {
	var cs []oldChunk
	if err := json.Unmarshal(raw, &cs); err != nil {
		return "", 0, fmt.Errorf("decode old chunks: %w", err)
	}
	var sb strings.Builder
	unresolved := 0
	for _, c := range cs {
		if c.GlossaryEntryID == nil {
			sb.WriteString(c.Text)
			continue
		}
		entry, ok := gl[*c.GlossaryEntryID]
		if !ok {
			// The entry was deleted after publication: the old format kept no
			// snapshot, so the word is unrecoverable. Counted and reported.
			unresolved++
			continue
		}
		idx := 0
		if c.FormIndex != nil {
			idx = *c.FormIndex
		}
		if idx >= 0 && idx < len(entry.forms) {
			sb.WriteString(entry.forms[idx])
			continue
		}
		unresolved++
		sb.WriteString(entry.translated)
	}
	return sb.String(), unresolved, nil
}

func loadOldChapters(t *testing.T, conn *pgx.Conn, bookID, branchID uuid.UUID, from, to int) []oldChapter {
	t.Helper()
	ctx := context.Background()
	gl := loadOldGlossary(t, conn, branchID)

	sql, args, err := storage.QB.
		Select("c.ordinal", "c.title", "c.raw_text", "tc.translated_title", "tc.translated_chunks").
		From("chapters c").
		Join("translated_chapters tc ON tc.chapter_id = c.id").
		Where("c.book_id = ?", bookID).
		Where("tc.branch_id = ?", branchID).
		Where(sq.GtOrEq{"c.ordinal": from}).
		Where(sq.LtOrEq{"c.ordinal": to}).
		OrderBy("c.ordinal").
		ToSql()
	if err != nil {
		t.Fatalf("build old chapter query: %v", err)
	}
	rows, err := conn.Query(ctx, sql, args...)
	if err != nil {
		t.Fatalf("load old chapters: %v", err)
	}
	defer rows.Close()

	var out []oldChapter
	for rows.Next() {
		var (
			ch      oldChapter
			title   *string
			ruTitle *string
			raw     []byte
		)
		if err := rows.Scan(&ch.Ordinal, &title, &ch.RawText, &ruTitle, &raw); err != nil {
			t.Fatalf("scan old chapter: %v", err)
		}
		if title != nil {
			ch.Title = *title
		}
		if ruTitle != nil {
			ch.RUTitle = *ruTitle
		}
		text, unresolved, err := flattenOldChunks(raw, gl)
		if err != nil {
			t.Fatalf("chapter %d: %v", ch.Ordinal, err)
		}
		ch.RUText = text
		ch.unresolvedGl = unresolved
		if strings.TrimSpace(ch.RawText) == "" || strings.TrimSpace(ch.RUText) == "" {
			t.Fatalf("chapter %d: empty source or translation in the old DB", ch.Ordinal)
		}
		out = append(out, ch)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read old chapters: %v", err)
	}
	if len(out) == 0 {
		t.Fatalf("no chapters in range %d..%d for book %s / branch %s", from, to, bookID, branchID)
	}
	return out
}

// ---------------------------------------------------------------------------
// Confirmation recorder: propose_glossary_entry logs every entry that was only
// created because the model insisted (§3.11 gates). Those are the ones a human
// has to eyeball, so they are captured and dumped separately.
// ---------------------------------------------------------------------------

type confirmation struct {
	Original   string `json:"term_original"`
	Translated string `json:"term_translated"`
	Reasons    string `json:"reasons"`
	Context    string `json:"context"`
}

type confirmRecorder struct {
	slog.Handler
	mu   *sync.Mutex
	list *[]confirmation
}

func (h confirmRecorder) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "glossary entry created after confirmation" {
		c := confirmation{}
		r.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "term_original":
				c.Original = a.Value.String()
			case "term_translated":
				c.Translated = a.Value.String()
			case "reasons":
				c.Reasons = a.Value.String()
			case "context":
				c.Context = a.Value.String()
			}
			return true
		})
		h.mu.Lock()
		*h.list = append(*h.list, c)
		h.mu.Unlock()
	}
	return h.Handler.Handle(ctx, r)
}

func (h confirmRecorder) WithAttrs(as []slog.Attr) slog.Handler {
	return confirmRecorder{Handler: h.Handler.WithAttrs(as), mu: h.mu, list: h.list}
}

func (h confirmRecorder) WithGroup(name string) slog.Handler {
	return confirmRecorder{Handler: h.Handler.WithGroup(name), mu: h.mu, list: h.list}
}

// ---------------------------------------------------------------------------
// The run
// ---------------------------------------------------------------------------

type chapterStat struct {
	Ordinal          int     `json:"ordinal"`
	Seconds          float64 `json:"seconds"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	CachedTokens     int     `json:"cached_tokens"`
	TotalTokens      int     `json:"total_tokens"`
	GlossarySize     int     `json:"glossary_size_after"`
	Error            string  `json:"error,omitempty"`
}

type shardSummary struct {
	From              int                 `json:"from"`
	To                int                 `json:"to"`
	Chapters          int                 `json:"chapters"`
	Failed            int                 `json:"failed"`
	WallSeconds       float64             `json:"wall_seconds"`
	Entries           int                 `json:"entries"`
	EntriesPerChapter float64             `json:"entries_per_chapter"`
	Confirmations     int                 `json:"confirmations"`
	UnresolvedChunks  int                 `json:"unresolved_old_chunks"`
	Totals            llmclient.Usage     `json:"token_totals"`
	Lint              glossarylint.Report `json:"lint"`
	Stats             []chapterStat       `json:"chapters_detail"`
}

func mustEnvInt(t *testing.T, name string) int {
	t.Helper()
	n, err := strconv.Atoi(os.Getenv(name))
	if err != nil {
		t.Fatalf("%s must be an integer: %v", name, err)
	}
	return n
}

func envUUID(t *testing.T, name, fallbackDoc string) uuid.UUID {
	t.Helper()
	raw := os.Getenv(name)
	if raw == "" {
		t.Fatalf("%s is required (%s)", name, fallbackDoc)
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		t.Fatalf("%s is not a UUID: %v", name, err)
	}
	return id
}

func TestGlossaryLongRun(t *testing.T) {
	oldURL := os.Getenv("E2E_OLD_DB_URL")
	outDir := os.Getenv("E2E_LONGRUN_OUT")
	if oldURL == "" || outDir == "" {
		t.Skip("glossary long run disabled: set E2E_OLD_DB_URL, E2E_LONGRUN_FROM/TO, E2E_LONGRUN_OUT (+ E2E_AGENT_*). Costs money — run on demand.")
	}
	if os.Getenv("E2E_AGENT_BASE_URL") == "" || os.Getenv("E2E_AGENT_API_KEY") == "" || os.Getenv("E2E_AGENT_MODEL") == "" {
		t.Fatal("E2E_AGENT_API_TYPE/BASE_URL/API_KEY/MODEL/MAX_OUTPUT_TOKENS are required")
	}
	from, to := mustEnvInt(t, "E2E_LONGRUN_FROM"), mustEnvInt(t, "E2E_LONGRUN_TO")
	if from < 1 || to < from {
		t.Fatalf("bad range %d..%d", from, to)
	}
	shards := 1
	if raw := os.Getenv("E2E_LONGRUN_SHARDS"); raw != "" {
		shards = mustEnvInt(t, "E2E_LONGRUN_SHARDS")
		if shards < 1 {
			t.Fatalf("E2E_LONGRUN_SHARDS must be >= 1")
		}
	}
	bookID := envUUID(t, "E2E_OLD_BOOK_ID", "book id in the old DB")
	branchID := envUUID(t, "E2E_OLD_BRANCH_ID", "translation branch id in the old DB")

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("create out dir: %v", err)
	}

	// Everything the run logs goes to a file; the confirmations are also kept
	// in memory so they can be dumped on their own.
	logFile, err := os.Create(filepath.Join(outDir, "run.log"))
	if err != nil {
		t.Fatalf("create run.log: %v", err)
	}
	defer func() {
		if err := logFile.Close(); err != nil {
			t.Logf("close run.log: %v", err)
		}
	}()
	var (
		confMu   sync.Mutex
		confList []confirmation
	)
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(confirmRecorder{
		Handler: slog.NewJSONHandler(logFile, &slog.HandlerOptions{Level: slog.LevelInfo}),
		mu:      &confMu, list: &confList,
	}))
	defer slog.SetDefault(prevLogger)

	oldConn := openOldDB(t, oldURL)
	chapters := loadOldChapters(t, oldConn, bookID, branchID, from, to)
	t.Logf("loaded %d chapters (%d..%d) from the old DB", len(chapters), from, to)

	env := newLongRunEnv(t)

	// Split into contiguous shards; every shard is an independent book with its
	// own auto glossary, so shards never share continuity.
	perShard := (len(chapters) + shards - 1) / shards
	var wg sync.WaitGroup
	summaries := make([]shardSummary, shards)
	for i := 0; i < shards; i++ {
		lo := i * perShard
		if lo >= len(chapters) {
			summaries[i].Chapters = 0
			continue
		}
		hi := lo + perShard
		if hi > len(chapters) {
			hi = len(chapters)
		}
		slice := chapters[lo:hi]
		wg.Add(1)
		go func(i int, slice []oldChapter) {
			defer wg.Done()
			summaries[i] = env.runShard(t, slice, outDir)
		}(i, slice)
	}
	wg.Wait()

	confMu.Lock()
	conf := append([]confirmation(nil), confList...)
	confMu.Unlock()
	writeConfirmations(t, filepath.Join(outDir, "confirmed.tsv"), conf)

	for i := range summaries {
		if summaries[i].Chapters == 0 {
			continue
		}
		summaries[i].Confirmations = len(conf) // shard-agnostic: one process, one log
		t.Logf("shard %d..%d: %d chapters, %d entries (%.2f/chapter), %d tokens, %.0fs",
			summaries[i].From, summaries[i].To, summaries[i].Chapters, summaries[i].Entries,
			summaries[i].EntriesPerChapter, summaries[i].Totals.TotalTokens, summaries[i].WallSeconds)
		if summaries[i].Failed > 0 {
			t.Errorf("shard %d..%d: %d chapters failed", summaries[i].From, summaries[i].To, summaries[i].Failed)
		}
	}
	t.Logf("confirmations: %d (see confirmed.tsv)", len(conf))
}

// longRunEnv is the throwaway v2 stack the run writes into.
type longRunEnv struct {
	db         *storage.DB
	originals  *storage.OriginalRepo
	chapters   *storage.OriginalChapterRepo
	books      *storage.TranslatedBookRepo
	translated *storage.TranslatedChapterRepo
	glossaries *storage.GlossaryRepo
	endpoints  *storage.EndpointRepo
	logs       *storage.TranslationLogRepo

	bookSvc    *service.TranslatedBookService
	chapterSvc *service.TranslatedChapterService

	deps     translator.Deps
	endpoint *domain.LLMEndpoint
}

func newLongRunEnv(t *testing.T) *longRunEnv {
	t.Helper()
	db := testdb.New(t)
	ctx := context.Background()
	e := &longRunEnv{
		db:         db,
		originals:  storage.NewOriginalRepo(db),
		chapters:   storage.NewOriginalChapterRepo(db),
		books:      storage.NewTranslatedBookRepo(db),
		translated: storage.NewTranslatedChapterRepo(db),
		glossaries: storage.NewGlossaryRepo(db),
		endpoints:  storage.NewEndpointRepo(db),
		logs:       storage.NewTranslationLogRepo(db),
	}
	ac := rbac.NewChecker(storage.NewPermissionRepo(db), time.Minute)
	e.bookSvc = service.NewTranslatedBookService(db, e.books, e.originals, e.glossaries, ac)
	e.chapterSvc = service.NewTranslatedChapterService(db, e.translated)

	apiType := os.Getenv("E2E_AGENT_API_TYPE")
	if apiType == "" {
		t.Fatal("E2E_AGENT_API_TYPE is required (deepseek | openai)")
	}
	ep, err := e.endpoints.Create(ctx, &domain.CreateEndpointParams{
		Name:            "e2e-longrun-agent",
		BaseURL:         os.Getenv("E2E_AGENT_BASE_URL"),
		APIKey:          os.Getenv("E2E_AGENT_API_KEY"),
		APIType:         apiType,
		ModelName:       os.Getenv("E2E_AGENT_MODEL"),
		MaxOutputTokens: requiredTokens(t, "E2E_AGENT_MAX_OUTPUT_TOKENS"),
		MaxConcurrent:   1,
		Options:         optionalJSON(t, "E2E_AGENT_OPTIONS"),
	})
	if err != nil {
		t.Fatalf("create agent endpoint: %v", err)
	}
	e.endpoint = ep

	e.deps = translator.Deps{
		Endpoints:          e.endpoints,
		Books:              e.books,
		Originals:          e.originals,
		Chapters:           e.chapters,
		TranslatedChapters: e.translated,
		Glossaries:         e.glossaries,
		Logs:               e.logs,
		Embed:              nil, // no embedder: semantic search stays off
		Bus:                events.NewBus(),
		NewLLM:             translator.DefaultLLMFactory,
		NewMT:              translator.DefaultMTFactory,
		Tx: func(ctx context.Context, fn func(context.Context) error) error {
			return storage.Tx(ctx, e.db, fn)
		},
	}
	return e
}

// runShard imports one contiguous slice of the old book as its own v2 book and
// runs populate_glossary over it, chapter by chapter, in order.
func (e *longRunEnv) runShard(t *testing.T, slice []oldChapter, outRoot string) shardSummary {
	ctx := context.Background()
	from, to := slice[0].Ordinal, slice[len(slice)-1].Ordinal
	name := fmt.Sprintf("r%d-%d", from, to)
	outDir := filepath.Join(outRoot, name)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Errorf("%s: create out dir: %v", name, err)
		return shardSummary{}
	}

	original, err := e.originals.Create(ctx, &domain.CreateOriginalParams{
		Title:      "longrun " + name,
		SourceLang: "zh",
		Status:     "ongoing",
	})
	if err != nil {
		t.Errorf("%s: create original: %v", name, err)
		return shardSummary{}
	}

	sum := shardSummary{From: from, To: to, Chapters: len(slice)}
	imported := make([]*domain.CreateTranslatedChapterParams, 0, len(slice))
	chapterIDs := make(map[int]uuid.UUID, len(slice))

	book, err := e.bookSvc.Create(ctx, &domain.CreateTranslatedBookParams{
		OriginalID:      original.ID,
		Title:           "longrun " + name,
		TargetLang:      "ru",
		Flow:            domain.FlowAgent,
		AgentEndpointID: &e.endpoint.ID,
	})
	if err != nil {
		t.Errorf("%s: create book: %v", name, err)
		return shardSummary{}
	}

	for _, c := range slice {
		title := c.Title
		ch, err := e.chapters.Upsert(ctx, &domain.CreateOriginalChapterParams{
			OriginalID: original.ID,
			Ordinal:    c.Ordinal,
			Title:      &title,
			RawText:    c.RawText,
		})
		if err != nil {
			t.Errorf("%s: seed chapter %d: %v", name, c.Ordinal, err)
			return sum
		}
		chapterIDs[c.Ordinal] = ch.ID
		sum.UnresolvedChunks += c.unresolvedGl

		// The old translation goes in as ONE plain text chunk: it carries no
		// glossary references into the new book (the entries do not exist here),
		// which is exactly what populate_glossary expects to read.
		chunksJSON, err := json.Marshal([]domain.Chunk{{Text: c.RUText}})
		if err != nil {
			t.Errorf("%s: marshal chunks for %d: %v", name, c.Ordinal, err)
			return sum
		}
		ruTitle := c.RUTitle
		imported = append(imported, &domain.CreateTranslatedChapterParams{
			TranslatedBookID: book.ID,
			ChapterID:        ch.ID,
			Ordinal:          c.Ordinal,
			TranslatedTitle:  &ruTitle,
			TranslatedChunks: chunksJSON,
			Source:           domain.ChapterSourceImport,
		})
	}
	if _, err := e.chapterSvc.ImportChapters(ctx, imported); err != nil {
		t.Errorf("%s: import chapters: %v", name, err)
		return sum
	}
	t.Logf("%s: imported %d chapters (%d unresolved old glossary chunks)", name, len(imported), sum.UnresolvedChunks)

	handler := translator.PopulateGlossaryHandler(e.deps)
	glossary, err := e.autoGlossaryOf(book.ID)
	if err != nil {
		t.Errorf("%s: %v", name, err)
		return sum
	}
	start := time.Now()

	for _, c := range slice {
		chStart := time.Now()
		stat := chapterStat{Ordinal: c.Ordinal}
		payload, err := json.Marshal(translator.PopulateGlossaryPayload{
			TranslatedBookID: book.ID, ChapterID: chapterIDs[c.Ordinal], Ordinal: c.Ordinal,
		})
		if err != nil {
			t.Errorf("%s: marshal payload: %v", name, err)
			return sum
		}
		jobCtx, cancel := context.WithTimeout(ctx, jobTimeout)
		err = handler(jobCtx, &domain.Job{ID: uuid.New(), JobType: "populate_glossary", Payload: payload})
		cancel()
		stat.Seconds = time.Since(chStart).Seconds()
		if err != nil {
			// A single chapter failing must not abort a 500-chapter run.
			stat.Error = err.Error()
			sum.Failed++
			slog.Error("populate_glossary failed", "shard", name, "ordinal", c.Ordinal, "error", err)
		}
		if u, ok := e.usageFor(t, book.ID, c.Ordinal); ok {
			stat.PromptTokens, stat.CompletionTokens = u.PromptTokens, u.CompletionTokens
			stat.CachedTokens, stat.TotalTokens = u.CachedTokens, u.TotalTokens
			sum.Totals.PromptTokens += u.PromptTokens
			sum.Totals.CompletionTokens += u.CompletionTokens
			sum.Totals.CachedTokens += u.CachedTokens
			sum.Totals.TotalTokens += u.TotalTokens
		}
		entries, err := e.glossaries.ListEntries(ctx, glossary.ID)
		if err != nil {
			t.Errorf("%s: list entries: %v", name, err)
			return sum
		}
		stat.GlossarySize = len(entries)
		sum.Stats = append(sum.Stats, stat)
		t.Logf("%s ch.%d: %.0fs, %d tokens, glossary %d entries%s",
			name, c.Ordinal, stat.Seconds, stat.TotalTokens, stat.GlossarySize, errSuffix(stat.Error))
	}
	sum.WallSeconds = time.Since(start).Seconds()

	entries, err := e.glossaries.ListEntries(ctx, glossary.ID)
	if err != nil {
		t.Errorf("%s: list entries: %v", name, err)
		return sum
	}
	sum.Entries = len(entries)
	if len(slice) > 0 {
		sum.EntriesPerChapter = float64(len(entries)) / float64(len(slice))
	}
	sum.Lint = glossarylint.Lint(entries, "ru", len(slice))

	writeGlossaryTSV(t, filepath.Join(outDir, "glossary.tsv"), entries)
	writeFile(t, filepath.Join(outDir, "lint.txt"), sum.Lint.String()+"\n")
	writeJSON(t, filepath.Join(outDir, "summary.json"), sum)
	return sum
}

func errSuffix(e string) string {
	if e == "" {
		return ""
	}
	return " ERROR: " + e
}

// autoGlossaryOf runs inside a shard goroutine, so it reports through an error
// rather than t.Fatalf (which is only legal on the test goroutine).
func (e *longRunEnv) autoGlossaryOf(bookID uuid.UUID) (domain.Glossary, error) {
	gs, err := e.glossaries.ListByBookAttachment(context.Background(), bookID)
	if err != nil {
		return domain.Glossary{}, fmt.Errorf("list glossaries: %w", err)
	}
	for _, g := range gs {
		if g.IsAuto {
			return g, nil
		}
	}
	return domain.Glossary{}, fmt.Errorf("book %s has no auto glossary", bookID)
}

// usageFor reads the translation_logs row populate_glossary wrote for a chapter.
func (e *longRunEnv) usageFor(t *testing.T, bookID uuid.UUID, ordinal int) (llmclient.Usage, bool) {
	t.Helper()
	ctx := context.Background()
	tc, err := e.translated.GetByOrdinal(ctx, bookID, ordinal)
	if err != nil || tc == nil {
		if err != nil {
			t.Errorf("load translated chapter %d: %v", ordinal, err)
		}
		return llmclient.Usage{}, false
	}
	log, err := e.logs.GetByChapterID(ctx, tc.ID)
	if err != nil {
		t.Errorf("load translation log for ordinal %d: %v", ordinal, err)
		return llmclient.Usage{}, false
	}
	if log == nil || len(log.TokenUsage) == 0 {
		return llmclient.Usage{}, false
	}
	var u llmclient.Usage
	if err := json.Unmarshal(log.TokenUsage, &u); err != nil {
		t.Errorf("decode token usage for ordinal %d: %v", ordinal, err)
		return llmclient.Usage{}, false
	}
	return u, true
}

// ---------------------------------------------------------------------------
// Dumps
// ---------------------------------------------------------------------------

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Errorf("write %s: %v", path, err)
	}
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Errorf("marshal %s: %v", path, err)
		return
	}
	writeFile(t, path, string(b)+"\n")
}

// writeGlossaryTSV dumps the glossary in the same column order as the old
// export, so `cmd/glossarylint` can read either file.
func writeGlossaryTSV(t *testing.T, path string, entries []domain.GlossaryEntry) {
	t.Helper()
	sorted := append([]domain.GlossaryEntry(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].CreatedAt.Before(sorted[j].CreatedAt) })
	var sb strings.Builder
	for _, e := range sorted {
		cat := ""
		if e.Category != nil {
			cat = string(*e.Category)
		}
		ctxNote := ""
		if e.Context != nil {
			ctxNote = *e.Context
		}
		// §3.18 export columns: forms_sg then forms_pl (cmd/glossarylint).
		fmt.Fprintf(&sb, "%s\t%s\t%s\t%s\t%s\t%s\t%t\t%s\n",
			tsv(e.TermOriginal), tsv(e.TermTranslated), tsv(cat), tsv(ctxNote),
			tsv(strings.Join(e.Singular, "|")), tsv(strings.Join(e.Plural, "|")),
			e.AutoGenerated, e.CreatedAt.Format(time.RFC3339))
	}
	writeFile(t, path, sb.String())
}

func writeConfirmations(t *testing.T, path string, cs []confirmation) {
	t.Helper()
	var sb strings.Builder
	for _, c := range cs {
		fmt.Fprintf(&sb, "%s\t%s\t%s\t%s\n", tsv(c.Original), tsv(c.Translated), tsv(c.Context), tsv(c.Reasons))
	}
	writeFile(t, path, sb.String())
}

// tsv makes a field safe for a tab-separated line.
func tsv(s string) string {
	return strings.NewReplacer("\t", " ", "\n", " ", "\r", " ").Replace(s)
}
