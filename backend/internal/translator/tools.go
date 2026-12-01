package translator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/forsen/llm_translator/internal/agent"
	"github.com/forsen/llm_translator/internal/chunks"
	"github.com/forsen/llm_translator/internal/domain"
	"github.com/forsen/llm_translator/internal/embedder"
	"github.com/forsen/llm_translator/internal/glossarylint"
	"github.com/forsen/llm_translator/internal/lang"
	"github.com/forsen/llm_translator/internal/llmclient"
	"github.com/forsen/llm_translator/internal/quality"
	"github.com/google/uuid"
)

// PublishResult holds the structured output from publish_chapter or hybrid flow.
type PublishResult struct {
	Title  *string
	Text   string          // plain text (set by translation step in hybrid, before annotation)
	Chunks json.RawMessage // parsed chunks (set by publish_chapter or annotation step)
}

// ToolExecutor provides translator-specific tools for the agent loop.
type ToolExecutor struct {
	glossaryRepo    GlossaryStore
	chapterRepo     ChapterStore
	glossaryIDs     []uuid.UUID // all attached glossaries (read scope)
	writeGlossaryID uuid.UUID   // the book's auto glossary (write target)
	originalID      uuid.UUID
	currentOrdinal  int
	targetLang      string // the book's target language — the `context` standard
	embedFn         embedder.EmbedFunc
	// scope is this run's glossary view (§3.15): committed entries plus the
	// drafts and staged updates of THIS job. Every glossary read and write the
	// tools make goes through it; nothing else in the system sees them until
	// the handler promotes them with the chapter.
	scope domain.GlossaryScope

	// The ORIGINAL text of the chapter being worked on plus its language and
	// its title, set by SetSourceChapter (B-47). publish_chapter needs the text
	// to tell a translation from a summary and the title to tell whether the
	// chapter is allowed to be published titleless (B-69). This is the original
	// of the SAME chapter only — never a previous chapter and never a previous
	// translation.
	sourceLang  string
	sourceTitle string
	sourceText  string

	mu       sync.Mutex
	aliasMap map[string]uuid.UUID // G1 → entry UUID
	aliasSeq int
	// known mirrors the originals of every entry in the read scope (filled by
	// PreloadAliases, extended on create) so the compositional-name check can
	// look for registered parts without a query per proposal.
	known []knownTerm
	// created counts the entries this job created — the per-job budget (§3.11).
	created int
	// touched is the set of glossary entries this run actually worked with:
	// every entry a search returned to the model, every entry it was pointed
	// at, and every entry it created or updated. The hybrid flow sends exactly
	// these to the MT endpoint as `terms` (§3.16) — sending the whole glossary
	// injected terms from other chapters into a chapter that never mentions
	// them. The set is filled by the tools, i.e. by the model's own decisions;
	// nothing here matches strings against the chapter text (§3.5).
	touched map[uuid.UUID]struct{}

	// Set by publish_chapter / fail_chapter / finalize / done for the handler to read.
	PublishResult *PublishResult
	FinalizeTitle *string // set by finalize in hybrid mode, nil when the original has no title
	// Finalized records that finalize actually fired (B-73). It is NOT the same
	// as FinalizeTitle != nil: a chapter whose original has no title finalizes
	// with an empty one, and the handler must tell that from a prep run that
	// never called finalize at all.
	Finalized bool
	FailReason    string
	Done          bool   // set by done (ModePopulate)
	DoneSummary   string // optional summary passed to done
}

// NewToolExecutor creates a new ToolExecutor for a single translation job.
// jobID is the job whose drafts this executor may see and write (§3.15) — it
// is never optional: every glossary write is staged under it.
func NewToolExecutor(
	glossaryRepo GlossaryStore,
	chapterRepo ChapterStore,
	glossaryIDs []uuid.UUID,
	writeGlossaryID uuid.UUID,
	originalID uuid.UUID,
	currentOrdinal int,
	targetLang string,
	embedFn embedder.EmbedFunc,
	jobID uuid.UUID,
) *ToolExecutor {
	return &ToolExecutor{
		glossaryRepo:    glossaryRepo,
		chapterRepo:     chapterRepo,
		glossaryIDs:     glossaryIDs,
		writeGlossaryID: writeGlossaryID,
		originalID:      originalID,
		currentOrdinal:  currentOrdinal,
		targetLang:      targetLang,
		embedFn:         embedFn,
		scope:           domain.JobGlossaryScope(jobID),
		aliasMap:        make(map[string]uuid.UUID),
		touched:         make(map[uuid.UUID]struct{}),
	}
}

// Scope returns the run's glossary view, for the handler steps that read the
// glossary outside the tool loop (the hybrid MT term list and the annotation
// pass both belong to the same run).
func (e *ToolExecutor) Scope() domain.GlossaryScope { return e.scope }

// touch records that the model has seen or written these glossary entries.
func (e *ToolExecutor) touch(ids ...uuid.UUID) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, id := range ids {
		e.touched[id] = struct{}{}
	}
}

// TouchedEntries returns the glossary entries this run worked with (a copy, so
// a caller cannot grow the set behind the tools' back). The hybrid handler
// reads it after the prep loop to build the MT term list (§3.16).
func (e *ToolExecutor) TouchedEntries() map[uuid.UUID]struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[uuid.UUID]struct{}, len(e.touched))
	for id := range e.touched {
		out[id] = struct{}{}
	}
	return out
}

// Mode selects the tool subset for one agent run.
type Mode int

const (
	// ModeTranslate — the agent translates and publishes (flow "agent").
	ModeTranslate Mode = iota
	// ModeHybridPrep — the agent only prepares the glossary and finalizes;
	// the translation itself is done by the MT endpoint (flow "hybrid").
	ModeHybridPrep
	// ModePopulate — glossary-only pass over an existing translation
	// (populate_glossary job). No publishing, terminates with done.
	ModePopulate
	// ModeRefactor — revise an existing translation (refactor_chapter job).
	// Same tools as ModeTranslate.
	ModeRefactor
)

// SetSourceChapter gives the executor the ORIGINAL title and text of the
// chapter it is working on and the language they are written in.
// publish_chapter refuses to run without the text (B-47): the
// length-plausibility gate has nothing to compare against, and silently
// skipping the gate would be exactly the fallback we do not allow. The title
// decides whether a titleless publish is legal (B-69) — an empty one here means
// the original really has no title, which is a normal chapter on many sites.
// Every chapter-scoped job sets this in chapterJob.newExecutor.
func (e *ToolExecutor) SetSourceChapter(sourceLang, rawTitle, rawText string) {
	e.sourceLang = sourceLang
	e.sourceTitle = strings.TrimSpace(rawTitle)
	e.sourceText = rawText
}

// ---------------------------------------------------------------------------
// §3.18 glossary forms: `number` + two declension OBJECTS keyed by case name.
// The schemas are built from domain.CaseNames so the tool contract and the
// stored shape can never drift apart.
// ---------------------------------------------------------------------------

// declensionSchema is the JSON schema of one declension block: exactly the six
// case keys, all required, no extras.
func declensionSchema(desc string) string {
	props := make([]string, 0, domain.CaseCount)
	req := make([]string, 0, domain.CaseCount)
	for i, name := range domain.CaseNames {
		props = append(props, fmt.Sprintf(`%q:{"type":"string","description":%q}`, name, domain.CaseLabels[i]))
		req = append(req, fmt.Sprintf("%q", name))
	}
	return fmt.Sprintf(`{"type":"object","description":%q,"properties":{%s},"required":[%s],"additionalProperties":false}`,
		desc, strings.Join(props, ","), strings.Join(req, ","))
}

const numberSchemaDesc = "Which grammatical numbers this term has. sg = singular only (personal names, unique named places/organizations/artifacts). " +
	"sg_pl = countable class (creatures, items, ranks/titles, techniques, generic organizations/places). " +
	"pl = plural only (terms that exist only as a group). The block a number excludes must NOT be sent."

var numberSchema = fmt.Sprintf(`"number":{"type":"string","enum":[%q,%q,%q],"description":%q}`,
	domain.NumberSg, domain.NumberSgPl, domain.NumberPl, numberSchemaDesc)

var proposeGlossaryEntrySchema = fmt.Sprintf(`{"type":"object","properties":{`+
	`"term_original":{"type":"string"},`+
	`"term_translated":{"type":"string","description":"The nominative form: must equal singular.nom (plural.nom when number=pl)"},`+
	`"category":{"type":"string","enum":["character","place","technique","item","rank","organization","creature","other"]},`+
	`"context":{"type":"string","description":"One short sentence in the target language: who/what this is and its role"},`+
	`%s,"singular":%s,"plural":%s,`+
	`"confirm":{"type":"boolean","description":"Set to true only to insist after a NEEDS CONFIRMATION answer; requires a context justifying the entry"}},`+
	`"required":["term_original","term_translated","category","number"]}`,
	numberSchema,
	declensionSchema("Singular declension: all six cases. Required unless number=pl, forbidden when number=pl."),
	declensionSchema("Plural declension: all six cases. Required when number=sg_pl or number=pl, forbidden when number=sg."))

var updateGlossaryEntrySchema = fmt.Sprintf(`{"type":"object","properties":{`+
	`"entry_id":{"type":"string"},`+
	`"term_translated":{"type":"string","description":"The nominative form: must equal singular.nom (plural.nom when number=pl)"},`+
	`%s,"singular":%s,"plural":%s,`+
	`"context":{"type":"string","description":"One short sentence in the target language: who/what this is and its role"}},`+
	`"required":["entry_id","term_translated","number"]}`,
	numberSchema,
	declensionSchema("Singular declension: all six cases. Required unless number=pl, forbidden when number=pl."),
	declensionSchema("Plural declension: all six cases. Required when number=sg_pl or number=pl, forbidden when number=sg."))

// glossaryTools are the read/write glossary + research tools shared by every mode.
func (e *ToolExecutor) glossaryTools() []agent.Tool {
	return []agent.Tool{
		toolFunc("search_glossary",
			"Search the glossary for terms by text match. Accepts multiple queries at once.",
			`{"type":"object","properties":{"queries":{"type":"array","items":{"type":"string"}}},"required":["queries"]}`,
			e.searchGlossary),
		toolFunc("search_glossary_semantic",
			"Semantic/fuzzy search the glossary using embeddings. Use when text search returns nothing.",
			`{"type":"object","properties":{"queries":{"type":"array","items":{"type":"string"}}},"required":["queries"]}`,
			e.searchGlossarySemantic),
		toolFunc("search_chapters",
			"Search previous chapter source texts for terms or phrases. Returns original text snippets.",
			`{"type":"object","properties":{"queries":{"type":"array","items":{"type":"string"}}},"required":["queries"]}`,
			e.searchChapters),
		toolFunc("get_chapter_text",
			"Get the full original source text of a specific chapter by ordinal number.",
			`{"type":"object","properties":{"ordinal":{"type":"integer"}},"required":["ordinal"]}`,
			e.getChapterText),
		toolFunc("propose_glossary_entry",
			"Register a new glossary entry for a term. Fails if term already exists. Declension forms are mandatory: `number` says which grammatical numbers the term has (sg / sg_pl / pl) and each requested block carries all six Russian cases. Suspicious proposals (digits in the term, a level/grade composition, a very long compositional name, a translation another entry already uses) answer NEEDS CONFIRMATION and create nothing — repeat the call with confirm=true and a context justifying it if the term really is a recurring proper noun.",
			proposeGlossaryEntrySchema,
			e.proposeGlossaryEntry),
		toolFunc("update_glossary_entry",
			"Update an existing auto-generated glossary entry. Use the alias (G1, G2...) from search results. The declensions are REPLACED by what this call passes: send `number` plus every block that number requires, in full.",
			updateGlossaryEntrySchema,
			e.updateGlossaryEntry),
	}
}

// Tools returns the tool set for the given mode.
func (e *ToolExecutor) Tools(mode Mode) *agent.ToolSet {
	tools := e.glossaryTools()

	if mode == ModePopulate {
		// Glossary-only pass: no chapter output at all, terminates with done.
		return agent.NewToolSet(append(tools, toolFunc("done",
			"Signal that the glossary pass is complete. Call when every term of the chapter is registered.",
			`{"type":"object","properties":{"summary":{"type":"string","description":"Optional short summary of what was added or fixed"}},"required":[]}`,
			e.done))...)
	}

	tools = append(tools, toolFunc("fail_chapter",
		"Abort translation due to a critical issue (corrupted text, wrong language, empty chapter).",
		`{"type":"object","properties":{"reason":{"type":"string"}},"required":["reason"]}`,
		e.failChapter))

	if mode == ModeHybridPrep {
		tools = append(tools, toolFunc("finalize",
			"Signal that glossary preparation is complete. Provide the translated chapter title. The actual translation will be performed by a specialized translation model.",
			`{"type":"object","properties":{"title":{"type":"string"}},"required":["title"]}`,
			e.finalize))
	} else {
		tools = append(tools, toolFunc("publish_chapter",
			"Submit the final translation. Mark glossary terms with <G1>text</G1> tags. `text` must be the COMPLETE translation of the whole chapter — every sentence and every paragraph of the original, in order. Never a summary, never abridged, never a retelling: a text much shorter than the original is rejected.",
			`{"type":"object","properties":{"title":{"type":"string"},"text":{"type":"string"}},"required":["title","text"]}`,
			e.publishChapter))
	}

	return agent.NewToolSet(tools...)
}

// PreloadAliases loads existing glossary entries and assigns aliases.
func (e *ToolExecutor) PreloadAliases(ctx context.Context) {
	for _, gid := range e.glossaryIDs {
		entries, err := e.glossaryRepo.ListEntriesInScope(ctx, gid, e.scope)
		if err != nil {
			slog.Error("preload glossary aliases", "glossary_id", gid, "error", err)
			continue
		}
		for _, entry := range entries {
			e.assignAlias(entry.ID)
			e.remember(entry.ID, entry.TermOriginal)
		}
	}
}

// ---------------------------------------------------------------------------
// Tool implementations
// ---------------------------------------------------------------------------

func (e *ToolExecutor) searchGlossary(ctx context.Context, args map[string]any) (string, error) {
	queries := parseStringArray(args["queries"])
	if len(queries) == 0 {
		return "error: queries is required", nil
	}

	var sb strings.Builder
	for _, query := range queries {
		var found []domain.GlossaryEntry
		for _, gid := range e.glossaryIDs {
			entries, err := e.glossaryRepo.SearchEntriesInScope(ctx, gid, query, e.scope)
			if err != nil {
				return "", err
			}
			found = append(found, entries...)
		}
		fmt.Fprintf(&sb, "### %s\n%s", query, e.formatEntries(found))
	}
	return sb.String(), nil
}

func (e *ToolExecutor) searchGlossarySemantic(ctx context.Context, args map[string]any) (string, error) {
	queries := parseStringArray(args["queries"])
	if len(queries) == 0 {
		return "error: queries is required", nil
	}
	if e.embedFn == nil {
		return "Semantic search unavailable (no embedding model). Use search_glossary instead.", nil
	}

	var sb strings.Builder
	for _, query := range queries {
		emb, err := e.embedFn(query)
		if err != nil {
			fmt.Fprintf(&sb, "### %s\nFailed to generate embedding: %v\n", query, err)
			continue
		}
		entries, err := e.glossaryRepo.SemanticSearchInScope(ctx, e.glossaryIDs, emb, 5, e.scope)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&sb, "### %s\n%s", query, e.formatEntries(entries))
	}
	return sb.String(), nil
}

func (e *ToolExecutor) searchChapters(ctx context.Context, args map[string]any) (string, error) {
	queries := parseStringArray(args["queries"])
	if len(queries) == 0 {
		return "error: queries is required", nil
	}

	var sb strings.Builder
	for _, query := range queries {
		snippets, err := e.chapterRepo.SearchByText(ctx, e.originalID, query, 5, e.currentOrdinal)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&sb, "### %s\n", query)
		if len(snippets) == 0 {
			sb.WriteString("No matches found.\n")
		} else {
			for _, s := range snippets {
				fmt.Fprintf(&sb, "- Chapter %d: ...%s...\n", s.Ordinal, s.Snippet)
			}
		}
	}
	return sb.String(), nil
}

func (e *ToolExecutor) getChapterText(ctx context.Context, args map[string]any) (string, error) {
	ordinal, ok := args["ordinal"].(float64)
	if !ok {
		return "error: ordinal is required", nil
	}
	if int(ordinal) >= e.currentOrdinal {
		return fmt.Sprintf("Cannot access chapter %d — only previous chapters (before %d) are available.", int(ordinal), e.currentOrdinal), nil
	}

	ch, err := e.chapterRepo.GetByOrdinal(ctx, e.originalID, int(ordinal))
	if err != nil {
		return "", err
	}
	if ch == nil {
		return fmt.Sprintf("Chapter %d not found.", int(ordinal)), nil
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "## Chapter %d", ch.Ordinal)
	if ch.Title != nil {
		fmt.Fprintf(&sb, ": %s", *ch.Title)
	}
	sb.WriteString("\n\n")
	sb.WriteString(ch.RawText)
	return sb.String(), nil
}

// ---------------------------------------------------------------------------
// Glossary hygiene (§3.11)
//
// Over 2331 chapters the old translator accumulated 6043 entries — 2.6 per
// chapter and accelerating — because every level (淬体三重…淬体十三重), every
// enumeration (19号魔窟), every long composition (天府内力凝练法) and every
// re-naming of one referent («небесный владыка» ×4) became its own row.
//
// Numbers, though, carry meaning in Chinese proper nouns (九阳神功, 七星剑,
// 三千大道), so a program cannot tell a name from a count. Exactly ONE class is
// refused outright — an original made of Arabic digits alone. Everything else
// is a *gate*: the tool answers NEEDS CONFIRMATION, creates nothing, and the
// model may insist with confirm=true plus a context justifying the entry.
// ---------------------------------------------------------------------------

const (
	// softEntryBudget — after this many creations in one job the CREATED
	// message carries an advisory.
	softEntryBudget = 12
	// hardEntryBudget — past this many creations every further entry needs a
	// confirmation.
	hardEntryBudget = 25
	// maxListedParts — how many already-registered parts/entries a gate lists.
	maxListedParts = 5
)

type knownTerm struct {
	id       uuid.UUID
	original string
}

func (e *ToolExecutor) remember(id uuid.UUID, original string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.known = append(e.known, knownTerm{id: id, original: original})
}

func (e *ToolExecutor) createdCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.created
}

func (e *ToolExecutor) countCreated() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.created++
	return e.created
}

func (e *ToolExecutor) proposeGlossaryEntry(ctx context.Context, args map[string]any) (string, error) {
	original, _ := args["term_original"].(string)
	translated, _ := args["term_translated"].(string)
	category, _ := args["category"].(string)
	ctxNote, _ := args["context"].(string)
	confirm, _ := args["confirm"].(bool)

	original = strings.TrimSpace(original)
	translated = strings.TrimSpace(translated)
	ctxNote = strings.TrimSpace(ctxNote)
	if original == "" || translated == "" {
		return "error: term_original and term_translated are required", nil
	}
	// B-63: an untranslated term is reported, never silently stripped — the
	// stripped remainder used to become the stored translation.
	if msg := e.cjkResidue(translated); msg != "" {
		return "error: term_translated: " + msg, nil
	}
	if e.writeGlossaryID == uuid.Nil {
		return "No glossary attached.", nil
	}

	// The one hard rule: a bare number is never a name, and confirm cannot
	// override it.
	if glossarylint.IsArabicDigitsOnly(original) {
		return fmt.Sprintf("error: %q is a number, not a name — numbers are translated inside the text (\"Двор №95\"), never registered. "+
			"If the object it counts recurs, register the named part of it instead.", original), nil
	}

	// The context standard is mechanical to satisfy, so it is a validation
	// error rather than a gate.
	if msg := e.checkContext(ctxNote); msg != "" {
		return msg, nil
	}

	// §3.18: the declensions are mandatory and enforced — a malformed forms
	// block creates nothing and is reported by field name.
	singular, plural, formsErr := declensionArgs(args, translated)
	if formsErr != "" {
		return formsErr, nil
	}

	// Check every attached glossary (B-5): a term already defined in a shared
	// base glossary must not be duplicated into the auto glossary.
	for _, gid := range e.glossaryIDs {
		existing, err := e.glossaryRepo.FindByOriginalTermInScope(ctx, gid, original, e.scope)
		if err != nil {
			return "", err
		}
		if existing != nil {
			return e.alreadyExists(existing), nil
		}
	}

	reasons, err := e.confirmReasons(ctx, original, translated)
	if err != nil {
		return "", err
	}
	if len(reasons) > 0 {
		if !confirm {
			var sb strings.Builder
			fmt.Fprintf(&sb, "NEEDS CONFIRMATION: %s → %s was not created.\n", original, translated)
			for _, r := range reasons {
				fmt.Fprintf(&sb, "- %s\n", r)
			}
			sb.WriteString("If this really is a recurring proper noun, call propose_glossary_entry again with confirm=true " +
				"and a `context` saying why (e.g. \"имя собственное, не уровень\"). Otherwise translate it in the text without an entry.")
			return sb.String(), nil
		}
		if ctxNote == "" {
			return "error: confirm=true requires a `context` — one short sentence in " + e.targetLangName() +
				" saying what this is and why it deserves an entry.", nil
		}
	}

	cat := domain.GlossaryCategory(category)
	p := &domain.CreateGlossaryEntryParams{
		GlossaryID:     e.writeGlossaryID,
		TermOriginal:   original,
		TermTranslated: translated,
		Category:       &cat,
		Singular:       singular,
		Plural:         plural,
		AutoGenerated:  true,
		// §3.15: created as a DRAFT of this job — invisible to everyone else
		// until the chapter that uses it is published.
		DraftJobID: e.scope.DraftJobID,
	}
	if ctxNote != "" {
		p.Context = &ctxNote
	}
	if e.embedFn != nil {
		emb, err := e.embedFn(original + " " + translated)
		if err == nil {
			p.Embedding = &emb
		}
	}

	created, err := e.glossaryRepo.CreateEntry(ctx, p)
	if err != nil {
		return "Failed to save: " + err.Error(), nil
	}
	if created == nil {
		return "Failed to save: entry not found after insert", nil
	}
	// CreateEntry is ON CONFLICT DO NOTHING + SELECT: if a concurrent job won
	// the race with a different translation, do not claim CREATED (B-5).
	if created.TermTranslated != translated {
		return e.alreadyExists(created), nil
	}
	// B-5b under §3.15: our row is a DRAFT, and a draft no longer collides with
	// a committed row — another job may have committed this very term between
	// the duplicate check above and the insert. Report the committed entry, so
	// the model tags the surviving one; the stray draft loses the promote-time
	// conflict and its chunk refs are remapped onto that same entry.
	if created.DraftJobID != nil {
		committed, err := e.glossaryRepo.FindByOriginalTermInScope(ctx, e.writeGlossaryID, original, domain.GlossaryScope{})
		if err != nil {
			return "", err
		}
		if committed != nil {
			return e.alreadyExists(committed), nil
		}
	}

	if len(reasons) > 0 {
		slog.Info("glossary entry created after confirmation",
			"term_original", original, "term_translated", translated,
			"reasons", strings.Join(reasons, "; "), "context", ctxNote)
	}

	alias := e.assignAlias(created.ID)
	e.touch(created.ID)
	e.remember(created.ID, created.TermOriginal)
	msg := fmt.Sprintf("CREATED: [%s] %s → %s [%s]. Use this alias in publish_chapter.", alias, original, translated, category)
	if n := e.countCreated(); n > softEntryBudget {
		msg += fmt.Sprintf(" NOTE: %d entries created in this chapter — that is many new entries; register only recurring proper nouns and translate everything else in the text.", n)
	}
	return msg, nil
}

// checkContext enforces the `context` standard: one short sentence in the
// target language, no source-language characters. Empty is allowed (the
// prompts ask for it, but an entry without a note is still usable).
func (e *ToolExecutor) checkContext(ctxNote string) string {
	if ctxNote == "" {
		return ""
	}
	tgt := e.targetLangName()
	switch glossarylint.ContextKindOf(ctxNote, e.targetLang) {
	case glossarylint.ContextCJK:
		return fmt.Sprintf("error: `context` must be written in %s and must not contain source-language characters. "+
			"Format: one short sentence, up to %d characters, saying who/what this is and its role (e.g. \"Главный герой, ученик Небесного Ордена\").", tgt, glossarylint.MaxContextRunes)
	case glossarylint.ContextOther:
		return fmt.Sprintf("error: `context` must be written in %s, not in another language. "+
			"Format: one short sentence, up to %d characters, saying who/what this is and its role (e.g. \"Секта, к которой принадлежит герой\").", tgt, glossarylint.MaxContextRunes)
	}
	if len([]rune(ctxNote)) > glossarylint.MaxContextRunes {
		return fmt.Sprintf("error: `context` is %d characters — keep it to one short sentence of at most %d characters.",
			len([]rune(ctxNote)), glossarylint.MaxContextRunes)
	}
	return ""
}

// confirmReasons collects every gate the proposal trips. Empty → create straight away.
func (e *ToolExecutor) confirmReasons(ctx context.Context, original, translated string) ([]string, error) {
	var reasons []string

	if glossarylint.HasDigits(original) {
		base := glossarylint.StripDigits(original)
		r := fmt.Sprintf("%q carries digits — enumerations and counts (壬95院, 19号魔窟) are written out in the text, not registered", original)
		if base != "" && base != original {
			r += fmt.Sprintf("; if the object recurs, register the base noun %q instead and write the number in the text", base)
		}
		reasons = append(reasons, r)
	}

	if base, level, ok := glossarylint.LevelComposition(original); ok {
		r := fmt.Sprintf("%q looks like one step/grade of a scale (%q) — register the base realm/attribute and write the level in the text "+
			"(«девятая ступень Закалки Тела»), instead of one entry per level", original, level)
		if base != "" {
			r += fmt.Sprintf("; the base here is %q", base)
			if existing, err := e.findByOriginal(ctx, base); err != nil {
				return nil, err
			} else if existing != nil {
				r += fmt.Sprintf(", already registered as [%s] %s → %s", e.assignAlias(existing.ID), existing.TermOriginal, existing.TermTranslated)
			} else {
				r += ", which is not in the glossary yet — register that"
			}
		}
		reasons = append(reasons, r)
	} else if glossarylint.IsNumericOnly(original) {
		reasons = append(reasons, fmt.Sprintf("%q is a number written in numerals — numbers are translated in the text, not registered", original))
	}

	if glossarylint.IsLongCompositional(original) {
		r := fmt.Sprintf("%q is a long compositional name (%d characters) — make sure it recurs as a unit and is not a phrase built from registered parts",
			original, glossarylint.CountCJK(original))
		if parts := e.registeredParts(original); len(parts) > 0 {
			r += "; parts already registered: " + strings.Join(parts, ", ")
		}
		reasons = append(reasons, r)
	}

	dup, err := e.findByTranslated(ctx, translated)
	if err != nil {
		return nil, err
	}
	if dup != nil {
		reasons = append(reasons, fmt.Sprintf("%q is already the translation of %s [%s] — if this is the same person/thing, use that entry instead of a new one; "+
			"if it is a different one, choose a translation that tells them apart", translated, dup.TermOriginal, e.assignAlias(dup.ID)))
	}

	if n := e.createdCount(); n >= hardEntryBudget {
		reasons = append(reasons, fmt.Sprintf("%d entries were already created in this chapter — that is far above what one chapter should add; "+
			"register only proper nouns that will recur", n))
	}

	return reasons, nil
}

// findByOriginal looks a term up across the whole read scope.
func (e *ToolExecutor) findByOriginal(ctx context.Context, term string) (*domain.GlossaryEntry, error) {
	for _, gid := range e.glossaryIDs {
		found, err := e.glossaryRepo.FindByOriginalTermInScope(ctx, gid, term, e.scope)
		if err != nil {
			return nil, err
		}
		if found != nil {
			return found, nil
		}
	}
	return nil, nil
}

// findByTranslated looks for an entry that already owns this translation
// (case-insensitively) anywhere in the read scope.
func (e *ToolExecutor) findByTranslated(ctx context.Context, term string) (*domain.GlossaryEntry, error) {
	for _, gid := range e.glossaryIDs {
		found, err := e.glossaryRepo.FindByTranslatedTermInScope(ctx, gid, term, e.scope)
		if err != nil {
			return nil, err
		}
		if found != nil {
			return found, nil
		}
	}
	return nil, nil
}

// registeredParts lists known entries whose original is a proper substring of
// the proposed one — the fingerprint of a composition.
func (e *ToolExecutor) registeredParts(original string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var parts []string
	for _, k := range e.known {
		if k.original == original || k.original == "" {
			continue
		}
		if strings.Contains(original, k.original) {
			parts = append(parts, k.original)
			if len(parts) == maxListedParts {
				break
			}
		}
	}
	return parts
}

func (e *ToolExecutor) targetLangName() string {
	if name := lang.Name(lang.Code(e.targetLang)); name != "" {
		return name
	}
	return e.targetLang
}

func (e *ToolExecutor) alreadyExists(existing *domain.GlossaryEntry) string {
	alias := e.assignAlias(existing.ID)
	// The model asked for this term and is told to use this entry for it.
	e.touch(existing.ID)
	return fmt.Sprintf("ALREADY EXISTS: [%s] %s → %s. Use update_glossary_entry with entry_id=%s to change.",
		alias, existing.TermOriginal, existing.TermTranslated, alias)
}

func (e *ToolExecutor) updateGlossaryEntry(ctx context.Context, args map[string]any) (string, error) {
	aliasStr, _ := args["entry_id"].(string)
	translated, _ := args["term_translated"].(string)

	if aliasStr == "" || translated == "" {
		return "error: entry_id and term_translated are required", nil
	}

	entryID, ok := e.resolveAlias(aliasStr)
	if !ok {
		return fmt.Sprintf("Unknown alias '%s'. Use search_glossary first.", aliasStr), nil
	}

	translated = strings.TrimSpace(translated)
	// B-63: same rule as propose_glossary_entry — report, never strip.
	if msg := e.cjkResidue(translated); msg != "" {
		return "error: term_translated: " + msg, nil
	}
	singular, plural, formsErr := declensionArgs(args, translated)
	if formsErr != "" {
		return formsErr, nil
	}
	ctxNote, _ := args["context"].(string)
	ctxNote = strings.TrimSpace(ctxNote)
	// The context standard (§3.11) holds for updates as well.
	if msg := e.checkContext(ctxNote); msg != "" {
		return msg, nil
	}

	existing, err := e.glossaryRepo.GetEntryByIDInScope(ctx, entryID, e.scope)
	if err != nil {
		return "", err
	}
	if existing == nil {
		return fmt.Sprintf("Entry '%s' not found.", aliasStr), nil
	}
	if !existing.AutoGenerated {
		return fmt.Sprintf("Entry '%s' was created by a user and cannot be auto-updated.", aliasStr), nil
	}

	existing.TermTranslated = translated
	// §3.18: the call carries the WHOLE declension set for the number it
	// declares — an update replaces both blocks, it never merges with what was
	// stored (a term that loses its plural says so with number=sg).
	existing.Singular = singular
	existing.Plural = plural
	if ctxNote != "" {
		existing.Context = &ctxNote
	}
	if e.embedFn != nil {
		emb, err := e.embedFn(existing.TermOriginal + " " + translated)
		if err == nil {
			existing.Embedding = &emb
		}
	}

	// Guarded update (B-6): the store refuses if the entry was claimed by a user
	// or modified since we read it.
	if err := e.glossaryRepo.UpdateEntryInScope(ctx, existing, e.scope); err != nil {
		if errors.Is(err, domain.ErrConflict) {
			return fmt.Sprintf("CONFLICT: entry '%s' was modified or claimed by a user meanwhile. Run search_glossary again and use the current translation.", aliasStr), nil
		}
		return "", fmt.Errorf("update glossary entry: %w", err)
	}
	e.touch(entryID)
	return fmt.Sprintf("UPDATED: [%s] %s → %s.", aliasStr, existing.TermOriginal, translated), nil
}

func (e *ToolExecutor) publishChapter(ctx context.Context, args map[string]any) (string, error) {
	rawTitle, _ := args["title"].(string)
	rawTitle = strings.TrimSpace(rawTitle)
	text, _ := args["text"].(string)
	text = strings.TrimSpace(text)
	if text == "" {
		return "error: text is required and must not be empty", nil
	}
	// B-69: a chapter whose ORIGINAL has a title must be published with the
	// translated one; an original without a title publishes titleless. Both
	// branches are explicit — neither is a default for a missing value.
	if msg := e.missingTitle(rawTitle, "publish_chapter"); msg != "" {
		return msg, nil
	}

	// Output hygiene (B-38/B-41): malformed or unknown glossary tags must
	// never reach the published text — the model fixes and republishes.
	if msg := e.tagResidue(rawTitle); msg != "" {
		return "error: title: " + msg, nil
	}
	if msg := e.tagResidue(text); msg != "" {
		return "error: " + msg, nil
	}

	var title *string
	if rawTitle != "" {
		// The title may carry glossary tags too; store its plain text (B-41).
		plain := chunks.PlainText(e.parseChunks(rawTitle), nil)
		title = &plain
	}

	cs := e.parseChunks(text)
	if msg, err := e.validateChunks(ctx, cs); err != nil {
		return "", err
	} else if msg != "" {
		return "error: " + msg, nil
	}
	// B-39: no untranslated Latin-script words in a Cyrillic target.
	plain := chunks.PlainText(cs, nil)
	if msg := e.latinResidue(plain, rawTitle); msg != "" {
		return "error: " + msg, nil
	}
	// B-63: no untranslated source-script characters either. They used to be
	// deleted here, which left a hole in the sentence instead of a fix.
	if msg := e.cjkResidue(plain, rawTitle); msg != "" {
		return "error: " + msg, nil
	}
	// B-47: a summary is not a translation — check paragraph coverage.
	msg, err := e.coverageShortfall(plain)
	if err != nil {
		return "", err
	}
	if msg != "" {
		return "error: " + msg, nil
	}
	chunksJSON, err := json.Marshal(cs)
	if err != nil {
		return "", fmt.Errorf("marshal chunks: %w", err)
	}

	glossaryRefs := 0
	for _, c := range cs {
		if c.GlossaryEntryID != nil {
			glossaryRefs++
		}
	}

	e.PublishResult = &PublishResult{Title: title, Chunks: chunksJSON}
	return fmt.Sprintf("Published: %d chunks, %d glossary references.", len(cs), glossaryRefs), agent.ErrTerminal
}

// coverageShortfall reports a published text that cannot be a full translation
// of its original (B-47): far fewer paragraphs than the original (primary,
// language-neutral, evidence-carrying), or — as a secondary note — a text below
// the runes-per-CJK-char floor. The measurement itself lives in
// internal/quality (§3.14), shared with the check_quality job so the publish
// gate and the post-translation check can never disagree. The returned string
// is model-facing; a Go error means the executor was wired without the
// original, which is a bug and must fail the job.
func (e *ToolExecutor) coverageShortfall(plain string) (string, error) {
	if e.sourceText == "" {
		return "", fmt.Errorf("publish_chapter: executor has no source chapter text (SetSourceChapter was not called)")
	}
	rep, shortfall := quality.Coverage(e.sourceLang, e.sourceText, plain)
	slog.Info("publish_chapter coverage check",
		"ordinal", e.currentOrdinal,
		"source_lang", rep.SourceLang,
		"original_paragraphs", rep.OriginalParagraphs,
		"published_paragraphs", rep.PublishedParagraphs,
		"source_cjk_chars", rep.SourceCJKChars,
		"published_runes", rep.PublishedRunes,
		"runes_per_cjk_char", rep.RunesPerCJKChar,
	)
	if !rep.FloorApplicable {
		slog.Debug("length sanity floor not applicable",
			"source_lang", rep.SourceLang, "ordinal", e.currentOrdinal, "source_cjk_chars", rep.SourceCJKChars)
	}
	return shortfall, nil
}

// missingTitle reports a published/finalized chapter that carries no title
// although its ORIGINAL has one (B-69). The two branches are explicit: many
// chapters genuinely have no name, and for those an empty title is the right
// answer and this returns ""; when the original IS titled, an empty title is a
// model slip that used to leave translated_title NULL without a word to anyone.
// The message quotes the original title so the model does not have to look it
// up again. tool names the tool to call again, because the same rule guards
// publish_chapter and finalize.
func (e *ToolExecutor) missingTitle(rawTitle, tool string) string {
	if rawTitle != "" || e.sourceTitle == "" {
		return ""
	}
	return fmt.Sprintf("error: the original chapter has a title (%q) — call %s again with the translated title", e.sourceTitle, tool)
}

// tagResidue reports malformed/unknown glossary tags in text (B-38/B-41).
// Well-formed <Gn[:idx]>…</Gn> pairs with a KNOWN alias are removed; any
// remaining '<' or '>' — bracket typos (<G6:p1]), spaced tags (< G3:0>),
// unterminated tags, stray '>' inside/after a term, lone closing tags — is a
// residue. Unknown aliases are reported by name. Empty string = clean.
func (e *ToolExecutor) tagResidue(text string) string {
	if text == "" {
		return ""
	}
	var unknown []string
	seen := map[string]bool{}
	rest := text
	var sb strings.Builder
	for {
		loc := openTagRe.FindStringSubmatchIndex(rest)
		if loc == nil {
			sb.WriteString(rest)
			break
		}
		alias := rest[loc[2]:loc[3]]
		closeTag := "</" + alias + ">"
		closeIdx := strings.Index(rest[loc[1]:], closeTag)
		if closeIdx < 0 {
			// Unterminated: keep the tag text so the '<' is caught below.
			sb.WriteString(rest[:loc[1]])
			rest = rest[loc[1]:]
			continue
		}
		if _, ok := e.resolveAlias(alias); !ok && !seen[alias] {
			seen[alias] = true
			unknown = append(unknown, alias)
		}
		sb.WriteString(rest[:loc[0]])
		sb.WriteString(rest[loc[1] : loc[1]+closeIdx]) // inner text (keeps stray '>' visible)
		rest = rest[loc[1]+closeIdx+len(closeTag):]
	}
	if len(unknown) > 0 {
		return fmt.Sprintf("unknown glossary alias %s — use only aliases returned by search_glossary/propose_glossary_entry in this session, then publish again", strings.Join(unknown, ", "))
	}
	cleaned := sb.String()
	if i := strings.IndexAny(cleaned, "<>"); i >= 0 {
		// B-72: window in RUNES, not bytes — a byte-sliced window cuts a
		// Cyrillic letter in half and the model is fed mojibake it then
		// reproduces instead of fixing the tag.
		runes := []rune(cleaned)
		ri := utf8.RuneCountInString(cleaned[:i])
		start := ri - 20
		if start < 0 {
			start = 0
		}
		end := ri + 20
		if end > len(runes) {
			end = len(runes)
		}
		return fmt.Sprintf("malformed glossary tag or stray '<'/'>' near %q — tags must be exactly <Gn:idx>text</Gn> (or <Gn:pidx> for plural), nothing else may contain '<' or '>'; fix and publish again", strings.TrimSpace(string(runes[start:end])))
	}
	return ""
}

var latinWordRe = regexp.MustCompile(`[A-Za-z]{3,}`)
var romanNumeralRe = regexp.MustCompile(`^[IVXLCMivxlcm]+$`)

// cyrillicTargets are target languages where Latin-script words are residue.
var cyrillicTargets = map[string]bool{"ru": true, "uk": true, "be": true, "bg": true, "sr": true, "mk": true, "kk": true}

// latinResidue reports untranslated Latin-script words (e.g. "cultivation")
// in a Cyrillic-target translation (B-39). Empty string = clean.
func (e *ToolExecutor) latinResidue(texts ...string) string {
	if !cyrillicTargets[strings.ToLower(e.targetLang)] {
		return ""
	}
	seen := map[string]bool{}
	var words []string
	for _, t := range texts {
		for _, w := range latinWordRe.FindAllString(t, -1) {
			if romanNumeralRe.MatchString(w) || seen[w] {
				continue
			}
			seen[w] = true
			words = append(words, w)
			if len(words) >= 5 {
				break
			}
		}
	}
	if len(words) == 0 {
		return ""
	}
	return fmt.Sprintf("untranslated Latin-script words in the %s text: %s — translate them (e.g. 修炼 → культивация/совершенствование) and publish again", e.targetLangName(), strings.Join(words, ", "))
}

func (e *ToolExecutor) failChapter(_ context.Context, args map[string]any) (string, error) {
	reason, _ := args["reason"].(string)
	if reason == "" {
		return "error: reason is required", nil
	}
	e.FailReason = reason
	return "Chapter marked as failed.", agent.ErrTerminal
}

// done terminates a glossary-only pass (ModePopulate). It produces no chapter
// output; everything it did already went through the glossary tools.
func (e *ToolExecutor) done(_ context.Context, args map[string]any) (string, error) {
	if s, ok := args["summary"].(string); ok {
		e.DoneSummary = s
	}
	e.Done = true
	return "Glossary pass complete.", agent.ErrTerminal
}

func (e *ToolExecutor) finalize(_ context.Context, args map[string]any) (string, error) {
	rawTitle, _ := args["title"].(string)
	rawTitle = strings.TrimSpace(rawTitle)
	// B-69: the hybrid path publishes the title finalize hands over — the MT
	// stage translates raw text only — so the rule is enforced here, on the
	// same terms as publish_chapter.
	if msg := e.missingTitle(rawTitle, "finalize"); msg != "" {
		return msg, nil
	}
	if rawTitle != "" {
		// B-63: an untranslated title goes back to the model, it is not
		// silently mutilated into a half-title.
		if msg := e.cjkResidue(rawTitle); msg != "" {
			return "error: title: " + msg, nil
		}
		e.FinalizeTitle = &rawTitle
	}
	e.Finalized = true
	return "Glossary preparation complete. Translation will be performed by the translation model.", agent.ErrTerminal
}

// ---------------------------------------------------------------------------
// Alias management
// ---------------------------------------------------------------------------

func (e *ToolExecutor) assignAlias(id uuid.UUID) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	for alias, existingID := range e.aliasMap {
		if existingID == id {
			return alias
		}
	}
	e.aliasSeq++
	alias := fmt.Sprintf("G%d", e.aliasSeq)
	e.aliasMap[alias] = id
	return alias
}

func (e *ToolExecutor) resolveAlias(alias string) (uuid.UUID, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	id, ok := e.aliasMap[alias]
	return id, ok
}

// ---------------------------------------------------------------------------
// Chunk parsing: <G1>text</G1> → structured chunks
// ---------------------------------------------------------------------------

// openTagRe matches <G1>, <G1:3> (singular form 3) or <G1:p2> (plural form 2).
var openTagRe = regexp.MustCompile(`<(G\d+)(?::(p?)(\d+))?>`)
var stripTagRe = regexp.MustCompile(`</?G\d+(?::p?\d+)?>`)

func (e *ToolExecutor) parseChunks(text string) []domain.Chunk {
	var chunks []domain.Chunk
	lastIdx := 0

	for {
		loc := openTagRe.FindStringSubmatchIndex(text[lastIdx:])
		if loc == nil {
			break
		}
		absStart := lastIdx + loc[0]
		alias := text[lastIdx+loc[2] : lastIdx+loc[3]]

		// Parse optional form index from <G1:3> / <G1:p3>.
		var formIdx *int
		plural := false
		if loc[6] >= 0 && loc[7] >= 0 {
			if n, err := strconv.Atoi(text[lastIdx+loc[6] : lastIdx+loc[7]]); err == nil {
				formIdx = &n
			}
			plural = loc[4] >= 0 && loc[5] > loc[4]
		}

		closeTag := "</" + alias + ">"
		closeIdx := strings.Index(text[lastIdx+loc[1]:], closeTag)
		if closeIdx < 0 {
			break
		}
		absCloseStart := lastIdx + loc[1] + closeIdx

		if absStart > lastIdx {
			chunks = append(chunks, domain.Chunk{Text: text[lastIdx:absStart]})
		}
		innerText := text[lastIdx+loc[1] : absCloseStart]
		entryID, resolved := e.resolveAlias(alias)
		if resolved {
			idStr := entryID.String()
			if formIdx == nil {
				zero := 0
				formIdx = &zero
			}
			// Snapshot the published text alongside the reference (B-2/B-3):
			// the reader renders Text; the ref drives highlighting/re-render.
			chunks = append(chunks, domain.Chunk{Text: innerText, GlossaryEntryID: &idStr, FormIndex: formIdx, Plural: plural})
		} else {
			chunks = append(chunks, domain.Chunk{Text: innerText})
		}
		lastIdx = absCloseStart + len(closeTag)
	}

	if lastIdx < len(text) {
		chunks = append(chunks, domain.Chunk{Text: text[lastIdx:]})
	}
	if lastIdx == 0 {
		chunks = []domain.Chunk{{Text: text}}
	}

	// Strip unmatched tags from plain text chunks.
	for i, c := range chunks {
		if c.GlossaryEntryID == nil {
			chunks[i].Text = stripTagRe.ReplaceAllString(c.Text, "")
		}
	}

	return chunks
}

// TaggedText renders stored chunks back into the tagged form the agent
// publishes (`<G1:0>текст</G1>`, `<G1:p2>текст</G1>`), so an existing
// translation can be handed back to the model for revision. Aliases are
// assigned (or reused) per referenced entry; plain chunks are emitted verbatim.
// parseChunks(TaggedText(chunks)) round-trips.
func (e *ToolExecutor) TaggedText(cs []domain.Chunk) string {
	var sb strings.Builder
	for _, c := range cs {
		if c.GlossaryEntryID == nil {
			sb.WriteString(c.Text)
			continue
		}
		id, err := uuid.Parse(*c.GlossaryEntryID)
		if err != nil {
			slog.Error("tagged text: invalid glossary entry id in chunk", "id", *c.GlossaryEntryID)
			sb.WriteString(c.Text)
			continue
		}
		alias := e.assignAlias(id)
		idx := 0
		if c.FormIndex != nil {
			idx = *c.FormIndex
		}
		prefix := ""
		if c.Plural {
			prefix = "p"
		}
		fmt.Fprintf(&sb, "<%s:%s%d>%s</%s>", alias, prefix, idx, c.Text, alias)
	}
	return sb.String()
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// validateChunks checks every glossary reference: entry exists and the
// (plural, form_index) pair is in range. Returns a model-facing message on
// validation failure, or an infra error.
func (e *ToolExecutor) validateChunks(ctx context.Context, chunks []domain.Chunk) (string, error) {
	cache := map[string]*domain.GlossaryEntry{}
	for _, c := range chunks {
		if c.GlossaryEntryID == nil {
			continue
		}
		entry, ok := cache[*c.GlossaryEntryID]
		if !ok {
			id, err := uuid.Parse(*c.GlossaryEntryID)
			if err != nil {
				return fmt.Sprintf("invalid glossary reference %s", *c.GlossaryEntryID), nil
			}
			entry, err = e.glossaryRepo.GetEntryByIDInScope(ctx, id, e.scope)
			if err != nil {
				return "", fmt.Errorf("load glossary entry %s: %w", id, err)
			}
			cache[*c.GlossaryEntryID] = entry
		}
		alias := e.aliasFor(*c.GlossaryEntryID)
		if entry == nil {
			return fmt.Sprintf("glossary entry [%s] no longer exists; run search_glossary again", alias), nil
		}
		idx := 0
		if c.FormIndex != nil {
			idx = *c.FormIndex
		}
		// §3.18: an entry carries a full declension per number it has, so the
		// index is always 0..5 and the only real question is whether the
		// entry has the NUMBER the tag asks for.
		if forms := entry.FormsFor(c.Plural); forms == nil {
			if c.Plural {
				return fmt.Sprintf("[%s] %s is singular-only (number=sg); use <%s:N> without the p prefix, or give it a plural with update_glossary_entry (number=sg_pl), then call publish_chapter again.",
					alias, entry.TermOriginal, alias), nil
			}
			return fmt.Sprintf("[%s] %s is plural-only (number=pl); use <%s:pN>, then call publish_chapter again.",
				alias, entry.TermOriginal, alias), nil
		}
		kind := "singular"
		if c.Plural {
			kind = "plural"
		}
		if idx < 0 || idx >= domain.CaseCount {
			return fmt.Sprintf("[%s] %s has no %s form with index %d (indices are 0..%d: %s). Fix the tag, then call publish_chapter again.",
				alias, entry.TermOriginal, kind, idx, domain.CaseCount-1, caseIndexList()), nil
		}
	}
	return "", nil
}

func (e *ToolExecutor) aliasFor(entryID string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	for alias, id := range e.aliasMap {
		if id.String() == entryID {
			return alias
		}
	}
	return entryID
}

func (e *ToolExecutor) formatEntries(entries []domain.GlossaryEntry) string {
	if len(entries) == 0 {
		return "No entries found.\n"
	}
	var sb strings.Builder
	for _, entry := range entries {
		alias := e.assignAlias(entry.ID)
		// Everything a search hands back is part of what the model is working
		// with for this chapter (§3.16).
		e.touch(entry.ID)
		cat := "other"
		if entry.Category != nil {
			cat = string(*entry.Category)
		}
		fmt.Fprintf(&sb, "- [%s] %s → %s [%s]", alias, entry.TermOriginal, entry.TermTranslated, cat)
		if len(entry.Singular) > 0 {
			fmt.Fprintf(&sb, " sg{%s}", numberedForms(entry.Singular, ""))
		}
		if len(entry.Plural) > 0 {
			fmt.Fprintf(&sb, " pl{%s}", numberedForms(entry.Plural, "p"))
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

// numberedForms renders a declension as "0И:form, 1Р:form" (prefix "p" for the
// plural: "p0И:form"): the index is what a <G1:N> tag carries, the case label
// tells the model which form it is (§3.18).
func numberedForms(d domain.Declension, prefix string) string {
	parts := make([]string, 0, len(d))
	for i, f := range d {
		label := ""
		if i < domain.CaseCount {
			label = domain.CaseLabels[i]
		}
		parts = append(parts, fmt.Sprintf("%s%d%s:%s", prefix, i, label, f))
	}
	return strings.Join(parts, ", ")
}

// caseIndexList renders "0И 1Р 2Д 3В 4Т 5П" for error messages.
func caseIndexList() string {
	parts := make([]string, 0, domain.CaseCount)
	for i, label := range domain.CaseLabels {
		parts = append(parts, fmt.Sprintf("%d%s", i, label))
	}
	return strings.Join(parts, " ")
}

// cjkTargets are target languages written with CJK ideographs: there a Han
// character is the translation, not residue.
var cjkTargets = map[string]bool{"zh": true, "ja": true, "ko": true}

// cjkResidue reports untranslated source-script characters left in the
// translated text (B-63). They used to be DELETED silently, which punched a
// hole in the sentence and hid the failure; now they are reported with the
// snippet they sit in, like every other output-hygiene check. Empty string =
// clean.
func (e *ToolExecutor) cjkResidue(texts ...string) string {
	if cjkTargets[strings.ToLower(e.targetLang)] {
		return ""
	}
	for _, t := range texts {
		runes := []rune(t)
		for i, r := range runes {
			if !glossarylint.IsCJK(r) {
				continue
			}
			end := i
			for end < len(runes) && glossarylint.IsCJK(runes[end]) {
				end++
			}
			return fmt.Sprintf("untranslated source-script characters in the %s text: %q near %q — translate them, then call publish_chapter again",
				e.targetLangName(), string(runes[i:end]), strings.TrimSpace(string(runes[max(0, i-20):min(len(runes), end+20)])))
		}
	}
	return ""
}

func parseStringArray(raw any) []string {
	arr, ok := raw.([]any)
	if !ok {
		if s, ok := raw.(string); ok && s != "" {
			return []string{s}
		}
		return nil
	}
	var result []string
	for _, v := range arr {
		if s, ok := v.(string); ok && s != "" {
			result = append(result, s)
		}
	}
	return result
}

// declensionArgs reads the §3.18 forms block of propose_glossary_entry /
// update_glossary_entry: `number` decides which of `singular` / `plural` must
// be present, each is an object with exactly the six case keys, and the whole
// set has to satisfy the same invariant storage enforces. Every violation is
// a model-facing error string naming the offending field — nothing is dropped
// or repaired silently (the old parseForms did, and shifted every index after
// the dropped item).
func declensionArgs(args map[string]any, termTranslated string) (singular, plural domain.Declension, errMsg string) {
	numberStr, _ := args["number"].(string)
	number := domain.Number(strings.TrimSpace(numberStr))
	switch number {
	case domain.NumberSg, domain.NumberSgPl, domain.NumberPl:
	default:
		return nil, nil, fmt.Sprintf("error: number is required and must be one of %q (singular only), %q (both numbers) or %q (plural only); got %q",
			domain.NumberSg, domain.NumberSgPl, domain.NumberPl, numberStr)
	}

	wantSg := number != domain.NumberPl
	wantPl := number != domain.NumberSg
	sgRaw, hasSg := presentArg(args, "singular")
	plRaw, hasPl := presentArg(args, "plural")

	if hasSg && !wantSg {
		return nil, nil, fmt.Sprintf("error: number=%s but singular was given — a plural-only term has no singular block", number)
	}
	if hasPl && !wantPl {
		return nil, nil, fmt.Sprintf("error: number=%s but plural was given — use number=%s if the term really has a plural", number, domain.NumberSgPl)
	}
	if wantSg && !hasSg {
		return nil, nil, fmt.Sprintf("error: number=%s requires singular: an object with the six keys %s", number, caseKeyList())
	}
	if wantPl && !hasPl {
		return nil, nil, fmt.Sprintf("error: number=%s requires plural: an object with the six keys %s", number, caseKeyList())
	}

	if wantSg {
		singular, errMsg = parseDeclension("singular", sgRaw)
		if errMsg != "" {
			return nil, nil, errMsg
		}
	}
	if wantPl {
		plural, errMsg = parseDeclension("plural", plRaw)
		if errMsg != "" {
			return nil, nil, errMsg
		}
	}

	// One source of truth for the content rules: the same check storage and
	// the human UI run.
	if err := domain.ValidateForms(singular, plural, termTranslated); err != nil {
		return nil, nil, "error: " + err.Error()
	}
	return singular, plural, ""
}

// presentArg reports whether the model actually sent a value; a JSON null is
// "absent", not an empty block.
func presentArg(args map[string]any, key string) (any, bool) {
	v, ok := args[key]
	if !ok || v == nil {
		return nil, false
	}
	return v, true
}

// parseDeclension turns one {"nom":…,"gen":…} object into a Declension. It
// only checks the JSON SHAPE (object, exactly the six known keys, strings);
// emptiness, CJK and the nominative rule belong to domain.ValidateForms.
func parseDeclension(field string, raw any) (domain.Declension, string) {
	if _, isArray := raw.([]any); isArray {
		return nil, fmt.Sprintf("error: %s must be an object keyed by case (%s), not an array", field, caseKeyList())
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Sprintf("error: %s must be an object keyed by case (%s)", field, caseKeyList())
	}
	for key := range obj {
		if _, known := domain.CaseByName(key); !known {
			return nil, fmt.Sprintf("error: %s has an unknown key %q; the keys are exactly %s", field, key, caseKeyList())
		}
	}
	d := make(domain.Declension, domain.CaseCount)
	for i, name := range domain.CaseNames {
		v, ok := obj[name]
		if !ok || v == nil {
			return nil, fmt.Sprintf("error: %s.%s is missing", field, name)
		}
		str, ok := v.(string)
		if !ok {
			return nil, fmt.Sprintf("error: %s.%s must be a string", field, name)
		}
		d[i] = strings.TrimSpace(str)
	}
	return d, ""
}

// caseKeyList renders "nom, gen, dat, acc, ins, pre" for error messages.
func caseKeyList() string { return strings.Join(domain.CaseNames[:], ", ") }

// ---------------------------------------------------------------------------
// toolFunc adapts a method to the agent.Tool interface.
// ---------------------------------------------------------------------------

type funcTool struct {
	def llmclient.Tool
	fn  func(ctx context.Context, args map[string]any) (string, error)
}

func (t *funcTool) Definition() llmclient.Tool { return t.def }

func (t *funcTool) Execute(ctx context.Context, argsJSON string) (string, error) {
	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "error: invalid JSON arguments", nil
	}
	return t.fn(ctx, args)
}

func toolFunc(name, description, schema string, fn func(ctx context.Context, args map[string]any) (string, error)) agent.Tool {
	return &funcTool{
		def: llmclient.Tool{
			Type: "function",
			Function: llmclient.ToolFunction{
				Name:        name,
				Description: description,
				Parameters:  json.RawMessage(schema),
			},
		},
		fn: fn,
	}
}
