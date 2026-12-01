# Plans

Living document. Each section is a workstream. When something ships, note it in
`STATE.md` (append-only) and trim/mark it here. Bugs get an ID (`B-n`) so STATE.md
and commits can reference them.

## 0. Ground rules for this phase

- Fix fundamentals before shipping features (import, modes, human glossary UI).
- Tests first: unit tests against fakes, then integration tests (testcontainers,
  `-tags integration`), **then** the fix. A bug is "done" only when a test that
  failed before the fix passes after it.
- Every bug found later goes into §2 with an ID before it is fixed.

## 1. Context (as of 2026-08-17)

- Backend: Go, Postgres 18 + pgvector, goose migrations (`backend/migrations`),
  squirrel query builder, chi, HTMX templates, PG-backed job queue (SKIP LOCKED),
  agent loop (`internal/agent`) with tool-calling, translator tools
  (`internal/translator/tools.go`), embedder (hugot, ONNX; optional at runtime).
- DB `llm_translator_v2` is **empty** (0 glossaries / 0 entries) — schema and
  chunk-format changes are cheap right now.
- Glossary UI is read-only today (`glossary.html` = search only). No `DeleteEntry`
  in the repo. Human editing is a future path — but tools/chunk model already have
  latent races and integrity holes a human editor (or a second concurrent agent)
  will trigger.
- Concurrency sources today: (a) clicking Translate twice → two batches for the
  same book run in parallel (enqueue only skips *already translated* ordinals, not
  ordinals with active jobs — `pages.go` translate handler); (b) two books sharing
  one glossary via `glossary_attachments` (M:N, forks); (c) future human edits.
  Within one batch, jobs are chained (`.After(prev)`) and tool calls in one turn
  run serially — a single batch is race-free with itself.

## 2. Bugs / integrity holes (found 2026-08-17 audit)

| ID  | Sev | Where | Problem | Fix |
|-----|-----|-------|---------|-----|
| B-1 | high | `translator/handler.go` (translation log save) | `TranslatedChapterID: p.ChapterID` passes the **original** chapter id; FK is `translated_chapters(id)`. `Upsert` result discarded, `translationLogRepo.Create` error ignored → logs never saved. | Use returned translated-chapter id; check + log the error. |
| B-2 | high | `server/pages.go` `readTranslatedChapter` | On missing entry or out-of-range form index the chunk is `continue`d — the word silently vanishes from the sentence. Reachable today: `publish_chapter` doesn't validate form indices (only hybrid annotation does); `update_glossary_entry` replaces `forms`/`forms_plural` wholesale (agent omitting `forms_plural` wipes plurals → existing chapters OOR). | Chunk snapshot text (§3.1) + validate in `publish_chapter` + render fallback to snapshot text. |
| B-3 | high | chunk format (`domain.Chunk.FormIndex`) | Index into `Forms ++ FormsPlural` concatenation. Adding a singular form shifts every plural index in every existing chapter. | `{form_index, plural bool}` (§3.1). |
| B-4 | high | `translator/handler.go` lazy auto-glossary | Two concurrent jobs on a book with no glossary both see zero glossaries → two "Auto" glossaries created+attached; `ListByBookAttachment` orders by `role` only → `glossaries[0]` (write target) nondeterministic; entries split. | Create auto glossary at book creation (in the book-create tx); DB guard: partial unique index on `glossary_attachments(translated_book_id) WHERE role='auto'`; handler fails clearly if none attached (no fallbacks). |
| B-5 | med | `tools.go` `proposeGlossaryEntry` | Checks only `glossaryIDs[0]` but `search_glossary` searches all attached glossaries → term in a shared/base glossary gets duplicated into Auto. Also `CreateEntry` (ON CONFLICT DO NOTHING + fallback SELECT) is race-safe, but the tool reports `CREATED: X → <agent's translation>` even when it got back a pre-existing entry with a *different* translation. | Check every attached glossary; compare returned entry's translation to the proposed one and report `ALREADY EXISTS` when they differ. |
| B-6 | med | `tools.go` `updateGlossaryEntry` + `GlossaryRepo.UpdateEntry` | `auto_generated` checked in Go, then blind `UPDATE … WHERE id=?` — TOCTOU vs. human claiming the entry, and lost-update between two agents (last writer wins, other's forms lost). | `UPDATE … WHERE id=? AND auto_generated=true AND updated_at=?` (optimistic); check rows affected; tool reports conflict to agent. |
| B-7 | low | `pages.go` reader | One `GetEntryByID` per glossary chunk → hundreds of queries per chapter. | `GetEntriesByIDs` batch load. |
| B-8 | low | `storage/glossaries.go` `UpdateEntry` | `Set("updated_at", "now()")` binds a *string* (PG happens to parse it); every other repo uses `sq.Expr("now()")`. | Use `sq.Expr`. |
| B-9 | low | `handler.go` | Prompt built with `glossaries[0].SourceLang` instead of `original.SourceLang`. | Use original. |
| B-10 | low | `handler.go` / `ListByBookAttachment` | Write-target glossary chosen by alphabetical `role` ordering (`'auto' < 'base'`). Accidental. | Explicit role constants + explicit selection of the auto glossary as write target. |
| B-11 | med | `pages.go` translate enqueue | Second click enqueues a second batch for the same ordinals while the first is still running (only *translated* ordinals are skipped). | Also skip ordinals with active `translate_chapter` jobs for the book (or reject if a batch is active). |
| B-12 | med | `pages.go` reader / glossary delete | `glossaries → glossary_entries` is `ON DELETE CASCADE`; deleting a glossary (or an entry, once a UI exists) blanks words in published chapters. | Fixed 2026-08-17: snapshot text (§3.1) already made it non-destructive; `GlossaryRepo.DeleteEntry` now counts referencing chapters (`CountChapterReferences`, jsonb `@>` + GIN index, `00001_schema.sql` (folded from 00003)) inside a tx and refuses with `domain.ErrReferenced`; the delete button answers 409 with the count. Glossary-level delete still cascades — no UI for it (§3.5). |
| B-13 | low | `handler.go` hybrid | `runAnnotationPass` returns error → whole job transient-fails and is retried including the Qwen-MT call (cost). | Fixed 2026-08-19 with B-51: a rejected annotation is repaired in-place (≤2 repair turns, the MT call is made ONCE and reused), and an annotation that stays broken after 3 attempts is a `PermanentError` (`annotationRejectedError`) — the job no longer retries the whole glossary prep + MT call for a dead end. The MT-stage gates (§3.16) run BEFORE the annotation pass, so a doomed chapter never pays for it. Tests: `TestAnnotationPass_RepairsTagResidueOnce`, `TestAnnotationPass_GivesUpAfterTwoRepairs`, `TestPopulateGlossary_AnnotationFailureIsTransientAndDiscardsDrafts` (asserts the 3-attempt budget). |
| B-14 | low | `pages.go` create-translation form | `flow == "" → "hybrid"` fallback. Violates no-fallbacks rule; the form should require a flow. | Fixed 2026-08-17: `server.validFlow` (checks `translator.AllFlows()`); missing/unknown flow → 400. Form `<select name="flow">` has no empty option, left as is. |
| B-15 | low | `service.TranslatedBookService.Create` | Book creation validates target_lang now (added with B-4 fix); the API handler (`translated_books.go` Create) still returns 500 for validation errors instead of 400. | Fixed 2026-08-17: `domain.ErrValidation` sentinel (`domain/errors.go`), service wraps validation errors with `%w`; API `Create` and `originalCreateTranslation` map `errors.Is` → 400 (still logged). "Original not found" → 400 (treated as bad input, not a missing resource). |
| B-16 | med | `service.TranslatedBookService.Create` / API `POST /api/translated-books` | `flow` is never validated server-side — only the HTML form path checks it (B-14). A JSON client can create a book with an empty/unknown flow; it fails later at job time (`SystemPromptForFlow` → `unknown flow`), after the book and its auto glossary exist. | Fixed 2026-08-17: the flow ids moved to `domain` (`domain.FlowAgent`/`FlowHybrid`/`ValidFlow`; `translator.FlowAgent` is now an alias, so no `service → translator` import), and `TranslatedBookService.Create` rejects an unknown/empty flow, a missing `agent_endpoint_id` (both flows) and a missing `translation_endpoint_id` for `hybrid` — all `domain.ErrValidation` → 400 in the API and the form handler, before the book or its auto glossary exist. Tests: `TestTranslatedBookService_Create_FlowValidation`, `TestDomainValidFlow`, `TestCreateTranslationRejectsUnknownFlow`. |
| B-17 | low | `pages.go` `originalCreateTranslation` | `target_lang == "" → "ru"` fallback (same class as B-14; the form's `<select name="target_lang">` always sends a value). | Fixed 2026-08-17: the fallback is gone — `originalCreateTranslation` passes the raw form value on and the service's existing `target_lang is required` check answers 400. The form's `<select name="target_lang">` (a select always submits its selected option) is unchanged. Test: `TestCreateTranslationRequiresTargetLang` (asserts the handler no longer substitutes "ru"). |
| B-18 | low | `server/PageHandler` | Holds the concrete `*storage.GlossaryRepo` (and `*storage.JobRepo`), so the glossary CRUD handlers cannot be unit-tested with fakes — coverage is storage integration tests + template render tests only. | Consumer-side `GlossaryStore` interface in `internal/server` (§3.2 style); then handler tests for 403/404/409 paths. |
| B-19 | low | `templates/pages/glossary.html` add-entry form | A created entry is prepended to the list (`hx-swap="afterbegin"`) regardless of the `term_original` ordering and of which page you are on — its position is only correct after a reload. Same for the total count in the header. | Re-render the list section (or OOB-swap the counter) after a create. |
| B-20 | med | `pages.go` `bookGlossary` | Text mode lists/paginates only `glossaries[0]`, so entries of an attached **base** glossary are invisible — yet semantic search covers every attached glossary, and creation always targets the auto glossary. Inconsistent view of "the glossary". | List across all attached glossaries (show the source glossary per entry) once glossary-level CRUD exists (§3.5). |
| B-21 | low | `pages.go` `bookGlossary` no-glossary branch | The page data omitted `Pagination`, so `partials/pagination` failed (`gt <no value> 1`) and the response was truncated mid-page — a book with no attached glossary showed a broken glossary page. | Fixed 2026-08-17: `server.emptyGlossaryPageData` supplies a 0-page `Pagination` (and `CanEdit`/`Categories`). Test: `TestGlossaryPageWithoutGlossaryRenders`. |
| B-22 | low | `pages.go` book page / chapters partial (`CountActiveByPayloadField`, ~l.361/523) | The "active jobs" badge counts only `translate_chapter`, so a running `populate_glossary` / `refactor_chapter` batch is invisible on the book page (the batch is still listed on /jobs). | Fixed 2026-08-17: the badge is `len(JobRepo.ActiveOrdinalsForBook(bookID))` — the same cross-type map the enqueue guard uses (B-23), so a `populate_glossary`/`refactor_chapter`/`import_chapter` batch is counted too (busy *ordinals*, not jobs). The repo error is logged instead of being dropped into `_`. Test: `TestBookChaptersPartialCountsAllChapterJobTypes`. |
| B-23 | med | `server/modes.go` + `pages.go` translate enqueue | The active-ordinal guard is *per job type*: a `refactor_chapter` and a `translate_chapter` job for the same ordinal can run concurrently and both `Upsert` the translated chapter (last writer wins); `populate_glossary` running next to either races the same glossary entries the other is reading. | Fixed 2026-08-17: `JobRepo.ActiveOrdinalsForBook(ctx, bookID)` returns the busy ordinals over `chapterScopedJobTypes` = `translate_chapter`/`refactor_chapter`/`populate_glossary`/`import_chapter` (status pending/blocked/running) and is used by **all four** enqueue paths (translate in `pages.go`, populate/refactor in `modes.go`, site import in `import_site.go` — that also closes B-29). Decision: `populate_glossary` blocks a concurrent translate/refactor of the same ordinal on purpose — one job per ordinal is the rule, and the populator reads exactly the glossary entries the other job writes. `planTranslation`/`planExisting` stay pure (the map is passed in). Tests: `TestJobRepoActiveOrdinalsForBook` (integration, mixed types/statuses), `TestStartTranslationSkipsOrdinalsWithAnyActiveJob`, `TestRefactorSkipsOrdinalsWithAnyActiveJob`, `TestPopulateGlossarySkipsOrdinalsWithAnyActiveJob`, `TestPlanTranslation_CrossTypeActiveJobsSkipped`, `TestPlanExisting_CrossTypeActiveJobsSkipped`. |
| B-24 | med | `internal/fetcher/shuhaige.go` `FetchChapterList` | For book 58049 (修罗武神) the fetcher returned 61 chapters starting at 第三章 while the site lists 6249 across 125 pages. Causes: ordinals were scanned for **Arabic** digits after 第, but the titles use Chinese numerals — the only digits in them come from the “（加更N）” suffix, so ch.1/2 got ordinal 0 (dropped) and the rest got the bonus-chapter number; `seen[num]` then deduplicated unrelated chapters and the loop stopped as soon as a page added nothing. | Fixed 2026-08-17: `parseShuhaigeListPage` (pure, tested against saved pages 1/2/125 in `internal/fetcher/testdata/shuhaige/`) reads `ul.read li a` in site order + the page count from the `.pagelist select` + the total from the caption; `FetchChapterList` walks page 1..N and numbers chapters **by their position in the list** (gapless), failing loudly instead of truncating. Live: 6249 chapters, ordinal 1 = 第一章 外门弟子. |
| B-25 | low | `templates/partials/book_chapters.html` + every batch handler | `HX-Trigger: translation-started` (translate / populate / refactor, §3.3) had **no listener** anywhere — the chapter list only refreshed on an SSE event or the 30s poll, so a started batch (and an import) looked like nothing happened. | Fixed 2026-08-17 (§3.6): `hx-trigger` on `#book-chapters` gained `translation-started from:body`. Test: `TestChapterListShowsImportedBadge`. |
| B-26 | low | `server/import.go` | An import writes chapters but no `translation_logs` row and publishes no `translation.done` event, so other open book/reader pages learn about it only through their 30s poll (the importing tab is refreshed by B-25's trigger). | Fixed 2026-08-17: both import paths publish `import.done` on the jobs topic — the `import_chapter` job (scope book+chapter, data `{ordinal, source}`) and the file import (`PageHandler` gained an `EventPublisher`; scope book, data `{ordinals, count, source}`), and `book_chapters.html` refreshes on `sse:import.done`. Still open by design: neither path writes a `translation_logs` row (nothing was translated). Tests: `TestImportCommitPublishesImportDone`, `TestImportRefusedPublishesNothing`, `TestImportChapterStoresChapter` (job event), `TestBookChaptersPartialCountsAllChapterJobTypes`. |
| B-27 | low | `server/import_site.go` `bookAlignmentContext` (and `server/import.go`) | The preview loads **every** original chapter (with `raw_text`) and every translated chapter (with its chunks) of the book to build two lookup maps. For «Воинственный Бог Асура» that is 6764 rows of full chapter text per preview click. | Load only the ordinals the range needs (`GetByOrdinal`, or a repo method returning ordinal+title+prefix). Same shape as the §3.6 import, so fix both. |
| B-28 | low | `transfetcher.ChapterNumber` + ifreedom list | One of the 6764 links of the live book is titled «лава 5141. Цель Чу Фэна» with the slug `/lava-5141-cel-chu-fena/` (missing «Г»), so the number cannot be parsed and the chapter is invisible to a range import. The preview now *reports* the count of such links (test: `TestSiteImportPreviewReportsUnnumberedChapters`) but offers no way to import them. | A manual "import this URL as ordinal N" row in the site tab. Do **not** widen the regex to `l?ava-` — that guesses. |
| B-29 | med | `server/import_site.go` commit | The site import does not skip ordinals that already have an active `import_chapter`/`translate_chapter`/`refactor_chapter` job (unlike translate/modes, which skip per job type). Two overlapping imports, or an import next to a translate batch, can both `Upsert` the same ordinal. | Fixed 2026-08-17 with B-23: `commitSiteImport` skips every ordinal in `ActiveOrdinalsForBook` (logged per ordinal) and answers 400 with "all N chapter(s) already have a job" when nothing is left. `PageHandler.jobRepo` is now the consumer-side `JobActivityRepo` interface, so the site handlers stay unit-testable with a fake. Tests: `TestSiteImportSkipsOrdinalsWithActiveJob`, `TestSiteImportAllOrdinalsBusy`. |
| B-30 | low | §3.9 alignment | The mapping the user confirms in the preview is realised only as `translated_chapters.chapter_id`; nothing stores the *piecewise offsets* (`import_alignment` in the §3.9 design). Importing the next slice re-runs the aligner from the raw offset, and a failed job leaves no record of where its chapter was meant to go. | Persist `{from_ru, offset}` (or the confirmed pairs) per translated book once layer 3 exists. |
| B-31 | med | §3.9 site import | Completeness is only checked when the user leaves the boxes on: with "Align with the original" **and** "Check for truncated text" both unticked, a chapter truncated by the auth wall is imported silently (that is exactly what the site returns for an expired session). Both default to on, and the job refuses a page that carries the login prompt, but the guarantee is a UI default, not an invariant. | Superseded 2026-08-18 by B-57: the import-time cut check is gone entirely (it was a false-positive veto). Completeness is now checked once, after the chapter lands, by the `check_quality` sibling every import batch chains (§3.14 `unfinished`) — that is an invariant of the DAG, not a UI default. |
| B-32 | med | `internal/fetcher/shuhaige.go` `FetchBookMeta` | Author came from the desktop book page's first `a[href*='/author/']`, which is a navigation item (“写作榜”), so every shuhaige import recorded the wrong author (58049 → “写作榜” instead of “善良的蜜蜂”). | Fixed 2026-08-17: title/author/cover are read from `div.detail` of the mobile list page (already fetched for the chapter count), the desktop page only supplies the description. Test: `TestShuhaigeParseListPageFirstPage`. |
| B-33 | low | `internal/fetcher/shuhaige.go` (titles) | Shuhaige randomly injects its domain into chapter titles — as a suffix, as a prefix, and sometimes as the **whole** anchor text (`“shuhaige.net”`), differently in every response. Unstripped it ends up in chapter titles; the whole-text case would create a titleless chapter. | Fixed 2026-08-17: `cleanShuhaigeTitle` removes the token wherever it sits (list + chapter `h1`); a title that is left empty marks the page garbled (`errShuhaigeGarbled`) and the page is re-fetched, failing loudly if it stays garbled. Tests: `TestCleanShuhaigeTitle`, `TestShuhaigeFetchChapterListRetriesGarbledPage`. |
| B-34 | med | `translator/modes.go` `refactor_chapter` | In the first real e2e run the agent answered a refactor instruction by calling `publish_chapter` with the **input text byte-identical** — nothing was changed, yet the job completed successfully, wrote a `translation_logs` row and published `translation.done`. A user who asks for an edit gets "done" and an unchanged chapter (and pays for it). | Fixed 2026-08-17: the handler compares the published chunks *and* title with the stored ones (`unchangedRefactor`, decoded chunks, so JSON formatting cannot hide a no-op). Unchanged → no `Upsert`, job completes with progress "ch.N: no changes", `slog.Warn` with the truncated instructions, and the event is `refactor.noop` instead of `translation.done` (the tokens are still logged against the existing row). Tests: `TestRefactorChapter_NoOpPublishIsNotUpserted`, `TestRefactorChapter_ChangedTitleIsUpserted`. |
| B-35 | high | `internal/agent/loop.go` + `translator` handlers | If the model writes the translation as plain assistant **content** instead of calling `publish_chapter`, `agent.Run` treats the turn as a natural stop and returns; the handler then fails the job with a PermanentError and the whole chapter (26k characters, already paid for, including a prefix-continuation repair) is thrown away. Hit once in the second e2e run (ch.2, `tool_calls=0 finish_reason=length` → continued to `stop`). | Fixed 2026-08-17: `agent.Config.OnNaturalStop`/`MaxNudges` — a natural stop while the mode's terminal tool has not fired pushes a Russian user message back (`NudgePublishChapter` / `NudgeFinalize` / `NudgeDone`) and continues the loop, at most `maxTerminalNudges` = 2 times, each logged at warn; the third stop fails the job as before, with the first 200 chars of the content in the error. Tests: `TestNaturalStopNudgeIsAppendedAsUserMessage`, `TestNaturalStopGivesUpAfterMaxNudges`, `TestNaturalStopHookCanDecline`, `TestTranslateChapter_ContentInsteadOfPublish_IsNudgedAndSaved`, `TestTranslateChapter_ContentOnlyThreeTimes_IsPermanentError`, `TestTranslateChapter_HybridFinalizeIsNudged`, `TestRefactorChapter_ContentInsteadOfPublish_IsNudged`, `TestPopulateGlossary_ContentInsteadOfDone_IsNudged`. |
| B-36 | low | `templates/partials/book_chapters.html` + `translator/modes.go` | A refactor that changes nothing now publishes `refactor.noop` (B-34), but the chapter list listens for `sse:translation.done, sse:import.done, sse:job.status_changed` only — the open page learns about the no-op through the 30s poll (which shows nothing, because nothing changed). The user sees a green job and no explanation unless they open the batch. | Fixed 2026-08-17: `book_chapters.html` now triggers on `sse:refactor.noop` as well (`sse:translation.done, sse:import.done, sse:refactor.noop, sse:job.status_changed, translation-started from:body, every 30s`). Surfacing the job's progress message on the book page is still open. Test: `TestBookChaptersPartialCountsAllChapterJobTypes`. |
| B-37 | low | `templates/pages/endpoints.html` + `server/pages.go` | `max_output_tokens` (§3.7) is required and settable only when an endpoint is **created**: the endpoints page has no edit form, so raising the limit after a truncation error means going through `PATCH /api/endpoints/{id}` or SQL. | Add an inline edit form for the endpoint fields (the service/API already validate and answer 400 on a bad value). |
| B-38 | high | `translator/tools.go` `parseChunks`/`publishChapter` | Model sometimes emits malformed tags (`<G6:p1]text</G6>`, `<G8:1` without `>`); `stripTagRe` only removes well-formed tags, so the residue is published verbatim (A/B run 2026-08-17: `effort_low` ch.4 had 40 residues, ch.5 had 2). | Fixed 2026-08-18: `ToolExecutor.tagResidue` (well-formed known-alias pairs removed, any remaining `<`/`>` or unknown alias → error to the model) runs in `publish_chapter` (title + text) and the hybrid annotation pass. Test: `TestPublishChapter_RejectsTagResidue`. |
| B-39 | med | `translator/prompts.go` + `publishChapter` | DeepSeek V4 (all thinking settings) sometimes leaves the English word "cultivation" for 修炼 in Russian output (A/B 2026-08-17: 4 chapters across 3 variants). | Fixed 2026-08-18: `latinResidue` rejects Latin-script words (≥3 letters, not roman numerals) when the target is Cyrillic; prompt says 修炼 → культивация. Test: `TestPublishChapter_RejectsLatinWordsInCyrillicTarget`. |
| B-40 | med | `agent/loop.go` usage accounting | `totalUsage.PromptTokens = resp.Usage.PromptTokens` keeps only the LAST turn's prompt; every turn re-bills the whole prompt (mostly cache hits), so logged input is far below billed input (dashboard 3.4M vs logs ~1.8M on 2026-08-17). Cached tokens likewise. | Fixed 2026-08-18: prompt/cached/completion/reasoning tokens summed over turns; `Result.LastPromptTokens` keeps the context-size signal. Test: `TestUsageAccumulation`. |
| B-41 | high | `translator/tools.go` `publishChapter` (title) + `parseChunks` | Glossary tags leak into published text: (a) the TITLE is never parsed — `<G64:0>Отказ от долга</G64>` was stored verbatim in `translated_title` (Luna, A/B 2026-08-18 ch.10); (b) in the body Luna emitted tags that survived as text (`<G55:1>…</G55>`, `< G33:0>` with a space) — 3 of 10 chapters. Same family as B-38. Also (round 3, Luna over Responses): `<G5:0>Чу Фэн></G5>` → the inner text keeps a stray `>` (45 occurrences in 10 chapters) — the residue check must also reject `>` immediately before a closing tag / inside inner text. | Fixed 2026-08-18 together with B-38: title parsed to plain text (`TestPublishChapter_TitleTagsAreParsed`); spaced tags, stray `>`, lone closing tags and unknown aliases all rejected. |
| B-43 | low | `translator/tools.go` `PreloadAliases` | The per-glossary `ListEntries` error was dropped into a bare `continue`: a failing read silently produced a job with **no aliases**, so every `<G1>` tag in the published text degraded to plain prose and every term looked new to `propose_glossary_entry`. Violates "never swallow repo errors". | Fixed 2026-08-18 (§3.11): the error is logged with `slog.Error` (glossary id + error) before the `continue`. |
| B-44 | low | `translator/tools.go` `glossaryTools` | `search_glossary_semantic` is offered in every mode even when `Deps.Embed == nil` (the embedder is optional at runtime): the model calls it, gets "Semantic search unavailable", and burns a turn. Seen on the first chapter of every §3.11 long-run shard (no embedder configured there). | Register the tool only when `embedFn != nil`. Not fixed yet — it changes the tool set the A/B runs compare, so it wants its own test-first change. |
| B-45 | low | `server/endpoints.go` `testEndpoint` | Since §3.12 `llmclient.FromEndpoint` refuses an api_type it does not know, so the endpoints page's **Test** button now answers "unsupported api_type \"qwen-mt\"" for the Qwen-MT row. It used to ping it as a chat completion (Qwen's `/compatible-mode/v1` accepts that) — by accident, because the old factory returned the OpenAI client for every api_type. | Fixed 2026-08-18: `EndpointHandler.Test` routes `api_type == "qwen-mt"` to `testQwenMT` (`llmclient.NewQwenMT` + a `你好` zh→ru ping with the endpoint's `max_output_tokens`); every other api_type still goes through `FromEndpoint`. Tests: `server.TestEndpointTestQwenMT` (httptest MT server: `/chat/completions`, `translation_options`, `max_tokens` = endpoint limit) and `server.TestEndpointTestUnknownAPIType`. |
| B-46 | low | `internal/aligner/aligner.go` | `Align` and `CheckCut` hard-code `MaxOutputTokens` (4096 and 256) instead of taking the endpoint's `max_output_tokens`. §3.7 says the limit always comes from the endpoint row; a long alignment batch can silently hit the 4096 ceiling and come back truncated (the aligner then fails to parse it, blaming the model). | Fixed 2026-08-18: `AlignRequest.MaxOutputTokens` and a `maxOutputTokens` argument on `CheckCut` are required (≤ 0 → error, no default), a truncated answer is an error naming `max_output_tokens` and the limit, and both callers pass `ep.MaxOutputTokens` (`server/import_site.go` `alignSiteChapters`, `jobs/import_chapter.go` `checkChapterCut` — where the job already wraps aligner errors in `domain.TransientError`). Tests: `aligner.TestAlignRequiresMaxOutputTokens` / `TestAlignPassesMaxOutputTokens` / `TestAlignRejectsTruncatedResponse` / `TestCheckCutRequiresMaxOutputTokens` / `TestCheckCutPassesMaxOutputTokens` / `TestCheckCutRejectsTruncatedResponse`, `server.TestSiteImportAlignUsesEndpointMaxOutputTokens` / `TestSiteImportAlignReportsTruncatedAnswer`, `jobs.TestImportChapterCutCheckUsesEndpointMaxOutputTokens` / `TestImportChapterCutCheckTruncatedIsTransient`. |
| B-47 | high | `translator/tools.go` `publishChapter` | A model can publish a SUMMARY instead of a translation and nothing stops it: fcia A/B 2026-08-18, Luna effort-low ch.16/17 came back at 28% of the expected length (4.3 KB vs 15 KB), ch.20 at 84%; judges flagged "heavy summarization". Human/flash translations run 2.5–3.5 Russian runes per CJK char. | Fixed 2026-08-18, two parts, prompt first. (a) `noSummarySection` («Перевод — НЕ пересказ (нарушение = брак)», «переводи КАЖДОЕ предложение и КАЖДЫЙ абзац оригинала», «НИКОГДА не сокращай, не резюмируй», объём 2.5–3.5×) spliced via `{{NO_SUMMARY}}` into `AgentTranslatorPrompt` and `RefactorPrompt`; hybrid-prep deliberately NOT covered (there the agent writes no prose — Qwen-MT does). `publish_chapter`'s tool description now says the text must be the COMPLETE translation, never a summary. Test: `TestPrompts_ForbidSummaries`. (b) Safety net = **paragraph coverage**, not a length ratio (user direction 2026-08-18: a raw `runes < K × cjk` gate is a proxy the model can satisfy by padding and tells it nothing about what it skipped; paragraph counts are evidence). `publishChapter` → `coverageShortfall`: `countParagraphs(original)` vs `countParagraphs(PlainText(cs, nil))` (non-empty lines; fetchers join paragraphs with `\n\n`, the title is a separate column so nothing to strip); published < `minParagraphCoverage` = **0.7** of the original → `"error: the original has N paragraphs, you published M — this looks like a summary, not a translation. Translate EVERY paragraph of the original 1:1 (do not merge or skip paragraphs), then call publish_chapter again"`. Secondary line only, never the primary signal: `minRunesPerCJKChar` floor **zh 1.0, ja 1.0, ko 0.6** (human fixtures run 3.67–4.77 runes/Han char, so 1.0 is ~a quarter of the honest figure; hangul is syllabic → ~a third of zh, hence 0.6); a source language with no CJK chars skips the floor (debug log) while coverage — language-neutral — still applies. Both numbers logged at Info per publish (`publish_chapter coverage check`). Original text + source lang reach the executor via `SetSourceChapter`, called in `chapterJob.newExecutor` (single choke point); `publish_chapter` returns a **Go** error if it was never set — no silent skip. 0.7 fits our contract («не объединяй абзацы»; human mga runs 0.98–1.11) — note the fcia human RU translator merges heavily (0.33–0.69), so a book translated in that style would trip it; revisit after the next A/B. Follow-up: §3.13 segmented publishing. Tests: `TestPublishChapter_RejectsSummary` (84 vs 23 paragraphs), `_AcceptsFullCoverage`, `_AcceptsSomewhatShorterWithFullCoverage`, `_LengthFloorCatchesStubParagraphs` (zh + ko), `_NonCJKSource_FloorOffCoverageOn`, `_GateAppliesToRefactorMode`, `_RequiresSourceChapter`. |
| B-48 | medium | `jobs/import_chapter.go` `checkChapterCut` + `server/import_site.go` | Ticking BOTH “Check for truncated text” and “Import cut chapters anyway” in the site-import dialog makes the import fail: the preview happily plans the cut chapters, then every import job runs its own cut check and refuses the chapter with a `PermanentError`. The user explicitly asked for those chapters and gets nothing. Found while wiring §3.14 (the `cut` flag has to be persisted on exactly those rows). | Fixed 2026-08-18 (§3.14): the payload carries the user's decision (`ImportCut`) and the preview's verdict (`CutNote`); `checkChapterCut` now returns the verdict instead of the error, and the handler only refuses when `ImportCut` is false. When the chapter is imported anyway the verdict is persisted as a `cut` quality flag on the stored row instead of being thrown away. Tests: `jobs.TestImportChapterImportsCutChapterWhenAsked`, `jobs.TestImportChapterFlagsPreviewCutVerdict`, `server.TestSiteImportCarriesCutVerdict`. |
| B-49 | high | `.gitignore` | Root rule `coverage.*` ignored `backend/internal/quality/coverage.go`, so HEAD `cc7c7ef`…`418124f` did not build from a clean checkout (`internal/quality: no non-test Go files`); prod unaffected (built from the working tree). Found 2026-08-18 by the champion-baseline worktree. | Fixed 2026-08-18: rule narrowed to `coverage.out/html/txt`, file committed; the A/B runbook builds from a fresh worktree, which is the regression check. |
| B-50 | med | glossary hygiene (§3.11) | Bare kinship titles get registered as `character` entries (`二伯 → Второй дядя`, `六叔 → Шестой дядя`) next to the proper `陈二伯 → Второй дядя Чэнь`; seen in the challenger glossary of A/B #1 (2026-08-18) and as "kinship-title noise" in the earlier fcia A/B — no gate exists for it in `glossarylint` or the prompt. | Plan: `glossarylint` rule "bare kinship/ordinal-relative term without a surname/given name → NEEDS CONFIRMATION" (list: 伯/叔/舅/姑/姨/哥/姐/弟/妹/爷/奶 + ordinal prefixes 大/二/三…/老), prompt rule in `glossaryRulesSection`; test with the two entries above; verify by a glossary-only A/B. Not started. |
| B-51 | high | `translator/handler.go` hybrid annotation pass | The annotation LLM call is one shot: a malformed tag in its output (`tagResidue`) fails the whole chapter job (hybrid A/B 2026-08-18, ch.4: «malformed glossary tag or stray '<'/'>' near "Взгляд <G20:1>Чэнь Цз"»), unlike `publish_chapter` where the model gets the error back and republishes. The MT translation (paid) is thrown away with it. | Fixed 2026-08-19 (bounded fix-retry, not an agent loop): `runAnnotationPass` keeps the conversation — attempt 1 is `AnnotationPrompt` byte-for-byte as before, and every rejected attempt is answered with the model's own output items plus `AnnotationRepairPrompt` carrying the validator message (≤2 repairs, 3 calls total). Qwen-MT is called once and its text reused across attempts. Tests (with the recorded ch.4 residue): `TestAnnotationPass_RepairsTagResidueOnce` (red: `run: annotation pass: annotation error: malformed glossary tag … "Взгляд <G20:1>Чэнь Цз"`), `TestAnnotationPass_GivesUpAfterTwoRepairs` (red: TransientError, want PermanentError). |
| B-52 | high | `llmclient` Qwen-MT / hybrid flow | Qwen-MT (Alibaba) refuses whole chapters with HTTP 400 `data_inspection_failed` ("Input text data may contain inappropriate content") — 2 of 10 fcia chapters (9, 10) in the hybrid A/B 2026-08-18, retried 3× each as if transient. Xianxia violence trips the provider's moderation; nothing we can fix on our side. | Fixed 2026-08-19: `llmclient.QwenMTHTTPError{Status,Code,Message,Body}` carries the provider's code (both spellings, `data_inspection_failed` / `DataInspectionFailed`); the client retry loop returns immediately on a 4xx≠429 (429/5xx/network still retried), and the hybrid branch turns a `Permanent()` one into `domain.PermanentError`: «qwen-mt refused the chapter: data_inspection_failed — the provider's content filter rejected the text; hybrid flow cannot translate this chapter, use the agent flow». The job now fails once instead of 3× (§3.16 records the genre caveat). Tests: `TestQwenMT_DataInspectionFailedIsNotRetried` (red: «HTTP requests = 3, want 1»), `TestQwenMT_NativeErrorShapeIsParsed`, `TestQwenMT_RateLimitAndServerErrorsAreRetried`, `TestHybrid_ModerationRefusalIsPermanent` (red: TransientError), `TestHybrid_ServerErrorStaysTransient`. |
| B-53 | high | `server/import_site.go` `maxSitePreviewRange` = 50 | Site import refuses ranges over 50 chapters ("import the book in slices"), because the preview fetches one translated page per chapter for alignment/cut check synchronously inside the request. A 211-chapter book (ifreedom klan-kultivatorov, 2026-08-18) cannot be imported in one go — user: "useless cock block". | Fixed 2026-08-18. Cap and “import in slices” texts removed; Preview = chapter list only (title/number mapping over the whole range, no per-chapter fetch); per-chapter fetch + alignment + cut check move into the `import_chapter` jobs (already per chapter, rate-limited, chained after each other), so a whole book is one batch. Payload gained `align`/`site_number`; `cut_note` dropped (the preview has no verdict any more); job timeout 120 s → 300 s (it now does the LLM calls). Unplaceable chapter → PermanentError; cut without `import_cut` → PermanentError, with it → stored + `cut` quality flag. Dead code removed: `alignSiteChapters`, `parseSiteCutVerdicts`, `SiteImportDeps.NewLLM`, the aligner columns of `ImportRow`/`ImportPlan` and the `cut`/`unaligned` statuses. Tests: `TestSiteImportPreviewsWholeBookWithoutFetchingChapters`, `TestSiteImportEnqueuesWholeBook` (211 → 422 jobs, DAG asserted), `TestSiteImportPassesChoicesToJobs`, `internal/jobs/import_align_test.go` (aligns in job / unaligned → permanent / cut ± `import_cut` / no align call when off / out-of-window answer refused). Consequence logged as B-56. |
| B-54 | med | `transfetcher` (translation sites) | No fetch cache: every preview/import re-downloads book page, chapter list and chapter pages; combined with removing the cap this would bombard the site. `fetcher.WithCache` (source sites) is in-memory, 5 min, per process. | Postgres-backed page cache (decision 2026-08-18: not Redis — no new infra, persists across restarts, TTL by `fetched_at`): table `page_cache(site, url, cred_fingerprint, status, body, fetched_at)`, used by both `fetcher` and `transfetcher` via a `WithCache` wrapper; TTL configurable (default 24 h for chapter pages, 10 min for lists), key includes a hash of the cookie (auth wall changes content); a "refresh" checkbox bypasses. Keep the per-host rate limit. Fixed 2026-08-18: `internal/pagecache` (Kind → TTL: chapter 24 h, meta/list 10 min; sha256/16-hex cookie fingerprint, `anon` when none; only 200s stored), `storage.PageCacheRepo` (squirrel), `page_cache` folded into `00001_schema.sql` — **deviation:** the table has an extra `kind` column in the PK, because a book page serves both the meta and the chapter list under one URL. `fetcher.WithCache`/`transfetcher.WithCache` now take the shared cache (the in-memory 5-min cache is gone); what is cached is the PARSED page as JSON, not raw HTML. `Credentials.Refresh` carries the form's new "Refresh (ignore the cached pages)" box. Tests: `internal/pagecache/pagecache_test.go` (hit/miss, TTL per kind, credential separation, refresh bypass, only-200, unknown kind), `fetcher`/`transfetcher` `cached_test.go`, `storage/page_cache_integration_test.go`, and `TestIfreedomLivePageCache` (real ifreedom klan-kultivatorov, opt-in `IFREEDOM_LIVE=1`, skips under `-short`). |
| B-55 | high | `transfetcher/ifreedom.go` | Logged-in ifreedom sessions that fetch chapters quickly get a CAPTCHA stub instead of the chapter: title intact, body «Вы слишком быстро читаете.\n\nВведите:» (65 chars). `FetchChapter` returns it as a normal chapter (probe 2026-08-18 with the user's cookie: ch.61/211 → 65 chars logged-in vs 13 KB anonymous). An import would store the stub (or the cut check would flag it as unfinished at best). | Detect the stub (exact marker «Вы слишком быстро читаете») in `FetchChapter` → typed error `ErrRateLimited`; the import_chapter job maps it to `domain.TransientError` with a longer backoff (the queue's retry), never stores it; the fetcher's per-host spacing for ifreedom logged-in fetches goes up (≥3 s, constant with comment) and the page cache (B-54) makes re-fetches free. Test-first with a recorded stub page in `transfetcher/testdata`. Fixed 2026-08-18: `ErrRateLimited` + marker check in `parseIfreedomChapter` (before parsing, so the stub can never become a chapter), `ifreedomInterval` 1 s → 3 s with a B-55 comment, `import_chapter` maps it to `TransientError` with a "will retry with a longer pause" message, and the cache stores nothing for a failed fetch. Tests: `TestIfreedomRateLimitStub`, `TestIfreedomRealChapterIsNotRateLimited`, `TestIfreedomRequestSpacing`, `TestImportChapterRateLimitStubIsTransient`, `TestCachedSiteDoesNotCacheRateLimitStub`, fixture `testdata/ifreedom_ratelimit_stub.html`. |
| B-56 | med | `server/import_site.go` `addQualityCheck` + `jobs/import_chapter.go` | Introduced with B-53 (2026-08-18): the `check_quality` sibling is built at enqueue time from the ordinal the preview guessed (number + offset), but the import job may align the chapter to a different ordinal. When it does, the sibling checks the ordinal nobody imported and fails permanently («ch.N … has no translation to check»), while the imported chapter gets no quality check. Harmless data-wise (the import itself is correct), noisy on the jobs page. | Fixed 2026-08-18 (a third way, cleanest of the three: the DAG parent hands its result to its dependents). After storing, the import job calls `JobRepo.RetargetChapterDependents(job.ID, "check_quality", chapterID, ordinal)`, which merges the stored `chapter_id`/`ordinal` into the payload of the `check_quality` jobs that depend on it (one UPDATE; raw JSONB `||` + dependency subquery inside squirrel `Set`/`Where`, commented). It runs on EVERY import, shift or not, so no branch guesses; `check_quality`, translate and refactor batches are untouched; a job with no dependents is a 0-row no-op; a failed re-point is a TransientError (the chapter is already stored). `ImportChapterDeps.Dependents` is required — nil is a PermanentError, no fallback. Tests: `TestImportChapterRetargetsQualityCheckAfterShift` / `…WithoutShift` / `TestImportChapterRetargetFailureIsTransient` (unit), and integration `TestImportChapterRetargetsQualityCheckOverRealBatch` (real batch through `EnqueueBatch`, aligner shift 7 → 8, sibling reloaded from Postgres and run: it checks ordinal 8) + `TestRetargetChapterDependentsScope`. Mutation-proved: with the retarget call removed the sibling stays at ordinal 7. |
| B-57 (reverted) | high | `jobs/import_chapter.go` cut veto | The import job FAILS a chapter when the LLM cut check (or the aligner) says "looks cut" unless the user pre-ticked "import cut anyway", with a message blaming the auth wall / cookies. Live 2026-08-18: batch-downloaded ch.101 (subscription bundle, 7.6 KB, complete) failed as "cut by the auth wall — refresh your cookies" — a false positive from an ending comparison, and a nonsense message for a bundle. User: "why does the importer allow… wtf is that logic". The check is also redundant: `check_quality` (§3.14) runs the same ending comparison after import and records `unfinished` as a flag. | Fixed 2026-08-18. A verdict is evidence, never a veto. `CheckCut`/`ImportCut` are gone from `ImportChapterPayload` and `siteImportInput`, the two form checkboxes (`check_cut`, `import_cut`) and every "import cut anyway" text are gone, and `checkChapterCut` + its LLM call are deleted from the import job (no compat shim; a stale form that still posts the values changes nothing). The import now stores the chapter whenever it has text, is not the site's login stub (`AuthWallHint` → `PermanentError`, the one message that may name the cookies) and, with alignment on, could be placed (unplaceable → `PermanentError`). The aligner's `cut`/`note` is written as the §3.14 `cut` quality flag with its detail and logged at Info (`import_chapter: stored with the cut flag`); the ending comparison lives only in `check_quality` → `unfinished`. Consequence: batch-mode imports (§3.17) make **zero LLM calls** unless alignment is on. `ImportOriginalChapterReader` no longer needs `GetByID`. Tests: `jobs.TestImportChapterStoresCutChapterFlagged` (the ch.101 case: stored, `cut` flag with the note, job returns nil — red before the fix with "came back cut by ifreedom.su's auth wall"), `jobs.TestImportChapterCutFlagWriteFailureIsTransient`, `jobs.TestImportChapterLoginStubIsPermanent`, `jobs.TestImportChapterCleanImportWritesNoFlags`, `jobs.TestImportChapterWithoutAlignMakesNoLLMCall`, `jobs.TestImportChapterUnalignedIsPermanent` (unchanged), `server.TestSiteImportFormHasNoCutCheckboxes`, `server.TestSiteImportPassesChoicesToJobs`. Removed with the check: `TestImportChapterCutTextIsPermanent`, `_CutCheckPasses`, `_CutCheckErrorIsTransient`, `_CutCheckGarbageIsTransient`, `_CutCheckUsesEndpointMaxOutputTokens`, `_CutCheckTruncatedIsTransient` (the last two were B-46's import-side coverage; `aligner.TestCheckCut*` and `check_quality` still cover it), `TestImportChapterImportsCutChapterWhenAsked`, `TestImportChapterCutWithoutImportCutStillRefuses`, `TestImportChapterAlignCutIsPermanent`, `TestImportChapterAlignCutImportedWhenAsked`, `server.TestSiteImportPassesCheckCutToJobs`. |
| B-58 | high | `server/import_site.go` batch DAG (§3.17) | In batch mode every `import_chapter` depended only on its group's `fetch_batch`, so imports ran unordered and in parallel: chapters 101–200 landed while chapters in 1–100 had failed. User (2026-08-18): "there is no reason to have chapter 101–200 when there are missing chapters from 1 to 100". | Fixed 2026-08-18: strict chain — `fetch_batch₁ → import 1 → … → import 100 → fetch_batch₂ → import 101 → …`; a failed chapter blocks everything after it, as the per-page chain always did. `check_quality` siblings still hang off their import only. Test: `TestSiteImportBatchDownloadDAG` (rewritten to walk the ordered chain). B-57's "never fail on a cut verdict" was REVERTED the same day: the verdicts on ch.20/29/101 were true (the site serves this server a truncated text) and importing flagged garbage would hide the gaps the user wants stopped. |
| B-59 | med | `pkg/browser` (`MustPage`/`MustClose`/`MustLaunch`/`MustConnect`) | rod `Must*` calls panic when the headless Chromium is gone or a tab cannot be closed; the job worker has no `recover`, so a browser hiccup during an ixdzs8 fetch (§3.19) would crash the whole server instead of failing that job. Found 2026-08-18 while checking tab cleanup. | Error-returning rod calls (`stealth.Page`, `page.Close`, `launcher.Launch`, `rod.Connect`), a `Close()` that makes later calls return an error, and a test that fetches a `data:` URL, closes the browser and asserts the next fetch returns an error instead of panicking (skips when no Chromium). Fixed 2026-08-18: `pkg/browser` has no `Must*` left (`launcher.Launch`, `rod.Connect`, `stealth.Page`, `page.Close`, `SelectAllText`/`Input` with errors), `Close()` is idempotent and makes later calls return `browser is closed`, tab-close failures are logged; test `TestFetchAfterCloseReturnsErrorNotPanic` (red: «fetch after Close panicked: Failed to open a new tab»; green after). Deployed same day. |
| B-60 | med | `templates/pages/book.html` translate dialog + `pages.go` `bookTranslate` / `planTranslation` | The Translate dialog always skips already translated chapters ("Already translated chapters will be skipped") and offers no way to redo them; the only re-translation paths are "Retranslate flagged" (quality flags only) and deleting chapters. User (2026-08-19): "why is there no checkbox with retranslate already translated chapters on translate button thingy". | Add a `retranslate` checkbox ("Retranslate already translated chapters") to the dialog; when ticked `planTranslation` ignores the translated set (active-job ordinals are still skipped, B-23) and the existing translation is replaced by the job's `Upsert`. Fixed 2026-08-19: `planTranslation(…, retranslate bool)`, handler `bookStartTranslation` reads `retranslate`, batch named `Retranslate: …`; active ordinals are still skipped. Tests: `TestPlanTranslation_Retranslate`, `TestStartTranslationRetranslateIncludesTranslated`, `TestStartTranslationWithoutRetranslateSkipsTranslated`, `TestTranslateDialogHasRetranslateCheckbox`. |
| B-61 | high | `translator/modes.go` `PopulateGlossaryHandler` | `populate_glossary` only ever writes glossary entries — the translated chapter it mined keeps its plain-text chunks, so none of the new terms are linked in the reader (imported chapters stay one plain chunk, §3.10 out-of-scope list). User (2026-08-19): "why is populate glossary doesn't update text with glossary items". | After `done`, run the existing annotation pass (`runAnnotationPass`, same as hybrid 12b) over the plain translation with the job-scoped glossary, and in the SAME transaction as `commitGlossary` replace only `translated_chunks` of the existing row (title, source, quality flags, `translated_at` untouched — a new repo method, not `Upsert`, which resets the flags). Annotation failure = TransientError (glossary discarded with it, §3.15 unit). e2e assertion "populate never rewrites the chapter" becomes "text unchanged, chunks reference the new entries". Tests: `TestPopulateGlossary_AnnotatesExistingTranslation`, `TestPopulateGlossary_AnnotationFailureIsTransientAndDiscardsDrafts`, integration `TestTranslatedChapterRepoUpdateChunksKeepsFlags`. Fixed 2026-08-19: after `done` the handler heartbeats `Annotating`, runs `runAnnotationPass` over the chunk body (title excluded — `plainTranslation` now returns body + withTitle; the model still sees the title in its user message), rejects an annotation whose plain text differs from the input (`annotationChangedText`, whitespace-insensitive → TransientError, drafts discarded; `TestPopulateGlossary_AnnotationThatChangesTextIsRejected`), and in the commit tx calls the new `TranslatedChapterRepo.UpdateChunks` (chunks only). Cost: +1 annotation LLM call per populate job. e2e assertion updated (plain text unchanged, source import, ≥1 entry ref); e2e NOT re-run yet. `glossary.populated` event gained `annotated`. |
| B-62 | high | `translator/tools.go` `publish_chapter` (agent flow) | The agent tags only the glossary terms it happened to `search_glossary` for; anything it did not look up is translated untagged even when the entry exists. Live 2026-08-19, ch.199 of «Клан Культиваторов» (retranslate): 85 chunks / 42 refs, `Гу Е` ×9 and `Е Ба` ×7 occur in the text with committed entries (`古叶`, `叶巴`, created by the first pass of the same chapter) and 0 tags — the tool log shows no search for either. User: "chapter 199 doesn't have half the words". Not a regression of B-60/B-61; the agent flow always worked this way. | Plan: `publish_chapter` answers the model with a hint instead of publishing blind — after the existing validation, scan the plain text for `term_translated`/forms of the attached glossaries' committed entries (and this job's drafts) that occur but are not tagged, and return `"error: these glossary terms occur untagged: Гу Е ×9 [G..], Е Ба ×7 [G..] — tag them (forms) or, if they are different things here, republish with confirm_untagged=true"`. String matching is used ONLY as feedback to the LLM (never auto-tagging — §3.5 stays); one extra turn only when something was missed; a `confirm_untagged` flag lets the model override false positives (common words that are also a term, e.g. «глава»). Same hook for `refactor_chapter`. Output-affecting → A/B per RUNBOOK before deploy (champion vs challenger on the ch.199-style chapters; judge tag recall + no text regressions). Tests: `TestPublishChapter_UntaggedGlossaryTermsAreReturnedAsHint`, `TestPublishChapter_ConfirmUntaggedPublishes`, `TestPublishChapter_UntaggedHintIgnoresDraftsOfOtherJobs`. Not started. |
| B-63 | low | `translator/tools.go` `sanitizeCJK` | Leftover CJK characters in MT/annotator output are silently **deleted** (hole in the sentence) instead of being reported like `latinResidue`. Zero occurrences in the judged hybrid run, severity unmeasured. Found by the 2026-08-19 hybrid analysis. | Fixed 2026-08-19: `sanitizeCJK` is gone; every call site trims and calls `cjkResidue` (same style as `latinResidue`, reuses `glossarylint.IsCJK`, skipped when the TARGET language is CJK — `cjkTargets` zh/ja/ko). `publish_chapter` (text+title), `propose_glossary_entry`/`update_glossary_entry` (`term_translated`) and `finalize` (title) return the error string to the model; on the hybrid path CJK in the MT output is a pre-annotation rejection (the annotator may only add markup, so it could not fix it without breaking the markup-only rule) while CJK the annotator itself introduced goes through the repair loop. No legitimate CJK-in-Russian case exists in the fixtures (0 Han chars in all 10 human mga RU chapters). Tests: `TestCJKResidue`, `TestPublishChapter_CJKResidueIsReturnedAsError`, `TestProposeGlossaryEntry_CJKResidueIsReturnedAsError`, `TestHybrid_CJKResidueInMTOutputIsRejected`, `TestHybrid_CJKResidueFromAnnotatorGoesToRepair` (mutation-checked: stubbing `cjkResidue` to `""` turns all of them red). |
| B-65 | med | `translator/handler.go` `runAnnotationPass` (+ `tools.go` `PreloadAliases`) | Same silent fallback as B-64 one function further on: the annotation pass logged a `ListEntriesInScope` failure and `continue`d, so the chapter was annotated with a glossary missing every term of the unreadable glossary — the reader loses the links, nothing says why. `ToolExecutor.PreloadAliases` swallows the same error (the agent then cannot resolve those aliases). Found 2026-08-19 while fixing B-64. | Annotation pass fixed 2026-08-19 (returns the error → TransientError; test `TestAnnotationPass_GlossaryListErrorFailsPass` — the pass fails and the LLM is not called at all; B-64's `TestHybrid_GlossaryListErrorFailsJob` covers the sibling in `runTranslationEndpoint`). `PreloadAliases` still swallows it — it returns no error and its callers live in `setup.go`, out of that batch's file scope. Open (PreloadAliases part). |
| B-67 | med | `translator/handler.go` `runAnnotationPass` + §3.16 markup-only gate | A chapter is lost outright when the annotator will not stop rewriting the MT text: after 3 attempts the job is `PermanentError` and the paid MT translation is thrown away. Measured in the 2026-08-19 scoped-terms A/B: 1 of 10 chapters on the flash challenger (ch.5, «the annotation pass may only ADD glossary tags»), 3 of 10 on the `qwen-mt-plus` variant (ch.2 tag residue, ch.3/ch.6 markup-only). Not caused by that batch — the champion tree has the same code and lost 0 of 7 to it; the failure rate depends on the MT text. | Not started. Options: (a) publish the MT text unannotated when the markup gate is the ONLY thing failing (the translation itself already passed its gates; the reader just loses the glossary links, and `populate_glossary` can annotate it later — B-61), (b) feed the annotator a diff of what it changed rather than a prose complaint, (c) chunk the annotation pass. (a) is the cheapest and turns a lost chapter into a degraded one; it needs a decision because it weakens the "every published chapter is annotated" invariant. Orchestrator note 2026-08-19: (a) is a silent fallback — rejected. Preferred (d): stop asking the annotator to return the whole text at all; have it return only a list of spans `{entry_id, form_index, plural, quoted occurrence}` and let the code place the tags on the MT text by exact-quote lookup (the LLM decides every span — this is not form-matching auto-tagging; a quote that is not found verbatim is returned as an error to the model). Removes the rewrite failure mode entirely and cuts annotation output tokens ~10×. Needs an A/B (output-affecting). |
| B-68 | low | `llmclient/openai.go` chat-completions dialect | The `openai-chat` dialect hardcodes `max_completion_tokens` and `parallel_tool_calls: true`; z.ai (GLM-5.3-Flash, 2026-08-27 survey) documents only `max_tokens` and no `parallel_tool_calls` — both names sit in `reservedFields`, so they cannot be overridden via endpoint options either. Unknown whether z.ai 400s or silently ignores them (silently running at the provider default output cap would violate §3.7). | Probed live 2026-08-27: z.ai **silently ignores** `max_completion_tokens` (asked 30, answered 671) and honours `max_tokens` exactly (`finish_reason:"length"` at 30) — i.e. the worst case, a silent run at the provider default cap, exactly what §3.7 forbids. `parallel_tool_calls:true` is tolerated, so it stays as-is. Fixed 2026-08-27: new endpoint-options key **`token_limit_field`**, consumed by the chat client (`splitTokenLimitField`) and stripped from the options before they are merged into the body — absent → `max_completion_tokens` (unchanged behaviour, OpenAI keeps working), `"max_tokens"` → legacy field, anything else (unknown name, empty string, non-string) is an error raised **before** any request is sent. The limit VALUE is still unsettable via options: `max_tokens`/`max_completion_tokens` stay in `reservedFields`. Tests: `TestChatClient_TokenLimitFieldOption` (4 subtests: legacy field only + knob not leaked into the body + explicit/absent default + reserved-value still rejected), `TestChatClient_TokenLimitFieldInvalidValueErrors` (3 subtests, asserts no request was sent). Red before the fix: «max_tokens = &lt;nil&gt;, want 32768», «token_limit_field leaked into the request body», «expected an error for an invalid token_limit_field». Exercised end-to-end by the GLM-5.3-Flash A/B run (`ab_runs/challenger_glm53flash_fcia10`). |
| B-66 | high | `internal/e2e/ab_test.go` A/B harness variant parsing | An `E2E_AB_VARIANTS` entry **without an `options` key** silently loses every structured field: the parser probes for `"options"` and, not finding it, treats the WHOLE object as the endpoint's options JSON (`v.options = rawV`) and never unmarshals it into the variant struct. `{"hybrid_flash":{"flow":"hybrid"}}` therefore ran the **agent** flow with `{"flow":"hybrid"}` merged into the provider request body — an A/B that looks like it compared hybrid code but did not. Found 2026-08-19 while setting up the scoped-terms A/B (the champion run was launched with exactly that JSON, spotted after ~5 min and killed; no chapter had been written). Same trap for `base_url` / `model` / `api_type` / `max_output_tokens`. | Fixed 2026-08-19: the variant struct's options became an exported `Options json.RawMessage` field and every entry is decoded with `DisallowUnknownFields` — the legacy "bare options object" form is gone, and an unknown or misspelt key fails the run with the list of accepted keys instead of being silently reinterpreted (no fallback). Verified with `go vet -tags e2e ./internal/e2e/`. |
| B-69 | med | `translator/tools.go` `publishChapter` (and `finalize`, same shape) | A chapter can be published with **no title at all**, silently. The tool schema marks `title` as required, but an empty string satisfies it and the code does `rawTitle = strings.TrimSpace(...)` then `if rawTitle != "" { title = &plain }` — an empty title simply leaves `translated_chapters.translated_title` NULL, with no error to the model and nothing in the log. That is a silent fallback (CLAUDE.md: require explicit data, fail clearly). Found 2026-08-27 in the GLM-5.3-Flash A/B: `ab_runs/challenger_glm53flash_fcia10/glm53flash/001.txt` starts with two blank lines — ch.1 of fcia («第1章 修仙世家，灵根提升») was published titleless while ch.2–10 all got titles, so it is a per-call model slip that our gate should have caught. The DeepSeek champion titled all 10. | Fixed 2026-08-27. The rule is CONDITIONAL, per the user: «empty title is fine since they don't always have name, but when they have name it needs to be translated». So: original title **non-empty** → `publish_chapter` / `finalize` with an empty (or whitespace-only, or absent) `title` returns `"error: the original chapter has a title (\"第2章 陈家镇\") — call publish_chapter again with the translated title"` (the original quoted, so the model needn't search for it) and publishes nothing; original title **empty/absent** → a titleless publish stays legal, unchanged. Not a fallback: both branches are explicit. The executor learns the original title through the existing construction path — `SetSourceChapter(sourceLang, rawTitle, rawText)` in `chapterJob.newExecutor` (no new repo query; the chapter was already loaded for the B-47 coverage gate). Covers `refactor_chapter` for free (same tool, `ModeRefactor`) and the hybrid path through `finalize`, whose error keeps the prep loop running instead of terminating it; a prep run that never satisfies it hits the existing nudge budget and fails the job. Tests: `TestPublishChapter_MissingTitleRejectedWhenOriginalHasOne` (empty/whitespace/absent), `TestPublishChapter_EmptyTitleAllowedWhenOriginalHasNone`, `TestPublishChapter_TitleGateAppliesToRefactorMode`, `TestFinalize_MissingTitleRejectedWhenOriginalHasOne`, `TestFinalize_EmptyTitleAllowedWhenOriginalHasNone`, `TestHybrid_TitlelessFinalizeOfTitledOriginalIsRejected`, `TestHybrid_UntitledOriginalPublishesWithoutTitle`. Output-affecting only in the defect corner (a titleless publish of a titled original now costs one correction turn instead of landing NULL) — same class as B-47/B-63, no A/B. |
| B-70 | high | `internal/agent/loop.go` `executeToolCalls` | **Observability hole:** the string a tool answers the model with was never logged. Only `slog.Error` on an infra failure (`Error: …`) and the `slog.Info("tool call", …)` name line existed, so a model-facing rejection (`"error: …"` — the whole publish gate family: tag residue, unknown alias, chunk validation, latin/CJK residue, coverage) was invisible after the fact. It is also exactly the string that steers the next turn. Found 2026-08-27 investigating the GLM-5.3-Flash A/B: `ab_runs/challenger_glm53flash_fcia10/run.log` shows ch.4 rejecting eight consecutive full-chapter publishes with no way to tell WHAT was rejected (the tool-call log with args+results is persisted only for chapters that finish, so a failed chapter keeps nothing). | Fixed 2026-08-27: `logToolErrorReply(turn, name, result)` in `executeToolCalls` logs every tool reply starting with `"error: "` at `slog.Info` (`msg="tool error reply"`, `turn`, `name`, `reply`), truncated to 500 runes + `…(truncated)` so a quoted chapter body cannot flood the log. Test: `TestAgentLoopLogsToolErrors` (red before: «the error reply fed to the model was not logged» / «the long error reply was not logged at all»). |
| B-71 | high | `llmclient/openai.go` chat dialect + endpoint options | **Dialect protocol violation with z.ai/GLM:** the chat client always DROPS `reasoning_content` (`slog.Info("reasoning content ignored")`) and never replays it, while the GLM-5.3-Flash endpoint was configured with `{"thinking":{"type":"enabled","clear_thinking":false}}`. docs.z.ai (thinking mode / `ChatThinking.clear_thinking`) makes replay a client obligation for that setting: «`false`: Retains `reasoning_content` from prior turns and includes it in the context sent to the model. To enable Preserved Thinking, you must forward the full, unmodified, and correctly ordered historical `reasoning_content` in `messages`. Missing, truncated, rewritten, or reordered blocks may degrade performance or prevent the feature from taking effect.» and, for tool loops, «When using interleaved thinking with tools, thinking blocks should be explicitly preserved and returned together with the tool results.» We asked for Preserved Thinking and then withheld every block — i.e. the A/B ran GLM in a state its own docs call degraded. Found 2026-08-27. | Fixed 2026-08-27 (opt-in, no fallback): new endpoint-options key **`retain_reasoning`** (absent → drop, unchanged for OpenAI/DeepSeek; non-boolean → error before any request is sent). With it on, `parseResponse` emits a `chat_reasoning` history item (a NEW item type — the Responses-API `reasoning` item stays unrepresentable and keeps erroring, §3.12) and `itemsToMessages` replays it as `reasoning_content` on the SAME assistant message as that turn's text and tool calls; a `chat_reasoning` item with the option off is an error, never a silent drop. `splitTokenLimitField` generalised to `splitClientOptions`. Test: `TestChatClient_RetainReasoningRoundTripsReasoningContent` (3 subtests; red before: «retain_reasoning leaked into the request body», «output items = 1, want 2 (reasoning + function_call)», «expected an error for a non-boolean retain_reasoning»). Output-affecting for any endpoint that turns it on → RUNBOOK A/B before it ships in a champion config. |
| B-72 | med | `translator/tools.go` `tagResidue` | The model-facing error message slices the text at **byte** offsets (`start := i - 20`, `end := i + 20`, `cleaned[start:end]`), so on Cyrillic/CJK it cuts mid-rune and hands the model mojibake. Observed live 2026-08-27, `ab_runs/glm53_debug_ch4_fixed/run.log`: «malformed glossary tag or stray '<'/'>' near "\x83льтивации <G18:0>Чэнь Цз"» — the snippet that is supposed to show the model WHERE to fix the tag starts with a broken byte. GLM then republished the same broken tag four turns in a row. `cjkResidue` already does this correctly (`[]rune` + `max/min`); `tagResidue` is the only one left. | Not started (out of scope for the 2026-08-27 GLM investigation — that batch owned `agent/loop.go` and `llmclient/openai.go` only). Fix: convert `cleaned` to `[]rune` and slice on rune indices exactly like `cjkResidue`. Test: `TestTagResidue_SnippetIsValidUTF8` (a malformed tag preceded by ≥20 bytes of Cyrillic → `utf8.ValidString(msg)` and the snippet contains no replacement char). Changes only the string fed to the model on a rejected publish → mildly output-affecting (it should IMPROVE repair success).  Fixed 2026-08-27 by the orchestrator: rune-boundary window in `tagResidue` (`TestTagResidueSnippetIsValidUTF8`, red with the exact `\x83льтивации` mojibake, green after). |
| B-73 | med | `translator/handler.go` hybrid branch (`terminalFired`, the "finished without calling finalize" check) | The hybrid prep run treated `executor.FinalizeTitle != nil` as "the terminal tool fired". With B-69 in place a chapter whose ORIGINAL has no title legitimately finalizes with an empty title, so `FinalizeTitle` stays nil and the handler would nudge the model twice and then fail the job with «agent finished without calling finalize» although `finalize` had fired on the first turn — the chapter is lost and the MT call never happens. Found 2026-08-27 while fixing B-69. | Fixed 2026-08-27: new `ToolExecutor.Finalized bool`, set by `finalize` itself; both the `OnNaturalStop` predicate and the post-loop check read it instead of the title. Test: `TestHybrid_UntitledOriginalPublishesWithoutTitle` (red: «run: agent finished without calling finalize (output: )»). |
| B-74 | high | `backend/fixtures.sql` (tracked in git since `a7a58db`) | The live DeepSeek API key is committed verbatim in the `deepseek-beta` INSERT — the exact key of the live `llm_endpoints` row (checked 2026-09-22), in violation of "never write keys into the repo". Repo is PRIVATE on GitHub, but the key is in history of every clone. Found while renaming the row to `deepseek-flash`. | Partly fixed 2026-09-22. Scope is THREE live keys, not one: `fixtures.sql` also held the live OpenAI (`openai-luna`) and Qwen-MT (`qwen-mt-flash`) keys (already noted in STATE 2026-08-18, never acted on), and its endpoint upserts overwrote `api_key_encrypted` on every `migrator fixtures`. Done: DeepSeek key rotated by the user (new key in the live `deepseek-flash` row, verified); the three `llm_endpoints` INSERTs removed from `fixtures.sql` (endpoints are created via the /endpoints UI). Test: `cmd/migrator` `TestFixturesContainNoAPIKeys` (red: 2 key literals, then widened to catch the dotted Qwen key; green after removal). **Still open (user):** rotate the OpenAI and Qwen-MT keys — they remain in git history, and most of both were also printed into a Claude transcript on 2026-09-22 by a faulty redaction. |
| B-75 | high | `templates/pages/book.html` translate dialog (§3.22) | "Translate Chapters" no longer opens the dialog (user report 2026-09-22, right after the §3.22 deploy). Reproduced in headless Chromium over CDP: `showModal()` alone → stays open; `showModal()` + `htmx.trigger('#translate-peak','peak-refresh')` → closed 1.5 s later. Cause: the peak block's GET sits INSIDE the translate `<form>`, whose `hx-on::after-request="if(event.detail.successful){…close()}"` also fires for the child's request because htmx:afterRequest bubbles — every successful peak refresh 'closed the dialog after submit'. (First guess, a view transition closing the modal, was wrong: `transition:false` did not help in the browser and was reverted.) §3.22's tests only checked markup, never the dialog in a browser. | Fixed 2026-09-22: the form's handler checks `event.detail.elt === this`; `TestTranslateFormLoadsPeakInfo` asserts it (red first). Browser check (patched live page via a local proxy, headless Chromium): opens, stays open when switching to deepseek-flash, reopens. Other close-on-success forms in book.html/original.html contain no nested htmx requests. Follow-up (user: "it now flashes after opening"): each block refresh still ran as a page-wide view transition (counted via a `startViewTransition` hook: 1 on open, 1 per endpoint change) → `hx-swap="innerHTML transition:false"` (asserted in the same test, red first); live count now 0, and the load-time "[VT] REJECTED" console error is gone with it. |
| B-64 | med | `translator/handler.go` `runTranslationEndpoint` | `ListEntriesInScope` error is logged and `continue`d — the chapter is then sent to Qwen-MT with a partial/empty `terms` list and published as if fine. That is a silent fallback (CLAUDE.md: no fallbacks). Found 2026-08-19. | Fixed 2026-08-19: the error is returned (`list glossary entries %s: %w`, still logged with `slog.Error`) → TransientError, and the MT endpoint is never called. Test: `TestHybrid_GlossaryListErrorFailsJob` (red: «err = <nil>, want TransientError»). |

**Status (2026-08-17):** B-1…B-12, B-14, B-15 fixed, each covered by a test that
failed before the fix (see STATE.md), B-21 likewise; B-24, B-32, B-33 fixed;
B-34 and B-35 fixed with §3.7; B-16, B-17, B-22, B-23, B-26, B-29 and B-36
fixed with the cross-type job guard (see the rows).
Open: every row above not marked Fixed (B-18, B-19, B-20, B-27, B-28,
B-30, B-31, B-37, and anything added later). B-13/B-51/B-52/B-63/B-64 fixed
2026-08-19 (hybrid robustness batch); B-65 partially fixed (PreloadAliases open).

**Deploy note (2026-08-17):** all schema changes were folded into `00001_schema.sql` (DB held only fixtures). Deploy = drop/recreate DB → `migrator up` → `migrator fixtures` → `scripts/build_prod.sh` → restart `llm-translator-v2`.

## 3. Design decisions

### 3.1 Chunk format (decided + shipped 2026-08-17)

Current: glossary chunk = `{glossary_entry_id, form_index}`; text resolved at
render time. Gives "rename → all chapters update" but makes edits/deletes
destructive (B-2, B-3, B-12).

New: `{text, glossary_entry_id, form_index, plural}`:
- `text` = snapshot of the form as published (`parseChunks` already has
  `innerText`; it currently discards it).
- Reader always renders `text`; entry ref drives click/popover/highlight and lets a
  *deliberate* "re-render with current glossary" job re-resolve forms.
- `plural` replaces the concatenated index (B-3).
- Trade-off: glossary edits no longer instantly change published text; you run a
  re-render/refactor job. Accepted because it makes human edits and imports safe.

### 3.2 Abstraction for testability

- `internal/translator` depends on concrete `*storage.*Repo` types and calls
  `llmclient.FromEndpoint` directly → cannot unit-test the handler.
- Introduce small interfaces in `translator` (consumer-side, Go style):
  `GlossaryStore`, `ChapterStore`, `TranslatedChapterStore`, `BookStore`,
  `OriginalStore`, `EndpointStore`, `LogStore`, plus `LLMFactory
  func(*domain.LLMEndpoint) llmclient.Client` and a `Translator` (Qwen-MT) factory.
  Storage repos satisfy them unchanged (compile-time asserts in tests).
- Bundle in a `Deps` struct; `TranslateChapterHandler(deps)`.
- Reader chunk→HTML becomes a pure function (`RenderChunks(chunks, entries)`)
  in its own package so it is unit-testable and reusable by the refactorer.
- Fakes live in `internal/translator/fakes_test.go` (in-memory maps). No mock
  framework.

### 3.3 Modes (shipped 2026-08-17)

Shared setup extracted to `translator/setup.go`: `loadChapterJob(ctx, Deps,
bookID, chapterID) (*chapterJob, error)` resolves book / original / original
chapter / agent endpoint / glossary scope (read set + auto glossary as write
target) with the same PermanentError semantics translate had; `chapterJob.
newExecutor` builds the `ToolExecutor` with aliases preloaded.
`Tools(hybrid bool)` became `Tools(mode Mode)` with
`ModeTranslate | ModeHybridPrep | ModePopulate | ModeRefactor`.

Three job types sharing one `ToolExecutor`:
- `translate_chapter` — unchanged behaviour (its tests are the spec).
- `populate_glossary` (`{translated_book_id, chapter_id, ordinal}`) — glossary
  tools + terminal `done`; requires an existing translated chapter
  (`TranslatedChapterStore.GetByBookAndChapter`, missing → PermanentError).
  User message = original text + the current translation as plain text
  (`chunks.PlainText` with entries batch-loaded via `GetEntriesByIDs`). Russian
  `GlossaryPopulatorPrompt`: register terms **with the rendering the provided
  translation already uses**, fix contradicting auto entries via
  `update_glossary_entry`, finish with `done`. Writes a `translation_logs` row
  against the existing translated chapter and publishes `glossary.populated`.
  Never upserts a chapter (it has no publish tool at all).
- `refactor_chapter` (`{…, instructions}`, empty instructions → PermanentError)
  — full translate tool set. User message = original + the stored translation
  rendered back to tagged form by `(*ToolExecutor).TaggedText` (`<Gk:idx>` /
  `<Gk:pidx>`, round-trips through `parseChunks`) + a legend of the referenced
  glossary entries (so the `Gk` aliases mean something to the model) + the
  instructions. Russian `RefactorPrompt`. `publish_chapter` → validated Upsert,
  log, `translation.done`.

Deviations from the plan, deliberate:
- The refactor user message also carries a legend of the glossary entries the
  chunks reference; without it the `Gk` aliases in the tagged text are opaque.
- `populate_glossary` finishing *without* `done` is logged (`slog.Warn`) but not
  an error: the glossary writes already happened through the tools, so failing
  the job would only re-run them.
- `ModePopulate` has no `fail_chapter` (nothing to fail — it never publishes).

UI: `book.html` gains "Populate Glossary" and "Refactor" dialogs next to
"Translate Chapters" (`.HasEndpoint` only — neither mode needs a flow).
Handlers live in `internal/server/modes.go` (`POST /books/{id}/populate-glossary`,
`POST /books/{id}/refactor`), share `startExistingChapterBatch`, RBAC
`write:translated_book`, eligible = chapters that already HAVE a translation
(`planExisting` in `translate_plan.go`), skip ordinals with an active
chapter-scoped job (see below), chain jobs with `.After(prev)`,
`HX-Trigger: translation-started`.

**One job per ordinal (B-23, 2026-08-17).** The enqueue guard is not per job
type: `JobRepo.ActiveOrdinalsForBook` returns the ordinals of a book that have a
pending/blocked/running `translate_chapter`, `refactor_chapter`,
`populate_glossary` or `import_chapter` job, and all four enqueue paths skip
them. Yes, that means a `populate_glossary` batch blocks a translate of the same
chapter — deliberately: the populator reads the very glossary entries the other
job writes, and the other three all `Upsert` the same translated chapter. The
same map is the book page's "active jobs" badge (B-22).

### 3.4 Reader glossary spans

Chunk-aware HTML builder: `<span class="gl" data-entry-id=…>` with popover
(original term, category, context, link to glossary page). `textToHTML` today
escapes one flat string; text chunks may span paragraph breaks so paragraphing
must be chunk-aware.

### 3.5 Human glossary CRUD (shipped 2026-08-17)

Entry-level CRUD on the book's glossary page, inline via HTMX.

Storage (`storage/glossaries.go`):
- `UpdateEntryByUser` — optimistic guard on `updated_at` **only** (a human may
  edit an entry another human already owns); sets `auto_generated=false` (the
  edit claims the entry, so the agent path `UpdateEntry` can no longer touch
  it) and `updated_at=now()`; 0 rows → `domain.ErrConflict`. `Embedding` is
  written only when non-nil so a missing embedder never wipes the vector.
- `CountChapterReferences` — `translated_chunks @> '[{"glossary_entry_id":…}]'`
  (raw SQL: squirrel has no jsonb containment), backed by the GIN index in
  `00001_schema.sql` (folded from 00003).
- `DeleteEntry` — count + delete in one `storage.Tx`; refuses with
  `domain.ErrReferenced` (wrapped with the count) while chapters reference the
  entry (B-12). Not SERIALIZABLE: a publish committed between the two
  statements can still add a reference; accepted, because the reader renders
  the chunk's snapshot text (§3.1) and a dangling ref only loses the popover.
- Creation reuses `CreateEntry` with `AutoGenerated:false`; the handler reports
  409 (not "created") when the ON CONFLICT path returned a pre-existing row.

HTTP (`server/glossary_edit.go`, partials `glossary_entry`,
`glossary_entry_form`, `glossary_notice`):
- `GET /books/{id}/glossary/entries/{entryID}` (card, used by Cancel),
  `…/{entryID}/edit` (form), `POST …/entries` (create in the book's **auto**
  glossary — resolved via `ListByBookAttachment` + `IsAuto`; none → 400, no
  fallback to another attached glossary), `POST …/{entryID}` (save, hidden
  `updated_at` RFC3339Nano → 409 on conflict), `POST …/{entryID}/delete`
  (409 with the reference count when refused).
- Every write requires `write:translated_book` (same as starting a
  translation — agents write the same rows); the card renders Edit/Delete only
  when `CanEdit`. Auto-generated entries carry an `auto` badge.
- List and every HTMX response render through the *same* card partial
  (`glossaryEntryView`). Error responses (400/409) are opted into swapping by a
  page-scoped `htmx:beforeSwap` hook, since htmx ignores error bodies.
- Entries are re-embedded (`term_original + " " + term_translated`) on create
  and save when the embedder is available.

Deliberately **not** built yet:
- Deleting a *referenced* entry. Needs a "re-render chapters" job (§3.3
  `refactor_chapter`) that rewrites the chunks of every chapter pointing at the
  entry before the row goes away; until then the guard just refuses.
- Glossary-level CRUD: create / rename / fork a glossary, attach or detach base
  glossaries to a book (roles `auto`/`base`), per-glossary ownership. The page
  still shows exactly one glossary (B-20).
- Bulk operations (import/export CSV, merge two entries, mass re-categorise).

### 3.6 Import of already-translated books (shipped 2026-08-17)

Upload an existing translation of a book and store it as translated chapters,
so the glossary/refactor modes (§3.3) can work on it. Nothing is sent to an LLM
and **no glossary is touched** — building the glossary from imported chapters is
the separate "Populate Glossary" action the dialog points at.

**Provenance.** `00001_schema.sql` (folded from 00004) adds
`translated_chapters.source TEXT NOT NULL DEFAULT 'agent' CHECK (source IN
('agent','import'))`. The DEFAULT exists only to backfill pre-existing rows:
every write path sets the column explicitly (`domain.ChapterSourceAgent` in
`translator/handler.go` + `translator/modes.go`, `ChapterSourceImport` in the
import handler), `Upsert` also updates it on conflict (re-translating an
imported chapter turns it back into `agent`), and `service.
TranslatedChapterService.Create` rejects a missing/unknown value with
`domain.ErrValidation` (the JSON API answers 400). Imported chapters carry an
`imported` badge in the book chapter list, the all-chapters page and the reader
header.

**Parsing (`internal/importer`, pure).** Two input shapes:
- `ParseZip(r io.ReaderAt, size int64, opts)` — ZIP of UTF-8 `.txt` files, one
  per chapter. Directories, non-`.txt` entries, `__MACOSX/` and AppleDouble
  `._name.txt` sidecars are ignored; the chapter number is the **first integer
  of the base name** (`глава-007-часть-3.txt` → 7). Files without a number,
  duplicate numbers, non-UTF-8 files and empty chapters are errors that list the
  offending files — never a silent drop or renumbering.
- `ParseSingleText(r, splitRe, opts)` — one big `.txt`; every line matching the
  user's Go regex starts a chapter and is its title; chapters are numbered
  1..n in document order; text before the first heading (foreword, TOC) is
  dropped; "regex matched nothing" and empty chapters are errors.
- `Options{FirstLineIsTitle}` moves the first non-empty line of a zip entry into
  the title. `Normalize` (both shapes): CRLF→LF, trailing whitespace stripped
  per line, runs of 3+ blank lines collapsed to one, outer blank lines trimmed.

**Alignment (`server/import_plan.go`, pure).** `planImport(chapters, offset,
originals(by ordinal), existing(translated ordinals), overwrite, skipMissing)`
computes target ordinal = chapter number + offset (negative offsets allowed) and
a status per row: `ok`, `overwrite`, `exists` (already translated → skipped),
`no_original` (no original chapter at that ordinal — unstorable, FK
`translated_chapters.chapter_id`), `skipped` (same, but the user ticked "skip
missing"). `Importable()` = ok + overwrite, `Blocked()` = no_original,
`Refused()` = any no_original: **an import with blocked rows is refused as a
whole**, because importing "most of" an upload leaves a book nobody can reason
about.

**HTTP/UI.** `POST /books/{id}/import/preview` renders the alignment table
(`partials/import_preview`: imported #, → ordinal, imported title, original
title, colour-coded status, counts) with a "Commit import" button;
`POST /books/{id}/import` re-parses, re-plans and upserts the importable rows in
one `storage.Tx` (`TranslatedChapterService.ImportChapters`) with
`Source: import`, `TranslatedChunks = [{"text": …}]` (a single plain-text chunk,
§3.1 snapshot semantics) and the imported title (nil when the upload has none).
Both take the same multipart fields (`file`, `mode=zip|text`, `split_regex`,
`first_line_is_title`, `offset`, `overwrite`, `skip_missing`), body capped at
64 MiB (`http.MaxBytesReader`, `maxImportUpload`). RBAC: `write:translated_book`
(the button and the dialog only render with it). The preview swaps into
`#import-preview` *inside* the form, so the file input keeps its selection and
the commit button re-submits the same form (`hx-include="#import-form"`).
Errors and refusals answer 400 with the same partial, opted into swapping by a
page-scoped `htmx:beforeSwap` hook; success sends
`HX-Trigger: translation-started` (B-25).

Deviations from the plan, deliberate:
- The transaction lives in the service (`ImportChapters`), not in the handler:
  `PageHandler` has no `*storage.DB` and the existing tx-owning code
  (`service.TranslatedBookService.Create`) sits in the same layer.
- `Blocked` and `Refused` are methods on `ImportPlan`, not fields.
- `._name.txt` sidecars are ignored next to `__MACOSX/` — otherwise a macOS zip
  fails with "duplicate chapter numbers".
- Text mode ignores `first_line_is_title`: the matched heading line *is* the
  title.
- `service.TranslatedChapterService.Create` (JSON API) now requires an explicit
  `source`; there is no default in Go code.

Not built (and deliberately out of scope):
- Fetching an existing translation from a translation site (the site fetchers
  only know originals) — file upload only.
- EPUB/FB2/DOCX input, HTML sanitising: UTF-8 plain text only.
- Re-alignment tools: splitting/merging imported chapters, matching by title or
  content similarity, per-row manual ordinal edits. The only alignment knob is
  one global offset (+ "skip missing"); everything else is refused with an
  explanation and fixed by re-uploading.
- Annotating imported chapters with glossary terms (that is an LLM pass, and
  §3.5 explicitly forbids form-matching); imported chapters stay single
  plain-text chunks until a `refactor_chapter` job rewrites them.
- No import job/queue: the upload is parsed and stored inside the request
  (64 MiB cap keeps that bounded).

## 4. Test plan

### 4.1 Unit (no DB, `go test ./...`)

- `translator/tools_test.go`: parseChunks keeps snapshot text; plural flag;
  publish validates form index (returns error to agent, no PublishResult);
  propose checks all glossaries; propose reports ALREADY EXISTS when repo returns
  a different translation; update reports conflict when store says 0 rows.
- `translator/handler_test.go` (fakes + scripted fake LLM): saves translation log
  with the translated chapter id (B-1); uses `original.SourceLang` (B-9); fails
  clearly when no glossary attached (B-4 policy); picks auto glossary as write
  target explicitly (B-10); hybrid path stores annotated chunks.
- `render` package: renders snapshot text when entry missing / OOR (B-2);
  batch-load helper called once (B-7); spans carry entry id; paragraphs split
  correctly across chunks.

### 4.2 Integration (`//go:build integration`, testcontainers Postgres pgvector,
goose migrations applied)

- `storage`: `CreateEntry` concurrent same-term → one row, both callers get same
  id; `UpdateEntry` guarded → 0 rows when `auto_generated=false` or stale
  `updated_at` (B-6); auto-attachment unique index (B-4); `translation_logs`
  insert with translated chapter id succeeds and FK rejects original id (B-1);
  `GetEntriesByIDs` (B-7); translated chapter upsert idempotent.
- `service`: book creation creates + attaches auto glossary atomically (B-4).

## 5. Order of work

1. ~~docs (this file, STATE.md), CLAUDE.md.~~ done
2. ~~Abstraction (§3.2).~~ done
3. ~~Unit tests (§4.1).~~ done
4. ~~Integration tests (§4.2).~~ done
5. ~~Fix B-1…B-11, chunk format §3.1, reader spans §3.4.~~ done
6. Modes §3.3 → human glossary CRUD §3.5 (+ B-12 guard) → import §3.6.
   Small leftovers first: B-14, B-15.

## 3.7 DeepSeek fold-in + explicit output limit (shipped 2026-08-17)

**Decision:** DeepSeek is a plain OpenAI-compatible endpoint. The `/beta` base
URL existed only for prefix completion, which existed only to repair answers
truncated by a hard-coded 8192-token cap. With the cap replaced by explicit
per-endpoint configuration, the repair (and the whole custom client) is gone:
truncation is a configuration error the user fixes by raising a number, not
something the code papers over.

Shipped:
1. `llm_endpoints.max_output_tokens INT NOT NULL CHECK (> 0)` (folded into
   `00001_schema.sql`) → `domain.LLMEndpoint.MaxOutputTokens` (plain `int`, no
   pointer, no default) through storage / service / API / HTML form. The
   service wraps the failure in `domain.ErrValidation`, so both the JSON API
   and the endpoints form answer **400** (B-15 pattern). Test:
   `TestEndpointMaxOutputTokensRoundTrip` (integration),
   `TestEndpointCreateRequiresMaxOutputTokens`.
2. `agent.Config.MaxTokens` is required — `agent.Run` refuses to start without
   it (`TestMaxTokensIsRequired`), and so does the OpenAI/Qwen-MT client
   (`TestOpenAIRequiresMaxTokens`). It is filled from the endpoint in
   `loadChapterJob` (missing → PermanentError before any call is made), for the
   translate/populate/refactor loops, the hybrid annotation pass (was 16384)
   and the Qwen-MT call (`translationEndpoint.MaxOutputTokens`). Tests:
   `TestTranslateChapter_MaxTokensComesFromEndpoint`,
   `TestTranslateChapter_EndpointWithoutMaxOutputTokens_IsPermanentError`,
   `TestTranslateChapter_AnnotationPassUsesEndpointLimit`.
3. `finish_reason == "length"` → `agent.Run` returns a `domain.TransientError`
   naming the limit ("output truncated at N max_output_tokens; raise the
   endpoint's max_output_tokens") and logs at error;
   `handleTruncation`/`PrefixContinue`/`llmclient.Continuator`/
   `llmclient/deepseek.go` are deleted. `FromEndpoint` always builds the
   OpenAI client — `api_type = "deepseek"` survives as a **compat alias** for
   existing rows. Tests: `TestTruncatedResponseIsTransientError`,
   `TestFromEndpointDeepSeekIsOpenAI`.
4. OpenAI client: `reasoning_content` is parsed and ignored for the answer
   (logged, never concatenated); `completion_tokens_details.reasoning_tokens`
   is surfaced as `Usage.ReasoningTokens` — **not** added to
   `CompletionTokens`, because providers already count reasoning inside it
   (deviation from the original plan wording, to avoid double counting). The
   endpoint's `options` JSONB is merged into every request body as top-level
   fields (`{"thinking": {"type": "disabled"}, "reasoning_effort": "low"}`),
   with no defaults; a key the client controls (`model`, `messages`,
   `max_tokens`, `tools`, `parallel_tool_calls`) is an error, never a silent
   override. Tests: `TestOpenAIPassesEndpointOptionsThrough`,
   `TestOpenAIWithoutOptionsSendsNoExtraFields`,
   `TestOpenAIRejectsReservedOption`, `TestOpenAIIgnoresReasoningContent`.
5. Endpoints page: required "Max Output Tokens" field with a hint (agent 32768,
   Qwen-MT 8192) and the value shown on each endpoint card; the API-type option
   reads "DeepSeek (OpenAI-compatible)". `fixtures.sql` carries the new column
   (`deepseek-beta` row → `https://api.deepseek.com`, `deepseek-v4-flash`,
   32768; `qwen-mt-flash` → 8192). e2e endpoints take
   `E2E_AGENT_MAX_OUTPUT_TOKENS` / `E2E_MT_MAX_OUTPUT_TOKENS` (required, fails
   before spending money).

**Live DB (user action, not done here):** the `llm_endpoints` row used by the
running server still points at `https://api.deepseek.com/beta` with model
`deepseek-chat` and has whatever `max_output_tokens` the fixtures set. Edit that
row: `base_url` without `/beta`, `model_name = deepseek-v4-flash`,
`max_output_tokens` large enough for a whole chapter (32768 was used in
testing). The schema change means the DB must be recreated + `migrator up` +
`migrator fixtures` anyway (deploy note in §2).

## 3.8 Real-data e2e tests (shipped 2026-08-17)

`internal/e2e`, build tag `e2e`, run on demand:
`go test -tags e2e ./internal/e2e -v -timeout 90m` (also in CLAUDE.md). It skips
with a clear message unless `E2E_AGENT_API_TYPE/BASE_URL/API_KEY/MODEL` are set
(`E2E_MT_BASE_URL/API_KEY/MODEL` optional → hybrid subtest). Keys come from the
live DB's `llm_endpoints` rows through the environment; nothing secret is
written to the repo.

**Fixture** `backend/testdata/e2e/mga/` — 修罗武神 / «Воинственный Бог Асура»:
- `cn/` first 20 source chapters (shuhaige 58049) + `book.json`, dumped with
  `go run ./cmd/e2efixture -site shuhaige dump 58049 20 testdata/e2e/mga/cn`
  (the tool now takes `-site`/`-lang` flags instead of `E2E_SITE`).
- `ru/` a human RU translation of ch.1–10 (ifreedom) + `chapters.json`.
- `fixture.go` (no build tag) loads both and `CheckAlignment` asserts RU N ↔ CN N
  by hand-verified title keywords; the zip for the import path is built in-test
  with `archive/zip` (`ZipRU`) so no binary lives in git. Covered by cheap unit
  tests (`fixture_test.go`) that run in `go test ./...`, so a broken fixture
  fails before any money is spent.

**Flow** (testcontainers PG → migrate → real repos/services → real job handlers
called as `queue.HandlerFunc`, sequentially — no worker pool):
seed original + 20 CN chapters → `TranslatedBookService.Create` (auto glossary)
→ translate ch.1–3 (agent flow) → glossary assertions → import RU ch.1–10 into a
second book with `source=import` + `populate_glossary` on ch.1–2 → refactor ch.1
→ hybrid ch.1 (Qwen-MT). Assertions per chapter: chunks decode, no Han
characters anywhere, every glossary ref resolves and its form index is in range,
title present; glossary: character entries carry ≥6 singular forms, entries are
reused across chapters (same entry id for 楚枫), no duplicate `term_original`
across the book's glossaries; populate never rewrites the chapter. Token usage
per step is read back from `translation_logs` and printed at the end.

**First real run (2026-08-17, DeepSeek `deepseek-chat` on `/beta` + Qwen-MT
`qwen-mt-flash`)** — see STATE.md for numbers. Observations that feed §3.7:
- The deprecated model name `deepseek-chat` still answers on the beta endpoint;
  no model-name error, no `reasoning_content` seen.
- Chapter 3 hit `finish_reason=length` at the hard-coded `MaxTokens: 8192`
  (24k-token turn) and the DeepSeek **prefix completion** repaired it
  (`prefix continuation success added_len=17106`) — the mechanism §3.7 wants to
  delete is load-bearing today; `llm_endpoints.max_output_tokens` must land
  before `PrefixContinue` goes away.
- A one-line refactor instruction («Замени все «ё» на «е»…») was answered with a
  byte-identical republish of the chapter: the model called `publish_chapter`
  with the input text unchanged and the job reported success (B-34). With the
  same instruction spelled out with examples (what the test uses now) the
  refactor did exactly what was asked (41 «ё» → 0, refs still valid).
- Second run, ch.2: the model emitted the finished translation as plain
  assistant content with **no tool call**, was truncated, prefix-continued to
  `stop` — and the agent loop returned it as a "natural stop", so the handler
  failed the job and discarded the whole chapter (B-35). The agent path is not
  deterministic: run 1 translated ch.1–3 without a hitch, run 2 lost ch.2.
## 3.9 Translation sites as import sources + alignment (shipped 2026-08-17, layers 1–2)

**Why:** ifreedom.su is an **auth wall**, not a paywall. Without a valid session
(no cookies, or expired ones) the *same URL* returns the chapter **silently
truncated** — live: ch.6752 is 133 paragraphs with cookies and 44 anonymously,
with an identical opening and no error. Sometimes a "log in to read the rest"
link is appended, sometimes not, so **no marker in the HTML can tell you whether
the text is complete**. Completeness is a semantic question: it is answered by
comparing the END of the translated chapter with the END of the original. Zip
upload (§3.6) stays as the generic path.

**Translation source fetchers — `internal/transfetcher`** (separate from
`fetcher.Site`, which knows only source-language sites). `Site{ID, Name,
Matches(url), FetchBookMeta(ctx,url,creds), FetchChapterList(ctx,url,creds),
FetchChapter(ctx,url,creds)}`, `Credentials{Cookie}`, `Registry{Register, Get,
Match(url), List}` (registration order, so `List` is stable).
`ChapterMeta{Number,Title,URL}` — `Number` is the number the *translation*
states, parsed by `ChapterNumber(title, url)` from «Глава N» and then from the
`glava-N-` slug; **0 = the site states none, never a position in the list**.
`Chapter{Title, Text (paragraphs joined by "\n\n"), AuthWallHint}` — there is
deliberately **no** "complete" flag; `AuthWallHint` means "the page carried a
login prompt", which proves a rejected session when true and proves *nothing*
when false.

Ifreedom impl (`ifreedom.go`, `pkg/scraper`, 1 req/s): book page = `.book-info`
h1 / `a[href*="lang[]="]` / `[data-name="Описание"] p` / `.book-img img`, chapter
list = `.chapterlinks .chapterinfo a` (full list inline, newest first → sorted
ascending by number); chapter page = `<h1>` + `.chapter-content` `<p>`s with
`.pc-adv`/`script`/`style`/`ins`/`iframe` removed and `<br>` turned into line
breaks. **Auth-wall hint (informational only):** `a[href*="/auth/"]` inside
`.chapter-content` («Для полного прочтения главы, пожалуйста, авторизуйтесь»).
It is never used as "this chapter is complete/incomplete" — only as a positive
signal in the import job, which refuses a fetch that came back with a login
prompt. **DDoS-Guard challenge:** title contains `ddos-guard`,
or `#ddg-content`/`#ddg-captcha`/`div.ddg-block`, or a `script[src]` from
ddos-guard → `ErrChallenge` ("refresh your cookies"); no browser fallback.
`pkg/scraper` gained `FetchDocHeaders(ctx, url, headers)` (backward compatible)
so the cookie can be sent per request.

Fixtures in `internal/transfetcher/testdata` are the real pages reduced to the
parsed regions, with the chapter list truncated to 40 of 6764 links (kept in the
site's own descending order) — no account data (verified by grep for the
username, `_wpnonce`, wpdiscuz nonces, avatars).

**Credentials — from the config file (changed 2026-08-18).** This is a
single-operator app, so a site cookie is the operator's own logged-in session,
not a user's: it lives in the gitignored `backend/cfg/cfg.yaml` under
`sites.cookies.<site_id>` (`cfg.Sites.Cookies map[string]string`, keyed by the
transfetcher site ID; documented in `cfg.example.yaml`). `main.go` passes that
map to `server.SiteImportDeps.Cookies` (`server.SiteCookies`) and to
`jobs.ImportChapterDeps.Cookies` (`jobs.SiteCookies`); both look the cookie up
by `site.ID()`. A DB reset cannot lose it, and a re-login means editing one
line of `cfg.yaml` + restarting.

The old per-user path is **gone**, not deprecated: `site_credentials` (table,
`storage.SiteCredentialRepo`, `domain.SiteCredential`), the cookie field and
the "cookies saved ✓ / Forget cookies" UI with `POST …/import/site/forget`,
and `ImportChapterPayload.UserID` (it existed only to look the cookie up). A
cookie posted with the form is ignored. The import form now only reports, per
site, whether its key is set. **No cookie configured → a clear error naming
`sites.cookies.<site_id>` in `cfg.yaml`, never an anonymous fetch**
(anonymously the site serves stubs); in the job that is a `PermanentError`.
The page cache's `cred_fingerprint` (B-54) is unchanged — it now fingerprints
the configured cookie. Tests: `cfg/cfg_test.go`
(`TestLoadSiteCookies`/`TestLoadWithoutSiteCookies`),
`TestSiteImportPreviewWithoutConfiguredCookie`,
`TestSiteImportIgnoresPostedCookie`, `TestSiteImportFormListsSites`,
`TestSiteImportFormReportsMissingCookie`,
`TestImportChapterWithoutConfiguredCookieIsPermanent`,
`TestImportChapterUsesTheCookieOfItsOwnSite`.

**Aligner — `internal/aligner`** (layer 2 + truncation detection).
`Align(ctx, llm, AlignRequest{Pairs []Item, BatchSize})` with
`Item{Number, Title, Opening, Closing, Candidates []Candidate{Ordinal, Title,
Opening, Closing}}` → `AlignResult{Matches map[int]Match}`,
`Match{RU, CN (0 = none), Quality, Cut, Note}`. `Opening(text)` / `Closing(text)`
= the first / last sentences, ≤400 runes, one line. **Both ends travel**: the
opening identifies which chapter it is, the closing shows whether the
translation stops early — a cut chapter's opening is perfectly normal, so
openings alone can never detect the auth wall. `Cut` is set only when the RU
text clearly ends before the matched CN chapter does; the prompt says so and
tells the model that wording differences are not a cut.
`CheckCut(ctx, llm, maxOutputTokens, ruClosing, cnClosing) (cut, note, error)`
is the same question for a single pair (one small call, strict JSON object),
used by `check_quality` (§3.14). B-57 removed its second caller: the import job
does not compare endings any more. Batches of 25 (§3.9 estimate: ~240 calls for
6000 chapters), Russian system prompt in the `translator/prompts.go` style,
strict JSON
`[{"ru":N,"cn":M|null,"quality":"ok"|"suspicious","cut":true|false,"note":""}]`.
Parsing is defensive and **fails instead of guessing**: unknown fields, a `cn`
that is not one of that item's candidates, an unknown quality, a missing or
duplicated `ru`, or an empty array are errors; only a ```json fence is
unwrapped. Per the user's addendum the aligner doubles as the first-pass quality
checker (`quality`+`note` are shown per row; they flag, they never block).

**Job `import_chapter`** (`internal/jobs/import_chapter.go`, deps struct
`ImportChapterDeps`), payload `{translated_book_id, chapter_id, ordinal, url,
site_id, align, site_number}`: reads the operator's cookie from cfg.yaml
(missing → `PermanentError`), fetches, `AuthWallHint` → `PermanentError` (the
session was rejected — the one message that may name the cookies),
`ErrChallenge` → `PermanentError`, `ErrRateLimited` → `TransientError` (B-55),
other fetch errors → `TransientError`. With `align` (B-53) it makes **one small
LLM call** on the book's agent endpoint, the ±3 snippet alignment, which places
the chapter (unplaceable → `PermanentError`) and may report the translation as
cut. B-57: that verdict is evidence, never a veto — it is stored as the §3.14
`cut` flag on the row and the job succeeds; without `align` the job makes no
LLM call at all. Then stores through
`service.TranslatedChapterService.ImportChapters` (single plain-text chunk,
title = the RU `<h1>`, `source=import`) so validation/tx are shared with §3.6;
publishes `translation.done` (B-26, site path).

**HTTP/UI** (`server/import_site.go`, partials `import_site_form`,
`import_site_preview`, wired by `PageHandler.UseSiteImport`):
`GET /books/{id}/import/site/form` (site list + credential state, lazy-loaded
when the "From a translation site" tab of the existing Import dialog is first
clicked), `POST …/import/site/forget`, `POST …/import/site/preview`,
`POST …/import/site`. Preview: `Match(url)` → creds → `FetchBookMeta` +
`FetchChapterList` → chapters of `[from,to]` → (with `align`, default on) one
chapter fetch per row for its opening + the aligner over candidates in ±3 around
`number+offset` → `planSiteImport` → the table. Commit: the preview's hidden
`map=<ru>:<cn>` rows → one chained `import_chapter` job per row
(`.After(prev)`, `WithTimeout(120)`, label `Import ch.N`, batch
`Import: <title> ch.a-b`) → `HX-Trigger: translation-started`. RBAC
`write:translated_book` + a signed-in user (the cookies are the user's).
`planSiteImport` reuses `ImportPlan`/`ImportRow`/the §3.6 statuses and adds
`cut` and `unaligned` statuses plus `AlignedCN`/`Quality`/`Cut`/`Note`/`URL`;
a row is `cut` when the aligner says so or the page carried a login prompt, it
is excluded from the import, and the preview explains what `cut` means. The
"import cut chapters anyway" checkbox (default **off**) is the explicit
override;
`no_original` still refuses the import as a whole unless "skip missing".

Deviations from the plan, deliberate:
- **Range cap 50 per preview** (`maxSitePreviewRange`), stated in the UI: with
  alignment on the preview costs one request per chapter at 1 req/s. A
  job-based preview is not built (B-30 territory); import long books in slices.
- The preview partial is its own template (`import_site_preview`) instead of
  extending `import_preview`: the site table has three more columns and hidden
  mapping rows. The *plan* types are shared, which is where the logic is.
- `PageHandler` gets the three §3.9 dependencies through `UseSiteImport`, not
  through `NewPageHandler` (already 16 parameters). Unwired → 503, never a
  guess.
- **Correction (user, 2026-08-17):** an earlier version of this section treated
  the `/auth/` link as a paywall marker and blocked on it (`Chapter.Locked`).
  That was wrong: the site is an auth wall that truncates *silently*, the link
  is not always there, and a cut chapter reads like a normal one. Completeness
  is now decided semantically (closing comparison, LLM) and the marker survives
  only as `AuthWallHint`.
- Preview fetches the book page twice (meta + list). One extra second, and the
  meta line lets the user check they pasted the right book and the right
  language before spending LLM calls.
- Chapters the site lists without a parsable number are not silently dropped:
  the preview reports how many there are (B-28).
- The cut check costs one LLM call per imported chapter on top of the aligner's
  batched call. It is a checkbox (default on) rather than always-on, because the
  aligner already judged the same chapter in the preview — but the job fetches
  again later, when the session may have expired in the meantime.
- `report_issue` (renamed from `report_misalignment`, §3.9 layer 4) is **not**
  built — `populate_glossary` is the translator package's; left for a later
  agent.

Not built (deliberately out of scope):
- Layer 3 (full-text agent aligner for flagged rows, merge/split decisions) and
  layer 4 (`report_issue` tool + batch stop).
- Persisted piecewise offsets / `import_alignment` (B-30). The durable mapping
  is `translated_chapters.chapter_id`, as the plan allowed.
- Site search / browsing translations, importing a book's metadata or cover from
  the translation site, and any second site (the registry takes them).
- Re-import after refreshing cookies: re-run the import for that range (the job
  is idempotent — `Upsert`).
- A deterministic length heuristic (RU chars vs CN chars) as a cheap pre-filter
  before the LLM cut check: tempting, but translation ratios vary per chapter,
  so it would either miss cuts or block good chapters.


## 3.10 Evaluate OpenAI GPT-5.6 Luna as a translation endpoint (planned 2026-08-17)

**Price check (official pages, 2026-08-17):**
- `gpt-5.6-luna` (OpenAI, Chat Completions + tools, 1.05M ctx, 128K max output):
  input $0.20 / cached $0.02 / output $1.20 per 1M. Cache writes 1.25×;
  >272K-input requests billed 2× in / 1.5× out. Source:
  https://developers.openai.com/api/docs/models/gpt-5.6-luna
- `deepseek-v4-flash` (current): cache-hit $0.007 / miss $0.22 / out $0.66
  off-peak; ×2 at peak (01–04 & 06–10 UTC). `deepseek-v4-pro`: $0.022 /
  $0.66 / $1.98 off-peak, ×2 peak. Source:
  https://api-docs.deepseek.com/quick_start/pricing
- **Real usage (user's DeepSeek dashboard, 2026-08-17, ~2.5 h of A/B + e2e ≈ 50
  chapters): 2.0M cache-hit input, 0.4M cache-miss input, 1.0M output** →
  ratio hit:miss:out ≈ 2 : 0.4 : 1 (≈83% cache hit; output dominates cost;
  ≈68k billed tokens per chapter). Per "unit" of 1M output (+2M hit, +0.4M miss):
  v4-flash **$0.76 off-peak / $1.52 peak**; Luna **$1.32**; v4-pro $2.29 / $4.58.
  Per 1000 chapters (≈20k out each): flash ≈ **$15 off-peak / $30 peak**, Luna
  ≈ **$26**, pro ≈ $46 / $92. So Luna ≈ 1.7× off-peak flash, ≈ 0.87× peak flash.
  (An earlier estimate here assumed 40% cache hit and 6k out — superseded.)
- Note: our own token accounting undercounts billed input (B-40): the agent loop
  keeps only the last turn's prompt tokens; the dashboard is the source of truth.

**Plan:** add Luna as an `openai` endpoint (`api_type: openai`, `max_output_tokens`
e.g. 32768, no thinking options) and run the existing A/B harness
(`internal/e2e/ab_test.go`) with Luna vs deepseek-v4-flash(effort low) on the
same 10 fixture chapters + blind judging (same PROMPT.md as the thinking A/B);
compare quality/40, glossary rank, tokens, wall time, and real $ from usage.
Decide per-book default (quality vs $) after that. Needs an OpenAI API key in the
endpoint row (never in git).

Addendum §3.10 (2026-08-18 run): OpenAI `/v1/chat/completions` rejects function
tools together with `reasoning_effort` (any level except `none`) for
`gpt-5.6-luna` ("use /v1/responses or set reasoning_effort to 'none'"); the
Chat Completions client also needed `max_completion_tokens` instead of the
legacy `max_tokens` (fixed, sent universally; DeepSeek accepts both). Result:
Luna is usable only with `reasoning_effort: none` unless we add a Responses-API
client (open item). Luna-none: 10/10 chapters, 128k tokens, 6 min.


## 3.11 Glossary hygiene (shipped 2026-08-18)

**The problem, measured.** The old translator's «Become a Martial Arts God»
glossary: 6043 entries over 2331 chapters — 2.59 per chapter and accelerating.
`cmd/glossarylint` on that export (`internal/glossarylint`) classifies them:

| class | old (6043 entries / 2331 ch) | per 100 ch |
|---|---|---|
| level/grade compositions (淬体三重 … 淬体十三重, 五品资质) | 252 | 10.8 |
| long compositional names (≥7 CJK: 天府内力凝练法) | 129 | 5.5 |
| enumerations carrying digits (壬95院, 19号魔窟, 1500道主宰威权) | 61 | 2.6 |
| pure numbers (1261 → «Тысяча Двести Шестьдесят Один») | 10 | 0.4 |
| entries sharing a translation (123 groups, e.g. «небесный владыка» ×4) | 248 | 10.6 |
| `context` containing Chinese | 830 | 35.6 |
| `context` English-only | 547 | 23.5 |
| `context` empty | 91 | 3.9 |
| `context` > 100 chars | 392 | 16.8 |

Forms were never the problem (6040 of 6043 entries carry 6 forms). The old
prompt only had a generic "what to add" list; ours had "Что НЕ добавлять" but
no rule for numbers, levels, compositions, context format or dedupe.

**Design decision: one hard rule, the rest are gates.** Numbers carry meaning in
Chinese proper nouns — 九阳神功, 七星剑, 三千大道, 十二地支 are real names, and
a purely syntactic rule (e.g. `<numeral>(重|层|级|阶|段|品|星)$`) would refuse
七星剑. So `propose_glossary_entry`:

- **rejects outright** only a `term_original` made of Arabic/full-width digits
  and punctuation (`1261`, `2000`) — never a name, and `confirm` cannot override it;
- **rejects as plain validation** (mechanical to fix, nothing to confirm) a
  `context` that contains ideographs, is not in the target language, or is
  longer than 100 characters — in `update_glossary_entry` too;
- **gates** everything else with `NEEDS CONFIRMATION: <reason + what to do
  instead>`, creating nothing. The tool schema has an optional `confirm`
  boolean; calling again with `confirm=true` **and** a `context` justifying the
  entry creates it. Gated classes: digits inside the term (with the
  digit-stripped base noun suggested), level/grade compositions (with the base
  realm named — and its alias when it is already registered), long
  compositional names (with the already-registered parts listed), a
  `term_translated` another entry already owns (case-insensitive,
  `GlossaryStore.FindByTranslatedTerm`), and the per-job budget (advisory in the
  CREATED message past 12 creations, gate past 25).

Every confirmed creation is logged (`slog.Info "glossary entry created after
confirmation"` with term, reasons and the justification) so confirmations can be
audited instead of trusted.

**Where the rules live.** `internal/glossarylint` holds the pure predicates
(`IsArabicDigitsOnly`, `HasDigits`, `StripDigits`, `LevelComposition`,
`IsLongCompositional`, `ContextKindOf`) — the guards in
`internal/translator/tools.go` and the offline lint share them, so "what the
tool refuses" and "what the lint counts" cannot drift. The package is a
**diagnostic**, never enforcement: `Lint(entries, targetLang, chapters) Report`
+ `Report.String()`, driven offline by `cmd/glossarylint -f entries.tsv
-chapters N` (same TSV columns as the old export, so old and new glossaries are
directly comparable).

**Prompts.** A single `glossaryRulesSection` is spliced through the
`{{GLOSSARY_RULES}}` placeholder into all four prompts that can propose entries
(translator, glossary prep, populator, refactor). It carries: what to register
vs what to write out in the text (with the exact evidence pairs — register
九阳神功 / 七星剑 / 三千大道, do not register 淬体九重 / 五品资质 / 壬95院 /
1261), the "one referent = one entry" dedupe step (`search_glossary` by original
**and** by intended translation before proposing), the `context` standard (one
sentence in the target language, ≤ 100 characters, no ideographs, no English,
with two examples), one-line category definitions, and what to do about a
`NEEDS CONFIRMATION` answer (default: do not insist).

**Measurement harness.** `internal/e2e/glossary_longrun_test.go` (tag `e2e`)
replays the old translator's shipped output — the original chapters plus the
translations a reader actually saw, flattened out of the old chunk format
(`{glossary_entry_id, form_index}` resolved against the old `forms` array) —
into a throwaway v2 stack as `source=import` chapters, then runs the real
`populate_glossary` handler over the range chapter by chapter. It translates
nothing, so it is cheap. `E2E_LONGRUN_SHARDS` splits the range into contiguous
shards, each its own book and glossary, run in parallel: shards do **not** share
continuity, so a 4-shard run measures four independent glossaries, not one long
one. Output per shard: `glossary.tsv`, `lint.txt`, `summary.json`, plus a
run-wide `confirmed.tsv` and `run.log`.

**Result (2026-08-18, run1: ch.1–100 and 101–200 as two independent shards,
DeepSeek flash effort-low, ~2.9M tokens, 30 min):** 211 + 315 entries
(2.1 / 3.2 per chapter). Per 100 chapters, new vs old: pure numbers 0 vs 0.4;
digits 1 vs 2.6 (both new ones model-confirmed: «Двор Жэнь-95», «Двор Бин-77»);
level compositions **0 vs 10.8**; long compositional 3 vs 5.5 (all confirmed,
real technique/place names); duplicate-translation entries 2 vs 10.6; context
non-Russian **0 vs 59**, empty 2 vs 3.9, >100 chars 0 vs 16.8; forms 6 in 99.8%.
8 confirmations / 200 chapters, each with a Russian justification
(`confirmed.tsv`). Open: whether the rate holds past ch.500 (rerun the harness
on 201–600 as a background check); B-44 (semantic tool offered without an
embedder). Outputs: scratchpad `longrun/run1`.

## 3.12 Responses API client (SHIPPED 2026-08-18)

**Why:** agentic tool loops belong on the Responses API (user). Chat
Completions refuses tools+reasoning for `gpt-5.6-luna`; DeepSeek V4 exposes a
Responses endpoint too. Research (official docs, 2026-08-18):
- OpenAI `POST /v1/responses`: `instructions`, `input` items (`message`,
  `function_call`, `function_call_output`, `reasoning`), function tools flat
  `{type:function,name,description,parameters,strict}`, `max_output_tokens`,
  `reasoning:{effort}` (Luna: none/low/medium/high/xhigh/max — tools allowed),
  `store`, `previous_response_id`, `parallel_tool_calls`. Stateless multi-turn =
  echo previous `output` items (incl. `reasoning` items; encrypted content
  returned by default when store:false) + append `function_call_output`.
  Reasoning items MUST be echoed when a turn contains function calls.
  `usage.input_tokens / input_tokens_details.cached_tokens / output_tokens /
  output_tokens_details.reasoning_tokens`; truncation via `status=incomplete` +
  `incomplete_details.reason` (verify exact shape live).
- DeepSeek `https://api.deepseek.com/responses` (v4-flash/pro): function tools
  supported; stateless only (`previous_response_id`, `store`, `include`
  unsupported; `parallel_tool_calls` always on; unknown params ignored);
  `reasoning.effort` same enum. Chat-completions stays available.
- adk-go evaluated and rejected for now: model interface is genai-shaped,
  `openaimodel` speaks Responses only through a generic BaseURL (DeepSeek
  untested), terminal-tool / nudge / tool-error-as-text / usage semantics not
  documented for Go, 125 issues / 195 PRs on v2. Our loop is small and already
  has what we need. Revisit for multi-agent orchestration only.

**Design:**
- `llmclient.Responses` client: stateless; request = instructions + input items
  + tools + max_output_tokens (+ `reasoning:{effort}` and other endpoint
  `options` merged, reserved keys refused) + `store:false`.
- Provider-neutral history: the agent loop keeps `[]llmclient.Item`
  (opaque `json.RawMessage` provider items) instead of chat messages; helpers
  `UserItem(text)`, `FunctionOutput(callID, text)`; the client returns
  `Response{OutputItems []Item (echo verbatim), Text, ToolCalls[{CallID,Name,
  Args}], Truncated, Usage}`. Chat-completions client adapts to the same
  interface (messages ⇄ items) so tests/fakes and the loop are shared.
- `FromEndpoint`: `openai`, `deepseek` → Responses; `openai-chat` → chat
  completions (explicit compat for OpenAI-compatible providers); `qwen-mt`
  unchanged. No defaults beyond that.
- Truncation → `domain.TransientError` naming `max_output_tokens`; usage summed
  per turn (B-40 semantics); nudges/terminal tools unchanged.
- Tests: httptest with recorded request/response shapes for both providers
  (function_call round-trip incl. reasoning item echo, truncation, usage,
  reasoning effort passthrough); loop tests unchanged in spirit; e2e: Luna
  `reasoning: low` and DeepSeek flash over Responses (10 chapters, blind judge
  again, same PROMPT.md).

**As built (2026-08-18).** Live probes against both providers before writing
the client (never from memory) confirmed the whole contract:
`POST {base_url}/responses` with `{model, instructions, input, tools,
max_output_tokens, store:false}` + the endpoint `options` merged as top-level
fields; **reasoning effort is `{"reasoning":{"effort":"low"}}` on BOTH OpenAI
and DeepSeek** (the chat-completions spellings `thinking` / `reasoning_effort`
are not Responses fields). Tools are flat (`{type,name,description,parameters,
strict:false}`). Output items: DeepSeek returns `reasoning` items with plain
`content:[{type:"reasoning_text"}]`, OpenAI returns `reasoning` items with
`encrypted_content` (present by default at `store:false`, no `include` needed);
both accept those items echoed back verbatim followed by
`function_call_output`. Truncation on both is `status:"incomplete"` +
`incomplete_details.reason:"max_output_tokens"`; usage is
`input_tokens / input_tokens_details.cached_tokens / output_tokens /
output_tokens_details.reasoning_tokens / total_tokens`.

Deviations from the sketch above:
- `Client.ChatCompletion` was renamed `Complete(ctx, *Request)`; `Request`
  carries `Instructions` + `Input []Item` + `Tools` + `MaxOutputTokens`, and
  `Response` carries `OutputItems` (verbatim echo), `Text`, `ToolCalls`
  (`{CallID,Name,Arguments}`), `Truncated`, `Usage`. `FinishReason` is gone —
  the two dialects report finishing differently and only `Truncated` was ever
  read.
- `agent.Run` takes `(…, tools, instructions string, input []llmclient.Item,
  cfg)`: the system prompt is a request field, not a history item.
- `llmclient.FromEndpoint` and therefore `translator.LLMFactory` /
  `server.LLMFactory` / `jobs.ImportChapterDeps.NewLLM` now return
  `(Client, error)` — api_type selects the dialect, and an unknown one must
  fail with a clear error instead of silently picking a client. Job handlers
  wrap it in `domain.PermanentError`.
- The chat client (`api_type: openai-chat`) converts items ⇄ messages
  (assistant text + its `function_call` items merge back into one assistant
  message; `function_call_output` → a `tool` message) and **refuses** an item
  type it cannot express (a `reasoning` item) rather than dropping it.
- `qwen-mt` endpoints are not agent endpoints and are not part of
  `FromEndpoint` any more — that broke the endpoints page's Test button for
  the Qwen row (B-45).

## 3.13 Segmented publishing (planned 2026-08-18)

Summarisation (B-47) is fundamentally a long-output problem: the model has to
hold a whole chapter's worth of prose in one `publish_chapter` argument, and
under output pressure it compresses. The paragraph-coverage check catches the
result but cannot prevent it.

Plan: publish a chapter in SEGMENTS. The prompt shows the model one slice of
the original at a time (a fixed number of paragraphs), the model publishes the
translation of exactly that slice, and coverage is enforced per segment (same
paragraph-count evidence, but over a window the model can actually verify);
the handler concatenates the segments into the chapter. Open questions: segment
size vs glossary-tag continuity across segments, how a segment retry interacts
with the nudge loop, and whether the agent history stays affordable.
Constraint (2026-08-18): segments are accumulated IN MEMORY by the executor and
the chapter is still written by ONE `Upsert` — never a partial chapter in the
DB. A staging table for segments (resume mid-chapter across retries) was
analysed and rejected: the agent history is not persisted, so a resume would
have to feed the model its own earlier segments, and the extra failure surface
is not worth it at our chapter sizes. Requires §3.15 first (a segment retry
multiplies mid-run failure points). Revisit trigger: `summarised` flags from
`check_quality` on the default endpoint, or a cheaper prose model.
Not started.

## 3.14 Post-translation quality check as a chained job (planned 2026-08-18)

**Why (user, 2026-08-18):** the publish-time coverage check (B-47) is the cheap
first line, but it cannot see everything and gives no visibility. Same idea as
the import cut check: run a check AFTER the chapter lands, persist flags, show
them, and let the user retranslate flagged chapters. Use the existing job DAG
(`queue.NewBatch` + `.After()`), not an inline step.

**Design:**
- Migration: `translated_chapters.quality_flags JSONB NOT NULL DEFAULT '[]'` (user: jsonb, not text[]; a JSON array of flag objects `{"flag":"unfinished","detail":"…"}` so each flag can carry its evidence, indexable with `@>`),
  `quality_checked_at TIMESTAMPTZ`. Flag vocabulary is explicit and small
  (constants in `domain`): `unfinished` (translation ends before the original —
  `aligner.CheckCut` ending comparison, one small LLM call on the book's agent
  endpoint), `summarised` (paragraph coverage / length — the SAME code as the
  publish gate, extracted into `internal/quality` so both layers share one
  implementation), `cut` (import: the site
  truncated the source — the aligner's verdict on the fetched text is persisted
  instead of thrown away; B-57 made it the only thing that verdict does). Flags are
  replaced wholesale by each check run and cleared by a new successful publish.
- New job `check_quality` (`internal/jobs/check_quality.go`), payload
  `{translated_book_id, chapter_id, ordinal}`; loads original + translation,
  runs the deterministic checks and CheckCut, writes flags, publishes
  `quality.checked` on the jobs SSE topic (scope book+chapter, data `{ordinal,
  flags}`); missing translation/endpoint → PermanentError, LLM failure →
  TransientError.
- Chaining: `translate_chapter`, `refactor_chapter` and `import_chapter` batches
  add a `check_quality` job `.After()` each chapter job. The next chapter's
  translate keeps depending only on the previous translate, so checks run off
  the critical path and in parallel. `ActiveOrdinalsForBook` must NOT count
  `check_quality` as holding the chapter (it is read-only) — verify B-11/B-23
  semantics; hybrid flow gets the same sibling.
- UI: flag pills per chapter in `book_chapters.html` (reuse the import
  `import-status--blocked` look), a "flagged only" filter, book-page buttons
  **Check quality** (batch of `check_quality` for all translated chapters) and
  **Retranslate flagged** (batch of translate→check pairs for flagged ordinals,
  same guards as the normal translate start). Reader shows the flag as an
  informational banner; nothing is hidden.
- Not in scope: an LLM "is it good" judge — CheckCut answers only "is it cut".
- Tests: unit (quality package; job handler with fakes; batch builders assert
  the DAG shape), integration (flags column round-trip, filter), e2e later.

**As built (2026-08-18).** Shipped as designed; the deviations are listed below.

**Exercised live (2026-08-18, e2e run against DeepSeek flash effort-low + Qwen-MT, mga fixture, 9 min total).**
`TestRealDataEndToEnd/quality_check` (4 subtests, all PASS): a fresh agent
translation of ch.2 → **no flags** (75/75 paragraphs, 4.47 runes/Han char);
the full human RU translation of ch.1 → **no flags** (80/79 paragraphs, 4.77);
the human ch.2 truncated to ~40% → `unfinished` (real `CheckCut`) **and**
`summarised` (31/75); every 4th paragraph of ch.3 with the ending kept →
`summarised` only (23/85). Each check 2–5 s. Zero false positives on the two
good chapters. DAG shape asserted against a real Postgres queue in
`server.TestTranslateBatchRunsQualityChecksOffTheCriticalPath` (`-tags
integration`, uses the same `TranslateBatch` builder the handler calls; goes
red when the check is put on the critical path): after translate ch.N
completes, `check_quality ch.N` and `translate ch.N+1` are claimable together.


*Storage.* `migrations/00002_quality_flags.sql` adds
`translated_chapters.quality_flags JSONB NOT NULL DEFAULT '[]'` +
`quality_checked_at TIMESTAMPTZ` and a `gin (quality_flags jsonb_path_ops)`
index for `@>` containment. `domain.QualityFlag{Flag,Detail}` plus the three
constants live in `internal/domain/quality_flag.go`. The repo gained
`SetQualityFlags` (replaces the array wholesale AND stamps `now()` — an empty
array with a timestamp is "checked, clean", which is what tells it apart from
"never checked"), `ClearQualityFlags` (back to never-checked),
`ListFlaggedByBook` and `CountFlaggedByBook` (`jsonb_array_length(...) > 0`, a
plain SQL expression squirrel takes as-is, so limit/offset stay honest). The
reset on a new publish lives in `Upsert`'s `ON CONFLICT DO UPDATE` — the single
choke point every publishing path (translate, refactor, both imports) goes
through.

*Shared check code.* `internal/quality` holds `CountParagraphs`, `CJKChars`,
`MinParagraphCoverage`, `MinRunesPerCJKChar` and `Coverage(sourceLang,
original, translated) (Report, shortfall)`. `translator.coverageShortfall` is
now a thin wrapper that logs the `Report` and returns the shortfall verbatim —
every B-47 test passed unchanged.

*Job.* `internal/jobs/check_quality.go`, payload `{translated_book_id,
chapter_id, ordinal}`; loads the translation (`GetByBookAndChapter`), the
original chapter, the book, the book's `Original` (the source LANGUAGE lives
there, and the length floor is language-aware) and the agent endpoint; runs
`quality.Coverage` → `summarised` and `aligner.CheckCut(…, aligner.Closing(
plain), aligner.Closing(orig.RawText))` → `unfinished`; writes the verdict and
publishes `quality.checked` on the jobs topic (scope book+chapter, data
`{ordinal, flags}`). Missing translation/original/book/endpoint, an unparsable
chunk blob and an empty stored translation are `PermanentError`; every read
failure and the LLM call are `TransientError`. Registered in `cmd/server/main.go`
next to `import_chapter`. `aligner.Closing` was already the shared helper, so
nothing had to move.

*Deviations from the plan.*
1. **The `cut` flag survives a re-check.** "Replaced wholesale" is true for
   everything `check_quality` measures, but `cut` is evidence about the SOURCE
   fetch (§3.9) that this job cannot re-derive, so it is carried over.
   Everything else is replaced.
2. **`check_quality` skips busy ordinals** in the "Check quality" batch. It has
   no DAG dependencies (as designed), but judging a chapter another job is
   rewriting right now would record a verdict about the old text — and that job
   brings its own chained check anyway.
3. **B-48 found and fixed on the way.** Ticking both "Check for truncated text"
   and "Import cut chapters anyway" made every cut chapter fail permanently, so
   there was no imported row to flag. `checkChapterCut` now returns the verdict
   instead of the error and the handler refuses only when `ImportCut` is false;
   the preview's verdict travels in the payload (`CutNote`, hidden `cut` inputs
   in `import_site_preview.html`) and lands as a `cut` flag on the stored row.
   **Superseded 2026-08-18 by B-57**: the import-time cut check, `CheckCut` and
   `ImportCut` are gone; the only cut evidence an import can produce is the
   aligner's, and it never refuses the chapter — the `cut` flag is written and
   the job succeeds. `unfinished` (this job's `CheckCut`) is now the only
   ending comparison in the system.
4. **`newPaginationWithQuery`** was added so `flagged=1` survives paging on the
   full chapter list (`newPagination` only ever knew about `q=`).

*UI.* A pill per flag (`import-status import-status--blocked`, evidence in
`title`) in `partials/chapter_item.html`, so every chapter list shows the same
thing; `book_chapters.html` listens for `sse:quality.checked` and carries a
"Flagged only (n)" filter that re-targets the partial; the full list page
(`/books/{id}/chapters?flagged=1`) filters server-side; the book page gained
**Check Quality** and **Retranslate Flagged (n)** in `.detail-actions` (never
inside `.book-detail-info`); the reader shows a `.reader-quality-notice`
banner. `populate_glossary` deliberately gets NO check (it does not rewrite the
translation).

*Tests (red → green).* `quality`: `TestCountParagraphs_IgnoresBlankLines`,
`TestCJKChars_CountsHanHangulKana`, `TestCoverage_FlagsSummary`,
`_AcceptsFullCoverage`, `_LengthFloorCatchesStubParagraphs`,
`_NonCJKSourceFloorOffCoverageOn`, `_EmptyOriginalIsNotAVerdict`. `jobs`:
`TestCheckQuality_CleanChapterWritesEmptyVerdict`, `_FlagsSummarised`,
`_FlagsUnfinished`, `_PreservesImportCutFlag`, `_PublishesEvent`,
`_MissingTranslationIsPermanent`, `_MissingOriginalIsPermanent`,
`_MissingEndpointIsPermanent`, `_LLMFailureIsTransient`,
`_EmptyTranslationIsPermanent`, plus B-48's import-side flag tests (replaced by
B-57's `TestImportChapterStoresCutChapterFlagged`,
`TestImportChapterCutFlagWriteFailureIsTransient`,
`TestImportChapterLoginStubIsPermanent`,
`TestImportChapterCleanImportWritesNoFlags`). `server`:
`TestStartTranslationChainsQualityCheck`, `TestRefactorChainsQualityCheck`,
`TestPopulateGlossaryHasNoQualityCheck`,
`TestBookCheckQualityEnqueuesEveryTranslatedChapter`,
`TestBookCheckQualitySkipsBusyOrdinals`,
`TestRetranslateFlaggedEnqueuesTranslateCheckPairs`,
`TestRetranslateFlaggedWithNothingFlaggedEnqueuesNothing`,
`TestBookChaptersPartialShowsQualityFlags`,
`TestBookChaptersPartialFlaggedFilter`, `TestSiteImportChainsQualityCheck`,
`TestSiteImportCarriesCutVerdict`. Integration:
`TestQualityFlagsRoundTrip`, `TestUpsertResetsQualityFlags`,
`TestListFlaggedByBook`, and `TestJobRepoActiveOrdinalsIgnoresCheckQuality` —
the last one was green from the start (`chapterScopedJobTypes` is an explicit
list and `check_quality` was never in it); it stays as a regression guard.
Existing tests updated for the new DAG shape:
`TestSiteImportEnqueuesChainedJobs`, `TestSiteImportSkipsOrdinalsWithActiveJob`,
and `modeHarness.enqueuedOrdinals` (skips the check siblings).

*e2e (2026-08-18, real DeepSeek `deepseek-v4-flash` + real Postgres).* The check
was exercised for real, four `check_quality` calls added to the e2e budget
(`TestRealDataEndToEnd/quality_check`, fixture mga):
`clean_agent_chapter_is_not_flagged` (the agent's own ch.2 — 75/75 paragraphs,
4.47 runes/CJK char → **clean**, the false positive that would matter most did
not happen), `full_human_translation_is_not_flagged` (the human RU ch.1 —
80/79 paragraphs, 4.77 → **clean**; the fcia caveat on B-47's 0.7 threshold is
untested, that fixture's translator merges paragraphs at 0.33–0.69 coverage and
the subtest says so in its failure message), `truncated_translation_is_unfinished`
(human ch.2 cut to its first 31 of 78 paragraphs → **unfinished** *and*
`summarised`; CheckCut's note named the scene the translation is missing) and
`summarised_translation_is_flagged` (one paragraph in four of ch.3, real ending
kept → **summarised** only — CheckCut correctly did NOT call it cut, so the two
checks are independent, not one signal counted twice). 2–5 s per check.

*e2e (DAG shape).* The translate batch builder was extracted out of
`bookStartTranslation` into the exported `server.TranslateBatch(name, bookID,
chapters)` — the handler now calls it, so the shape under test is the shipped
one — and `server_test.TestTranslateBatchRunsQualityChecksOffTheCriticalPath`
(`-tags integration`, real Postgres, real `JobService.EnqueueBatch` +
`JobRepo.Claim/Complete`) drives it: only translate ch.1 is claimable at the
start; completing it makes check ch.1 **and** translate ch.2 claimable at the
same time; translate ch.2 completes while check ch.1 is still running and
releases translate ch.3; all three translates finish with the checks still in
flight; and `ActiveOrdinalsForBook` stays empty, so a running check never
blocks a re-translate. Verified red by chaining translate N+1 behind check N
(the test then fails at "translate ch.2 is blocked, want pending").

**Range (2026-08-18):** "Check Quality" now takes a From–To chapter range like
the other batch actions (user: "why doesn't check quality have range like other
stuff?" — no reason, it was built as a whole-book button). `bookCheckQuality`
requires `from`/`to` (from ≤ 0 → 1; missing/inverted `to` → 400, no whole-book
fallback), filters translated chapters by ordinal, batch title carries the range;
`book.html` gets a `quality-dialog` mirroring the translate one. Tests:
`TestBookCheckQualityHonoursRange`, `TestBookCheckQualityRejectsBadRange` (red
before), the two existing check-quality tests post a range now.

## 3.15 Publish as a unit: glossary drafts committed with the chapter (SHIPPED 2026-08-18)

**Why (user):** a run that dies halfway (timeout, max_output_tokens,
cancel, summarised-then-failed) leaves the glossary half-populated — the next
run starts from a state the first attempt never saw. The chapter text is
already all-or-nothing (`publish_chapter` fills an in-memory result; the
handler does one `Upsert`), the glossary is not: `propose_glossary_entry` /
`update_glossary_entry` write immediately.

**Design:** entries created during a run carry `draft_job_id`; the run's own
reads (`search_glossary`, `get_glossary`, tag validation) see committed rows +
its own drafts; on successful publish the handler promotes the drafts in the
SAME DB transaction as the chapter `Upsert` (chunks reference the entry IDs, so
they must land together); on failure the drafts are deleted (`slog.Info` with
counts). Updates to existing entries are staged as pending diffs applied at
commit through the existing `auto_generated=true` + `updated_at` guard SQL.
Reader, annotation and every other read path filter `draft_job_id IS NULL`.
Concurrency rule (the hard part): a parallel job on a shared glossary
(populate, another book) cannot see drafts and may commit the same
`term_original` first — at promote time `UNIQUE(glossary_id, term_original)`
conflicts are resolved by keeping the committed row and remapping the draft's
chunk refs to it (never a second entry, never a dropped chunk).

**Trade-off recorded honestly:** a failed run's entries are usually still
valid terms, so today's retry is cheaper ("already exists"); with drafts a
retry re-proposes them (~10–20% of a run's tokens). Accepted for
determinism and hygiene. Not urgent — the §3.11 gates already stop most junk;
do it before §3.13.

**Tests:** unit (executor sees own drafts, not other jobs'), integration
(promote-in-transaction; failure deletes drafts; conflict remap keeps chunk
refs), e2e later.

**As built (2026-08-18).**

*Schema* — `migrations/00003_glossary_drafts.sql`: `glossary_entries.draft_job_id
UUID NULL` (no FK to `jobs`: job rows are prunable history, the drafts are
cleaned up by the handler), the global `UNIQUE(glossary_id, term_original)`
replaced by two partial uniques — `… WHERE draft_job_id IS NULL` (committed
rows keep the old guarantee) and `(glossary_id, term_original, draft_job_id)
WHERE draft_job_id IS NOT NULL` (one draft per term per job) — plus a partial
index on `draft_job_id`. The global unique HAD to go: a draft must not block
another job from committing that term, otherwise the promote-time conflict rule
below is unreachable. `glossary_entry_updates_pending(job_id, entry_id, patch
jsonb, created_at)` holds staged updates (PK `(job_id, entry_id)`, FK to the
entry ON DELETE CASCADE). `goose up`/`down`/`up` verified against pg18.

*Staging updates: pending-diff table, not copy-on-write.* Copy-on-write would
need a second row per updated entry plus id remapping for entries that are NOT
new — exactly the machinery the conflict rule already carries for created ones,
duplicated. The diff table keeps the guard semantics literally: the patch
records the `updated_at` the run read, and the commit re-runs the §3.11 guarded
UPDATE (`auto_generated = true AND updated_at = <base>`), so an entry a user
claimed meanwhile keeps the user's value (the patch is dropped with a
`slog.Warn`, the chapter still publishes). The run's own reads overlay the patch
in the storage layer, so `search_glossary` / `validateChunks` show what the run
wrote, and `FindByTranslatedTermInScope` also matches a translation the run only
STAGED (otherwise the dedupe gate would miss a term the run itself renamed).

*Scoping* — `domain.GlossaryScope{DraftJobID *uuid.UUID}`; the zero value is the
committed scope. The repo implements `…InScope` methods and the old names became
committed-only wrappers, so every read path that is NOT the running job (reader,
annotation of another job, glossary pages, paging/counts, exports,
`GetEntriesByIDs` for chunk rendering, `glossarylint`) stayed correct by
construction; forgetting a scope is loud (the run does not see its own work),
never silent (a draft leaking to readers). `translator.GlossaryStore` now
declares only the scoped methods, so the executor cannot call an unscoped read
by accident. The job id reaches the executor explicitly:
`chapterJob.newExecutor(ctx, d, ordinal, job.ID)` → `NewToolExecutor(…, jobID)`;
a job without an id, or `Deps.Tx == nil`, is a `PermanentError` (no fallback).

*Commit* — `Deps.Tx` (a `TxRunner` over `storage.Tx`/`internal/dbtx`) wraps
`PromoteDrafts` + the chapter `Upsert` in ONE transaction, in `translate_chapter`
(agent AND hybrid) and `refactor_chapter`. Deviation from the brief: hybrid
commits with the chapter upsert, not at `finalize` — §3.15's own rule ("the same
transaction as the chapter Upsert, because the chunks reference the entry ids")
applies to hybrid too, and committing at `finalize` would leave the MT call and
the annotation pass outside the unit, so a failed annotation would keep entries
a published chapter never referenced. `populate_glossary` has no chapter, so its
commit point IS the terminal `done` tool (promote inside a transaction of its
own); a pass that never reached `done` now writes nothing at all (it used to
leave a partial glossary and log a warning — it still returns success, since
nothing was written and re-running is the user's call). A refactor that
republished the chapter byte-identically (B-34 no-op) also discards, for the
same reason: nothing was published.

*Failure* — every non-publishing exit discards through a `defer` on a context
detached from the job's (`context.WithoutCancel` + 30 s), so cancellation and
transport failures clean up too; counts are logged (`slog.Info "glossary drafts
discarded"`). The discard also runs at the START of each of the three handlers:
a killed process cannot clean up after itself and a retry carries the SAME job
id, so its leftovers would otherwise ride along on the next commit. That is
cleanup keyed by job id, not a fallback.

*Conflict rule* — at promote, a draft whose `(glossary_id, term_original)` is
already committed (another job on a shared glossary won the race) loses: the
committed row is kept, the draft row is deleted, and `PromoteDrafts` returns
`draft id → committed id`, which `commitGlossary` applies to the chunk JSON
being upserted (`glossary_entry_id` only — the snapshot text is never touched,
so no chunk is dropped and the published wording is unchanged). Logged as
"glossary draft lost a race, chunk refs remapped". The same race one step
earlier is handled in `propose_glossary_entry`: after inserting its draft it
re-checks for a committed row and answers ALREADY EXISTS with it (B-5b), so the
model tags the surviving entry.

*Effect on a successful sequential run:* none — the tools return the same
strings, and a chapter's drafts are committed before the next chapter starts.
Two runs writing the SAME glossary at the same time (parallel chapters of one
book) now stop seeing each other's in-flight entries, so they may propose the
same term twice; the promote keeps one row and remaps. The A/B harness gives
every variant its own book and glossary and runs its chapters sequentially, so
it does not hit that path.

*Tests* — unit (`internal/translator/drafts_test.go`):
`TestGlossaryDrafts_ExecutorSeesOwnDraftsOnly`,
`TestGlossaryDrafts_UpdateOfCommittedEntryIsStaged`,
`TestTranslateChapter_PromotesDraftsWithTheChapter`,
`…_DiscardsDraftsWhenAgentFails`, `…_DiscardsDraftsWhenChapterSaveFails`,
`…_RemapsChunkRefsWhenDraftLosesTheRace`, `…_DiscardsLeftoverDraftsAtJobStart`,
`…_RequiresTxAndJobID`, `…_HybridPromotesDraftsWithTheChapter`,
`TestPopulateGlossary_CommitsAtDone`, `…_DiscardsWhenDoneNeverFires`,
`TestRefactorChapter_DiscardsDraftsWhenNothingChanged`,
`…_PromotesDraftsWithTheRepublishedChapter`, `TestRemapChunkRefs`. Storage
integration (`internal/storage/glossary_drafts_integration_test.go`):
`TestGlossaryDrafts_VisibleOnlyInTheOwningJobsScope`,
`…_TwoJobsMayDraftTheSameTerm`, `TestPromoteDrafts_RollbackLeavesNothingVisible`,
`…_RequiresATransaction`, `…_ConflictKeepsCommittedRowAndRemaps`,
`…_PromotedDraftBehavesLikeACommittedEntry`,
`TestPendingUpdate_StagedThenAppliedAtCommit`,
`…_DroppedWhenTheEntryWasClaimedByAUser`,
`TestUpdateEntryInScope_OwnDraftIsWrittenInPlace`,
`…_AnotherJobsDraftIsAConflict`,
`TestDiscardDrafts_DeletesDraftsAndPendingUpdatesOfThatJobOnly`. Handler
integration against a real database
(`internal/translator/publish_integration_test.go`):
`TestPublishUnit_ChapterAndGlossaryLandTogether`,
`…_FailureInsideTheTransactionLeavesNeither`,
`…_StartOfJobCleanupRemovesLeftovers`,
`…_ConflictingDraftIsRemappedOntoTheCommittedEntry`. Red was verified by
mutation, not only by writing the test first: dropping the promote fails 4
tests, dropping the failure cleanup 3, dropping the start-of-job cleanup 1,
creating entries committed instead of drafted 6, promoting in a separate
transaction fails the atomicity test, and skipping the remap fails the conflict
test. e2e: not run (costs money) — the challenger A/B is the next step.

## 3.16 Hybrid flow verdict (2026-08-18)

Hybrid (agent glossary prep → Qwen-MT → agent annotation) vs agent flow, fcia
ch.1–10, blind judges: agent 33.0 vs hybrid 26.8 /40 on the 4 chapters hybrid
managed to finish; 6/10 hybrid chapters failed (Qwen moderation refusals
B-52 ×2, one-shot annotation B-51 ×1, provider stalls ×2, DNS ×1). Tokens
≈45% lower where it works, wall time higher. Decision needed (user): keep
hybrid as a cheap option with B-51/B-52 fixed and a "not for this genre"
caveat, or remove the flow (deleting `ModeHybridPrep`, the annotation pass,
`qwen-mt` client and endpoints, the hybrid e2e subtest and UI option). Until
decided: no further hybrid work; agent flow is the champion.
**Decision (user, 2026-08-18): keep the hybrid flow.** B-51/B-52 stay open
as low-priority fixes; the flow is documented as unsuitable for books that
trip Qwen's moderation.

**Hybrid publish gates (2026-08-19).** The hybrid path never calls
`publish_chapter`, so it applies that tool's gates itself, in two places:

- *Before the annotation pass*, on the raw MT text — `finish_reason == "length"`
  (silent truncation at `max_tokens` → TransientError naming
  `max_output_tokens`), empty output, `latinResidue` (B-39), `cjkResidue`
  (B-63) and `coverageShortfall` (B-47, same 0.7 threshold and length floor).
  These describe the TRANSLATION: the annotator may only add markup, so it can
  never repair them, and checking first saves a full chapter of annotation
  tokens on a doomed chapter (B-13). Violation → `PermanentError`
  («qwen-mt output rejected: …»).
- *Per annotation attempt* — `tagResidue`, `validateChunks`, the B-61
  markup-only rule (`annotationChangedPlainText`, the very comparison
  `populate_glossary` uses, whitespace-insensitive), plus the three text gates
  again (the annotator can drop paragraphs or drag source text back in). Every
  failing gate is reported in ONE repair turn; after 3 attempts the job fails
  `PermanentError` (a retry would re-run the glossary prep and re-pay the MT
  call for the same dead end).

Neither path changes a successful translation: attempt 1 uses the unchanged
`AnnotationPrompt`, and the repair prompt only exists on the failure path.

**Chapter-scoped MT terms + a real `domains` prompt (2026-08-19, A/B'd).**
Two output-affecting changes to the hybrid MT call, both from the 2026-08-19
weakness analysis:

- `runTranslationEndpoint` no longer sends every in-scope entry of every
  attached glossary as `translation_options.terms`. It sends only the entries
  the prep agent **touched** this run: everything `search_glossary` /
  `search_glossary_semantic` returned to the model, every entry it was pointed
  at (`ALREADY EXISTS`), and every entry it created or updated. The set lives on
  `ToolExecutor` (`touched`, read through the `glossaryPrep` interface:
  `Scope()` + `TouchedEntries()`), so **the agent decides** what belongs to the
  chapter — there is still no string matching against the chapter text (§3.5).
  An empty set sends an empty `terms` list; that is the correct payload for a
  chapter with no established vocabulary, not a fallback, and the count is
  logged (`terms_count`, `touched_entries`). Measured on fcia ch.1–7: the term
  list stays 9–26 entries instead of growing 10 → 60, which also postpones the
  8,192-token Qwen input cap the old behaviour was heading for.
- `domains` is the named constant `QwenMTDomains` in `prompts.go` (genre,
  register, Palladius names, "translate every paragraph in full, keep every
  break, no notes") instead of the hardcoded "Light novel / web novel
  translation". English only, per the provider's docs.
- **Open:** wiring `book.prompt_override` into `domains` is NOT done. The
  provider documents `domains` as English-only while the override's language is
  unconstrained, so it needs its own decision (translate the override? require
  English overrides? a separate English-only field?).

**A/B result (fcia ch.1–10, both sides hybrid, agent `deepseek-beta`, MT
`qwen-mt-flash`).** Champion `7ee81bf` (`ab_runs/hybrid_champion_7ee81bf_fcia10`)
vs challenger (`ab_runs/hybrid_challenger_scopedterms_fcia10`), judged blind on
the 6 chapters both finished (1,2,3,4,6,7): **challenger 176/240 vs champion
166/240** (29.3 vs 27.7 per 40), wins 4–2, no compression flags, per-dimension
delta accuracy +2, fluency +4, **names_terms +4** (the dimension the analysis
predicted would move), structure ±0. Glossary judge 35 vs 37 for the champion —
noise, since neither change touches how entries are made. Verdict: challenger
≥ champion, ship it. `qwen-mt-plus` was run as a third variant in the same
challenger tree (`mt_model` knob) and is **rejected**: 3/10 chapters completed
against flash's 6/10 (it merges paragraphs — ch.7 came back with 41 of 80
paragraphs and was refused by the coverage gate), even though the two chapters
both models finished scored 58 vs 51 in its favour.


## 3.17 ifreedom batch download (subscription) — planned 2026-08-18

**Why (user):** the user has an ifreedom subscription; the site offers a
"Скачать" tab that bundles up to 100 chapters per request. Importing 211
chapters as 211 page fetches (≥3 s apart, B-55) is slow and trips throttles;
3 requests do the same job.

**Mechanism (read from the site's JS + one live request with the user's
cookie, 2026-08-18):**
- Book page, logged in + subscribed: `<div data-name="Скачать"
  data-countdownload="100">` (batch size; `0` = not subscribed/anonymous →
  "Для скачивания глав оформите подписку"), text «Суточный лимит: 100 / 2000».
- Chapter list anchors carry `data-id` (chapter post id). The JS slices the
  chronological list into batches of `countdownload`.
- Captcha precheck: `POST https://ifreedom.su/wp-admin/admin-ajax.php` body
  `action=checkecaptchadownload` → empty body = no captcha; non-empty = a
  Contact-Form-7 captcha form (must be passed in the browser; not automatable).
- Download: `POST https://ifreedom.su/skachat-glavy/` form fields
  `download[]=<id>` (repeated) + `type=HTML|EPUB|PDF`. Response: 200,
  `application/octet-stream`, `content-disposition: attachment;
  filename=<slug>_<from>-<to>.html`. HTML body: reader controls, `<h3>
  Оглавление:</h3>` with `<a href="#<id>">`, then per chapter
  `<h2 id="<id>">Title</h2>` followed by `<p>` paragraphs until the next `<h2>`.
  Fixture: `backend/internal/transfetcher/testdata/ifreedom_batch_download.html`
  (2 chapters, trimmed).

**Design:**
- `transfetcher.ChapterMeta` gains `ID string` (data-id). New optional
  interface `BatchDownloader{ BatchSize(ctx, bookURL, creds) (int, error);
  FetchChapterBatch(ctx, bookURL, ids []string, creds) ([]Chapter, error) }`
  implemented by `Ifreedom`: batch size from `data-countdownload` (0 → typed
  error "subscription required"), captcha precheck (non-empty → typed
  `ErrCaptchaRequired`), POST, parse `h2[id]` sections into `Chapter{Title,
  Text}` (paragraph text joined by `\n\n`, same normalisation as
  `FetchChapter`). One request per batch; spacing constant between batches.
- Import pipeline: when the site is a `BatchDownloader` and a cookie is
  configured, the batch builder inserts `fetch_batch` jobs (one per ≤BatchSize
  ids of the requested range, chained sequentially) that fetch the bundle and
  write every chapter into the page cache (kind=chapter, keyed by the chapter
  URL, cred fingerprint) — and every `import_chapter` job `.After()`s its
  batch job, so it is served from cache (0 site requests) and keeps align +
  quality-check behaviour unchanged. B-57: since the import's own cut check is
  gone, a batch-mode import makes **zero LLM calls** unless "align" is ticked
  (the `check_quality` siblings make their own, off the critical path). Captcha/subscription errors → PermanentError
  with a message telling the user what to do in the browser; the daily-limit
  text is logged.
- UI: import form shows "batch download (N per request)" when available; a
  checkbox to disable it (per-page fetch) for debugging.
- Tests: parser (fixture), batch-size/captcha/subscription errors (httptest),
  batch builder DAG (fetch_batch → import_chapter → check_quality), job
  handler (fake site) writes cache entries; existing per-page path untouched
  for sites without the interface.

**As built (2026-08-18), as designed except where noted:**
- `transfetcher`: `ChapterMeta.ID` (the list anchor's `data-id`), typed
  `ErrCaptchaRequired` / `ErrSubscriptionRequired`, optional interfaces
  `BatchDownloader` and `ChapterCacheWriter`. `Ifreedom` implements the first
  (`internal/transfetcher/ifreedom_batch.go`): captcha precheck
  (`admin-ajax.php`, `action=checkecaptchadownload`, non-empty body →
  `ErrCaptchaRequired`, and the download is not attempted), then `POST
  /skachat-glavy/` with repeated `download[]` + `type=HTML`; the reply must
  carry `content-disposition: attachment` (a page instead → the subscription
  notice becomes `ErrSubscriptionRequired`, anything else an error quoting the
  headers), the B-55 stub marker is checked on the bundle, and `h2[id]`
  sections are parsed with the SAME normalisation as `FetchChapter`
  (`<br>`→newline, ads/scripts dropped, paragraphs joined by `\n\n`).
  Requested-vs-returned ids are reconciled both ways: a missing or an
  unrequested id is an error naming it.
- **Deviation (batch size):** `BatchSize(ctx, bookURL, creds)` reads
  `data-countdownload` off the BOOK PAGE parse — it rides on
  `BookMeta.BatchSize` (0 = no bulk download) instead of being its own fetch,
  so the page cache (kind=meta) serves it and the preview, which already
  fetches the book page, pays nothing for it. 0/absent → `ErrSubscriptionRequired`.
- **Deviation (cache wrapper):** `transfetcher.WithCache` now returns `Site`,
  not `*CachedSite`: a cached site must advertise `BatchDownloader` only when
  its inner site has one, so the wrapper is a different type in that case
  (`cachedBatchSite`). `CachedSite.StoreChapter` writes a chapter under the
  key `FetchChapter` reads (kind=chapter, chapter URL, cookie fingerprint) via
  the new `pagecache.Cache.Store` (`Load` now writes through it too). No
  schema change — the entries are ordinary `page_cache` rows.
- **Deviation (scraper):** `pkg/scraper` gained `PostFormHeaders` +
  `scraper.Response` (raw body + headers) — the goquery helpers can neither
  send repeated form keys nor show `content-disposition`.
- `jobs/fetch_batch.go` (`fetch_batch`, registered in `cmd/server/main.go`):
  payload `{translated_book_id, site_id, book_url, chapter_ids[],
  chapter_urls[]}` (parallel slices). It requires the site to be BOTH a
  `BatchDownloader` and a `ChapterCacheWriter` (else PermanentError — no
  emulation), fetches the bundle once and writes every chapter into the page
  cache under its chapter URL, and stores nothing else. Captcha/subscription →
  PermanentError telling the user to open the book page and pass the captcha in
  the «Скачать» tab (or untick batch download); challenge → Permanent;
  rate-limit stub → Transient; a short bundle or an empty chapter → Permanent
  before anything is cached.
- `server/import_site.go`: `batch` checkbox (default ON in the form). When the
  matched site is a `BatchDownloader` and the box is ticked, `resolveBatchDownload`
  asks for the size — a site that offers none is the per-page path unchanged,
  but a site that REFUSES (no subscription, stale cookies) is an error naming
  “batch download”, never a silent per-page import. The importable rows are
  grouped ≤ size into `fetch_batch` jobs, chained one after another; each
  `import_chapter` `.After()`s ITS group's download **only** — the per-chapter
  chaining is dropped in this mode because those jobs make no site request any
  more — and keeps its `check_quality` sibling (B-56 retargeting untouched).
  A listed chapter without a `data-id` refuses the commit (guessing an id would
  download somebody else's text). `fetch_batch` timeout 600 s. Preview and the
  result line announce "N batch download(s) of up to M chapters".
- Not done: the «Суточный лимит: 100 / 2000» text is not parsed or logged (the
  batch size is what the flow needs); EPUB/PDF formats are not used.
- Tests (no request ever goes to ifreedom.su — httptest + the saved bundle):
  `transfetcher/batch_test.go` (bundle parse from the fixture: 2 chapters,
  ids 1913572/1913573, titles + first paragraphs, no ToC/controls leakage;
  missing/unknown ids; stub; `BatchSize` 100 and 0/absent → subscription;
  captcha precheck stops the download; rate-limited bundle; page instead of a
  file; no cookie → no request; `WithCache` keeps/does not invent the
  capability; `StoreChapter` → `FetchChapter` served from cache, other session
  not), `jobs/fetch_batch_test.go` (3 chapters → 3 cache writes, ids/urls/cookie
  forwarded; captcha/subscription Permanent, rate limit/cache write Transient,
  missing cookie names `sites.cookies.ifreedom`, mismatched payload, non-batch
  site, short bundle), `server/import_site_test.go` (211 chapters × size 100 →
  3 `fetch_batch` + 211 `import_chapter` + 211 `check_quality` with asserted
  `DependsOn`; box off and site-without-interface keep the old shape;
  subscription refusal → 400; chapter without an id → 400; preview announces
  the downloads), and integration
  `jobs/fetch_batch_integration_test.go` (real Postgres page cache: the job
  writes 3 entries, another session's fingerprint reads nothing, and
  `import_chapter` for one of them stores the chapter with a tripwire site that
  fails on any per-chapter fetch).

## 3.18 Glossary forms: enforced 2 numbers × 6 cases + explicit number policy (decided 2026-08-18)

**User (2026-08-18):** refactor the glossary so every entry has единственное
and множественное число with a fixed set of case forms each — confirmed as
**6** cases (И Р Д В Т П) and **enforcement**; the model must also decide
explicitly which terms need only ЕД, ЕД+МН, or only МН; the system prompts get
proper examples; every mode that touches the glossary is covered. Live DB is
disposable → `00001_schema.sql` edited in place, DB reset at deploy.

**Analysis (what exists):** sg/pl already exist as two free `TEXT[]`
(`forms`, `forms_plural`; same on drafts + `glossary_entry_updates_pending`),
the case order is a prompt convention (60/61 live entries have 6 forms in
И-Р-Д-В-Т-П order; the outlier «четыре великих бессмертных клана» has 1 sg
form + 6 pl — a plural-only term the model could not express), enforced
nowhere: tool schemas are free arrays (`tools.go:154,158`), `parseForms`
silently drops empty/CJK items (index shift), `validateChunks` checks
`idx < len` only, the UI is two "one per line" textareas, `glossarylint` only
histograms lengths, all consumers are anonymous-positional (`0:…`, `p0:…`).

**Decisions:**
- `domain`: `Case` = 6 named indices (`nom gen dat acc ins pre`; labels И Р Д
  В Т П; index order fixed forever), `Declension` = exactly 6 non-empty,
  CJK-free strings, `Validate()`. Entry has `Singular *Declension`, `Plural
  *Declension`; number is DERIVED from which are set (no separate column — one
  source of truth): sg-only / sg+pl / pl-only, never neither, never partial.
  `term_translated` = nominative of the singular (of the plural for pl-only).
  Same shape on `GlossaryEntryDraft` / `GlossaryEntryUpdate`.
- Storage: columns `forms_sg TEXT[]`, `forms_pl TEXT[]` on all three tables
  with `CHECK` (each NULL or cardinality 6 with no empty element; at least one
  set) in `00001_schema.sql` (in place; live DB dropped + `migrator up` at
  deploy).
- Tools (`propose_glossary_entry`, `update_glossary_entry`): `number`
  (required enum `sg | sg_pl | pl`) + `singular` / `plural` OBJECTS keyed by
  case name (`{"nom":…,"gen":…,"dat":…,"acc":…,"ins":…,"pre":…}`), all six
  required in every block the `number` demands, forbidden in the block it
  excludes; any violation is a tool error string naming the field. Update
  replaces the whole declension set (no omit-keeps semantics). Chunk refs stay
  §3.1 (`form_index` 0..5 = case, `plural` = number); a `pN` tag on a
  sg-only entry / plain `N` on a pl-only entry is a validation error naming
  the entry's number.
- Model-facing rendering (search_glossary, formatEntries, annotation
  glossary): `sg{0И:…, 1Р:…, 2Д:…, 3В:…, 4Т:…, 5П:…} pl{p0И:…, …}` — indices
  unchanged, case letters added; tags stay `<G1:N>` / `<G1:pN>`.
- Prompts — ONE shared forms section rendered into every prompt that touches
  the glossary: `AgentTranslatorPrompt`, `GlossaryPrepPrompt` (hybrid),
  `GlossaryPopulatorPrompt`, `RefactorPrompt`, plus the tool descriptions and
  the `AnnotationPrompt` (case-labelled indices). Number policy with
  examples: **sg only** — personal names and unique named things (a person, a
  unique named place/organization/artifact); **sg + pl** — countable classes
  (creatures, items, ranks/titles, techniques as classes, generic
  organizations/places); **pl only** — pluralia tantum and terms that exist
  only as a group (四大仙族 → «Четыре великих бессмертных клана», 天门 →
  «Небесные Врата»). Three worked JSON examples (one per number).
- Human UI: entry form = number radio (ед. / ед.+мн. / мн.) + 2×6 labelled
  inputs; server-side validation mirrors `Validate()`; card lists forms with
  case labels.
- `glossarylint`: rule `nom_mismatch` (term_translated ≠ nominative) and
  `character_with_plural` (info); the length histogram goes; CSV of
  `cmd/glossarylint` carries `sg`/`pl` columns.
- Reader render (`chunks/render.go`) semantics unchanged; pl-only entries
  render from `Plural`.
- Output-affecting (prompts + tool schema) → champion/challenger per
  `docs/ab/RUNBOOK.md` before deploy; e2e/A-B assertions updated (6 forms,
  number consistency).

**Tests first:** unit — `Declension.Validate`, entry number invariants, tool
arg parsing (objects, `number` mismatch → error string naming the field),
`validateChunks` (idx 5 ok / 6 refused / pN on sg-only refused), rendering
labels, prompt contains the three examples in all four system prompts;
integration — CHECK constraints reject 5/7-length, empty element, both NULL,
on all three tables; drafts/pending-updates round-trip; server — form
round-trip for the three numbers. Status: IMPLEMENTED 2026-08-18, committed `1227128`. A/B
(`ab_runs/judge_bdea4c7_vs_1227128`, STATE 2026-08-18): prose 313 vs 323 (−10, noise
threshold, 7–3), glossary ranked 1st; deploy pending the user's decision (deploy
now vs 20-chapter extension). Deploy = `build_prod.sh`, live DB drop + `migrator up`,
restart.

**Deviations from the plan, as built:**
- `Singular` / `Plural` are `Declension` (a `[]string` named type), not
  `*Declension`: pgx scans `TEXT[]` straight into them and `nil` already means
  "this number is absent". `NumberOf` / `ValidateForms` treat length 0 as
  absent, so nothing can hold a non-nil empty declension.
- "all three tables" is two places, not three: drafts live in
  `glossary_entries` (`draft_job_id`), so the columns exist there and in the
  JSONB `patch` of `glossary_entry_updates_pending`. The pending table got a
  JSONB CHECK (`jsonb_array_length` = 6, no `""`/`null` element via `@>`, at
  least one block) so a malformed patch cannot wait until commit to be found.
- `glossarylint` keeps `no_forms` (now "no declension at all") next to the new
  `nom_mismatch` / `character_with_plural`; only the length histogram is gone.
  `cmd/glossarylint`'s TSV grew a column (`forms_sg`, `forms_pl`) and now needs
  6 columns minimum; the e2e glossary export writes both.
- The populate prompt keeps one extra line after the shared section ("take
  term_translated and the forms FROM the existing translation") because the
  shared section cannot carry that mode-specific rule.
- Server-side: the entry form re-renders with the values the editor typed when
  validation fails (a 2×6 grid is too much to lose over one cell); an entry
  whose stored row has no declension at all opens on the sg shape — a UI
  default only, nothing is stored until `ValidateForms` passes.
- Handler-level HTTP round-trip tests for the glossary CRUD are not possible
  without a DB (`PageHandler.glossaries` is the concrete `*storage.GlossaryRepo`),
  so the server coverage is `parseEntryForm` + partial rendering, with the
  storage side covered by the integration tests.

## 3.19 ixdzs8 as a source site (shipped 2026-08-18)

**Why (user):** shuhaige lags and answers 502s; needed another source for
家族修仙：我以子嗣登仙 "without cockblocks". Probe 2026-08-18: shuhaige search timed
out (25 s); quanben and 69shu do not carry the book (69shu search returns nothing
even for the short title); **ixdzs8 has it** (book `569262`, 2053 chapters, author
勤劳的大蜜蜂), and its text is identical to the shuhaige-based e2e fixture (ch.1 and
ch.20, paragraph for paragraph). ixdzs8 answers chapter pages over plain HTTP with a
JS-challenge stub («正在進行安全驗證», 422 bytes); the fetcher's headless-Chromium
path (`pkg/browser`, go-rod + stealth, `/usr/bin/chromium`) renders them — 12
chapters in a burst: 12/12 ok, ~1.3 s each, no throttling. Search/meta/list come
over plain HTTP.

**Shipped:** `internal/fetcher.Ixdzs8` (existed, unregistered) is registered in
`cmd/server/main.go` behind the page cache with one lazily-launched shared
browser (closed on shutdown); parse functions extracted (`parseIxdzs8Search`,
`parseIxdzs8Book`) and covered by `ixdzs8_test.go` against recorded fixtures
(`testdata/ixdzs8/{search,book,chapter}.html`); the chapter test asserts equality
with `testdata/e2e/fcia/cn/020.txt`. Verified on the deployed service: `/api/sites`
lists ixdzs8, search + meta answer in <2 s, and headless Chromium renders a
challenged chapter page from a systemd scope as the service user.
Known cost: every chapter page costs one wasted HTTP request before the browser
render (the fetcher tries plain HTTP first) — reuse of the challenge cookie for
plain HTTP would halve it; not done.

## 3.20 LNReader plugin + "LNReader Plugin" link, like the non-rewrite version (shipped 2026-08-19)

User (2026-08-19): "add lnreader plugin with link just like in non rewrite version".

**What the old version had** (read-only reference, `old/`):
- `old/lnreader-plugin/src/LLMTranslator.ts` — an LNReader (v3 plugin API, `@libs/fetch`) plugin
  `id=llm-translator`, `name=LLM Translator`, `lang=Russian`, with two plugin settings: `serverUrl`
  and an optional `authToken` sent as `Authorization: Bearer …`. It talked to a JSON API under
  `{site}/api`: `GET /books` (popular + search, client-side filter), `GET /books/{id}`,
  `/books/{id}/branches`, `/books/{id}/chapters`, `/chapters/{id}`, and
  `GET /reader/{branchId}?ordinal=N` for chapter text (joined `translated_chunks[].text`, raw
  text as fallback, "Not translated yet" otherwise); `resolveUrl` pointed back at the web UI.
- Built artifact `old/lnreader-plugin/.dist/js/llm-translator.js` + `.dist/plugins.min.json`
  (repository index: `[{id,name,site,lang,version,url,iconUrl}]`). Hosted on GitHub
  (`Shiro836/lnreader-plugins`, branch `plugins/v3.0.0`), and the old server also served a
  self-hosted copy at `/.dist/plugins.min.json` (index built from the request Host) and
  `/.dist/js/llm-translator.js` (read from disk).
- Frontend: an **"LNReader Plugin"** button on the home page that copied the repository URL
  (`https://raw.githubusercontent.com/Shiro836/lnreader-plugins/plugins/v3.0.0/.dist/plugins.min.json`)
  to the clipboard ("Copied!" for 2 s) — the user pastes it into LNReader → Settings → Plugins →
  Add repository.

**Shipped 2026-08-19** (pending the user's manual phone test). Researched the
current upstream first (LNReader app v2.1.0, `LNReader/lnreader-plugins` master
2026-08-16) instead of copying the old plugin:

- **Loader contract.** The app evaluates a plugin file as
  `Function('require','module','const exports = module.exports = {}; <code>; return exports.default')`
  with a `require` that resolves only its own injected modules (`cheerio`,
  `htmlparser2`, `dayjs`, `urlencode`, `@libs/fetch`, `@libs/storage`,
  `@libs/novelStatus`, `@libs/defaultCover`, `@libs/filterInputs`, `@libs/aes`,
  `@libs/utils`, `@libs/isAbsoluteUrl`). The artifact must therefore be plain
  CommonJS ES5 with bare `require("@libs/…")` — `tsc` only, no bundler.
- **Index entry**: `{id,name,site,lang,version,url,iconUrl}`, and `lang` must be
  the DISPLAY name the app groups by — `Русский`. The old index said `Russian`,
  which would not group under Russian: fixed here.

**Decisions (differ from the plan above):**
1. **No auth, no API tokens.** In the rewrite every GET route is already
   anonymous-readable (`auth.Middleware` only attaches a user when a cookie
   exists; rbac guards writes), so the per-user token / `Authorization` header
   part of the plan is dropped: no token store, no `authToken` setting.
2. **No `serverUrl` setting either.** The server serves the plugin JS and
   injects its own base URL: the TS source carries
   `site = '__LLM_TRANSLATOR_SITE__'` and `GET /.dist/js/llm-translator.js`
   replaces it with the request's base URL (`X-Forwarded-Proto`/`X-Forwarded-Host`
   when proxied, else `r.TLS`/`r.Host`) — the same helper (`requestBaseURL`)
   feeds `site`/`url`/`iconUrl` in the index. A missing placeholder is a build
   error caught by a unit test, not a runtime fallback.

**What was built:**
- `backend/internal/server/api_lnreader.go` — read-only JSON API under
  `/api/v1/lnreader` (separate from `/api/books`, which returns domain rows with
  chunk markup): `GET /books?page=N&q=…` →
  `{"books":[{id,title,author,cover_url,chapter_count,updated_at}]}` (20/page,
  `q` reaches storage as the existing `ListPaged` ILIKE title filter — the same
  call the library page makes, so ordering is `created_at DESC`, not
  `updated_at`; covers made absolute against the request base URL);
  `GET /books/{id}` → book + every translated chapter ascending by ordinal;
  `GET /books/{id}/chapters/{ordinal}` → `{title, paragraphs[]}` built from
  `chunks.Text` with the paragraph splitting `chunks.HTML` uses (glossary markup
  dropped, no chunk ever dropped). Untranslated/unknown ordinal → 404
  `{"error":"not translated yet"}`, no original-text fallback. CORS `*` on
  `/api/v1/lnreader/*` and `/.dist/*`.
- Plugin repository served by the server: `GET /.dist/plugins.min.json`,
  `GET /.dist/js/llm-translator.js`, `GET /.dist/icon.png` (all anonymous).
- `lnreader-plugin/` (repo root): `src/llm-translator.ts`, trimmed upstream type
  declarations in `types/`, `tsconfig.json` (ES5/CommonJS, `@libs/*` mapped to
  the ambient decls), `build.sh` (`npm ci && npx tsc` + copy), `README.md`, and
  `icon/main.go` (deterministic 96×96 PNG, stdlib only). Built artifacts are
  committed under `backend/internal/server/static/lnreader/` and embedded by
  `render.go`'s `//go:embed static/*`; `node_modules/`, `dist/` are gitignored.
  Plugin: `id=llm-translator`, `version=2.0.0`, no settings; `resolveUrl` points
  at the web book page for both novels and chapters (the web reader is keyed by
  chapter UUID, not ordinal).
- Home page: an **LNReader Plugin** button that copies
  `{origin}/.dist/plugins.min.json`, flips to "Copied!" for 2 s, and falls back
  to a `prompt()` showing the URL when the clipboard API refuses (error
  surfacing, not silent).
- Tests (unit, fakes): `TestLNReaderAPIBooksListsTranslatedBooks`,
  `TestLNReaderAPIBookChaptersAscending`,
  `TestLNReaderAPIChapterReturnsPlainParagraphs`,
  `TestLNReaderAPIChapterUntranslatedIs404`, `TestLNReaderIndexUsesRequestHost`,
  `TestLNReaderPluginJSHasSiteInjected` (placeholder replaced, bare
  `require("@libs/fetch")` survives, embedded JS version == `lnreaderPluginVersion`),
  `TestHomePageHasLNReaderPluginButton`. No storage change → no integration test.
  Manual (open): add the repo in LNReader on the phone, open a book, read a chapter.

Out of scope: write operations from the plugin, glossary popovers inside LNReader, original-text
fallback.

## 3.21 Chapter translation provenance + per-batch endpoint/flow choice (shipped 2026-08-27)

**Problem.** Nothing recorded which model produced a translated chapter.
`translated_chapters.source` only says `agent` vs `import`, and the book's
`agent_endpoint_id` is mutable configuration, not history — after an A/B ships a
new champion, every chapter of the book claims to have been produced by the new
one. There was also no way to translate a range with a different endpoint or
flow without editing the book itself.

### Data model (migrations `00002` + `00003`, strictly additive)

`00002_chapter_provenance.sql` adds three **nullable** columns to
`translated_chapters` — no drops, no rewrites:

- `translated_by_endpoint_id UUID REFERENCES llm_endpoints(id) ON DELETE SET NULL`
  — deleting an endpoint must never take a chapter the user reads with it.
- `translated_by_model TEXT` — a **snapshot** of the endpoint's `model_name` at
  write time. Endpoint rows get edited, so this text is the durable provenance
  and the FK is only a convenience link (it is what survives a deletion).
- `translated_by_flow TEXT` — the flow of the WRITE, deliberately a superset of
  `translated_books.flow`: `agent | hybrid | refactor | import`
  (`domain.ChapterFlow*`, `domain.ValidChapterFlow`). A refactor and an import
  are writes a book-level flow cannot describe.

**Provenance is always the LAST writer.** The `Upsert` replaces all three
columns exactly like it replaces the text (`ON CONFLICT … DO UPDATE`), so a
refactored chapter says `refactor` and a re-translated import says `agent`/
`hybrid`. `UpdateChunks` (the B-61 re-annotation of `populate_glossary`) does
NOT touch them — it did not write the text.

`00003_backfill_chapter_provenance.sql` derives what the database already knows
about the rows written before the columns existed. The endpoint has never been
switchable (it is picked once, in the create-translation dialog), so for any
chapter an agent job wrote, **the book's endpoint IS the historical endpoint**;
what the book cannot tell us is which KIND of write produced the text, because
one book mixes imported human chapters with agent-translated ones and some
imports were re-translated later. That comes from the job history: the LAST
completed chapter-writing job of each `(book, original chapter)` pair —
`import_chapter` → `import` with NULL endpoint/model, `refactor_chapter` →
`refactor`, `translate_chapter` → the book's flow; endpoint/model from the book's
endpoint and its current `model_name`. Chapters with no completed writing job
(the file-upload import path runs no job; job rows are prunable) stay NULL —
honest, not guessed. The statement writes ONLY the three new columns, only where
all three are still NULL; it inserts and deletes nothing.

### Write paths

Every path that upserts a translated chapter stamps what it knows:

- `translate_chapter`, agent flow → agent endpoint id + its `model_name` + `agent`.
- `translate_chapter`, hybrid flow → the AGENT endpoint id (the MT endpoint is
  the book's, not a per-batch choice) and **both** models in the snapshot,
  `"<agent-model> + <mt-model>"`, flow `hybrid`. Two models produced that text
  and the string says so.
- `refactor_chapter` → the refactoring endpoint + its model + `refactor`.
- Both import paths (`server/import.go` file upload, `jobs/import_chapter.go`
  site fetch) → flow `import`, endpoint and model NULL: a human wrote it, there
  is no model behind it.

### Per-batch endpoint / flow

`TranslateChapterPayload` gained `endpoint_id` (optional `*uuid.UUID`) and
`flow` (optional string). Absent means "the book's own" — the job resolves them
from the book exactly as before, and the payload of a default batch is
byte-identical to what it always was. Present means "this batch runs with THIS":
`chapterJob.applyEndpointOverride` swaps the resolved agent endpoint (an id that
does not resolve, or an endpoint without `max_output_tokens`, is a
`PermanentError`), and `resolveFlow` validates the flow (unknown → PermanentError,
B-14/B-16). Neither ever falls back to the book's configuration silently, and the
book row is never modified.

The translate dialog on the book page grew an **Endpoint** and a **Flow**
selector, defaulted to the book's own. `qwen-mt` rows are not offered — they
cannot run the agent loop (§3.12). `PageHandler.parseTranslateOptions` validates
the selection at enqueue time (unknown endpoint / unknown flow → 400, nothing
enqueued) and `TranslateBatch(…, TranslateOptions)` writes it into every
`translate_chapter` payload of that batch; the chosen endpoint/flow is logged.
`bookRetranslateFlagged` shares the same parser and payload builder (its button
posts no selectors today, so it uses the book's defaults).

### UI

- Chapter lists (`partials/chapter_item.html`, used by the book page, the
  chapters partial and the full chapter list) render a `badge--model` pill with
  the model snapshot and the flow, tooltipped with the endpoint's current name
  ("endpoint row no longer exists" when it was deleted). A chapter with no
  recorded model renders no pill — an empty cell is the honest rendering of
  "unknown"; the imported ones keep their existing `imported` badge.
- The reader footer says "Translated by <model> (<flow> flow) · endpoint <name>",
  "Imported translation — not produced by a model", or
  "Translated by — (recorded before this was tracked)".
- The JSON API serialises the domain struct, so the three fields ride along
  (`translated_by_endpoint_id`, `translated_by_model`, `translated_by_flow`);
  no new endpoints.

### Tests

- Integration: `TestTranslatedChapterProvenanceRoundTrip` (upsert/create round
  trip, last-writer replacement, NULLs for a writer with nothing to say,
  `ON DELETE SET NULL` leaving the model snapshot intact);
  `TestBackfillChapterProvenanceFromJobHistory` (seeded job history: imported,
  translated, imported-then-retranslated, refactored, no-history; a failed later
  job must not decide; already-stamped rows are inert; the UPDATE leaves title /
  source / chunks / `translated_at` untouched). It executes the UP statement read
  out of the migration file itself, so the test cannot drift from what ships.
- Unit (translator): `TestTranslateChapter_RecordsAgentProvenance`,
  `TestTranslateChapter_HybridRecordsBothModels`,
  `TestRefactorChapter_RecordsRefactorProvenance`,
  `TestTranslateChapter_PayloadEndpointOverridesBookEndpoint`,
  `TestTranslateChapter_PayloadEndpointNotFound_IsPermanentError`,
  `TestTranslateChapter_PayloadFlowOverridesBookFlow`,
  `TestTranslateChapter_PayloadUnknownFlow_IsPermanentError`.
- Unit (server): `TestTranslatePlanUsesSelectedEndpoint`,
  `TestTranslatePlanWithoutSelectionKeepsBookDefaults`,
  `TestTranslatePlanRejectsUnknownEndpoint`, `TestTranslatePlanRejectsUnknownFlow`,
  `TestTranslateFormHasEndpointAndFlowSelectors`, `TestBookChaptersShowProvenance`,
  `TestTranslatedChapterLinksCarryProvenance`; the import provenance assertions
  ride on `TestImportCommitStoresChapters` and
  `TestImportChapterStoresImportedChapter`.

Not output-affecting: no prompt, no tool, no gate changed. What a batch runs on
is now a user choice, so the RUNBOOK A/B discipline applies to CHOOSING a
different endpoint, not to this change.

## 3.22 DeepSeek peak / off-peak hours in the translate dialog (built 2026-09-22, not yet deployed)

User ask: "add to the website, off peak hours and peak hours of deepseek when you start translation with warning if
next peak hours is close". Schedule (api-docs.deepseek.com/quick_start/pricing, read 2026-09-22): peak 01:00–04:00 and
06:00–10:00 UTC Mon–Fri, 2× the off-peak price; weekends and Chinese public holidays off-peak in full.

- `internal/pricing`: `Schedule` (weekly UTC windows) + `DeepSeek`; `Schedule.At(now)` → in peak until X / next peak
  at Y; `ScheduleFor(baseURL)` matches the official host `api.deepseek.com` only (DeepSeek weights on DeepInfra etc.
  are billed by that host, no peak pricing).
- `GET /translate-peak?endpoint_id=` (`server/peak.go`, partial `translate_peak`): empty 200 for an endpoint without a
  schedule, 400 bad id, 404 unknown id. Shows the windows in UTC plus the viewer's local time (browser-side), and the
  status: "Peak hours now … until …", "Peak hours start in N min" (warning) when the next window is ≤ `peakWarnLead`
  = 1 h away, else "Off-peak now. Next peak: …". Loaded under the dialog's endpoint picker on page load, on
  endpoint change, and each time the dialog opens (`peak-refresh`), so a page left open never shows a stale status.
- Clock: `PageHandler.now` (set to `time.Now` in `NewPageHandler`; tests pin it).
- Not modelled: Chinese public holidays (stated in the UI), the per-batch duration (the warning is a fixed 1 h lead,
  not "this batch will overlap the peak"). The "Retranslate Flagged" button has no dialog and shows nothing.
