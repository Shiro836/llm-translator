//go:build e2e

// Real-data end-to-end test (PLANS §3.8). It boots a throwaway Postgres,
// seeds the fixture book, and runs the REAL job handlers against REAL LLM
// endpoints — it costs money and is never part of `go test ./...`.
//
//	E2E_AGENT_API_TYPE/BASE_URL/API_KEY/MODEL  agent endpoint (required).
//	                                           api_type: openai | deepseek
//	                                           (Responses API, §3.12) or
//	                                           openai-chat (chat completions).
//	E2E_MT_BASE_URL/API_KEY/MODEL              Qwen-MT endpoint (optional,
//	                                           enables the hybrid subtest)
//
// Budget: 3 chapters translated, 2 chapters of glossary population, 1
// refactor, plus 1 hybrid chapter when the MT endpoint is configured, plus 4
// quality checks (§3.14 — one small ending-comparison call each, no
// translation).
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/forsen/llm_translator/internal/chunks"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/importer"
	"github.com/forsen/llm_translator/internal/jobs"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/forsen/llm_translator/internal/queue"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/forsen/llm_translator/internal/service"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/testdb"
	"github.com/forsen/llm_translator/internal/translator"
	"github.com/google/uuid"
)

// jobTimeout caps one translate_chapter job. Overridable for slow endpoints
// (z.ai GLM-5.3-Flash outputs ~49 tok/s vs DeepSeek's 122; a turn-heavy
// chapter can legitimately exceed 10 min there): E2E_JOB_TIMEOUT, a
// time.ParseDuration string, e.g. "20m".
var jobTimeout = func() time.Duration {
	raw := os.Getenv("E2E_JOB_TIMEOUT")
	if raw == "" {
		return 10 * time.Minute
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		panic("E2E_JOB_TIMEOUT: " + err.Error())
	}
	return d
}()

// usage accumulates the token usage of every job the test runs.
type usageTotals struct {
	steps []usageStep
}

type usageStep struct {
	name  string
	usage llmclient.Usage
}

func (u *usageTotals) add(name string, usage llmclient.Usage) {
	u.steps = append(u.steps, usageStep{name: name, usage: usage})
}

func (u *usageTotals) report(t *testing.T) {
	t.Helper()
	var total llmclient.Usage
	t.Log("token usage per step:")
	for _, s := range u.steps {
		t.Logf("  %-28s prompt=%6d completion=%6d cached=%6d total=%6d",
			s.name, s.usage.PromptTokens, s.usage.CompletionTokens, s.usage.CachedTokens, s.usage.TotalTokens)
		total.PromptTokens += s.usage.PromptTokens
		total.CompletionTokens += s.usage.CompletionTokens
		total.CachedTokens += s.usage.CachedTokens
		total.TotalTokens += s.usage.TotalTokens
	}
	t.Logf("  %-28s prompt=%6d completion=%6d cached=%6d total=%6d",
		"TOTAL", total.PromptTokens, total.CompletionTokens, total.CachedTokens, total.TotalTokens)
}

type env struct {
	db *storage.DB

	originals        *storage.OriginalRepo
	originalChapters *storage.OriginalChapterRepo
	books            *storage.TranslatedBookRepo
	translated       *storage.TranslatedChapterRepo
	glossaries       *storage.GlossaryRepo
	endpoints        *storage.EndpointRepo
	logs             *storage.TranslationLogRepo

	bookSvc    *service.TranslatedBookService
	chapterSvc *service.TranslatedChapterService

	deps translator.Deps

	agentEndpoint *domain.LLMEndpoint
	mtEndpoint    *domain.LLMEndpoint // nil unless E2E_MT_* is set

	original   *domain.Original
	cnChapters []*domain.OriginalChapter // index 0 == ordinal 1
	fixture    *Book
	ru         []Chapter

	usage usageTotals
}

// requiredTokens reads an endpoint's max_output_tokens from the environment.
// §3.7 gives it no default: a run without it would fail on the first turn, so
// it fails here instead — before any money is spent.
func requiredTokens(t *testing.T, envVar string) int {
	t.Helper()
	raw := os.Getenv(envVar)
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		t.Fatalf("%s is required and must be a positive number (got %q)", envVar, raw)
	}
	return n
}

// optionalJSON reads an endpoint's options JSONB from the environment.
func optionalJSON(t *testing.T, envVar string) json.RawMessage {
	t.Helper()
	raw := os.Getenv(envVar)
	if raw == "" {
		return nil
	}
	var probe map[string]any
	if err := json.Unmarshal([]byte(raw), &probe); err != nil {
		t.Fatalf("%s is not a JSON object: %v", envVar, err)
	}
	return json.RawMessage(raw)
}

func setup(t *testing.T) *env {
	t.Helper()
	if os.Getenv("E2E_AGENT_BASE_URL") == "" || os.Getenv("E2E_AGENT_API_KEY") == "" || os.Getenv("E2E_AGENT_MODEL") == "" {
		t.Skip("real-data e2e disabled: set E2E_AGENT_API_TYPE/BASE_URL/API_KEY/MODEL/MAX_OUTPUT_TOKENS (and optionally E2E_MT_BASE_URL/API_KEY/MODEL/MAX_OUTPUT_TOKENS). Costs money — run on demand.")
	}

	fixture, err := LoadCN()
	if err != nil {
		t.Fatalf("load cn fixture: %v", err)
	}
	ru, err := LoadRU()
	if err != nil {
		t.Fatalf("load ru fixture: %v", err)
	}
	if err := CheckAlignment(fixture, ru); err != nil {
		t.Fatalf("fixture alignment: %v", err)
	}

	db := testdb.New(t)
	ctx := context.Background()

	e := &env{
		db:               db,
		originals:        storage.NewOriginalRepo(db),
		originalChapters: storage.NewOriginalChapterRepo(db),
		books:            storage.NewTranslatedBookRepo(db),
		translated:       storage.NewTranslatedChapterRepo(db),
		glossaries:       storage.NewGlossaryRepo(db),
		endpoints:        storage.NewEndpointRepo(db),
		logs:             storage.NewTranslationLogRepo(db),
		fixture:          fixture,
		ru:               ru,
	}
	ac := rbac.NewChecker(storage.NewPermissionRepo(db), time.Minute)
	e.bookSvc = service.NewTranslatedBookService(db, e.books, e.originals, e.glossaries, ac)
	e.chapterSvc = service.NewTranslatedChapterService(db, e.translated)

	// Endpoints straight from the environment — keys never touch the repo.
	apiType := os.Getenv("E2E_AGENT_API_TYPE")
	switch apiType {
	case "openai", "deepseek", "openai-chat":
	default:
		t.Fatalf("E2E_AGENT_API_TYPE = %q; want openai | deepseek (Responses API) or openai-chat", apiType)
	}
	e.agentEndpoint, err = e.endpoints.Create(ctx, &domain.CreateEndpointParams{
		Name:            "e2e-agent",
		BaseURL:         os.Getenv("E2E_AGENT_BASE_URL"),
		APIKey:          os.Getenv("E2E_AGENT_API_KEY"),
		APIType:         apiType,
		ModelName:       os.Getenv("E2E_AGENT_MODEL"),
		MaxOutputTokens: requiredTokens(t, "E2E_AGENT_MAX_OUTPUT_TOKENS"),
		MaxConcurrent:   1,
		// Optional raw JSON merged into every request body (§3.7). On the
		// Responses API that is e.g. {"reasoning":{"effort":"low"}}; on
		// openai-chat {"thinking":{"type":"disabled"}} / {"reasoning_effort":…}.
		Options: optionalJSON(t, "E2E_AGENT_OPTIONS"),
	})
	if err != nil {
		t.Fatalf("create agent endpoint: %v", err)
	}
	if os.Getenv("E2E_MT_BASE_URL") != "" {
		e.mtEndpoint, err = e.endpoints.Create(ctx, &domain.CreateEndpointParams{
			Name:            "e2e-mt",
			BaseURL:         os.Getenv("E2E_MT_BASE_URL"),
			APIKey:          os.Getenv("E2E_MT_API_KEY"),
			APIType:         "qwen-mt",
			ModelName:       os.Getenv("E2E_MT_MODEL"),
			MaxOutputTokens: requiredTokens(t, "E2E_MT_MAX_OUTPUT_TOKENS"),
			MaxConcurrent:   1,
		})
		if err != nil {
			t.Fatalf("create mt endpoint: %v", err)
		}
	}

	// Seed the original book and its 20 source chapters.
	author := fixture.Author
	sourceURL := fmt.Sprintf("https://m.shuhaige.net/%s/", fixture.BookID)
	e.original, err = e.originals.Create(ctx, &domain.CreateOriginalParams{
		Title:      fixture.Title,
		Author:     &author,
		SourceLang: fixture.SourceLang,
		SourceURL:  &sourceURL,
		Status:     "ongoing",
	})
	if err != nil {
		t.Fatalf("create original: %v", err)
	}
	for _, c := range fixture.Chapters {
		title := c.Title
		ch, err := e.originalChapters.Upsert(ctx, &domain.CreateOriginalChapterParams{
			OriginalID: e.original.ID,
			Ordinal:    c.Ordinal,
			Title:      &title,
			RawText:    c.Text,
		})
		if err != nil {
			t.Fatalf("seed chapter %d: %v", c.Ordinal, err)
		}
		e.cnChapters = append(e.cnChapters, ch)
	}

	e.deps = translator.Deps{
		Endpoints:          e.endpoints,
		Books:              e.books,
		Originals:          e.originals,
		Chapters:           e.originalChapters,
		TranslatedChapters: e.translated,
		Glossaries:         e.glossaries,
		Logs:               e.logs,
		Embed:              nil, // semantic search stays off; the embedder is optional
		Bus:                events.NewBus(),
		NewLLM:             translator.DefaultLLMFactory,
		NewMT:              translator.DefaultMTFactory,
		Tx: func(ctx context.Context, fn func(context.Context) error) error {
			return storage.Tx(ctx, e.db, fn)
		},
	}
	return e
}

// createBook creates a translated book (with its auto glossary) for one flow.
func (e *env) createBook(t *testing.T, title, flow string, withMT bool) *domain.TranslatedBook {
	t.Helper()
	p := &domain.CreateTranslatedBookParams{
		OriginalID:      e.original.ID,
		Title:           title,
		TargetLang:      "ru",
		Flow:            flow,
		AgentEndpointID: &e.agentEndpoint.ID,
	}
	if withMT {
		if e.mtEndpoint == nil {
			t.Fatal("hybrid book requested without an MT endpoint")
		}
		p.TranslationEndpointID = &e.mtEndpoint.ID
	}
	book, err := e.bookSvc.Create(context.Background(), p)
	if err != nil {
		t.Fatalf("create translated book %q: %v", title, err)
	}
	return book
}

// runJob calls a real job handler directly (no worker pool needed — jobs are
// sequential here) and records the token usage of the chapter it produced.
func (e *env) runJob(t *testing.T, handler queue.HandlerFunc, jobType string, payload any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), jobTimeout)
	defer cancel()

	start := time.Now()
	err = handler(ctx, &domain.Job{
		ID:      uuid.New(),
		JobType: jobType,
		Payload: raw,
	})
	if err != nil {
		t.Fatalf("%s failed after %s: %v", jobType, time.Since(start).Round(time.Second), err)
	}
	t.Logf("%s done in %s", jobType, time.Since(start).Round(time.Second))
}

// recordUsage reads the translation log of a chapter and adds it to the totals.
func (e *env) recordUsage(t *testing.T, step string, translatedChapterID uuid.UUID) {
	t.Helper()
	log, err := e.logs.GetByChapterID(context.Background(), translatedChapterID)
	if err != nil {
		t.Fatalf("load translation log: %v", err)
	}
	if log == nil {
		t.Errorf("%s: no translation_logs row was written", step)
		return
	}
	var u llmclient.Usage
	if len(log.TokenUsage) > 0 {
		if err := json.Unmarshal(log.TokenUsage, &u); err != nil {
			t.Errorf("%s: token usage %s: %v", step, log.TokenUsage, err)
		}
	}
	e.usage.add(step, u)
}

// autoGlossary returns the book's auto glossary (the agents' write target).
func (e *env) autoGlossary(t *testing.T, bookID uuid.UUID) domain.Glossary {
	t.Helper()
	gs, err := e.glossaries.ListByBookAttachment(context.Background(), bookID)
	if err != nil {
		t.Fatalf("list glossaries: %v", err)
	}
	for _, g := range gs {
		if g.IsAuto {
			return g
		}
	}
	t.Fatalf("book %s has no auto glossary", bookID)
	return domain.Glossary{}
}

// assertChapterSane runs the per-chapter assertions: chunks decode, no source
// script left in the text, every glossary reference resolves, title present.
func (e *env) assertChapterSane(t *testing.T, step string, ch *domain.TranslatedChapter) {
	t.Helper()
	if ch == nil {
		t.Fatalf("%s: no translated chapter stored", step)
	}
	if ch.TranslatedTitle == nil || strings.TrimSpace(*ch.TranslatedTitle) == "" {
		t.Errorf("%s: translated title is empty", step)
	} else if hasCJK(*ch.TranslatedTitle) {
		t.Errorf("%s: translated title still contains CJK: %q", step, *ch.TranslatedTitle)
	}

	cs, err := chunks.Parse(ch.TranslatedChunks)
	if err != nil {
		t.Fatalf("%s: chunks do not decode: %v", step, err)
	}
	if len(cs) == 0 {
		t.Fatalf("%s: no chunks", step)
	}

	ctx := context.Background()
	var glossaryChunks int
	for i, c := range cs {
		if hasCJK(c.Text) {
			t.Errorf("%s: chunk %d still contains CJK: %q", step, i, truncate(c.Text, 120))
		}
		if c.GlossaryEntryID == nil {
			continue
		}
		glossaryChunks++
		id, err := uuid.Parse(*c.GlossaryEntryID)
		if err != nil {
			t.Errorf("%s: chunk %d has an unparsable entry id %q", step, i, *c.GlossaryEntryID)
			continue
		}
		entry, err := e.glossaries.GetEntryByID(ctx, id)
		if err != nil {
			t.Fatalf("%s: load entry: %v", step, err)
		}
		if entry == nil {
			t.Errorf("%s: chunk %d references entry %s which does not exist", step, i, id)
			continue
		}
		if c.FormIndex == nil {
			t.Errorf("%s: chunk %d references entry %s without a form index", step, i, id)
			continue
		}
		// §3.18: an entry carries a full 6-case declension per number it has;
		// a tag must ask for a number the entry actually carries.
		forms := entry.FormsFor(c.Plural)
		if forms == nil {
			t.Errorf("%s: chunk %d asks for the %s of %q, which is number=%s",
				step, i, pluralWord(c.Plural), entry.TermOriginal, entry.Number())
			continue
		}
		if *c.FormIndex < 0 || *c.FormIndex >= domain.CaseCount {
			t.Errorf("%s: chunk %d form index %d out of range (cases are 0..%d)",
				step, i, *c.FormIndex, domain.CaseCount-1)
		}
	}
	plain := chunks.PlainText(cs, nil)
	t.Logf("%s: %d chunks (%d glossary refs), %d runes, title %q",
		step, len(cs), glossaryChunks, len([]rune(plain)), derefString(ch.TranslatedTitle))
}

func TestRealDataEndToEnd(t *testing.T) {
	e := setup(t)
	ctx := context.Background()

	agentBook := e.createBook(t, "Воинственный Бог Асура (agent)", translator.FlowAgent, false)
	autoGlossary := e.autoGlossary(t, agentBook.ID)

	translateHandler := translator.TranslateChapterHandler(e.deps)
	populateHandler := translator.PopulateGlossaryHandler(e.deps)
	refactorHandler := translator.RefactorChapterHandler(e.deps)

	// --- 1. Translate chapters 1..3 with the agent flow. -------------------
	var chuFengEntryID uuid.UUID
	t.Run("translate_agent_ch1_3", func(t *testing.T) {
		for ordinal := 1; ordinal <= 3; ordinal++ {
			chapter := e.cnChapters[ordinal-1]
			step := fmt.Sprintf("translate ch.%d", ordinal)
			e.runJob(t, translateHandler, "translate_chapter", translator.TranslateChapterPayload{
				TranslatedBookID: agentBook.ID,
				ChapterID:        chapter.ID,
				Ordinal:          ordinal,
			})

			stored, err := e.translated.GetByBookAndChapter(ctx, agentBook.ID, chapter.ID)
			if err != nil {
				t.Fatalf("load translated chapter %d: %v", ordinal, err)
			}
			e.assertChapterSane(t, step, stored)
			if stored.Source != domain.ChapterSourceAgent {
				t.Errorf("%s: source = %q, want %q", step, stored.Source, domain.ChapterSourceAgent)
			}
			e.recordUsage(t, step, stored.ID)

			// The protagonist 楚枫 must be registered once and reused by
			// every later chapter.
			entry, err := e.glossaries.FindByOriginalTerm(ctx, autoGlossary.ID, "楚枫")
			if err != nil {
				t.Fatalf("find 楚枫: %v", err)
			}
			if entry == nil {
				t.Fatalf("%s: no glossary entry for the protagonist 楚枫", step)
			}
			if chuFengEntryID == uuid.Nil {
				chuFengEntryID = entry.ID
				t.Logf("楚枫 → %q (number=%s)", entry.TermTranslated, entry.Number())
			} else if entry.ID != chuFengEntryID {
				t.Errorf("%s: 楚枫 was registered again as %s (first %s) — entries are not being reused",
					step, entry.ID, chuFengEntryID)
			}
		}
	})

	// --- 2. Glossary shape after three chapters. --------------------------
	t.Run("glossary", func(t *testing.T) {
		glossaries, err := e.glossaries.ListByBookAttachment(ctx, agentBook.ID)
		if err != nil {
			t.Fatalf("list glossaries: %v", err)
		}
		seen := map[string]uuid.UUID{}
		var total, characters int
		for _, g := range glossaries {
			entries, err := e.glossaries.ListEntries(ctx, g.ID)
			if err != nil {
				t.Fatalf("list entries: %v", err)
			}
			for _, entry := range entries {
				total++
				if other, dup := seen[entry.TermOriginal]; dup {
					t.Errorf("term %q exists twice in the book's glossaries (%s and %s)", entry.TermOriginal, other, entry.ID)
				}
				seen[entry.TermOriginal] = entry.ID
				// §3.18: every entry satisfies the enforced shape, and a
				// character (one person) is singular-only.
				if err := entry.ValidateForms(); err != nil {
					t.Errorf("entry %q → %q violates the forms invariant: %v",
						entry.TermOriginal, entry.TermTranslated, err)
				}
				if entry.Category != nil && *entry.Category == domain.CategoryCharacter {
					characters++
					if entry.Number() != domain.NumberSg {
						t.Errorf("character %q → %q has number=%s (plural %v), want sg",
							entry.TermOriginal, entry.TermTranslated, entry.Number(), entry.Plural)
					}
				}
				if entry.TermTranslated == "" {
					t.Errorf("entry %q has no translation", entry.TermOriginal)
				}
				if hasCJK(entry.TermTranslated) {
					t.Errorf("entry %q translated to CJK text %q", entry.TermOriginal, entry.TermTranslated)
				}
			}
		}
		if total == 0 {
			t.Fatal("the agent registered no glossary entries at all")
		}
		if characters == 0 {
			t.Error("no character entries — the agent is not categorising names")
		}
		t.Logf("glossary after 3 chapters: %d entries, %d characters", total, characters)
	})

	// --- 3. Import the human RU translation, then populate the glossary. ---
	t.Run("import_and_populate_glossary", func(t *testing.T) {
		importBook := e.createBook(t, "Воинственный Бог Асура (import)", translator.FlowAgent, false)
		importGlossary := e.autoGlossary(t, importBook.ID)

		// The upload the UI would receive, built from the fixture at test time.
		blob, err := ZipRU(e.ru)
		if err != nil {
			t.Fatalf("build ru zip: %v", err)
		}
		parsed, err := importer.ParseZip(bytes.NewReader(blob), int64(len(blob)), importer.Options{FirstLineIsTitle: true})
		if err != nil {
			t.Fatalf("parse ru zip: %v", err)
		}
		if len(parsed) != 10 {
			t.Fatalf("parsed %d chapters, want 10", len(parsed))
		}

		var params []*domain.CreateTranslatedChapterParams
		for _, c := range parsed {
			chunksJSON, err := json.Marshal([]domain.Chunk{{Text: c.Text}})
			if err != nil {
				t.Fatalf("marshal chunks: %v", err)
			}
			title := c.Title
			params = append(params, &domain.CreateTranslatedChapterParams{
				TranslatedBookID: importBook.ID,
				ChapterID:        e.cnChapters[c.Number-1].ID,
				Ordinal:          c.Number,
				TranslatedTitle:  &title,
				TranslatedChunks: chunksJSON,
				Source:           domain.ChapterSourceImport,
			})
		}
		imported, err := e.chapterSvc.ImportChapters(ctx, params)
		if err != nil {
			t.Fatalf("import chapters: %v", err)
		}
		if len(imported) != 10 {
			t.Fatalf("imported %d chapters, want 10", len(imported))
		}

		before := map[int]string{}
		for _, c := range imported {
			cs, err := chunks.Parse(c.TranslatedChunks)
			if err != nil {
				t.Fatalf("parse imported chunks of ch.%d: %v", c.Ordinal, err)
			}
			// Trimmed on both sides: the annotation pipeline trims the model's
			// output wholesale (sanitizeCJK), so trailing whitespace is not a
			// rewrite of the text.
			before[c.Ordinal] = strings.TrimSpace(chunks.PlainText(cs, nil))
		}

		for ordinal := 1; ordinal <= 2; ordinal++ {
			step := fmt.Sprintf("populate ch.%d", ordinal)
			e.runJob(t, populateHandler, "populate_glossary", translator.PopulateGlossaryPayload{
				TranslatedBookID: importBook.ID,
				ChapterID:        e.cnChapters[ordinal-1].ID,
				Ordinal:          ordinal,
			})
			stored, err := e.translated.GetByBookAndChapter(ctx, importBook.ID, e.cnChapters[ordinal-1].ID)
			if err != nil {
				t.Fatalf("load imported chapter %d: %v", ordinal, err)
			}
			// B-61: populate_glossary re-annotates the chapter it mined, so
			// the chunks DO change — but only their markup. The text the
			// reader sees must come out byte-identical, the provenance must
			// stay "import", and the new terms must actually be linked.
			storedChunks, err := chunks.Parse(stored.TranslatedChunks)
			if err != nil {
				t.Fatalf("%s: parse stored chunks: %v", step, err)
			}
			if got := strings.TrimSpace(chunks.PlainText(storedChunks, nil)); got != before[ordinal] {
				t.Errorf("%s: the imported chapter's text was rewritten", step)
			}
			if stored.Source != domain.ChapterSourceImport {
				t.Errorf("%s: source changed to %q", step, stored.Source)
			}
			if len(chunks.EntryIDs(storedChunks)) == 0 {
				t.Errorf("%s: no chunk references a glossary entry — the chapter was not annotated (%d chunks)",
					step, len(storedChunks))
			}
			e.recordUsage(t, step, stored.ID)
		}

		entries, err := e.glossaries.ListEntries(ctx, importGlossary.ID)
		if err != nil {
			t.Fatalf("list entries: %v", err)
		}
		if len(entries) == 0 {
			t.Fatal("populate_glossary registered no entries")
		}
		entry, err := e.glossaries.FindByOriginalTerm(ctx, importGlossary.ID, "楚枫")
		if err != nil {
			t.Fatalf("find 楚枫: %v", err)
		}
		if entry == nil {
			t.Fatal("no entry for 楚枫 after populating from the human translation")
		}
		if !strings.Contains(entry.TermTranslated, "Чу Фэн") {
			t.Errorf("楚枫 → %q, want the human translation's rendering «Чу Фэн»", entry.TermTranslated)
		}
		t.Logf("populate_glossary produced %d entries; 楚枫 → %q", len(entries), entry.TermTranslated)
	})

	// --- 4. Refactor chapter 1 of the agent book. -------------------------
	t.Run("refactor_ch1", func(t *testing.T) {
		chapter := e.cnChapters[0]
		beforeChapter, err := e.translated.GetByBookAndChapter(ctx, agentBook.ID, chapter.ID)
		if err != nil {
			t.Fatalf("load chapter 1: %v", err)
		}
		beforeChunks, err := chunks.Parse(beforeChapter.TranslatedChunks)
		if err != nil {
			t.Fatalf("parse chunks: %v", err)
		}
		beforeText := chunks.PlainText(beforeChunks, nil)
		t.Logf("chapter 1 before refactor: %d runes, %d «ё»", len([]rune(beforeText)),
			strings.Count(beforeText, "ё")+strings.Count(beforeText, "Ё"))
		if !strings.ContainsAny(beforeText, "ёЁ") {
			t.Skip("the translation of chapter 1 contains no «ё» — nothing for this instruction to change")
		}

		e.runJob(t, refactorHandler, "refactor_chapter", translator.RefactorChapterPayload{
			TranslatedBookID: agentBook.ID,
			ChapterID:        chapter.ID,
			Ordinal:          1,
			// Spelled out with examples: a terse "замени ё на е" was
			// republished verbatim by DeepSeek in the first real run.
			Instructions: "Во всём тексте главы замени букву «ё» на «е» " +
				"(например: «звёзды» → «звезды», «её» → «ее», «всё» → «все»). " +
				"Больше ничего не меняй: ни слова, ни порядок предложений, ни разметку глоссария.",
		})

		after, err := e.translated.GetByBookAndChapter(ctx, agentBook.ID, chapter.ID)
		if err != nil {
			t.Fatalf("load chapter 1 after refactor: %v", err)
		}
		e.assertChapterSane(t, "refactor ch.1", after)
		afterChunks, err := chunks.Parse(after.TranslatedChunks)
		if err != nil {
			t.Fatalf("parse chunks: %v", err)
		}
		afterText := chunks.PlainText(afterChunks, nil)
		if strings.ContainsAny(afterText, "ёЁ") {
			t.Errorf("refactor left «ё» in the text (%d occurrences)", strings.Count(afterText, "ё")+strings.Count(afterText, "Ё"))
		}
		if afterText == beforeText {
			t.Error("refactor did not change the text at all")
		}
		e.recordUsage(t, "refactor ch.1", after.ID)
	})

	// --- 5. Hybrid flow (agent glossary prep + Qwen-MT), if configured. ----
	t.Run("translate_hybrid_ch1", func(t *testing.T) {
		if e.mtEndpoint == nil {
			t.Skip("E2E_MT_BASE_URL not set — hybrid flow not exercised")
		}
		hybridBook := e.createBook(t, "Воинственный Бог Асура (hybrid)", translator.FlowHybrid, true)
		chapter := e.cnChapters[0]
		e.runJob(t, translateHandler, "translate_chapter", translator.TranslateChapterPayload{
			TranslatedBookID: hybridBook.ID,
			ChapterID:        chapter.ID,
			Ordinal:          1,
		})
		stored, err := e.translated.GetByBookAndChapter(ctx, hybridBook.ID, chapter.ID)
		if err != nil {
			t.Fatalf("load hybrid chapter: %v", err)
		}
		e.assertChapterSane(t, "hybrid ch.1", stored)
		e.recordUsage(t, "hybrid ch.1", stored.ID)
	})

	// --- 6. Post-translation quality check (§3.14) on the real endpoint. ---
	// The cut check is one small LLM call per chapter, so this section adds
	// four cheap calls to the budget and no translation.
	t.Run("quality_check", func(t *testing.T) {
		checkHandler := jobs.CheckQualityHandler(jobs.CheckQualityDeps{
			Translations: e.translated,
			Originals:    e.originalChapters,
			Books:        e.books,
			Sources:      e.originals,
			Endpoints:    e.endpoints,
			NewLLM:       translator.DefaultLLMFactory,
			Bus:          e.deps.Bus,
		})

		// The false positive is the failure that matters: a good translation
		// that gets flagged sends the user re-translating for nothing. ch.2 is
		// used because ch.1 is rewritten by the refactor subtest above.
		t.Run("clean_agent_chapter_is_not_flagged", func(t *testing.T) {
			stored := e.checkQuality(t, checkHandler, agentBook.ID, 2)
			if stored.QualityCheckedAt == nil {
				t.Error("quality_checked_at was not stamped — the row still reads as never checked")
			}
			if len(stored.QualityFlags) != 0 {
				t.Errorf("the agent's own translation of ch.2 was flagged %v — false positive",
					flagDetails(stored.QualityFlags))
			}
		})

		// The negative cases run on a book of their own so each one owns its
		// ordinal (translated_chapters is UNIQUE(book, ordinal)).
		qualityBook := e.createBook(t, "Воинственный Бог Асура (quality)", translator.FlowAgent, false)

		// A complete human translation must pass BOTH checks. If the human
		// translator merges paragraphs heavily (the fcia fixture runs 0.33–0.69
		// coverage), `summarised` here is a real finding about the 0.7
		// threshold (B-47), not something to tune away — hence the explicit
		// message.
		t.Run("full_human_translation_is_not_flagged", func(t *testing.T) {
			ru := e.ru[0]
			e.storeTranslation(t, qualityBook.ID, 1, ru.Title, ru.Text)
			stored := e.checkQuality(t, checkHandler, qualityBook.ID, 1)
			if hasFlag(stored.QualityFlags, domain.QualityFlagUnfinished) {
				t.Errorf("the complete human translation of ch.1 was called unfinished: %v",
					flagDetails(stored.QualityFlags))
			}
			if hasFlag(stored.QualityFlags, domain.QualityFlagSummarised) {
				t.Errorf("the complete human translation of ch.1 tripped the coverage gate (%s): "+
					"record this against B-47/§3.14 — the human translator of fixture %q merges paragraphs",
					flagDetails(stored.QualityFlags), FixtureName())
			}
		})

		// A translation that stops early: the same human text cut to its first
		// 40% of paragraphs. This is the case aligner.CheckCut exists for.
		t.Run("truncated_translation_is_unfinished", func(t *testing.T) {
			ru := e.ru[1]
			paras := paragraphsOf(ru.Text)
			keep := len(paras) * 40 / 100
			if keep < 3 {
				t.Fatalf("ch.2 of the fixture has only %d paragraphs — nothing to truncate", len(paras))
			}
			t.Logf("truncated ch.2: %d of %d paragraphs", keep, len(paras))
			e.storeTranslation(t, qualityBook.ID, 2, ru.Title, strings.Join(paras[:keep], "\n\n"))
			stored := e.checkQuality(t, checkHandler, qualityBook.ID, 2)
			if !hasFlag(stored.QualityFlags, domain.QualityFlagUnfinished) {
				t.Errorf("a translation cut to %d%% was not flagged unfinished (flags %v)",
					keep*100/len(paras), flagDetails(stored.QualityFlags))
			}
		})

		// A summary: one paragraph in four, but the chapter's real ending kept,
		// so the coverage check has to be what catches it.
		t.Run("summarised_translation_is_flagged", func(t *testing.T) {
			ru := e.ru[2]
			paras := paragraphsOf(ru.Text)
			var kept []string
			for i, p := range paras {
				if i%4 == 0 {
					kept = append(kept, p)
				}
			}
			if last := paras[len(paras)-1]; kept[len(kept)-1] != last {
				kept = append(kept, last)
			}
			t.Logf("summarised ch.3: %d of %d paragraphs (ending kept)", len(kept), len(paras))
			e.storeTranslation(t, qualityBook.ID, 3, ru.Title, strings.Join(kept, "\n\n"))
			stored := e.checkQuality(t, checkHandler, qualityBook.ID, 3)
			if !hasFlag(stored.QualityFlags, domain.QualityFlagSummarised) {
				t.Errorf("a text of %d/%d paragraphs was not flagged summarised (flags %v)",
					len(kept), len(paras), flagDetails(stored.QualityFlags))
			}
			// Not an assertion: the ending is genuine, so CheckCut should say
			// "not cut" — worth seeing when it does not.
			if hasFlag(stored.QualityFlags, domain.QualityFlagUnfinished) {
				t.Logf("note: the summary also reads as unfinished to CheckCut: %v",
					flagDetails(stored.QualityFlags))
			}
		})
	})

	e.usage.report(t)
}

// storeTranslation stores text as the translation of one chapter, through the
// same service the ZIP import uses (one chunk, source=import).
func (e *env) storeTranslation(t *testing.T, bookID uuid.UUID, ordinal int, title, text string) {
	t.Helper()
	chunksJSON, err := json.Marshal([]domain.Chunk{{Text: text}})
	if err != nil {
		t.Fatalf("marshal chunks: %v", err)
	}
	if _, err := e.chapterSvc.ImportChapters(context.Background(), []*domain.CreateTranslatedChapterParams{{
		TranslatedBookID: bookID,
		ChapterID:        e.cnChapters[ordinal-1].ID,
		Ordinal:          ordinal,
		TranslatedTitle:  &title,
		TranslatedChunks: chunksJSON,
		Source:           domain.ChapterSourceImport,
	}}); err != nil {
		t.Fatalf("store translation of ch.%d: %v", ordinal, err)
	}
}

// checkQuality runs the REAL check_quality handler over a stored chapter and
// returns the row it wrote its verdict on.
func (e *env) checkQuality(t *testing.T, h queue.HandlerFunc, bookID uuid.UUID, ordinal int) *domain.TranslatedChapter {
	t.Helper()
	chapterID := e.cnChapters[ordinal-1].ID
	e.runJob(t, h, "check_quality", jobs.CheckQualityPayload{
		TranslatedBookID: bookID,
		ChapterID:        chapterID,
		Ordinal:          ordinal,
	})
	stored, err := e.translated.GetByBookAndChapter(context.Background(), bookID, chapterID)
	if err != nil {
		t.Fatalf("load checked chapter %d: %v", ordinal, err)
	}
	if stored == nil {
		t.Fatalf("ch.%d has no translated row after the check", ordinal)
	}
	t.Logf("check_quality ch.%d → %v", ordinal, flagDetails(stored.QualityFlags))
	return stored
}

// paragraphsOf splits a chapter into its non-empty paragraphs — the unit the
// coverage check counts (internal/quality.CountParagraphs).
func paragraphsOf(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, strings.TrimSpace(line))
		}
	}
	return out
}

func hasFlag(flags []domain.QualityFlag, name string) bool {
	for _, f := range flags {
		if f.Flag == name {
			return true
		}
	}
	return false
}

// flagDetails renders a verdict for test output: the flag names with the
// evidence that produced them.
func flagDetails(flags []domain.QualityFlag) []string {
	if len(flags) == 0 {
		return []string{"clean"}
	}
	out := make([]string, 0, len(flags))
	for _, f := range flags {
		out = append(out, fmt.Sprintf("%s(%s)", f.Flag, truncate(f.Detail, 160)))
	}
	return out
}

func hasCJK(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func pluralWord(plural bool) string {
	if plural {
		return "plural"
	}
	return "singular"
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
