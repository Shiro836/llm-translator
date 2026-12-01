# State log (append-only)

Rules: append entries at the bottom, never edit or delete earlier entries. One
entry per meaningful step (finding, decision, shipped change, test result).
Reference bug IDs from `PLANS.md` (`B-n`). Format: `## YYYY-MM-DD — short title`.

## 2026-08-17 — Feasibility analysis: importing already-translated books

Feasible. Storage supports plain-text chunks; translate-range enqueue already
skips translated ordinals; agent glossary tools are reusable for a
glossary-population pass. Hard constraint: `translated_chapters.chapter_id` FK →
original must exist with matching ordinals; chapter alignment is the main risk.
Details in `PLANS.md` §3.6.

## 2026-08-17 — Glossary / tools / concurrency audit

Read `storage/glossaries.go`, `translator/tools.go`, `translator/handler.go`,
`server/pages.go` (reader + translate enqueue), `agent/loop.go`, schema. Found
B-1…B-13 (see `PLANS.md` §2). Confirmed against live DB (`llm_translator_v2`,
port 5434): DB is empty (0 glossaries/entries); `'now()'` string binds do parse in
PG 18 (B-8 is style-only). Glossary UI is read-only; no `DeleteEntry` exists.

## 2026-08-17 — Decisions

- Chunk format → snapshot text + `plural` flag (PLANS §3.1). Trade: glossary
  edits no longer instantly rewrite published text; explicit re-render job.
- Tests-first policy: unit (fakes) → integration (testcontainers, `-tags
  integration`) → fix. No fixes before tests.
- Consumer-side interfaces in `internal/translator` + `Deps` struct (PLANS §3.2).

## 2026-08-17 — Abstraction + tests written (red)

- `internal/translator/deps.go`: consumer-side interfaces (`GlossaryStore`,
  `ChapterStore`, …), `Deps` struct, `LLMFactory`/`MTFactory`;
  `TranslateChapterHandler(Deps)`. `domain.ChapterSnippet` moved from storage.
- `internal/chunks`: chunk→HTML rendering extracted from `pages.go` (pure).
- `internal/server/translate_plan.go`: pure `planTranslation` extracted.
- `domain.Chunk.Plural`, `domain.ErrConflict`, `GlossaryRoleAuto/Base`,
  `GlossaryRepo.GetEntriesByIDs` added (surface only).
- `internal/testdb`: testcontainers Postgres (pgvector/pg18) + goose harness,
  `-tags integration`.
- Unit tests: `translator/handler_test.go`, `translator/tools_test.go` (+fakes),
  `chunks/render_test.go`, `server/translate_plan_test.go`.
  Integration: `storage/glossaries_integration_test.go`,
  `service/translated_books_integration_test.go`.
- Red as intended: 14 unit failures in translator (B-1, B-2, B-3, B-4, B-5, B-6,
  B-9, B-10, snapshot text), 7 in chunks (B-2/B-3/spans), 1 in server (B-11);
  integration: `TestUpdateEntry_Guarded` (B-6), `TestAttachToBook_SingleAutoPerBook`
  (B-4), `TestTranslatedBookService_Create_AttachesAutoGlossary` (B-4).
- Added dependency: testcontainers-go (test only).

## 2026-08-17 — Fixes shipped (all tests green)

- B-1: `handler.go` saves `translation_logs` with the upserted translated
  chapter id; Create error logged. Test: `TestTranslateChapter_SavesLogWithTranslatedChapterID`.
- B-2/B-3: chunk = snapshot `text` + `{entry_id, form_index, plural}`; tag
  syntax `<G1:N>` singular / `<G1:pN>` plural; `publish_chapter` and the hybrid
  annotation pass validate refs via `validateChunks` (error back to the model,
  no PublishResult); reader (`internal/chunks`) never drops a chunk. Prompts
  updated (`prompts.go`), `search_glossary` output shows numbered forms
  `sg: {0:…} pl: {p0:…}`. Tests: `TestParseChunks_KeepsSnapshotText`,
  `TestParseChunks_PluralFlag`, `TestPublishChapter_*`, `chunks/render_test.go`.
- B-4/B-10: auto glossary provisioned + attached in
  `TranslatedBookService.Create` (tx); migration `00002` adds partial unique
  index (`translated_book_id WHERE role='auto'`); handler picks the `IsAuto`
  glossary as write target and returns PermanentError if none — no lazy
  creation. Tests: `TestTranslatedBookService_Create_AttachesAutoGlossary`,
  `TestAttachToBook_SingleAutoPerBook`, `TestTranslateChapter_NoGlossaryAttached_IsPermanentError`,
  `TestTranslateChapter_ProposeWritesToAutoGlossary`.
- B-5: `propose_glossary_entry` checks all attached glossaries; reports
  ALREADY EXISTS when the insert race was lost. Tests:
  `TestProposeGlossaryEntry_ChecksAllGlossaries`, `…_ConcurrentInsertReportsExisting`.
- B-6/B-8: `GlossaryRepo.UpdateEntry` guarded in SQL
  (`auto_generated=true AND updated_at=?`, `sq.Expr("now()")`), returns
  `domain.ErrConflict`; tool reports CONFLICT; `forms_plural` omitted → kept.
  Tests: `TestUpdateEntry_Guarded` (integration), `TestUpdateGlossaryEntry_*`.
- B-7: `GetEntriesByIDs` used by the reader. Test: `TestGetEntriesByIDs`.
- B-9: prompt uses `original.SourceLang`. Test: `TestTranslateChapter_UsesOriginalSourceLang`.
- B-11: `JobRepo.ActiveOrdinalsByPayloadField` + `planTranslation` skips
  queued/running ordinals. Test: `TestPlanTranslation_ActiveJobsSkipped`.
- Reader glossary support: `<span class="gl" data-entry-id>` + click popover
  (translated/original/category/context, link to glossary search) in
  `reader.html`, CSS in `style.css`.
- Signature changes: `NewTranslatedBookService(db, books, originals, glossaries, ac)`,
  `NewToolExecutor(…, glossaryIDs, writeGlossaryID, …)`,
  `TranslateChapterHandler(Deps)`.
- New bugs logged: B-14 (flow fallback in create form), B-15 (validation → 500).
- Not deployed. Requires `migrator up` (00002) before restart.

## 2026-08-17 — B-14 / B-15 fixed

- B-14: `internal/server/flow.go` adds pure `validFlow(id)` over
  `translator.AllFlows()` (`internal/server` already imports `translator`, no
  cycle). `originalCreateTranslation` no longer defaults an empty `flow` to
  `"hybrid"` — missing/unknown flow → 400 naming the offending value. The form
  (`templates/pages/original.html`) renders `<select name="flow">` from
  `.Flows` with no empty option, so it always sends a valid id; left unchanged.
  Test: `TestValidFlow` (red: `undefined: validFlow`).
- B-15: new sentinel `domain.ErrValidation` in `internal/domain/errors.go`
  (next to, not duplicating, `ErrConflict` in `glossary.go`).
  `service.TranslatedBookService.Create` wraps its four validation failures
  (title / original_id / target_lang required, original not found) with `%w`.
  API handler `server.TranslatedBookHandler.Create` and page handler
  `originalCreateTranslation` map `errors.Is(err, domain.ErrValidation)` → 400,
  everything else stays 500; both still `slog.Error` first.
  Decision: "original not found" is 400 (bad input in the request body/form),
  not 404 — the 404s in this handler are about the *route's* resource.
  Tests: `TestTranslatedBookService_Create_ValidationErrors` (4 subtests, nil
  repos — validation must precede any repo call) and
  `TestTranslatedBookService_Create_OriginalNotFound` (fake `OriginalGetter`
  returning `nil, nil`), both red before the fix.
- Green: `go build ./... && go vet ./... && go test ./...`;
  `go test -tags integration ./internal/service/ ./internal/storage/`.
- New bugs logged: B-16 (flow unvalidated on the JSON API path — a book can be
  created with an unknown flow that only fails at job time), B-17 (`target_lang`
  `"" → "ru"` fallback in the same page handler). Not fixed (out of scope).
- Not deployed.

## 2026-08-17 — Human glossary CRUD shipped (PLANS §3.5, B-12)

- Storage (`internal/storage/glossaries.go`): `UpdateEntryByUser` (optimistic on
  `updated_at` only, sets `auto_generated=false`, `updated_at=now()`, writes
  `embedding` only when non-nil → `domain.ErrConflict` on 0 rows);
  `CountChapterReferences` (raw SQL, jsonb `@>` containment — squirrel cannot
  express it); `DeleteEntry` (count + delete in one `storage.Tx`, refuses with
  `domain.ErrReferenced` wrapped with the count). Agent-path `UpdateEntry`
  untouched.
- New sentinel `domain.ErrReferenced` (`internal/domain/errors.go`).
- Migration `migrations/00003_chunk_refs_index.sql`: GIN
  (`jsonb_path_ops`) index on `translated_chapters.translated_chunks` for the
  reference count. Must be applied before the new binary runs.
- HTTP (`internal/server/glossary_edit.go`, new): routes
  `GET  /books/{id}/glossary/entries/{entryID}` (card, Cancel),
  `GET  …/{entryID}/edit` (form), `POST …/entries` (create),
  `POST …/{entryID}` (save), `POST …/{entryID}/delete`. All gated on
  `write:translated_book`. Create resolves the book's **auto** glossary
  (`ListByBookAttachment` + `IsAuto`); none → 400 (no fallback). Duplicate term
  → 409 (pre-check + post-check of the ON CONFLICT row, B-5 rule). Save parses
  the hidden `updated_at` (RFC3339Nano) → 409 "modified by someone else" with a
  Reload button. Delete refused → 409 card with the chapter count.
  Entries are re-embedded (`term_original + " " + term_translated`) on
  create/save when `embedFn != nil`.
- Templates: new partials `glossary_entry.html`, `glossary_entry_form.html`,
  `glossary_notice.html`; `pages/glossary.html` now renders the list through the
  card partial, always keeps `#glossary-list` (so the add form has a target),
  adds a collapsible add-entry form (CanEdit only) and a page-scoped
  `htmx:beforeSwap` hook that lets 400/409 bodies swap (htmx ignores error
  responses by default). `auto` badge marks agent-created entries. CSS appended
  to `static/css/style.css`.
- `pages.go` (shared file, minimal): 5 route lines, `bookGlossary` now builds
  `[]glossaryEntryView` and passes `CanEdit`/`Categories`; repo errors that were
  swallowed with `_` are logged.
- Tests. Unit (`internal/server/glossary_edit_test.go`): `TestParseFormsField`,
  `TestParseCategory`, `TestGlossaryCategories`, `TestGlossaryPartialsRender`
  (renders both partials, checks target ids, the `updated_at` token, the auto
  badge, and that controls disappear without permission). Integration
  (`internal/storage/glossary_crud_integration_test.go`): `TestUpdateEntryByUser`
  (happy / claims-auto / stale → ErrConflict / user entry still editable),
  `TestCountChapterReferences` (0 and 1, with a real published chapter),
  `TestDeleteEntry_ReferenceGuard` (ErrReferenced + count in the message,
  unreferenced deletes). All red before the code existed (compile failure), green
  after: `go build ./... && go vet ./... && go test ./...` ok;
  `go test -tags integration ./internal/storage/` ok for every glossary test.
- Deviation from the brief: added a fifth route (`GET …/entries/{entryID}`
  returning the card) so Cancel can restore the card without reloading the page.
- Known limits logged as bugs: B-18 (handlers untestable — `PageHandler` holds
  the concrete `*storage.GlossaryRepo`), B-19 (created entry is prepended,
  ignoring sort/pagination and the header count), B-20 (`bookGlossary` lists only
  `glossaries[0]`, so base-glossary entries are invisible in text mode).
- Future work documented in PLANS §3.5: deleting a *referenced* entry needs a
  "re-render chapters" job; glossary-level CRUD (create/fork/attach base
  glossaries); bulk import/export/merge.
- Not deployed.

## 2026-08-17 — Modes §3.3 shipped (populate_glossary + refactor_chapter)

- Shared setup extracted: `internal/translator/setup.go` — `chapterJob` +
  `loadChapterJob(ctx, Deps, bookID, chapterID)` (book / original / original
  chapter / agent endpoint / glossary read scope + auto glossary write target,
  PermanentError on every missing piece, identical to what translate did) and
  `(*chapterJob).newExecutor`. `TranslateChapterHandler` now calls it; its
  behaviour and tests are unchanged.
- `(*ToolExecutor).Tools(hybrid bool)` → `Tools(mode Mode)` with
  `ModeTranslate / ModeHybridPrep / ModePopulate / ModeRefactor`; tool list
  factored into `glossaryTools()`. New terminal tool `done` (ModePopulate only,
  sets `Done`/`DoneSummary`). New `(*ToolExecutor).TaggedText(chunks)` renders
  stored chunks back to `<Gk:idx>` / `<Gk:pidx>` (round-trips through
  `parseChunks`).
- New job `populate_glossary` (`internal/translator/modes.go`): requires an
  existing translated chapter (`TranslatedChapterStore.GetByBookAndChapter`,
  new in `deps.go` + `storage/translated_chapters.go`); user message = original
  text + current translation as plain text (`chunks.PlainText`, entries via the
  new `GlossaryStore.GetEntriesByIDs`); glossary tools + `done`; writes a
  `translation_logs` row against the existing translated chapter; publishes
  `glossary.populated`; never upserts a chapter. Prompt: Russian
  `GlossaryPopulatorPrompt` — reuse the rendering the provided translation
  already uses, never invent a new one; fix contradicting auto entries.
- New job `refactor_chapter`: `{…, instructions}` required (empty →
  PermanentError); user message = original + `TaggedText(current chunks)` +
  a legend of the referenced glossary entries + the instructions; full translate
  tool set; `publish_chapter` → validated Upsert + log + `translation.done`.
  Prompt: Russian `RefactorPrompt`.
- Wiring: `cmd/server/main.go` builds one `translator.Deps` and registers all
  three handlers (`translate_chapter`, `populate_glossary`, `refactor_chapter`).
- UI: `internal/server/modes.go` — `POST /books/{id}/populate-glossary`,
  `POST /books/{id}/refactor` (two route lines added in `pages.go`), shared
  `startExistingChapterBatch`: RBAC `write:translated_book`, eligible =
  chapters that already HAVE a translation, skips ordinals with an active job of
  the same type (`ActiveOrdinalsByPayloadField`), chains jobs `.After(prev)`,
  batch names "Glossary: <title> ch.a-b" / "Refactor: <title> ch.a-b", labels
  "Glossary ch.N" / "Refactor ch.N", `HX-Trigger: translation-started`.
  Planning is the pure `planExisting` in `translate_plan.go`. `book.html` gains
  two dialogs (`.HasEndpoint`; refactor has a required `instructions` textarea);
  `.dialog-hint` appended to `style.css`.
- Tests added (all red before the change): `translator/modes_test.go` —
  populate writes to the auto glossary and never upserts, missing translation →
  PermanentError, log against the existing translated chapter + event, `done`
  terminates the loop, user message carries original *and* translation, the
  populate tool set has no publish/finalize; refactor — empty instructions →
  PermanentError, missing translation → PermanentError, `TaggedText` round trip
  (incl. plural `:p1`), publish → validated Upsert + log + event, instructions
  and tagged text present in the messages, mode tool sets.
  `server/translate_plan_test.go` — `planExisting` range + active-job skip.
  `storage/translated_chapters_integration_test.go` — `GetByBookAndChapter`
  (hit, other chapter, other book, none).
  `fakes_test.go` extended (not forked): `GetByBookAndChapter`,
  `GetEntriesByIDs`, `seedTranslation`, populate/refactor job runners.
- Deviations from the plan (documented in PLANS §3.3): refactor also gets a
  glossary legend for the referenced entries (otherwise `Gk` aliases are
  meaningless to the model); populate finishing without `done` is `slog.Warn`,
  not an error (the glossary writes already happened, a retry would redo them);
  `ModePopulate` has no `fail_chapter`.
- Green: `go build ./... && go vet ./... && go test ./...`;
  `go test -tags integration ./...`.
- New bugs logged: B-22 (book page active-jobs badge counts only
  `translate_chapter`, so populate/refactor batches are invisible there — left
  as-is), B-23 (the active-ordinal guard is per job type, so translate and
  refactor for the same ordinal can run concurrently and both upsert).
- Not deployed.
- Found + fixed while wiring the page: **B-21** — the no-glossary branch of
  `bookGlossary` never passed `Pagination`, so `partials/pagination` failed
  (`gt <no value> 1`) and the response was truncated mid-page (the empty state
  never reached the browser). `server.emptyGlossaryPageData` now supplies a
  0-page `Pagination` (plus `CanEdit`/`Categories`). Test:
  `TestGlossaryPageWithoutGlossaryRenders` (red before the helper existed).

## 2026-08-17 — DeepSeek research + e2e plan

Research agent (official docs): V4 models, 384K output, prefix completion still
beta-only. Decision: fold DeepSeek into the OpenAI client after e2e exists
(PLANS §3.7); e2e plan recorded (PLANS §3.8). No code changed.

## 2026-08-17 — Import of already-translated books shipped (PLANS §3.6)

- Migration `00004_translated_chapter_source.sql`: `translated_chapters.source
  TEXT NOT NULL DEFAULT 'agent' CHECK (source IN ('agent','import'))`. The
  DEFAULT only backfills old rows — every code path sets it explicitly:
  `domain.ChapterSourceAgent` in `translator/handler.go` and
  `translator/modes.go` (one line each), `ChapterSourceImport` in the import
  handler. `storage.TranslatedChapterRepo` writes it on insert *and* on the
  upsert conflict path and scans it everywhere;
  `service.TranslatedChapterService.Create` now rejects a missing/unknown
  source with `domain.ErrValidation` (JSON API answers 400 instead of 500).
- New pure package `internal/importer`: `ParseZip` (ZIP of UTF-8 `.txt`, number
  = first integer of the base name, `__MACOSX`/`._*`/non-txt ignored) and
  `ParseSingleText` (one big `.txt` split by a user regex, heading line = title,
  numbering 1..n). `Normalize`: CRLF→LF, per-line right-trim, 3+ blank lines →
  one, outer blanks trimmed. Missing numbers, duplicates, non-UTF-8 and empty
  chapters are errors that list the offending files.
- New pure `server/import_plan.go`: `planImport(chapters, offset, originals,
  existing, overwrite, skipMissing)` → rows with status
  ok/overwrite/exists/no_original/skipped, `Importable()`, `Blocked()`,
  `Refused()` (any `no_original` refuses the import as a whole).
- New `server/import.go`: `POST /books/{id}/import/preview` and
  `POST /books/{id}/import` (two route lines in `pages.go`), same multipart
  fields, 64 MiB `http.MaxBytesReader`, RBAC `write:translated_book`. Commit
  upserts through the new `TranslatedChapterService.ImportChapters`, which runs
  the batch in one `storage.Tx` (the service owns the tx — `PageHandler` has no
  `*storage.DB`); chunks are `[{"text": …}]`, title = imported title or nil,
  `Source: import`. Errors/refusals answer 400 with the same partial
  (page-scoped `htmx:beforeSwap` hook in `book.html`); success sends
  `HX-Trigger: translation-started`. Glossaries are never touched — the dialog
  and the result summary tell the user to run Populate Glossary next.
- UI: `partials/import_preview.html` (plan table + counts + Commit button that
  re-submits the same form via `hx-include="#import-form"`, swapped into
  `#import-preview` *inside* the form so the file input keeps its selection),
  import dialog + button in `book.html` (`.CanWriteTranslatedBook`), `imported`
  badge in `partials/chapter_item.html` and the reader header, import styles in
  `static/css/style.css`.
- Tests (all red before the code existed): `internal/importer/importer_test.go`
  (table-driven, in-memory zips: ordering, CRLF/blank-line normalisation, title
  extraction, base-name numbering, missing-number/duplicate/empty/non-UTF-8
  errors, single-text split + its errors); `server/import_plan_test.go` (offset
  incl. negative, no_original, skip_missing, exists/overwrite, counts);
  `server/import_test.go` (httptest + hand-written fakes for the book/chapter/
  original-chapter services and `rbac.Store`, `PageHandler` built as a struct
  literal — B-18's concrete repos are not needed by these handlers): preview
  writes nothing, commit stores one plain-text chunk per chapter with
  `source=import` and the offset applied, refusal 400 + skip_missing path,
  exists/overwrite, bad-input matrix, 403 without permission, book page and
  chapter-list render tests.
  `storage/translated_chapters_integration_test.go`: `TestUpsertChapterSource`
  (insert, read paths, conflict path rewrites the source, CHECK rejects
  anything else). Existing integration tests and the translator fakes/tests were
  updated to pass and assert an explicit `source`.
- Green: `go build ./... && go vet ./... && go test ./...` and
  `go test -tags integration ./...` (Docker).
- New bugs: **B-25** (found + fixed here — `HX-Trigger: translation-started` had
  no listener at all, so the chapter list never refreshed after starting a
  batch; `#book-chapters` now also triggers on `translation-started from:body`)
  and **B-26** (an import publishes no event/log, so other open pages only see
  it on their 30s poll — left as is).
- Deviations from the plan are listed in PLANS §3.6 (tx in the service;
  `Blocked`/`Refused` as methods; `._*` sidecars ignored; text mode ignores
  `first_line_is_title`; API `Create` now requires an explicit source).
- Not deployed. `00004` must be applied (`go run ./cmd/migrator up`) before the
  new binary starts.

## 2026-08-17 — Import (zip/text) shipped; ifreedom source + aligner designed

Agent D shipped §3.6 (importer pkg, planImport, import.go, migration 00004
`source` column, badges); B-25 fixed, B-26 open. Full tree verified green
(unit + integration). Found B-24 (shuhaige list fetcher) while building the e2e
fixture; RU ch.1–10 of «Воинственный Бог Асура» (ifreedom) and CN source
(shuhaige 58049) identified. Design for translation-site import + layered
alignment recorded in PLANS §3.9 (snippet-based LLM aligner per user's input).

## 2026-08-17 — §3.9 shipped: ifreedom.su import source, site cookies, import jobs, alignment layers 1–2

Agent F. Everything below is new code with tests; the tree is green
(`go build ./... && go vet ./... && go test ./...` and
`go test -tags integration ./...`, Docker).

- New `internal/transfetcher` (kept apart from `internal/fetcher`, which knows
  only source-language sites): `Site` interface with per-call
  `Credentials{Cookie}`, `Registry` (`Get`/`Match(url)`/`List`, registration
  order), `ChapterNumber(title, url)` (layer 1 — «Глава N» then the `glava-N-`
  slug; 0 = the site states none), and the ifreedom.su implementation.
  Paywall detection is the explicit `/auth/` link the site renders **instead of**
  the missing text (the live paywalled page contains no «платное» at all, and it
  still shows 44 paragraphs — a paragraph-count rule would have been wrong);
  DDoS-Guard pages → `ErrChallenge` ("refresh your cookies"), no browser
  fallback. `pkg/scraper.FetchDocHeaders` added (backward compatible) so the
  cookie header can be sent per request.
- Fixtures `internal/transfetcher/testdata/*.html` are the real pages reduced to
  the parsed regions, chapter list truncated to 40 of 6764 links in the site's
  own (descending) order. Verified free of the account username, `_wpnonce`,
  wpdiscuz nonces and avatar URLs.
- Migration `00005_site_credentials.sql` + `storage.SiteCredentialRepo`
  (Upsert/Get/Delete, squirrel) + integration test (replace, per-user and
  per-site isolation, delete twice). `domain.SiteCredential.Cookie` is
  `json:"-"`; the cookie is never logged and never rendered back — the UI shows
  "cookies saved ✓ <date>" / "no cookies saved" and a "Forget cookies" button.
- New `internal/aligner` (layer 2 + the addendum's quality check): batched
  (25/call) Russian-prompt LLM pass matching RU openings against the originals
  in a ±3 window, strict JSON, and a parser that errors instead of guessing
  (unknown `cn`, unknown quality, missing/duplicate `ru`, unknown fields, empty
  array). Tests use a fake `llmclient.Client`.
- New job `import_chapter` (`internal/jobs/import_chapter.go`): missing cookies
  → PermanentError (never an anonymous fetch), `Locked` → PermanentError,
  challenge → PermanentError, network → TransientError; stores via
  `TranslatedChapterService.ImportChapters` (`source=import`, one plain-text
  chunk) and publishes `translation.done` — **B-26 fixed for the site path**
  (the file import still publishes nothing).
- New `server/import_site.go` + `import_site_plan.go` + partials
  `import_site_form` / `import_site_preview`, and a "From a translation site"
  tab in the existing Import dialog (lazy-loads the form on first click).
  Preview = meta + list + (optional, default on) one fetch per chapter for its
  opening + aligner → plan table with `locked`/`unaligned` statuses and the
  quality verdict; commit = one chained `import_chapter` job per confirmed
  `map=<ru>:<cn>` row. Range capped at 50 chapters per preview (1 req/s).
  Wired in `cmd/server/main.go` via `PageHandler.UseSiteImport` + the new job
  type; unwired → 503.
- Live check against the real site (5 requests, cookies from the operator's
  scratchpad, never stored): meta = «Воинственный Бог Асура ♔», lang
  «Китайский», 6764 chapters; list sorted 1…6752; ch.1 = 80 paragraphs; ch.6752
  **with** cookies = 133 paragraphs, `locked=false`; **anonymously** = 44
  paragraphs, `locked=true`. Exactly one of the 6764 links («лава 5141.», slug
  `lava-5141-…`) has no parsable number (B-28) — the preview now reports the
  count instead of quietly dropping it.
- New bugs: **B-27** (preview loads every chapter's text to build lookup maps),
  **B-28** (unnumbered chapter links cannot be imported), **B-29** (site import
  does not skip ordinals with an active job — B-11/B-23 class), **B-30**
  (piecewise offsets not persisted); **B-26** updated to "partially fixed".
- Deviations are listed in PLANS §3.9 (range cap, own preview partial,
  `UseSiteImport` instead of a 19-parameter constructor, `/auth/` marker,
  double book-page fetch). `report_issue` (layer 4) is **not** built — it
  belongs to the translator package and a later agent.
- Not deployed. `00005` must be applied (`go run ./cmd/migrator up`) before the
  new binary starts.

## 2026-08-17 — §3.9 correction: ifreedom is an AUTH wall, truncation is semantic

User checked the site: the `/auth/` link is **not** a reliable paywall marker.
Without a valid session the same URL returns the chapter silently cut, and a cut
chapter looks like a normal one — no marker, no error. Completeness can only be
judged by comparing content, so the whole "locked" concept was wrong and is gone.

- `transfetcher.Chapter.Locked` → `AuthWallHint` (documented as a hint that
  proves a rejected session when true and proves nothing when false). No flag
  claims the text is complete. Fixture renamed `ifreedom_cut_anon.html`; tests
  renamed/reworded (`TestIfreedomChapterTruncatedAnonymously`).
- `internal/aligner`: `Item`/`Candidate` now carry `Opening` **and** `Closing`
  (`Closing(text)` = last sentences, ≤400 runes); `Match` gains `Cut`; the
  Russian prompt explains the auth-wall truncation and asks for `cut` only when
  the translation clearly ends before the original does. New
  `CheckCut(ctx, llm, ruClosing, cnClosing)` — one small call, strict JSON
  object — for the single-pair case. Tests: cut round trip, `CheckCut` cut/ok,
  garbage/empty-input errors, `Closing` behaviour.
- `import_chapter` job: `ImportChapterHandler(ImportChapterDeps{…})` (now also
  originals, books, endpoints, LLM factory), payload flag `check_cut` (default
  on from the form). Login prompt → PermanentError; `cut` → PermanentError
  ("refresh your cookies"), nothing written; LLM/parse failure → TransientError;
  `check_cut=false` → no LLM call. All four covered by tests.
- Preview/plan: status `locked` → `cut` (row is cut when the aligner says so or
  the page carried the login prompt), `CutCount`, `ImportRow.Cut`, legend line
  explaining what `cut` means, checkboxes "Check every imported chapter for
  truncated text" (default on) and "Import chapters the alignment reported as
  cut anyway" (default off). Tests: cut excluded, hint excluded, override
  imports anyway, `check_cut` reaches the job payload.
- Live check (2 requests, cookies from the scratchpad only, nothing stored):
  ch.6752 with cookies = 133 paragraphs / 10698 chars; anonymously = 44
  paragraphs / 3708 chars; **openings identical, closings different** — which is
  precisely why the check compares endings.
- New bug **B-31**: with both boxes unticked a truncated chapter can still be
  imported silently (the guarantee is a UI default, not an invariant).
- Green: `go build ./... && go vet ./... && go test ./...` and
  `go test -tags integration ./...`.

## 2026-08-17 — B-24/B-32/B-33 (shuhaige fetcher), e2e fixture + real-data e2e run

Agent D3 (fetcher + §3.8).

**B-24 (+B-32, B-33), `internal/fetcher/shuhaige.go`.** Root cause of the 61
chapters starting at 第三章: ordinals were scanned for Arabic digits after 第,
but the titles are Chinese numerals — the only digits in them come from the
“（加更N）” bonus-chapter suffix, so ch.1/2 got 0 (dropped), the rest got the
bonus number, `seen[num]` deduplicated unrelated chapters and the loop stopped
at the first page that added nothing. Now: `parseShuhaigeListPage` (pure) reads
`ul.read li a` in site order, the page count from `.pagelist select`, the total
from the caption, plus title/author/cover from `div.detail`; `FetchChapterList`
walks page 1..N and numbers chapters **by list position**, failing loudly rather
than truncating. Live check: 6249 chapters (matches the site's own count),
ordinal 1 = 第一章 外门弟子. B-32: the author was read from the desktop page's
first `/author/` link, which is a nav item — every shuhaige book had author
“写作榜”. B-33: the site injects “shuhaige.net” into random titles of random
responses (prefix, suffix, or the *entire* anchor text) — it is stripped
wherever it sits, and a title that ends up empty marks the response garbled and
triggers a re-fetch. Tests (red first) against saved pages 1/2/125 and chapter
1 + its subpage in `internal/fetcher/testdata/shuhaige/`, plus httptest servers
for pagination, the garbled-page retry and the fail-loudly path.
`cmd/e2efixture` rewritten: `-site`/`-lang` flags (no `E2E_SITE`), errors
instead of silent short dumps, `book.json` with per-chapter char counts.

**Fixture `backend/testdata/e2e/mga/`.** `cn/` = first 20 chapters of 修罗武神
(shuhaige 58049, 1.9k–2.8k chars each) + `book.json`; `ru/` = the human RU
translation of ch.1–10 (unchanged, from ifreedom). `internal/e2e/fixture.go`
loads both, `CheckAlignment` pins RU N ↔ CN N by hand-verified title keywords
(外门弟子 = «Ученики перед входом» …) and `ZipRU` builds the import zip in
memory — no binary in git. Covered by unit tests in `go test ./...`.
Note on the source text: shuhaige's copy has pinyin substitutions (九sè, 明ri)
and occasional dropped characters; that is the real material, left as is.

**§3.8 e2e (`internal/e2e`, `-tags e2e`).** Testcontainers PG → real repos and
services → real job handlers called directly as `queue.HandlerFunc`. Skips with
a clear message without `E2E_AGENT_*`. Two real runs against DeepSeek
(`deepseek-chat` on `/beta`) + Qwen-MT (`qwen-mt-flash`):
- Run 1: translate ch.1–3 PASS, glossary PASS, import + populate PASS, hybrid
  PASS, refactor FAIL. 119k tokens total (72k prompt / 51k completion, 60k
  cached), ~6.5 min. Per chapter: translate 16k–24k tokens (54s–2m), populate
  16k–18k (27–35s), hybrid 10.5k (53s).
- Run 2 (after making the refactor instruction explicit): refactor PASS
  (41 «ё» → 0, 265 chunks, 132 glossary refs still valid), populate/import/
  hybrid PASS, translate FAIL on ch.2 (B-30). 92k tokens, ~6.4 min.
- Quality: the agent registered 23–27 entries after three chapters, 7 of them
  characters with 6 Russian singular forms each (楚枫 → «Чу Фэн», 青龙宗 →
  «Секта Лазурного Дракона», 九州大陆 → «Континент Девяти Провинций»); entries
  are reused across chapters (same entry id), no duplicate `term_original`, no
  Han characters anywhere in the output, every chunk reference resolved with an
  in-range form index. `populate_glossary` over the *human* translation
  produced 21–29 entries in the imported book's own glossary with the
  translator's renderings (楚枫 → «Чу Фэн», 青龙宗 → «Школа Лазурного Дракона»)
  and never rewrote a chapter.
- New bugs: **B-34** (a refactor that changes nothing is reported as success —
  the model republished the input byte-identically for a terse instruction) and
  **B-35** (translation emitted as assistant content instead of a
  `publish_chapter` call is discarded and the job permanently fails; hit once in
  run 2). Neither is fixed here — both live in `internal/agent` /
  `internal/translator`, outside this workstream's files.
- For §3.7: the deprecated model name `deepseek-chat` still answers on `/beta`,
  no `reasoning_content` was seen, and the 8192-token cap was hit twice — the
  `PrefixContinue` repair worked both times (added 17k and 26k characters), so
  `max_output_tokens` must land before that code is deleted.

`go build ./... && go vet ./... && go test ./...` green; `go test -tags e2e
./internal/e2e -v` documented in CLAUDE.md (costs money, on demand only).

## 2026-08-17 — Migrations folded; e2e run findings

- Migrations 00002–00005 folded into `00001_schema.sql` (user: DB has only
  fixtures). `translated_chapters.source` has NO default now; `test_fixtures.sql`
  updated (source column, chunk objects). Integration suite green on the folded
  schema.
- Agent E: B-24 root cause = Chinese numerals in shuhaige titles (ordinal by list
  position now; 6249 chapters, ch.1 = 第一章 外门弟子); B-32/B-33 fixed;
  fixture `testdata/e2e/mga` (20 CN + 10 RU); `internal/e2e` real runs: 2 runs,
  ~119k/92k tokens, ~6.5 min each; translate/glossary/import+populate/hybrid/
  refactor all passed at least once. Found B-34 (no-op refactor reported as
  success) and B-35 (model answers with content instead of publish_chapter →
  chapter discarded, job permanently failed). DeepSeek `/beta` + `deepseek-chat`
  still works; 8192 cap hit twice, PrefixContinue repaired both — §3.7 must add
  `max_output_tokens` before removing it.
- Agent D2 correction: ifreedom is an auth wall with silent truncation;
  cut detection is now an LLM closing-comparison (`aligner.CheckCut`,
  `check_cut` in `import_chapter`).

## 2026-08-17 — B-35, B-34, §3.7 (agent loop, DeepSeek fold-in, explicit output limit)

Agent F (`internal/agent`, `internal/translator`, `internal/llmclient`,
endpoints stack).

**B-35 (high) — content instead of `publish_chapter` is no longer thrown away.**
`agent.Config` gained `OnNaturalStop func(content string) (nudge string, ok bool)`
and `MaxNudges`; a natural stop while the mode's terminal tool has not fired
appends the nudge as a **user** message (the assistant's content stays in the
history, so the model can republish it verbatim) and continues the loop, at most
twice, each nudge logged at warn. The third stop ends the run as before and the
handler fails with the first 200 chars of the content in the error. Nudges are
Russian and per mode: `NudgePublishChapter` (translate/refactor), `NudgeFinalize`
(hybrid prep), `NudgeDone` (populate); the hook declines when the terminal tool
already fired. Red-first tests: `TestNaturalStopNudgeIsAppendedAsUserMessage`,
`TestNaturalStopGivesUpAfterMaxNudges`, `TestNaturalStopHookCanDecline`,
`TestTranslateChapter_ContentInsteadOfPublish_IsNudgedAndSaved`,
`TestTranslateChapter_ContentOnlyThreeTimes_IsPermanentError`,
`TestTranslateChapter_HybridFinalizeIsNudged`,
`TestRefactorChapter_ContentInsteadOfPublish_IsNudged`,
`TestPopulateGlossary_ContentInsteadOfDone_IsNudged`.

**B-34 (med) — a refactor that changes nothing is no longer "done".**
`unchangedRefactor` compares the published title and **decoded** chunks with the
stored ones; identical → no `Upsert`, `slog.Warn` with the truncated
instructions, heartbeat "ch.N: no changes", event `refactor.noop` instead of
`translation.done`. The `translation_logs` row is still written against the
existing chapter (the tokens were spent). Tests:
`TestRefactorChapter_NoOpPublishIsNotUpserted`,
`TestRefactorChapter_ChangedTitleIsUpserted`. New **B-36**: nothing listens for
`sse:refactor.noop` in the chapter list (that partial belongs to another
workstream right now).

**§3.7 — DeepSeek folded into the OpenAI client, output limit made explicit.**
`llm_endpoints.max_output_tokens INT NOT NULL CHECK (> 0)` (edited in
`00001_schema.sql`; `fixtures.sql`: agent row 32768 + base URL without `/beta` +
model `deepseek-v4-flash`, `qwen-mt-flash` 8192; `test_fixtures.sql` has no
endpoint rows). Domain → storage → service → API/HTML form; a missing/0 value is
`domain.ErrValidation` → 400 (B-15 pattern), and the DB refuses it as well.
`agent.Run`, the OpenAI client and the Qwen-MT client now **require** the limit
(no 8192/16384 defaults anywhere); it is read from the endpoint in
`loadChapterJob` (missing → PermanentError before a single call), and the hybrid
path passes the MT endpoint's own limit. `finish_reason=length` → a
`domain.TransientError` naming the limit; `handleTruncation`, `PrefixContinue`,
`llmclient.Continuator` and `llmclient/deepseek.go` are deleted; `FromEndpoint`
always builds the OpenAI client and `api_type "deepseek"` is documented as a
compat alias. OpenAI client: `reasoning_content` parsed and ignored (logged),
`completion_tokens_details.reasoning_tokens` surfaced as
`Usage.ReasoningTokens` — deliberately **not** added to `CompletionTokens`
(providers already count reasoning inside it; adding would double-count, a
deviation from the plan's wording), and the endpoint's `options` JSONB is merged
into the request body as top-level fields with reserved keys refused loudly.
httptest-backed tests: `TestOpenAISendsMaxTokens`, `TestOpenAIRequiresMaxTokens`,
`TestOpenAIPassesEndpointOptionsThrough`,
`TestOpenAIWithoutOptionsSendsNoExtraFields`, `TestOpenAIRejectsReservedOption`,
`TestOpenAIIgnoresReasoningContent`, `TestOpenAIReportsTruncation`,
`TestFromEndpointDeepSeekIsOpenAI`; storage round trip
`TestEndpointMaxOutputTokensRoundTrip` (integration, incl. the NOT NULL/CHECK
path). Endpoints page: required "Max Output Tokens" field with a hint and the
value on each card. e2e endpoints take `E2E_AGENT_MAX_OUTPUT_TOKENS` /
`E2E_MT_MAX_OUTPUT_TOKENS` (required; the run aborts before spending money).
New **B-37**: the endpoints page can only *create*, so raising the limit on an
existing endpoint needs the API or SQL.

**Live DB, user action:** the running server's `llm_endpoints` row still has
`https://api.deepseek.com/beta` and `deepseek-chat`. It must become
`https://api.deepseek.com`, `deepseek-v4-flash`, with `max_output_tokens` set
(32768 in testing). Nothing in the live DB was touched from here; the schema
change means a drop/recreate + `migrator up` + `migrator fixtures` anyway.

Green: `go build ./... && go vet ./... && go test ./...`,
`go test -tags integration ./...` (the one failure,
`TestTranslatedBookService_Create_AttachesAutoGlossary`, is another agent's
in-flight `service/translated_books.go` change, not this workstream),
`go vet -tags e2e ./internal/e2e/`.

## 2026-08-17 — One job per ordinal (B-23/B-29/B-22), import events (B-26/B-36), book-create validation (B-16/B-17)

**B-23 + B-29 — the chapter guard is now cross-type.** `JobRepo.
ActiveOrdinalsForBook(ctx, bookID)` (raw SQL, jsonb `->>`, commented) returns
the ordinals of a book with a pending/blocked/running job of any
`chapterScopedJobTypes` = `translate_chapter`, `refactor_chapter`,
`populate_glossary`, `import_chapter`. It replaced the per-type
`ActiveOrdinalsByPayloadField`/`CountActiveByPayloadField` (both removed — no
callers left) and is used by all four enqueue paths: translate
(`pages.go`), populate/refactor (`modes.go`) and the site import commit
(`import_site.go`, which had no guard at all — B-29). Decision, documented in
§3.3: a `populate_glossary` really does block a translate/refactor of the same
ordinal. One job per ordinal is the rule — the populator reads exactly the
glossary entries the other job writes, and the other three all `Upsert` the same
translated chapter. `planTranslation`/`planExisting` stayed pure (the map is an
argument). The site import skips busy ordinals one by one (each logged) and,
when nothing is left, answers 400 with "all N chapter(s) already have a job"
instead of a silent empty success.

`PageHandler.jobRepo` is no longer the concrete `*storage.JobRepo` but a
consumer-side `JobActivityRepo` interface (one method), so the enqueue handlers
are unit-testable with a fake — part of B-18 falls out of this.

**B-22.** The "active jobs" badge on the book page and in the chapters partial
is `len(ActiveOrdinalsForBook(...))`, i.e. busy *ordinals* across all four job
types (a refactor/populate/import batch used to be invisible). The repo error is
logged with `slog.Error` instead of being dropped into `_`.

**B-26 + B-36.** Both import paths announce themselves on the jobs topic with
the same event type `import.done`: the `import_chapter` job (scope
book+chapter, data `{ordinal, source}` — it published `translation.done`
before) and the file import, for which `PageHandler` gained an `EventPublisher`
(`bus`, wired in `cmd/server/main.go`; scope book, data
`{ordinals, count, source}`, published only after the chapters are stored).
`book_chapters.html` triggers on `sse:import.done` and — closing B-36 —
`sse:refactor.noop`. Neither import writes a `translation_logs` row: nothing was
translated, so there is nothing to log (noted on the B-26 row).

**B-16.** The flow ids moved to `domain` (`FlowAgent`, `FlowHybrid`,
`ValidFlow`); `translator/flow.go` keeps its names as aliases (a two-line
change; the translator package is another agent's file, flagged in the report).
`service.TranslatedBookService.Create` now refuses an empty/unknown flow, a
missing `agent_endpoint_id` (both flows need the agent) and a missing
`translation_endpoint_id` for `hybrid`, all as `domain.ErrValidation` → 400 from
the JSON API and the form handler. Before, a JSON client could create a book —
plus its auto glossary — that no job could ever run. There is deliberately no
`service → translator` import.

**B-17.** The `target_lang == "" → "ru"` fallback in `originalCreateTranslation`
is gone; the value goes to the service unchanged and comes back as a 400. The
form's `<select name="target_lang">` always submits its selected option, so the
UI is unaffected (no template change needed).

Tests (each red first — the storage/interface ones as compile failures, the
behavioural ones checked red by reverting the fix):
`TestJobRepoActiveOrdinalsForBook` (integration: running/pending/blocked vs.
completed/failed/cancelled, a non-chapter job type, another book),
`TestStartTranslationSkipsOrdinalsWithAnyActiveJob`,
`TestRefactorSkipsOrdinalsWithAnyActiveJob`,
`TestPopulateGlossarySkipsOrdinalsWithAnyActiveJob`,
`TestBookChaptersPartialCountsAllChapterJobTypes`,
`TestSiteImportSkipsOrdinalsWithActiveJob`, `TestSiteImportAllOrdinalsBusy`,
`TestPlanTranslation_CrossTypeActiveJobsSkipped`,
`TestPlanExisting_CrossTypeActiveJobsSkipped`,
`TestImportCommitPublishesImportDone`, `TestImportRefusedPublishesNothing`,
`TestImportChapterStoresChapter` (job event type/scope/data),
`TestTranslatedBookService_Create_FlowValidation`, `TestDomainValidFlow`,
`TestCreateTranslationRequiresTargetLang`,
`TestCreateTranslationPassesFieldsThrough`,
`TestCreateTranslationRejectsUnknownFlow`.
The existing `TestTranslatedBookService_Create_OriginalNotFound` and the service
integration test were updated to pass a flow + agent endpoint (the integration
one creates a real `llm_endpoints` row).

Green: `go build ./... && go vet ./... && go test ./...` and
`go test -tags integration ./...`.

**Real e2e run (2026-08-17, one run, `deepseek-v4-flash` on
`https://api.deepseek.com` — no `/beta` — + `qwen-mt-flash`): all five subtests
PASS on the first attempt.** 141k tokens (86k prompt / 56k completion, 82k
cached), 401s total: translate ch.1–3 268s (16k–39k tokens each), populate ch.1–2
48s, refactor ch.1 27s (35 «ё» → 0, 219 chunks, 109 glossary refs still valid),
hybrid ch.1 54s (201 chunks). **No truncation, no nudges, no warnings in the
whole run** — with `max_output_tokens = 32768` the 8192 cap that used to need
prefix repair is simply gone.
Endpoint facts confirmed by cheap probes before the run (not from memory):
`deepseek-v4-flash` answers on the non-beta URL; `deepseek-chat` still resolves
(the response's `model` field says `deepseek-v4-flash`), so old rows keep
working; thinking is **on by default** and returns `reasoning_content` with
`completion_tokens_details.reasoning_tokens`, and a probe showed
`completion_tokens == reasoning_tokens` (5 == 5) — i.e. reasoning is already
inside `completion_tokens`, which is why `Usage.ReasoningTokens` is reported
separately instead of being added; `{"thinking":{"type":"disabled"}}` as a
top-level field is accepted and suppresses it. The run used exactly that through
the endpoint `options` passthrough (new optional `E2E_AGENT_OPTIONS` env var), so
the §3.7 options path is covered by a real call as well as by the httptest test.

## 2026-08-17 — Live regression: translate-meta

Deployed build (22:40, by user) broke the "translate meta" button: hard-coded
`max_tokens: 1024` + DeepSeek V4 thinking-on-by-default → the whole budget was
spent as reasoning (`reasoning_tokens: 1024` in the log), empty answer; the
Qwen-MT branch would also fail ("max_tokens is required"). Fixed test-first
(`server/translate_meta.go`, `translate_meta_test.go`): endpoint
`max_output_tokens` used for both branches; errors surfaced. Rebuilt +
restarted. Recommendation recorded: set the DeepSeek endpoint `options` to
`{"thinking":{"type":"disabled"}}` for translation work (B-37: no edit form yet).

## 2026-08-17 — Thinking A/B (10 chapters × 4 variants, blind Sonnet judges)

Totals /40 (acc+flu+names+struct), avg rank, glossary rank, tokens, wall:
thinking on 32.9 / 2.00 / 1 / 472k / 30m; effort high 31.7 / 2.20 / 4 / 454k /
29m; effort low 30.0 / 2.70 / 2 / 265k / 18m; thinking off 28.8 / 3.10 / 3 /
245k / 15m. Thinking helps; `high` is not worth it (worse names/glossary);
`low` = value point. **Decision (user): default `reasoning_effort: low`** —
live DeepSeek endpoint `options` set to
`{"thinking":{"type":"enabled"},"reasoning_effort":"low"}`, fixtures.sql
updated. Harness: `internal/e2e/ab_test.go` (`E2E_AB_OUT`, `E2E_AB_CHAPTERS`,
`E2E_AB_VARIANTS`). Bugs found: B-38 (malformed tag residue published), B-39
("cultivation" left in English); shared misreads: 一个时辰 as 1 hour, 仙灵草
losing 仙/灵 (prompt/glossary material).

## 2026-08-17 — Luna price check recorded (PLANS §3.10)

GPT-5.6 Luna: $0.20/$0.02/$1.20 per 1M; ~$11/1000 chapters vs deepseek-v4-flash
$8 off-peak / $16 peak. Evaluation planned via the existing A/B harness.
Corrected with the user's real DeepSeek usage (2.0M hit / 0.4M miss / 1.0M out
over ~50 chapters): Luna ≈ $26/1000 ch vs flash ≈ $15 off-peak / $30 peak.
Found B-40: agent-loop usage accounting undercounts billed input (last-turn
prompt only).

## 2026-08-18 — Luna A/B round 2 (10 chapters, blind Sonnet judges)

Luna works with tools only at `reasoning_effort: none` over chat-completions
(400 otherwise) and needs `max_completion_tokens` (client switched, DeepSeek
accepts it). Totals /40: DeepSeek thinking-on 34.9 (won 8/10, best glossary),
flash effort-low 31.4, Luna-none 27.7 (30.4 on the 7 chapters without tag
leaks); Luna: 128k tokens / 6 min vs flash-low 303k / 17 min. Tag leaks in 3
Luna chapters → B-41 (title unparsed; residue survives). Decision: keep flash
effort-low as default; Luna is a speed/price option after B-38/41; Responses-API
client needed for Luna reasoning levels (§3.10 open item).

## 2026-08-18 — B-40 fixed
`agent.Run` now sums billed usage over turns (prompt, cached, completion,
reasoning) and exposes `LastPromptTokens`; `TestUsageAccumulation` updated
(red → green). Earlier per-run token figures in STATE (A/B runs) undercount
input by design of the old accounting — the dashboard numbers stand.

## 2026-08-18 — Responses API client shipped (PLANS §3.12)

The agent loop no longer speaks chat completions. `llmclient.Client` is now
`Complete(ctx, *Request) (*Response, error)` over a provider-neutral history of
opaque items (`llmclient.Item = json.RawMessage`, helpers `UserItem`,
`AssistantTextItem`, `FunctionOutputItem`), and `internal/llmclient/responses.go`
implements it against `POST {base_url}/responses` for **both** OpenAI and
DeepSeek. `api_type` now selects the dialect with no default:
`openai` / `deepseek` → Responses, `openai-chat` → chat completions,
anything else → a clear error (`FromEndpoint` returns `(Client, error)`, and so
do `translator.LLMFactory`, `server.LLMFactory` and
`jobs.ImportChapterDeps.NewLLM`; job handlers wrap the error in
`domain.PermanentError`).

**Facts established by live probes before any code was written** (cheap
one-shot curls against both providers, keys read from the live DB, never
echoed):
- Reasoning effort on the Responses API is `{"reasoning":{"effort":"low"}}` for
  **both** OpenAI (`gpt-5.6-luna`) and DeepSeek (`deepseek-v4-flash`). The
  chat-completions spellings (`thinking`, `reasoning_effort`) are not Responses
  fields — the live endpoint rows and `fixtures.sql` were updated accordingly.
- Function tools are flat: `{type,name,description,parameters,strict:false}`.
- Stateless multi-turn works on both by echoing the previous `output` items
  verbatim and appending `function_call_output`. DeepSeek's `reasoning` items
  carry plain `content:[{type:"reasoning_text",…}]`; OpenAI's carry
  `encrypted_content`, returned by default at `store:false` (no `include`
  parameter needed). Both accepted their own items back unchanged.
- Truncation is `status:"incomplete"` + `incomplete_details.reason:
  "max_output_tokens"` on both (still a `domain.TransientError` naming the
  limit). Usage is `input_tokens` / `input_tokens_details.cached_tokens` /
  `output_tokens` / `output_tokens_details.reasoning_tokens`.

`agent.Run(ctx, llm, tools, instructions, input, cfg)` keeps `[]llmclient.Item`:
after each turn it appends `resp.OutputItems` **verbatim** (reasoning items
included — reasoning models reject the next turn otherwise) and then one
`FunctionOutputItem` per executed tool call, in call order; a nudge is a
`UserItem`. `Response.FinishReason` is gone (the two dialects report finishing
differently and only `Truncated` was ever read).

Tests (red → green): `internal/llmclient/responses_test.go` — request shape
(instructions/input/flat tools/max_output_tokens/store:false/options
passthrough incl. `reasoning`), reserved-option refusal, function-call round
trip asserting the reasoning + function_call items are echoed byte-identical,
truncation, non-truncation `incomplete` reasons, DeepSeek-shaped response,
multi-part text; `openai_test.go` gained item⇄message conversion, output-item
construction and a "cannot represent a reasoning item" refusal; `factory` tests
cover all four api_types. `agent/loop_test.go` keeps every behavioural test on
the new interface (the mock now emits realistic message/function_call items)
plus `TestHistoryEchoesOutputItemsThenToolOutputs`. Translator/aligner/server
fakes emit items too, so the echo path is exercised end to end.

Green: `go build ./... && go vet ./... && go test ./...`,
`go test -tags integration ./...`, `go vet -tags e2e ./internal/e2e/`.

**Real e2e run (one run, `deepseek-v4-flash` over `POST
https://api.deepseek.com/responses`, options `{"reasoning":{"effort":"low"}}`,
+ `qwen-mt-flash`): all five subtests PASS on the first attempt, zero WARN and
zero ERROR lines in the whole run** — no truncation, no nudges, no tool errors.
529s wall, 335,743 tokens (271,671 prompt / 64,072 completion / 221,696 cached,
summed per turn as of B-40): translate ch.1–3 294s (44k/57k/66k), populate
ch.1–2 51s, refactor ch.1 50s, hybrid ch.1 130s (199 chunks, 99 glossary refs).

New bugs: **B-45** (the endpoints page's Test button now answers "unsupported
api_type" for the `qwen-mt` row — it used to ping it as a chat completion by
accident; route it to the Qwen-MT client) and **B-46** (the aligner hard-codes
`max_output_tokens` 4096/256 instead of taking the endpoint's — pre-existing,
found while migrating its callers). Neither is fixed.

## 2026-08-18 — A/B over the Responses API (10 chapters, `scratchpad/ab/out5`)

First A/B where **both** variants go through the new Responses client, both with
`options {"reasoning":{"effort":"low"}}` (§3.12), run concurrently, one book
and glossary each, 10 chapters sequential per book. Zero failures, zero WARN
and zero ERROR lines in the whole run — no truncation, no nudges, no tool
errors on either provider.

| variant | provider | tokens | wall | glossary entries |
|---|---|---|---|---|
| `luna_low` | OpenAI `gpt-5.6-luna`, `/v1/responses` | 291,763 | 317s (~32s/ch) | 46 |
| `flash_low_responses` | DeepSeek `deepseek-v4-flash`, `/responses` | 434,884 | 809s (~81s/ch) | 38 |

Luna is ~2.5× faster and ~33 % cheaper in tokens here. Token totals are the
B-40 per-turn sums, so they are NOT comparable with the pre-B-40 figures in the
earlier A/B entries. **Quality is not judged in this entry** — the outputs are
left in `out5/{luna_low,flash_low_responses}/{001..010}.txt` + `glossary.txt`
for the user to judge.

The one thing worth flagging: **B-38 / B-41 tag residue is still there** —
`luna_low` ch.3 and ch.6 and `flash_low_responses` ch.4 carry raw `<G10:0>` /
`</G15:0>` / `</G19:3>` markup in the published text. Unrelated to §3.12
(same failure as the 2026-08-17 and 2026-08-18 runs); it belongs to the
glossary-hygiene workstream in `translator/tools.go`.

Luna now works with tools at a real reasoning effort: the chat-completions
restriction recorded on 2026-08-18 ("tools only at `reasoning_effort: none`,
400 otherwise") is a chat-completions restriction, not a model one. Over
`/responses` Luna ran all 10 chapters at `effort: low` without a single error.

## 2026-08-18 — Responses API shipped; A/B round 3 (all over Responses)

§3.12 shipped by agent (stateless Responses client for OpenAI+DeepSeek,
item-based agent history, `openai-chat` explicit compat; e2e green live).
Live endpoint rows updated to `{"reasoning":{"effort":"low"}}`. A/B round 3,
blind Sonnet judges, totals /40: DeepSeek thinking-on anchor 34.3 (9/10 wins),
flash effort-low over Responses 31.3 (13.5 min/10 ch, ~20% faster than chat),
Luna effort-low 25.8 (5.3 min; garbled words, dropped line, English residue,
`Чу Фэн>` tag residue) but best glossary of the three. Decision unchanged:
flash effort-low default; thinking-on for max quality; Luna not for prose
(candidate for populate_glossary). B-41 extended with the `>`-before-close case.

## 2026-08-18 — Glossary hygiene long-run result

Agent shipped §3.11 (guards as confirmation gates, prompt rewrite, glossarylint
pkg/CLI, long-run harness) but dropped off before reporting; run1 (200 chapters
of the old book, 2 shards) had completed: level compositions 0/100ch (old 10.8),
context non-Russian 0 (old 59), duplicates 2 (old 10.6), 8 confirmations with
justifications. Numbers recorded in PLANS §3.11.

## 2026-08-18 — B-38 / B-39 / B-41 fixed (publish-time output hygiene)
`tagResidue` (unknown alias / any leftover `<` `>` after removing well-formed
known tags) on title + text + annotation pass; `latinResidue` for Cyrillic
targets; title tags parsed to plain text; prompt rule for 修炼. Tests red → green;
full suite green. Ready for a fresh A/B (Luna's `Чу Фэн>` and `<G6:p1]` cases
would now bounce back to the model instead of being published).

## 2026-08-18 — fcia A/B (家族修仙：我以子嗣登仙, 20 ch, flash-low vs luna-low over Responses) — checkpoint

Fixture `testdata/e2e/fcia` (20 CN shuhaige 341836 + 20 human RU ifreedom);
`E2E_FIXTURE` selects fixtures. Run: luna_low 910k tokens / 14.7 min,
flash_low 1.31M / 34 min, 0 tag residue (B-38/41 fix live). Judging 17/20
in: flash_low ≈ 32/40 (majority of wins), luna_low ≈ 28.5/40; Luna SUMMARISED
ch.16/17 (28% of expected length) → B-47 (length-plausibility gate) logged,
not fixed. Glossary judge: luna (99 entries) ranked above flash (108) — luna
cleaner (kinship-title noise in flash) but has a name collision 陈景亢/陈景安.
Bundles/verdicts in scratchpad `ab/judge4`; remaining judges: ch.7, 14, 18, 20.
Nothing committed/deployed since the Responses build.

## 2026-08-18 — fcia A/B final (20/20 judged)
flash effort-low 31.7/40 (acc 7.9, flu 7.7, names 7.6, struct 8.6), 13 wins,
1.31M tokens / 34 min; Luna effort-low 29.1/40 (7.3/7.8/7.1/7.1), 7 wins,
910k / 15 min, summarised ch.16–17 (B-47). Glossary: Luna ranked above flash
(kinship-title noise in flash; name collision 陈景亢/陈景安 in Luna).
Recommendation unchanged: DeepSeek flash effort-low default.

## 2026-08-18 — Direction: summaries must be impossible (B-47), tag bug status

User: a summary should not even be possible; the system prompt must say so.
Audit: `AgentTranslatorPrompt` only says «полный перевод главы» / «не объединяй
абзацы» — no explicit anti-summary rule (the refactor prompt has «не удаляй и
не сокращай», the translator prompt does not). B-47 plan rewritten: prompt
rule first (explicit "перевод — не пересказ, каждое предложение", expected
volume 2.5–3.5×), then the length gate as safety net. Not implemented yet.
Tag residue (B-38/B-41) IS fixed and was live in the fcia run: 0 residue in
40 chapters. Nothing else changed.

## 2026-08-18 — B-45 + B-46 fixed (endpoint Test button for Qwen-MT, aligner limits)

B-45: `EndpointHandler.Test` (`server/endpoints.go`) now branches on
`api_type == "qwen-mt"` into a new `testQwenMT` that pings the row with
`llmclient.NewQwenMT` and a one-word `你好` zh→ru translation using the
endpoint's `max_output_tokens`; every other api_type keeps the `FromEndpoint`
+ `Complete` ping, so an unknown api_type still renders as a failed test
instead of a 500. New `server/endpoints_test.go`: `TestEndpointTestQwenMT`
(httptest MT server — asserts `/chat/completions`, `translation_options` and
`max_tokens` = the endpoint's 512; red before the fix with "unsupported
api_type") and `TestEndpointTestUnknownAPIType`.

B-46: the aligner no longer hard-codes 4096/256. `AlignRequest` gained
`MaxOutputTokens`, `CheckCut` gained a `maxOutputTokens` argument; both refuse
(`≤ 0` → "max_output_tokens is required (set it on the endpoint)") with no
default, and a `Response.Truncated` answer is an error naming the limit
("hit max_output_tokens (N) — raise the endpoint's max_output_tokens").
Callers pass the endpoint row's value: `server/import_site.go`
`alignSiteChapters` (rendered to the user as "Alignment failed: …") and
`jobs/import_chapter.go` `checkChapterCut`, where the existing wrapper turns it
into `domain.TransientError` — verified by test. Tests: six in
`internal/aligner/aligner_test.go` (required / passed-through / truncated for
both `Align` and `CheckCut`), `server.TestSiteImportAlignUsesEndpointMaxOutputTokens`
+ `TestSiteImportAlignReportsTruncatedAnswer`,
`jobs.TestImportChapterCutCheckUsesEndpointMaxOutputTokens` +
`TestImportChapterCutCheckTruncatedIsTransient`; the caller fakes now carry a
real `MaxOutputTokens` on their endpoint rows.

`go build ./...`, `go vet ./...`, `go test -count=1 ./...` and
`go test -tags integration ./internal/server/... ./internal/jobs/...
./internal/aligner/...` all green (those three packages have no DB-backed
integration tests, so the tagged run is the same set). Nothing committed,
nothing deployed.

## 2026-08-18 — B-47 fixed: paragraph-coverage check (length gate rejected mid-flight)

Shipped in the order the user asked for — prompt first, safety net second.

(a) Prompt. New shared `noSummarySection` in `translator/prompts.go`, spliced
through `{{NO_SUMMARY}}` into `AgentTranslatorPrompt` and `RefactorPrompt`:
«Перевод — НЕ пересказ (нарушение = брак)», «переводи КАЖДОЕ предложение и
КАЖДЫЙ абзац оригинала», «НИКОГДА не сокращай, не резюмируй и не «сжимай»
текст», «Ориентир объёма: … в 2.5–3.5 раза длиннее оригинала по числу
символов». `GlossaryPrepPrompt` (hybrid) deliberately does NOT get it: there the
agent only prepares the glossary, Qwen-MT writes the prose. The
`publish_chapter` tool description now states the text must be the COMPLETE
translation of the whole chapter, never a summary or abridgement.

(b) Direction change during implementation. A length-plausibility gate
(`runes(text) < K × cjkChars(original)`, K=1.5 for zh/ja) was written and
working, then rejected by the user: a raw length proxy invites the model to
satisfy the number by padding, and it says nothing about WHAT was skipped. It
was reworked, not layered over, into a **paragraph-coverage** check whose error
is evidence the model can act on.

`publishChapter` now runs `coverageShortfall` last (after tag/chunk/latin
checks): `countParagraphs(original)` vs `countParagraphs(chunks.PlainText(cs,
nil))` — non-empty lines, since fetchers join paragraphs with `\n\n`
(`internal/fetcher/*.go`) and the chapter title lives in its own column, so
there is no title line to strip. Below `minParagraphCoverage` = **0.7** →
model-facing `"error: the original has N paragraphs, you published M — this
looks like a summary, not a translation. Translate EVERY paragraph of the
original 1:1 (do not merge or skip paragraphs), then call publish_chapter
again"`. A **secondary** line (never the primary signal) fires when the text is
below `minRunesPerCJKChar` — **zh 1.0, ja 1.0, ko 0.6** — which catches the
"right number of paragraphs, each a stub" shape. Nil Go error, so the agent
loop feeds it straight back to the model; no new retry machinery (verified in
`agent/loop.go`: a non-terminal tool result becomes a `FunctionOutputItem` and
the loop continues, MaxTurns 100).

Numbers and rationale. Coverage 0.7: our prompt makes 1:1 paragraphs the
contract, and the human mga fixture (a 1:1 translator) runs 0.98–1.11, so 0.7
leaves room for a few merged dialogue lines. Caveat recorded in PLANS: the fcia
human RU translator merges heavily (0.33–0.69 paragraphs vs the CN source) — a
book translated in THAT style would trip the check, so revisit 0.7 after the
next A/B. Length floor: human fixtures run 3.67–4.24 (fcia) and 4.25–4.77 (mga)
Russian runes per Han char, so 1.0 is ~a quarter of the honest figure and only a
gross under-translation reaches it; ko has no fixture — hangul is syllabic (a
Han char ≈ 2–3 syllables), so its honest ratio is ~a third of Chinese and the
floor is set proportionally at 0.6. A source language with no CJK characters has
no meaningful ratio: the floor is explicitly NOT APPLICABLE (debug log) while
the language-neutral coverage check still applies — non-applicability, not a
fallback. Both numbers logged at Info on every publish
(`publish_chapter coverage check`: original/published paragraphs, source CJK
chars, published runes, runes-per-CJK-char).

Wiring: the ORIGINAL text of the SAME chapter + its source language reach the
executor through the new `ToolExecutor.SetSourceChapter`, called in
`chapterJob.newExecutor` — the single place every chapter-scoped job builds an
executor, so no mode can be wired without it. If it was never called,
`publish_chapter` returns a **Go** error (job fails loudly) instead of skipping
the check. No previous translation is read anywhere by this change.

Tests (all red before, green after): `TestPrompts_ForbidSummaries`,
`TestPublishChapter_RejectsSummary` (fcia ch.16 shape: 84 original paragraphs,
23 published), `_AcceptsFullCoverage`, `_AcceptsSomewhatShorterWithFullCoverage`
(complete but tighter prose must publish), `_LengthFloorCatchesStubParagraphs`
(zh + ko), `_NonCJKSource_FloorOffCoverageOn`, `_GateAppliesToRefactorMode`,
`_RequiresSourceChapter`. One existing test
(`TestTranslateChapter_UsesOriginalSourceLang`) published the 1-rune text "y"
against a 4-Han-char original and now legitimately trips the floor — its
scripted publish text was made plausible. `go build`, `go vet`, `go test ./...`
green; `go test -tags integration ./internal/translator/... ./internal/jobs/...`
green (neither package has integration-tagged tests — they just build); e2e NOT
run (costs money). New follow-up: PLANS §3.13 segmented publishing (planned) —
summarisation is a long-output problem, so publish per original slice with
per-segment coverage. Nothing committed or deployed.

## 2026-08-18 — B-47 direction change + §3.14 planned (post-translation quality check)

User challenged the length gate ("would force the translator to make up shit
to pass") — the raw ratio gate was reworked into the paragraph-coverage check
(shipped, see previous entry). User then asked for a post-translation quality
check "like the import cut check, with a retranslate button", reusing the job
DAG chaining. §3.14 written: `check_quality` job chained `.After()` every
translate/refactor/import chapter job (off the critical path), flags persisted
in `translated_chapters.quality_flags` **JSONB** (user: jsonb, not text[]),
vocabulary `unfinished` (CheckCut ending compare) / `summarised` (shared
coverage code, to be extracted into `internal/quality`) / `cut` (import),
pills + filter + "Check quality" / "Retranslate flagged" buttons. B-45/B-46
fixed by a second agent (see their entry). Full unit suite green on the
combined tree; nothing committed yet.

## 2026-08-18 — §3.14 shipped: post-translation quality check as a chained job

Implemented §3.14 end to end (tests first everywhere; the "As built" paragraph
in PLANS §3.14 has the full deviation list and test names).

Shape: `translated_chapters.quality_flags JSONB` + `quality_checked_at`
(migration `00002_quality_flags.sql`, gin/jsonb_path_ops index), a
`domain.QualityFlag{Flag,Detail}` vocabulary of exactly three names
(`unfinished` / `summarised` / `cut`), and a new `check_quality` job chained
`.After()` every job that publishes a chapter — translate, refactor and site
import. The next chapter's translate keeps depending only on the previous
translate, so the checks never sit on the critical path; `populate_glossary`
gets no check because it does not rewrite the translation. `check_quality` is
NOT a chapter-scoped job type, so a running check never blocks a re-translate
(regression test added; that part was already correct).

The B-47 publish-gate code moved into `internal/quality`
(`Coverage(sourceLang, original, translated) → (Report, shortfall)`), which the
publish gate and the job now share — one implementation, so the two layers
cannot disagree. Every existing translator test passed unchanged.

Reset semantics: a new successful publish clears the verdict inside
`TranslatedChapterRepo.Upsert`'s `ON CONFLICT DO UPDATE` — the one place every
publishing path goes through. `SetQualityFlags` replaces the array wholesale
and always stamps `quality_checked_at`, so "checked and clean" (empty array +
timestamp) is distinguishable from "never checked" (empty array + NULL).

Two judgement calls worth recording. (1) A re-check preserves an existing `cut`
flag: it is evidence about the SOURCE fetch that this job cannot re-derive,
while everything the run measures is replaced. (2) The manual "Check quality"
batch skips ordinals with an active chapter-scoped job — it has no DAG deps, but
judging a chapter that is being rewritten right now would record a verdict about
the old text.

Found and fixed on the way: **B-48** — ticking both "Check for truncated text"
and "Import cut chapters anyway" made every cut chapter fail permanently, so the
chapters the user explicitly asked for were never imported and there was no row
to flag. `checkChapterCut` now returns the verdict instead of the error; the
handler refuses only when `ImportCut` is false, and the preview's verdict
travels with the payload (hidden `cut` inputs) to land as a `cut` flag on the
imported row.

UI: a pill per flag in `partials/chapter_item.html` (evidence in `title`), a
server-side "flagged only" filter on both the partial and the full chapter list,
`sse:quality.checked` in the chapter list's `hx-trigger`, **Check Quality** and
**Retranslate Flagged (n)** buttons in `.detail-actions`, and an informational
banner in the reader.

`go build ./...`, `go vet ./...` (also with `-tags integration` and `-tags e2e`),
`go test -count=1 ./...` and `go test -tags integration -count=1 ./...` all
green. e2e NOT run (costs money). Nothing committed, nothing deployed.

## 2026-08-18 — §3.14 exercised for real (e2e + DAG integration test)

User (rightly): "exercise it before shipping". Added `quality_check` e2e
subtests running the real `check_quality` handler on the e2e Postgres against
DeepSeek flash: clean agent chapter → no flags; full human translation → no
flags; truncated human translation → `unfinished` (real CheckCut) +
`summarised`; paragraph-sampled text with ending kept → `summarised` only.
Full `TestRealDataEndToEnd` PASS in 541 s (translate ch.1–3 285 s, populate 61 s,
refactor 28 s, hybrid 152 s, quality 12 s). Translate batch builder extracted
to `server.TranslateBatch` (same code path as the handler) and its DAG shape
asserted against a real queue in
`TestTranslateBatchRunsQualityChecksOffTheCriticalPath` (integration; verified
red when the check is chained onto the critical path). CLAUDE.md e2e budget
line updated (+4 check_quality calls). Committed after this entry; the deployed
binary already contains §3.14 (deployed before this run — noted as the wrong
order, corrected by the run).

## 2026-08-18 — §3.14 exercised for real: e2e quality checks + live DAG shape

The post-translation quality check had shipped on unit+integration tests only.
Ran it against real LLM behaviour and a real queue.

**e2e (`go test -tags e2e ./internal/e2e -v -timeout 90m -run TestRealDataEndToEnd`,
agent endpoint = the live `deepseek-beta` row, `deepseek-v4-flash`, reasoning
effort low, 32768 max output; MT = `qwen-mt-flash`; fixture mga).** Whole suite
PASS in 541 s: translate ch.1–3 (285 s), glossary, import+populate (61 s),
refactor (28 s), hybrid (152 s), and the new `quality_check` subtest (12 s).
Token usage 287 496 total (prompt 232 025, completion 55 471, cached 202 752) —
the four `check_quality` calls are not in that table because the job writes no
`translation_logs` row; each took 2–5 s wall clock.

Four cases, all as designed:
- the agent's OWN ch.2, straight out of `translate_chapter` → **clean**
  (75/75 paragraphs, 4.47 runes per CJK char, `quality_checked_at` stamped).
  No false positive — that was the outcome that mattered most.
- the complete HUMAN RU ch.1 → **clean** (80/79 paragraphs, 4.77). Note the
  fcia human translator merges paragraphs (0.33–0.69 coverage per B-47), so
  that fixture is the one that could still trip `summarised`; the subtest names
  it explicitly if it ever does, instead of the threshold being tuned around.
- the human ch.2 truncated to its first 31 of 78 paragraphs → **unfinished +
  summarised**. `aligner.CheckCut` on the real endpoint did not just say "cut",
  it said which scene is missing («оригинал продолжается сценой с Су Жоу и
  правилами испытания, а перевод заканчивается на ощущениях Чу Фэна»).
- one paragraph in four of ch.3 with the real ending kept → **summarised
  only**. CheckCut correctly refused to call it cut, which is the evidence that
  the two flags are independent signals and not one signal counted twice.

**DAG shape, live (no LLM).** The translate batch builder was extracted from
`bookStartTranslation` into the exported `server.TranslateBatch` (the handler
calls it, so the test cannot drift from what ships) and driven through the real
`JobService.EnqueueBatch` + `JobRepo.Claim/Complete/promoteDependents` against a
throwaway Postgres in `server_test.TestTranslateBatchRunsQualityChecksOffTheCriticalPath`
(`-tags integration`). What the queue actually does: at the start only translate
ch.1 is claimable; completing it makes check ch.1 AND translate ch.2 claimable
simultaneously; translate ch.2 can complete while check ch.1 is still running,
which releases translate ch.3; all three translates finish with checks still in
flight; `ActiveOrdinalsForBook` reports no held ordinals, so a running check
never blocks a re-translate. Confirmed red first by chaining translate N+1
behind check N — the test then fails with "translate ch.2 is blocked, want
pending".

No bugs found, nothing to add to the bug list. `go test -count=1 ./...`,
`go test -tags integration -count=1 ./...` and `go vet` (plain, `-tags
integration`, `-tags e2e`) all green. e2e budget in CLAUDE.md updated (+4
`check_quality` calls). Nothing committed, nothing deployed.

## 2026-08-18 — Publish-level transactions analysed; §3.15 planned, §3.13 constrained

User asked for publish-wise (not DB-wise) transactions so partial output never
touches the real chapter and a new run never starts from a half-populated
glossary. Finding: the chapter is already all-or-nothing (in-memory result, one
Upsert); the glossary is not (immediate writes). Decided: §3.13 segments stay
in memory (no staging table — resume-mid-chapter rejected); new §3.15 glossary
drafts (`draft_job_id`) promoted in the chapter's Upsert transaction, deleted
on failure, conflict rule = keep committed row + remap chunk refs. Trade-off
(retries re-propose, ~10–20% tokens) accepted. Not started; do §3.15 before
§3.13.

## 2026-08-18 — A/B champion baseline produced (418124f, fcia 1–10)

The champion/challenger discipline now has a durable home and a first baseline.
Infrastructure: `backend/ab_runs/` (added to `.gitignore`), the judging protocol
persisted verbatim at `docs/ab/PROMPT.md`, the procedure at `docs/ab/RUNBOOK.md`,
and a keyless runner `backend/scripts/ab_run.sh <out_dir> <n_chapters> [fixture]`
that pulls base_url/key/model/max_output_tokens/api_type from the live DB row
`deepseek-beta` at run time, redacts `sk-…` from the log and runs the backend of
the tree it lives in (so a challenger is started from the challenger worktree's
own copy).

Baseline run: commit `418124f`, executed from a pinned worktree so a concurrently
edited main checkout could not contaminate it. `E2E_FIXTURE=fcia`, chapters 1–10,
single variant `flash_low` = `{"reasoning":{"effort":"low"}}` on
deepseek-v4-flash (api_type `deepseek` → Responses API, max_output_tokens 32768).
Output: `backend/ab_runs/champion_418124f_fcia10/` — `flash_low/001..010.txt`,
`flash_low/glossary.txt`, `summary.json`, `run.log`.

Stats: 10/10 chapters published, 0 failures, 983 s wall (16.4 min), 598 479
tokens, 122 tool calls, 67 glossary entries at the end. Per-chapter cost climbs
from 30k (ch.1, empty glossary) to 60–90k (ch.8–10) as the glossary grows;
ch.8 was the outlier at 165 s / 90k / 18 tool calls. Sanity: non-empty line
counts match the CN source exactly on 7 of 10 chapters and within ±4 on the
other three (2, 6, 7) — no summarising; zero CJK residue; no markup or meta
leakage; no empty or identity glossary entries; categories split
21 character / 14 item / 13 organization / 10 place / 4 rank / 3 creature /
2 technique. Not judged — judging is pairwise against a challenger.

Noise caveat recorded in the runbook: both sides run the same model at the same
config, so over 10 chapters a gap under ~1 point per 40 (≈10 points on the /400
total), or a 6–4 ranking split, is run-to-run variance rather than a result.

Incidental finding: `backend/internal/quality/coverage.go` is untracked because
the root `.gitignore` rule `coverage.*` (meant for coverage profiles) matches
it. A fresh worktree of HEAD therefore does not build
(`internal/quality: no non-test Go files`); the file had to be copied in from
the main checkout before the run. The ignore rule needs narrowing
(`coverage.out`/`coverage.html`) and the file committing. Nothing committed,
nothing deployed.

## 2026-08-18 — B-49: internal/quality/coverage.go was never committed (.gitignore `coverage.*`)

Found by the champion-baseline agent from a fresh worktree: HEAD did not build
(`internal/quality: no non-test Go files`) because the root .gitignore rule
`coverage.*` (meant for coverage profiles) swallowed `coverage.go`. Rule
narrowed to `coverage.out|html|txt`, file committed. Prod was unaffected (built
from the working tree). Lesson: build from a clean worktree before calling a
commit shippable — the runbook baseline step now does exactly that.

## 2026-08-18 — §3.15 shipped: glossary writes of a run are drafts, committed with the chapter

Implemented "publish as a unit". Entries created during a job carry
`glossary_entries.draft_job_id` (migration `00003_glossary_drafts.sql`, which
also splits `UNIQUE(glossary_id, term_original)` into two partial uniques so a
draft never blocks another job from committing that term) and updates to
already-committed entries are staged in `glossary_entry_updates_pending`
(job_id, entry_id, patch jsonb). Chose the pending-diff table over
copy-on-write drafts: it keeps the §3.11 guard literal — the patch stores the
`updated_at` the run read and the commit re-runs the guarded UPDATE, so an
entry a user claimed meanwhile keeps the user's value (patch dropped with a
warning, the chapter still publishes).

Reads are scoped through `domain.GlossaryScope{DraftJobID}`: the repo gained
`…InScope` methods and the old names are committed-only wrappers, so reader,
annotation of other jobs, glossary pages, exports and `GetEntriesByIDs` stayed
committed-only by construction. The job id reaches the executor explicitly
(`newExecutor(…, job.ID)`); no job id or no `Deps.Tx` is a PermanentError.
`Deps.Tx` (over `storage.Tx`) wraps promote + chapter upsert in one
transaction for translate (agent and hybrid) and refactor; `populate_glossary`
commits at its terminal `done` tool. Every non-publishing exit discards the
job's staging area on a detached context (`context.WithoutCancel`, counts
logged), and the same discard runs at the START of each handler so leftovers of
a killed attempt of the same job id cannot ride along on the retry's commit.
Promote-time term collisions keep the committed row, delete the draft and remap
`glossary_entry_id` in the chunks being written — the snapshot text is never
touched, so no chunk is dropped and the published wording is unchanged.

Deviation from the brief: hybrid commits with the chapter upsert, not at
`finalize`, so the MT call and the annotation pass stay inside the unit.
Behavioural change worth watching: a populate pass that never calls `done`, and
a refactor that republished the chapter unchanged, now write nothing instead of
leaving a partial glossary; and a failed run's terms have to be re-proposed on
retry (the trade-off §3.15 accepted).

Tests: 14 unit (`internal/translator/drafts_test.go`), 11 storage integration
(`internal/storage/glossary_drafts_integration_test.go`), 4 handler-level
integration against a real database
(`internal/translator/publish_integration_test.go`). Red was verified by
mutating the implementation (no promote → 4 failures, no failure cleanup → 3,
no start-of-job cleanup → 1, entries created committed → 6, promote in a
separate transaction → the atomicity test, no remap → the conflict test).
`go test ./...`, `go test -tags integration ./...`, `go vet` (plain,
`-tags integration`, `-tags e2e`) all green; migration up/down/up verified on
pg18. e2e not run (costs money) — the A/B challenger run is next. Not
committed, not deployed.

## 2026-08-18 — Champion/challenger A/B #1: 418124f (champion) vs 4ba9e65 (§3.15 glossary drafts)

Both runs: fcia ch.1–10, DeepSeek flash effort-low over Responses, from
`backend/scripts/ab_run.sh`; champion 983 s / 598k tokens, challenger 974 s,
10/10 chapters each, no summarising (coverage 78–92 paragraphs ≈ originals),
§3.15 live evidence: every chapter `promoted=N remapped=0 updates_dropped=0`.
Blind Sonnet judges (docs/ab/PROMPT.md, labels randomised per chapter, key
hidden), full table in `backend/ab_runs/judge_418124f_vs_4ba9e65/RESULT.md`:
prose **32.6 vs 32.6 /40, 5–5 wins, 0 compression** (accuracy 8.1/8.2,
fluency 7.9/8.1, names 7.7/7.5, structure 8.9/8.8) — exact parity, as expected:
§3.15 does not change what a successful sequential run sees. Glossary judge:
champion 9/7/9 vs challenger 6/9/6 (clean/coverage/consistency), champion
ranked first — challenger has bare kinship entries (二伯, 六叔) and a botanical
slip, champion misses exam ranks / a nickname character. Neither code version
has a bare-kinship gate (grep glossarylint/prompts: none), and the earlier fcia
A/B already recorded "kinship-title noise in flash" for champion-era code, so
the glossary delta is model-proposal variance under identical gates, not a
§3.15 effect. Ops lessons: a subagent busy-looped while waiting (killed; its
child e2e run died with it — rerun detached); my own `pgrep -f` wait matched
itself. Both recorded in docs/agents/loop.md. NOT deployed — user's rule
("beat the champion") is met on prose (tie) and not on the glossary
hygiene axis; decision left to the user.

## 2026-08-18 — A/B #1 tokens (user: "you didn't count tokens difference")
Challenger 660,777 vs champion 598,479 total (+10.4%): cached input +13.5%,
uncached input −11%, completion +8.6%, tool calls 135 vs 122, entries 72 vs 67,
wall −1%. Per-chapter deltas swing ±40k both ways, so with n=1 the +10% is
inside the noise; mechanically §3.15 adds nothing on a successful run. Money
delta ≈ +$0.01/10 chapters at off-peak flash prices (growth is cache-hit
input). Strict reading: challenger loses on tokens and glossary hygiene, ties
on prose. Still not deployed; a second challenger run would be needed to
separate variance from effect.

## 2026-08-18 — §3.15 shipped; migrations folded to 00001; live DB reset

User: ship §3.15 and deploy; and fold migrations into one since the DB holds
nothing yet. 00002 (quality flags) and 00003 (glossary drafts) folded into
`00001_schema.sql` (files removed; integration suite green on the folded
schema). Live DB: `DROP SCHEMA public CASCADE`, `migrator up` (v1),
`migrator fixtures` (endpoint rows, admin grant for known emails on next login).
Prod rebuilt and `llm-translator-v2` restarted. Note flagged to the user:
`backend/fixtures.sql` is tracked in git with real-looking API keys (since
679240e, on origin/rewrite) — rotate + untrack recommended, not done.

## 2026-08-18 — Hybrid flow A/B (agent glossary prep + Qwen-MT + annotation) vs agent flow

User: "why did you not mention hybrid — run the comparison". Harness got a
`flow:"hybrid"` variant + `ab_run.sh` exports `E2E_MT_*` from the qwen-mt-flash
row. Run `backend/ab_runs/hybrid_ddb2504_fcia10` (fcia ch.1–10, flash
effort-low agent, Qwen-MT flash): **4/10 chapters succeeded** in 40 min —
ch.9/10 refused by Qwen moderation (`data_inspection_failed`, B-52), ch.4
failed on a malformed annotation tag with no retry (B-51), ch.7/8 600 s
timeouts on single DeepSeek calls, ch.3 DNS failure to the Alibaba host.
Blind judges on the 4 good chapters vs the agent run of the same code
(`challenger_4ba9e65`): **agent 33.0 vs hybrid 26.8 /40, agent 4–0**
(hybrid: wrong clan name «клана Юэ», midwife's 她老婆子 → «её супруге»,
五灵根 → «пятый корень», dropped author notes, garbled herb name, invented
text in ch.5). Cost on those chapters: hybrid 22–50k tokens vs agent 38–83k
(≈45% fewer tokens) but 1.3–2× slower wall time. Conclusion: hybrid is not
viable for this genre as-is — worse quality by 6 points and unusable on 2/10
chapters because of provider moderation. Recorded as §3.16 decision input.

## 2026-08-18 — ifreedom import failure triaged; B-53 (50-cap) and B-54 (page cache) planned

User could not import ifreedom klan-kultivatorov (211 ch). Probe with the
real fetcher: meta, list and chapters 1/61/211 load anonymously. The app
refuses earlier: (1) no saved cookies for ifreedom — the DB reset today wiped
`site_credentials`, user must paste the cookie again; (2) the 50-chapter
preview cap. Decisions: cap removed by moving per-chapter fetch/align/cut into
the import_chapter jobs (B-53); Postgres-backed page cache shared by fetcher +
transfetcher instead of Redis (B-54, no new infra). Hybrid flow stays (user).

## 2026-08-18 — B-53 (50-cap gone), B-54 (Postgres page cache), B-55 (ifreedom captcha stub) shipped to the branch

B-53: the site-import preview no longer fetches anything per chapter. It reads
the book page and the chapter list once and maps every chapter by number +
offset, so a 211-chapter book previews in one request (`maxSitePreviewRange`
and every "import in slices" text removed). Everything per chapter moved into
`import_chapter`: the page fetch, the ±3 alignment (`aligner.Align`, new
payload fields `align`/`site_number`, candidates read via
`GetByOrdinal` around the expected ordinal) and the cut check. Verdicts became
job outcomes — unplaceable → PermanentError, cut without `import_cut` →
PermanentError, cut with it → stored + `cut` quality flag (§3.14, the
`cut_note` payload field is gone with the preview verdict). Batch shape is
unchanged (imports chained, `check_quality` sibling per import); the job
timeout went 120 s → 300 s because it now makes the LLM calls. Cost note: the
aligner used to batch ~25 chapters per call, now it is one small call per
chapter. Dead code removed with it: `alignSiteChapters`,
`parseSiteCutVerdicts`, `SiteImportDeps.NewLLM`, the aligner columns of
`ImportRow`/`ImportPlan`, the `cut`/`unaligned` preview statuses.

B-54: `internal/pagecache` + `storage.PageCacheRepo` + `page_cache` folded into
`00001_schema.sql` (live DB untouched — it will be reset by the orchestrator).
TTL per page kind (chapter 24 h, meta/list 10 min, named constants — there is
no config struct for such knobs, `cfg` is deployment infra). The key is
(site, kind, url, cred_fingerprint); the fingerprint is a sha256/16-hex of the
cookie (`anon` when there is none), never the cookie. Deviation from the B-54
sketch: a `kind` column in the PK, because a book page serves both the meta and
the chapter list under the same URL. Both `fetcher.WithCache` (the in-memory
5-minute cache is gone) and the new `transfetcher.WithCache` read through it;
what is stored is the parsed page as JSON, status always 200 — only successful
fetches are cached, so a challenge/captcha/HTTP error caches nothing. The form
has a "Refresh (ignore the cached pages)" box (`Credentials.Refresh`).
Verified against the live site: `TestIfreedomLivePageCache` (opt-in
`IFREEDOM_LIVE=1`, skips under `-short`) fetched the real klan-kultivatorov
chapter list + chapter 1 once and served both from Postgres afterwards with
zero further HTTP requests — PASS in 9.9 s.

B-55: `parseIfreedomChapter` refuses the «Вы слишком быстро читаете» stub with
the new `ErrRateLimited` before parsing, `import_chapter` maps it to a
TransientError ("will retry with a longer pause"), nothing is stored and
nothing is cached; `ifreedomInterval` 1 s → 3 s. Fixture
`testdata/ifreedom_ratelimit_stub.html` was built from the marker, not from an
account page.

New bug found and logged, not fixed: **B-56** — after an alignment shift in the
job, the `check_quality` sibling still points at the pre-alignment ordinal and
fails permanently, so the shifted chapter goes unchecked.

Verify: `go build ./...`, `go vet ./...` (+ `-tags integration`, `-tags e2e`),
`go test -count=1 ./...` and `go test -tags integration -count=1 ./...` all
green. Not committed, not deployed; no e2e run, no migrator against the live DB.

## 2026-08-18 — B-56 fixed: the import re-points its own quality-check sibling

Follow-up to 0b49993. The `check_quality` sibling is built at enqueue time with
the ordinal the preview guessed, so an in-job alignment shift left it checking
an ordinal nobody imported (permanent failure) while the stored chapter went
unchecked. Fix: the import job, right after storing, calls the new
`JobRepo.RetargetChapterDependents(job.ID, "check_quality", chapter_id,
ordinal)` — one UPDATE merging the stored `chapter_id`/`ordinal` into the
payload of the jobs that depend on it (`job_dependencies`), i.e. a DAG parent
handing its result to its dependents. Chosen over "let the import enqueue its
own check" (changes the batch shape the user sees) and over recording a result
the child then interprets (two sources of truth, a fallback branch). It runs on
every import, shift or not, so nothing has to guess; translate/refactor batches
and the `check_quality` handler are unchanged; a job with no dependents is a
0-row no-op; a failed re-point is a TransientError because the chapter is
already stored. `ImportChapterDeps.Dependents` is required (nil → PermanentError).

Proof: `TestImportChapterRetargetsQualityCheckOverRealBatch` enqueues a real
batch (import + sibling), runs the import with an aligner shift 7 → 8, reloads
the sibling from Postgres (payload now chapter_id/ordinal of 8) and runs it —
the quality check publishes ordinal 8. With the retarget call stubbed out the
same test reports «check_quality ordinal = 7, want the ordinal the import
stored (8)», which is exactly the B-56 symptom. `go build ./...`,
`go vet ./...` (+ `-tags integration`, `-tags e2e`), `go test -count=1 ./...`
and `go test -tags integration -count=1 ./...` green. Not committed, not
deployed.

## 2026-08-18 — translation-site cookies move from the DB to `cfg.yaml`

User direction: "put it in some gitignored file so I can put new cookies in case
I relogin". This is a single-operator app — a site cookie is the operator's own
logged-in session, not a per-user secret — so the per-user store was the wrong
shape: a DB reset wiped it and re-login meant pasting into a form.

Now: `cfg.Sites.Cookies map[string]string` (`sites.cookies.<site_id>` in the
gitignored `backend/cfg/cfg.yaml`, keyed by the transfetcher site ID,
documented with a placeholder in `cfg.example.yaml`). `main.go` hands that map
to `server.SiteImportDeps.Cookies` (`server.SiteCookies`) and to
`jobs.ImportChapterDeps.Cookies` (`jobs.SiteCookies`); both resolve by
`site.ID()`. The live cookie was moved from `backend/cfg/secrets.env` into
`cfg.yaml` in place; `secrets.env` and its `.gitignore` line are deleted (no
code ever read that file — only the `IFREEDOM_LIVE` probe did, by hand).

Removed, not deprecated (no compat shim): the `site_credentials` table in
`00001_schema.sql`, `storage.SiteCredentialRepo`, `domain.SiteCredential`, the
cookie form field and the "cookies saved ✓ / Forget cookies" UI with its
`POST /books/{id}/import/site/forget` route and handler, and
`ImportChapterPayload.UserID` (it existed only to look the cookie up; the
sign-in check in `siteImportPrelude` stays). A cookie posted with the form is
ignored. Missing cookie → an error naming `sites.cookies.<site_id>` in
`cfg.yaml` (in the job: `PermanentError`), never an anonymous fetch. The
import form now reports per site only whether its key is set. B-54's
`cred_fingerprint` is untouched — it fingerprints the configured cookie.

Deviation from the brief, flagged: the brief said to remove the
"cookies saved / forget" UI outright; the form keeps a one-line per-site
"cookie configured ✓ `sites.cookies.<id>`" / "no cookie — set … in cfg.yaml"
status (no value, no button, no storage), because otherwise the dialog gives no
hint that the config key is missing until a fetch fails.

Proof: `cfg` `TestLoadSiteCookies` / `TestLoadWithoutSiteCookies` (red as a
compile error before the field existed — unavoidable for a new struct field);
server `TestSiteImportPreviewWithoutConfiguredCookie` (preview AND commit, 400
naming the key, nothing fetched), `TestSiteImportIgnoresPostedCookie`,
`TestSiteImportFormListsSites`, `TestSiteImportFormReportsMissingCookie`; jobs
`TestImportChapterWithoutConfiguredCookieIsPermanent`,
`TestImportChapterUsesTheCookieOfItsOwnSite`. Mutation-proved: with the
missing-cookie check turned into `if false` the server test fails; with the job
taking any cookie from the map instead of `d.Cookies[p.SiteID]` both job tests
fail ("credentials passed to the site: [{Cookie:session=other …}]").
`go build ./...`, `go vet ./...` (+ `-tags integration`, `-tags e2e`),
`go test -count=1 ./...` and `go test -tags integration -count=1 ./...` green
(integration re-applies `00001_schema.sql` without `site_credentials`). Not
committed, not deployed; no ifreedom fetch (the account is throttled); the
migrator was not run against the live DB.

Out of scope, for the orchestrator: `CLAUDE.md`'s "External sites" bullet still
says «Cookies live in `site_credentials` / `backend/cfg/secrets.env`» — both are
gone; it should read `sites.cookies.<site_id>` in `backend/cfg/cfg.yaml`.


## 2026-08-18 — §3.17 ifreedom batch download implemented (not committed, not deployed)

Built §3.17 end to end: `transfetcher` learned the site's «Скачать» bulk
download, a new `fetch_batch` job fills the page cache from one download, and
the site-import builder chains the existing `import_chapter` jobs behind it.
A 211-chapter import is now **3 site requests instead of 211** (each of which,
per B-55, had to be 3 s apart and could come back as the "reading too fast"
captcha stub). NO request was made to ifreedom.su: everything is httptest plus
the saved bundle `testdata/ifreedom_batch_download.html`.

Shape: `ChapterMeta.ID` (`a[data-id]`); `BatchDownloader` /
`ChapterCacheWriter` optional interfaces; `Ifreedom.BatchSize` +
`FetchChapterBatch` (captcha precheck → `ErrCaptchaRequired`, `POST
/skachat-glavy/` with `download[]`+`type=HTML`, `content-disposition` check,
B-55 marker on the bundle, `h2[id]` sections with the same normalisation as
`FetchChapter`, missing/unknown ids named); `jobs/fetch_batch.go` writes each
downloaded chapter into `page_cache` under its chapter URL and the cookie
fingerprint, so `import_chapter` reads it with zero requests and keeps
alignment/cut/quality behaviour unchanged; `server/import_site.go` groups the
importable chapters into ≤BatchSize `fetch_batch` jobs (chained), every import
`.After()`s its own group and keeps its `check_quality` sibling (B-56
retargeting untouched); UI checkbox “Batch download” (default ON) + hints, and
the preview announces "N batch download(s) of up to M chapters".

Decisions/deviations (details in PLANS §3.17 "As built"): the batch size rides
on `BookMeta.BatchSize` (parsed from `data-countdownload`) so the cached book
page serves it instead of a separate fetch; `transfetcher.WithCache` now
returns `Site` and yields a batch-aware wrapper ONLY for an inner site that has
a bulk download (otherwise a cached non-batch site would falsely advertise the
capability); `pagecache.Cache.Store` added (and `Load` writes through it);
`pkg/scraper.PostFormHeaders` added (repeated form keys + response headers).
No schema change — bulk-downloaded chapters are ordinary `page_cache` rows, so
the migrator was NOT run against the live DB. No fallbacks: a site without the
interface is imported page by page exactly as before, a site that refuses the
bulk download (no subscription / stale cookies) fails with a message naming
“batch download” and `sites.cookies.<site>`, and a listed chapter without a
`data-id` refuses the commit rather than guessing an id.

Proof: all new tests were red first (compile-level for the new API, then
behavioural). Mutation proof for the cache handoff: with `StoreChapter` writing
under `kind=meta` instead of `kind=chapter`, the integration test fails
("nothing cached for https://ifreedom.su/kniga/glava-1-x/") — restored, green.
`go build ./...`, `go vet ./...` (+ `-tags integration`, `-tags e2e`),
`go test -count=1 ./...` and `go test -tags integration -count=1 ./...` green.
Nothing committed, nothing deployed, no e2e run.

## 2026-08-18 — Deployed: B-53/54/55/56, cookies-in-config, §3.17 batch download

Committed 0b49993…6c07f7a. Live DB reset again (schema 00001 now has
page_cache, no site_credentials; users/originals rows the user had recreated
were dropped — user must log in again and re-fetch the original). fixtures
applied (3 endpoints). Prod built, llm-translator-v2 restarted. Ops notes: the
§3.17 worker got stuck twice on `pgrep -f` self-match waits (killed by the
orchestrator); worker.md now mandates foreground tests and PID/sentinel waits.

## 2026-08-18 — B-57 fixed: the import's cut check is gone, a cut verdict only flags

`import_chapter` no longer vetoes a chapter that "looks cut". Removed:
`ImportChapterPayload.CheckCut`/`.ImportCut`, `siteImportInput.CheckCut`/
`.ImportCut`, the `check_cut` / `import_cut` form checkboxes and every "import
cut anyway" text, and `checkChapterCut` with its LLM call (no compat shim — a
stale form posting the old values changes nothing). The job now refuses a page
only on hard evidence: no text, the site's login stub (`AuthWallHint` →
`PermanentError`, the one message that may still name the cookies), or, with
alignment on, no place for the chapter. The aligner's `cut`/`note` is written
as the §3.14 `cut` quality flag with its detail (Info log
`import_chapter: stored with the cut flag`) and the job returns nil. The ending
comparison now lives only in `check_quality` → `unfinished`.
`ImportOriginalChapterReader` lost `GetByID` (nothing in the import reads an
original chapter by id any more).

Consequence: a batch-mode import (§3.17) makes **zero LLM calls** unless
"align" is ticked; the `check_quality` siblings still make their own, off the
critical path. Live trigger: batch-downloaded ch.101 (a complete 7.6 KB
subscription bundle) had failed as "cut by the auth wall — refresh your
cookies".

Red→green proof: `jobs.TestImportChapterStoresCutChapterFlagged` and
`jobs.TestImportChapterCutFlagWriteFailureIsTransient` were written first and
failed against the old handler with exactly the veto error ("ch.101 came back
cut by ifreedom.su's auth wall (перевод обрывается на середине) — refresh your
cookies"); `server.TestSiteImportFormHasNoCutCheckboxes` failed against the old
template. Also new/updated: `TestImportChapterLoginStubIsPermanent`,
`TestImportChapterCleanImportWritesNoFlags`,
`TestImportChapterWithoutAlignMakesNoLLMCall`,
`server.TestSiteImportPassesChoicesToJobs`. The check_quality retarget
integration test is untouched and still green.

`go build ./...`, `go vet ./...` (+ `-tags integration`, `-tags e2e`),
`go test -count=1 ./...` and `go test -tags integration -count=1 ./...` all
green. Docs synced: B-57 row (fixed), B-31 marked superseded, §3.9 job
paragraph + `CheckCut` blurb, §3.14 flag vocabulary / deviation 3 / test list,
§3.17 batch note. Nothing committed, nothing deployed, no e2e run, live DB
untouched.

## 2026-08-18 — B-58: ordered import restored in batch mode; B-57 reverted

User: "no reason to have chapters 101–200 when 1–100 have missing chapters".
Batch mode had made imports depend only on their download group → unordered.
Now one strict chain (download → its imports one after another → next
download). B-57 (cut verdict → flag instead of failure) reverted: the cut
verdicts on ch.20/29/101 were TRUE — the site serves this server (logged in
with the user's cookie) a truncated text ending in «…», while the user's own
EPUB download from their browser is complete. Cause not yet established
(IP-bound DDoS-Guard cookies suspected); waiting for the user's EPUB or the
browser's download request as cURL to compare. I also wrongly claimed the user
said their EPUB was cut — they did not; recorded so it is not repeated.

## 2026-08-18 — §3.18 decided: enforced 2×6 glossary forms + number policy

User asked to refactor glossary forms; analysis showed sg/pl already exist as
free `TEXT[]` in И-Р-Д-В-Т-П order by prompt convention only (60/61 live
entries), nothing enforced, no way to express plural-only terms. Confirmed with
the user: 6 cases (the "7" was a miscount), enforcement everywhere, an explicit
number policy (sg / sg+pl / pl) with examples in every glossary-touching prompt
(agent, hybrid prep, populate, refactor, annotation), all modes covered, live
DB disposable (schema edited in place, DB reset at deploy). Plan in §3.18;
implementation delegated to an Opus worker; A/B before deploy.

## 2026-08-18 — §3.18 implemented: enforced 2×6 glossary forms + number policy

Glossary forms are now a DATA SHAPE, not a prompt convention. `domain`: `Case`
(6 fixed indices, `CaseNames` nom/gen/dat/acc/ins/pre, `CaseLabels` И Р Д В Т
П), `Declension` (exactly 6 non-empty, CJK-free forms, `Validate`), `Number`
(`sg` / `sg_pl` / `pl`) DERIVED from which declensions are set, and one shared
`ValidateForms` (≥1 declension, each valid, `term_translated` = nominative of
the leading number) used by the tools, the storage tests and the human form
alike. Entries/params/patches carry `Singular` / `Plural` instead of
`Forms` / `FormsPlural`; `00001_schema.sql` edited in place: `forms_sg` /
`forms_pl TEXT[]` with CHECKs (cardinality 6, no NULL/empty element, at least
one set) and a JSONB CHECK on the staged `patch`. Tools: `propose_glossary_entry`
/ `update_glossary_entry` take `number` + `singular` / `plural` OBJECTS keyed by
case (schemas generated from the domain table, `additionalProperties:false`);
every violation is an error string naming the field, nothing is dropped
(`parseForms` and the "omitting forms_plural keeps the plurals" branch are
gone — an update replaces the whole set). `validateChunks` now checks 0..5 and
the entry's NUMBER (`…is singular-only (number=sg); use <G1:N>`). Model-facing
rendering is `sg{0И:…, 1Р:…}` / `pl{p0И:…}` in search_glossary, formatEntries
and the annotation glossary. Prompts: ONE `glossaryFormsSection`
(`{{GLOSSARY_FORMS}}`) with the number policy and three worked JSON examples
(Линь Фэн sg / Огненный Лев sg_pl / Четыре великих бессмертных клана pl) spliced
into agent, hybrid-prep, populate AND refactor (which had no forms section at
all); tag lines and `AnnotationPrompt` re-written for the labelled indices. UI:
number radio + 2×6 labelled case grid, server-side `ValidateForms`, card shows
«ед.: И … · Р …». `glossarylint`: `nom_mismatch` + `character_with_plural`
replace the length histogram; TSV/CSV carry `forms_sg`/`forms_pl`. Tests
(red→green, several mutation-proved): domain `TestDeclensionValidate` /
`TestEntryNumber` / `TestEntryValidateForms`; translator
`TestProposeGlossaryEntry_AllThreeNumbers` / `_FormsViolations` /
`_NominativeMustMatchTranslation`, `TestUpdateGlossaryEntry_ReplacesBothDeclensions`
/ `_FormsViolations`, `TestPublishChapter_FormIndexAndNumberRules`,
`TestFormatEntries_LabelledForms`, `TestGlossaryToolSchemas`,
`TestPrompts_CarryGlossaryFormsContract` / `_TagRulesUseCaseLabels`; chunks
`TestHTML_PluralOnlyEntry`; glossarylint `TestLint_NomMismatch` /
`_CharacterWithPlural`; server `TestParseEntryForm_Numbers` / `_Rejects`,
`TestGlossaryEntryFormRendersValidationError`, `TestGlossaryPageAddFormHasDeclensionGrid`;
storage integration `TestGlossaryEntryFormsCheckConstraints`,
`TestPendingUpdatePatchFormsCheckConstraint`,
`TestDraftPromoteCarriesBothDeclensions`, `TestStagedUpdateCarriesDeclensions`.
`go build`, `go vet` (plain, `-tags integration`, `-tags e2e`),
`go test -count=1 ./...` and `go test -tags integration -count=1 ./...` all
green. NOT committed, NOT deployed, no e2e run, live DB untouched — the prompt
and tool-schema changes are output-affecting and need the A/B first, and the
deploy needs a DB reset (columns renamed in place).

## 2026-08-18 — §3.18 implemented + A/B: champion bdea4c7 vs challenger 1227128

Implementation landed in `1227128` (Opus worker, tests-first; unit + integration
green, verified by the orchestrator). A/B per RUNBOOK, both runs fresh the same
evening (fcia 1–10, flash_low, deepseek-v4-flash): `ab_runs/champion_bdea4c7_fcia10`
(pre-change HEAD, worktree) vs `ab_runs/challenger_1227128_forms_fcia10`; judged
blind by 10 Sonnet chapter judges + 1 glossary judge, `ab_runs/judge_bdea4c7_vs_1227128`
(RESULT.md, key.json). 10/10 chapters on both sides, no compression, no CJK, paragraph
counts exact on 10/10 (challenger) vs 8/10 (champion).

Prose: **champion 323 vs challenger 313 /400** (Δ −10 = exactly the runbook's noise
threshold), wins champion 7 / challenger 3. Per dimension (C vs X): accuracy 8.1/7.4,
fluency 8.0/7.7, names_terms 8.1/7.4, structure 8.1/8.8. The two largest challenger
losses (ch.10 −6, ch.4 −2) are the judges objecting to «Бессмертный клан Бай/Чэнь»
in the text — the challenger run registered 白氏仙族 as «Бессмертный клан Бай» where
the champion run happened to pick «Клан Бай»; with "tag every occurrence" the
epithet then follows the term. That is glossary-state divergence between two
non-deterministic runs (the runbook's named noise source), not the forms mechanism.
Glossary: **challenger ranked 1st** — coverage 8/7, transliteration 8/6, forms 8/8,
number_choice 6/7, categories 8/6, noise 8/6; number split 56 sg / 19 sg_pl / 1 pl
(四大仙族 correctly plural-only; the champion gave it a fake singular and gave a
character a plural). Judge nits on the challenger: 灵雨术 (technique) given a plural,
«духовные рисовые отруби» tagged sg (pluralia tantum → should be pl), 老黄精 sg_pl.
Cost: challenger 700,324 vs 563,799 total tokens (+24%; prompt 551,557 vs 426,890,
uncached prompt 67,205 vs 36,874) and 135 vs 125 tool calls — the shared forms
section is longer than the blocks it replaced and now also sits in the refactor prompt.

Verdict: prose at the noise threshold with a 7–3 split, glossary better; the change
is a user-mandated data-integrity feature. Deploy decision left to the user
(deploy now vs extend the A/B to 20 chapters). Not deployed yet.

## 2026-08-18 — §3.18 DEPLOYED

User decision: deploy now (prose Δ within noise, glossary win). `build_prod.sh`,
service stopped, live DB `DROP SCHEMA public CASCADE` + `migrator up` (v1, new
`forms_sg`/`forms_pl` + CHECKs) + `migrator fixtures` (the three `llm_endpoints`
rows and permissions restored from `fixtures.sql`), service started 22:28 UTC —
healthy (embedder loaded, workers up). All previous books/chapters/glossaries/users
are gone by design (the user declared the DB disposable); users are re-created on
next login. Champion baseline for future A/Bs: `ab_runs/challenger_1227128_forms_fcia10`
(commit `1227128`).

## 2026-08-18 — ixdzs8 registered as a source (shuhaige lag/502)

User: shuhaige is lagging/502ing, find an alternative for 家族修仙：我以子嗣登仙 without
cockblocks. Probed all four fetchers: only ixdzs8 carries the book (569262, 2053 ch.),
text identical to the shuhaige fixture; chapter pages need the headless-Chromium
path (JS challenge over plain HTTP), 12-chapter burst clean at ~1.3 s/chapter.
Registered `Ixdzs8` in the server (page cache + shared lazy browser), extracted and
tested its parsers against recorded fixtures (`TestIxdzs8ParseSearch`,
`TestIxdzs8ParseBookMeta`, `TestIxdzs8ParseChapterMatchesShuhaigeFixture` — red
before the extraction), rebuilt, restarted; `/api/sites` now lists ixdzs8 and search/
meta work on the deployed service; Chromium confirmed working under systemd as
`forsen`. PLANS §3.19.

## 2026-08-18 — B-59: pkg/browser panic-proofed; browser hygiene answered

User asked whether the ixdzs8 wiring cleans up (tabs/memory) and whether it
touched the other Chromiums on the box. Answer: the translator launches its OWN
headless Chromium via rod (`leakless` parent, own `/tmp/rod/user-data/…` profile,
random port), one per server process, lazily; every fetch opens one tab and
closes it; the chrome-devtools-mcp and browsertv Chromiums (113 of the 131
chromium processes, ~1.6 GB) are separate trees that were only listed, never
touched. Found B-59 in the process: rod `Must*` calls in `pkg/browser` panic when
the browser is gone and the job worker has no recover → whole server down.
Fixed test-first (`TestFetchAfterCloseReturnsErrorNotPanic`, red with the rod panic,
green after), verified a real ixdzs8 chapter fetch through the refactored package,
rebuilt, restarted (healthy, `/api/sites` lists ixdzs8). Note: after the first
ixdzs8 use the server keeps one Chromium (~500 MB RSS across its processes) alive
until restart — by design (lazy, shared); an idle-timeout close is not implemented.

## 2026-08-18 — Check Quality takes a chapter range

User asked why "Check Quality" had no From–To like the other batch actions; it
was simply built as a whole-book button (§3.14). Added the range (handler
validation like the translate start, dialog like the translate one), tests red
→ green (`TestBookCheckQualityHonoursRange`, `TestBookCheckQualityRejectsBadRange`),
rebuilt, restarted, healthy.

## 2026-08-19 — B-60 retranslate checkbox, B-61 populate_glossary annotates the chapter

User: "why is there no checkbox with retranslate already translated chapters on
translate button thingy" / "why is populate glossary doesn't update text with
glossary items". Both were deliberate earlier decisions (translate skips existing
translations; populate "only ever writes glossary entries — never chapters",
imported chapters stay one plain chunk) — now reversed, logged as B-60/B-61
before the fix.

- B-60: `#translate-dialog` gained `retranslate` ("Retranslate already
  translated chapters"); `planTranslation(…, retranslate)` ignores the translated
  set when ticked, busy ordinals (B-23) are always skipped; batch name
  `Retranslate: …`. The existing translation is replaced by the job's normal
  Upsert (same path as Retranslate Flagged). Tests red→green:
  `TestPlanTranslation_Retranslate`, `TestStartTranslationRetranslateIncludesTranslated`,
  `TestStartTranslationWithoutRetranslateSkipsTranslated`, `TestTranslateDialogHasRetranslateCheckbox`.
- B-61: after `done`, `PopulateGlossaryHandler` runs the hybrid `runAnnotationPass`
  (reused unchanged, job-scoped glossary so the run's own drafts are visible)
  over the chunk body, then in ONE tx `commitGlossary` + new
  `TranslatedChapterRepo.UpdateChunks` (chunks only — title/source/quality
  flags/translated_at untouched; Upsert would reset the verdict). Annotation
  failure or a changed plain text (`annotationChangedText`, whitespace-insensitive)
  → TransientError, drafts discarded (§3.15 unit). `plainTranslation` now returns
  body + withTitle so the title is not annotated into the chunks. Cost: +1 LLM
  call per populate job; `AnnotationPrompt` untouched. Tests red→green:
  `TestPopulateGlossary_AnnotatesExistingTranslation`,
  `TestPopulateGlossary_AnnotationFailureIsTransientAndDiscardsDrafts`,
  `TestPopulateGlossary_AnnotationThatChangesTextIsRejected`, integration
  `TestTranslatedChapterRepoUpdateChunksKeepsFlags`. e2e assertion "populate never
  rewrites" → "plain text unchanged + ≥1 entry ref"; e2e not re-run (deferred,
  costs money). Full unit + storage/translator integration suites green.

## 2026-08-19 — B-62 logged: agent leaves known glossary terms untagged

User on ch.199 after the retranslate: "doesn't have half the words". Checked:
text complete (CN 2178 → RU 7964 chars, ch.198 2257 → 8495; start/end match),
but `Гу Е` ×9 / `Е Ба` ×7 untagged although entries exist — the agent never
searched 叶巴/古叶 in that run. Tagging recall depends on what the agent chose
to look up; not a regression of today's B-60/B-61. Plan in B-62: publish_chapter
returns an "untagged glossary terms" hint to the model (string match as LLM
feedback only, no auto-tagging), with a confirm flag; A/B before deploy.

## 2026-08-19 — §3.20 planned: LNReader plugin + link (port of the old version's)

User: "add lnreader plugin with link just like in non rewrite version". Surveyed
`old/lnreader-plugin` (TS plugin, `/api` JSON endpoints, serverUrl+authToken
settings), the old server's self-hosted `/.dist/plugins.min.json` +
`/.dist/js/llm-translator.js`, and the old home-page "LNReader Plugin"
copy-to-clipboard button. Plan written as §3.20 (read-only `/api/v1`, bearer
token, embedded plugin + index, copy button). Not started.

## 2026-08-19 — §3.20 shipped: LNReader plugin, self-hosted repository, home-page link

Researched current upstream before writing anything (user: "research newer
lnreader shit first, don't live in the past"): LNReader app **v2.1.0**
(2026-07-26), `LNReader/lnreader-plugins` master 2026-08-16. Facts that shaped
the build: the app evaluates a plugin as
`Function('require','module','const exports = module.exports = {}; <code>; return exports.default')`
with a `require` resolving only its injected modules (`@libs/fetch`,
`@libs/storage`, `@libs/novelStatus`, `@libs/defaultCover`, `@libs/filterInputs`,
cheerio, htmlparser2, dayjs, …) — so the artifact must be plain CommonJS ES5
with bare `require("@libs/…")`, `tsc` only, no bundler; index entries are
`{id,name,site,lang,version,url,iconUrl}` and `lang` must be the DISPLAY name
(`Русский`) — the old index's `Russian` would not group under Russian (fixed).
Upstream's own hosting branch is `plugins/v3.0.0`; irrelevant to us since we
self-host.

Decisions, both dropping parts of the written plan: (1) **no auth/API tokens** —
every GET in the rewrite is already anonymous (`auth.Middleware` only attaches a
user when a cookie exists), so no token store and no `authToken` setting;
(2) **no `serverUrl` setting** — the TS source carries
`site='__LLM_TRANSLATOR_SITE__'` and the server replaces it with the request's
base URL (`X-Forwarded-Proto`/`X-Forwarded-Host`, else `r.TLS`/`r.Host`) via one
helper (`requestBaseURL`) that also builds `site`/`url`/`iconUrl` in the index; a
missing placeholder is a unit-test failure, not a runtime fallback.

Built: `backend/internal/server/api_lnreader.go` (read-only JSON API
`/api/v1/lnreader/books`, `/books/{id}`, `/books/{id}/chapters/{ordinal}` +
`/.dist/plugins.min.json|js/llm-translator.js|icon.png`, CORS `*`), wired in
`cmd/server/main.go`; `lnreader-plugin/` at the repo root (TS source, trimmed
upstream type decls, ES5/CommonJS tsconfig, `build.sh`, README, stdlib-only
`icon/main.go`) with the built JS + 96×96 icon committed under
`backend/internal/server/static/lnreader/` (embedded by `//go:embed static/*`,
verified from the embed FS in a test); home page gained an **LNReader Plugin**
button copying `{origin}/.dist/plugins.min.json` ("Copied!" 2 s, `prompt()` when
the clipboard API refuses). Chapter text is `chunks.Text` + the paragraph
splitting `chunks.HTML` uses — markup dropped, no chunk dropped; untranslated
ordinal is 404 `{"error":"not translated yet"}` with no original-text fallback.
Book list reuses `ListPaged` (existing ILIKE title filter), so ordering is
`created_at DESC` like the library page, not `updated_at`.

Tests red→green (all unit, fakes): `TestLNReaderAPIBooksListsTranslatedBooks`,
`TestLNReaderAPIBookChaptersAscending`,
`TestLNReaderAPIChapterReturnsPlainParagraphs`,
`TestLNReaderAPIChapterUntranslatedIs404`, `TestLNReaderIndexUsesRequestHost`,
`TestLNReaderPluginJSHasSiteInjected`, `TestHomePageHasLNReaderPluginButton`.
Also verified outside Go: the built artifact loads under the app's exact
`Function(require, module, …)` contract and drives a fake API end-to-end
(popular/search/parseNovel/parseChapter/resolveUrl, 404 → thrown error). No
translation-output surface touched. Open: the user's manual phone test (add the
repo in LNReader, open a book, read a chapter); not deployed, not committed.

## 2026-08-19 — Qwen-MT model survey (is there a newer MT model; does our key still work)

Investigation only, no code changed. User asked whether a newer Qwen-MT-like
model exists and whether the existing token still works on it.

**Live probe of our own workspace endpoint**
(`https://ws-<workspace-id>.eu-central-1.maas.aliyuncs.com/compatible-mode/v1`,
key from the `qwen-mt-flash` row — note `api_key_encrypted` is stored in
plaintext, there is no decryption step anywhere in the code, `scanEndpoint`
reads the column straight into `domain.LLMEndpoint.APIKey`):

- `GET /models` → HTTP 200, 79 models. Exactly four MT ids are visible:
  `qwen-mt-turbo`, `qwen-mt-plus`, `qwen-mt-lite`, `qwen-mt-flash`. No
  `qwen3-mt*`, no `qwen-mt-max`, no dated MT snapshot, no `qwen-mt-image`, no
  `qwen3.5-livetranslate-*`. Speculative ids (`qwen3-mt-plus`, `qwen3-mt-flash`,
  `qwen3.5-mt`, `qwen-mt-max`, `qwen-mt-plus-latest`) all answer HTTP 404
  `{"code":"model_not_found","message":"Model not exist."}`.
- One-sentence zh→ru probe (`陈家镇的清河县。`, the exact body shape
  `llmclient.QwenMT` sends) → **HTTP 200 on all four**: flash, plus, lite,
  turbo. ~65 prompt / ~20 completion tokens each. `translation_options.terms`
  honoured by both plus and flash (probe with two terms, HTTP 200).
- The same key also works on general models in that workspace
  (`qwen3.8-max` chat completion → HTTP 200), so it is a normal Model Studio
  key, not MT-only.
- `source_lang`/`target_lang`: we send the raw ISO codes (`zh`/`ru`) because
  `runTranslationEndpoint` passes `lang.Code(...)` and the client does
  `string(req.SourceLang)`. Probed both spellings — `zh`/`ru` and
  `Chinese`/`Russian` return byte-identical output. Not a bug, just noted.

**Cross-region**: the same key against the generic international endpoint
`https://dashscope-intl.aliyuncs.com/compatible-mode/v1` → **HTTP 401**
`{"code":"invalid_api_key","message":"Incorrect API key provided."}` for
`GET /models` and for chat completions on flash/plus/lite. Matches the docs
(<https://www.alibabacloud.com/help/en/model-studio/regions/>): "Each region has
its own access domain, API Key, and model list. These cannot be used across
regions." Our eu-central-1 workspace URL is required for this key.

**Docs research** (Model Studio machine-translation page, release notes, Qwen
blog, HF `Qwen` org): no text-MT model newer than plus/flash exists as of
2026-08-19. `qwen-mt-turbo` is explicitly deprecated ("This model will not be
updated in the future. Use flash instead."). 2026 additions in the MT family are
other modalities only: `qwen3.5-livetranslate-flash-realtime` (audio/video,
2026-05-19) and `qwen-mt-image` (in-image text), plus the regional
`qwen-mt-lite-us`. Max input for all four MT models is 8,192 tokens. Pricing per
1M tokens in the Germany/eu-central-1 tier: plus $0.259 in / $0.775 out, flash
$0.101 / $0.280, lite $0.086 / $0.229 — i.e. plus is ~2.6× flash in and ~2.8×
out (<https://www.alibabacloud.com/help/en/model-studio/model-pricing>).

**Conclusion**: no new token needed, nothing to activate in the console. The
only available "upgrade" inside the MT family is switching the existing
endpoint's `model_name` from `qwen-mt-flash` to `qwen-mt-plus` (same key, same
base_url, same request shape) at ~2.7× the price — an output-affecting change,
so it would need an A/B against the current hybrid champion before shipping.

## 2026-08-19 — Hybrid flow weakness analysis (analysis only, no code changed)

User: "analyze weaknesses in hybrid approach and find out if it can be improved,
either by system prompt, agentic workflow tools or other means". Re-read the
2026-08-18 A/B (`ab_runs/hybrid_ddb2504_fcia10`, `judge_agent_vs_hybrid`),
`translator/handler.go`, `llmclient/qwenmt.go`, and the Qwen-MT docs.

**Per-dimension de-anonymised A/B (4 judged chapters, /40 each side)**: accuracy
hybrid 26 vs agent 33, fluency 29/32, structure 30/35, **names_terms 22 vs 32 —
the worst gap by far**. The stage that is supposed to guarantee names is the one
that fails.

**Root cause found, evidenced.** `runTranslationEndpoint` (handler.go:270-282)
sends **every entry of every attached glossary** as `translation_options.terms`.
In ch.6 the term `岳氏二房 → Вторая ветвь клана Юэ` (mined from an earlier
chapter) contaminated unrelated text: CN 006 contains `岳` **zero** times, yet
Qwen-MT emitted «клана Юэ» for 陈氏 (line 155) and «четвёртая ветвь клана Юэ»
for 四房 (line 161). Judge: «"клана Юэ" — fabricated wrong clan name, used twice
(should be Chen/陈氏)». Forcing an unrelated term also produced the literal
五灵根 → «пятый Духовный Корень» that the agent flow avoided. Counter-finding
(honest): Qwen-MT DOES decline injected RU terms correctly («без Духовного
Корня», «Духовным Корнем») — the nominative-only `terms` payload is not the
morphology problem it looked like.

**Scaling wall.** 39 entries ≈ 1.8 KB of terms JSON ≈ 0.8–1 k tokens. Qwen-MT's
input cap is 8,192 tokens for all four MT models, so ~200–250 glossary entries
saturate it before the chapter text is added. fcia reached 39 in 6 chapters.
Unverified whether `terms` counts against the cap — one cheap probe settles it.

**Gates missing on the hybrid publish path.** Hybrid never goes through
`publish_chapter`: `runAnnotationPass` runs only `tagResidue` + `validateChunks`
(handler.go:374-382). So `coverageShortfall` (B-47), `latinResidue` (B-39) and
`annotationChangedText` (the B-61 markup-only guard, applied in populate but not
here) do **not** apply. A Qwen-MT output truncated at `max_tokens` (docs: silent
truncation, no error) or an annotator that rewrites/drops prose publishes
unchecked; `check_quality` only flags it afterwards.

**Other findings.** `book.prompt_override` reaches only the glossary-prep agent
(handler.go:70) — it cannot influence hybrid prose at all. `domains` is the
hardcoded string "Light novel / web novel translation"; docs allow free English
text (register, paragraphing) — unused headroom. `tm_list` unused (and using it
with our own prior translations would violate the no-previous-translations rule).
B-13/B-51/B-52 each re-run the **whole** job on retry — a doomed chapter burns up
to 3 full glossary-prep passes (22–50 k agent tokens each) before failing.
`sanitizeCJK` silently deletes untranslated CJK instead of reporting it.

**Cost (measured, same 4 chapters).** Agent-side tokens hybrid 126 667 vs agent
251 138 (−50%); wall 560 s vs 351 s (1.6× slower). The MT call itself is ~$0.001;
the annotation pass is a full chapter in+out on the expensive model, so it eats
most of the saving. Consequence: **qwen-mt-plus at 2.7× MT price costs ~$0.002
more per chapter (~$0.42 for a 211-chapter book)** — effectively free.

**Ranked candidates** (output-affecting ⇒ A/B per docs/ab/RUNBOOK.md, hybrid
variant already supported by `ab_test.go`):
1. Scope `terms` to the chapter (prefer: the entries the prep agent actually
   searched/created this run — agentic, no string matching). Output-affecting.
2. Apply `coverageShortfall`/`latinResidue`/`annotationChangedText` to the hybrid
   path. Robustness.
3. B-51/B-13: annotation as a bounded repair loop (feed the residue error back,
   ≤2 attempts) instead of one shot. Robustness.
4. B-52: `data_inspection_failed` → PermanentError, no retries, surfaced in UI.
   Robustness.
5. Real `domains` prompt (English, register + keep paragraphs) and wire
   `prompt_override` into it. Output-affecting.
6. `qwen-mt-plus` instead of flash — near-zero absolute cost. Output-affecting.

## 2026-08-19 — B-63/B-64 logged from the hybrid analysis

Orchestrator spot-checked the analysis above against the code: `runTranslationEndpoint`
(`handler.go:269-296`) indeed sends every in-scope entry of every attached glossary as
`terms`, and `sanitizeCJK` (`tools.go:1197`) deletes. Logged B-63 (sanitizeCJK deletes
silently) and B-64 (glossary-list error `continue`d → chapter translated with partial terms,
a silent fallback). No code changed; the ranked candidates (B1 chapter-scoped terms → A/B;
B4/B3/B2 robustness, no A/B; B6+B5 as a second A/B) await the user's pick.

## 2026-08-19 — Hybrid robustness batch shipped: B-52, B-51/B-13, §3.16 publish gates, B-63, B-64, B-65

User: "let's try to fix the hybrid approach then, but this time db holds valuable
translations so careful". Nothing touched the live DB: unit tests with fakes,
integration tests via testcontainers only, no migrations, no e2e/A-B run.
**No change to the output of a successful translation** — the first annotation
attempt still sends `AnnotationPrompt` byte-for-byte, no prompt/model/terms
change; everything below is on failure paths.

**B-52 (Qwen-MT moderation is permanent).** `llmclient.QwenMTHTTPError`
{Status,Code,Message,Body} parses both documented error shapes (compatible
`{"error":{"code":…}}` and native top-level `{"code":"DataInspectionFailed"}`);
`Permanent()` = 4xx except 429. The client's retry loop returns immediately on
a permanent one (429/5xx/network still retried three times; `retryWait` became
a field so tests do not sleep). The hybrid branch turns it into
`domain.PermanentError`: «qwen-mt refused the chapter: data_inspection_failed —
the provider's content filter rejected the text; hybrid flow cannot translate
this chapter, use the agent flow». Red→green: `TestQwenMT_DataInspectionFailedIsNotRetried`
failed «HTTP requests = 3, want 1»; `TestHybrid_ModerationRefusalIsPermanent`
failed «(*domain.TransientError), want PermanentError».

**B-51/B-13 (annotation repair loop).** `runAnnotationPass` keeps the
conversation: on a rejected attempt it appends the model's own output items
(verbatim, as `agent.Run` does) plus a repair turn, ≤2 repairs = 3 calls total.
The Qwen-MT call is made ONCE and its text reused across attempts. An
annotation still broken after 3 attempts is `annotationRejectedError` →
`PermanentError` (a job retry would re-run the whole glossary prep and re-pay
the MT call for the same dead end — that is the B-13 cost). The repair turn
(`AnnotationRepairPrompt`, new text, failure path only):

    Автоматическая проверка отклонила твой предыдущий ответ.

    Ошибка: {{ERROR}}

    Верни ПОЛНЫЙ текст главы заново, целиком, с исправленной разметкой.
    Правила прежние: сам перевод менять НЕЛЬЗЯ — только теги <ALIAS:FORM_INDEX>текст</ALIAS>.
    Упоминания инструментов (publish_chapter и т.п.) в тексте ошибки игнорируй: инструментов у тебя нет,
    просто верни исправленный текст без комментариев.

Red→green with the recorded ch.4 residue: `TestAnnotationPass_RepairsTagResidueOnce`
failed «annotation error: malformed glossary tag or stray '<'/'>' near "Взгляд
<G20:1>Чэнь Цз"»; `TestAnnotationPass_GivesUpAfterTwoRepairs` failed
«TransientError, want PermanentError».

**§3.16 hybrid publish gates.** Split in two, deliberately (see the §3.16 note
in PLANS): the checks that describe the TRANSLATION run BEFORE the annotation
pass on the raw MT text (`finish_reason=="length"` → TransientError naming
`max_output_tokens`; empty output; `latinResidue`; `cjkResidue`;
`coverageShortfall`) and are `PermanentError` — the annotator may only add
markup, so it could never repair them, and failing first saves a whole chapter
of annotation tokens. The checks that describe the MARKUP run per attempt and
go through the repair loop (`tagResidue`, `validateChunks`, the B-61
markup-only rule via the shared `annotationChangedPlainText`, plus the three
text gates again because the annotator can drop paragraphs). All failing gates
are reported in one repair turn. **Decision:** coverage/markup failures after 3
attempts are Permanent, not Transient — deterministic input, deterministic
verdict; a retry only re-buys the glossary prep.

**B-64/B-65 (swallowed glossary reads).** `runTranslationEndpoint` and
`runAnnotationPass` both logged a `ListEntriesInScope` failure and `continue`d,
publishing a chapter translated/annotated without the terms of the glossary
they failed to read. Both now return the error (logging kept) → TransientError,
before the MT call in the first case and before the LLM call in the second.
B-65 logged as a new row; its `PreloadAliases` half is still open (that
function returns no error and its callers are in `setup.go`, outside this
batch's file scope).

**B-63 (`sanitizeCJK` deleted silently).** Gone. Every call site now trims and
runs `cjkResidue` (mirrors `latinResidue`, reuses `glossarylint.IsCJK`, skipped
when the target language is CJK): `publish_chapter` (text + title),
`propose_glossary_entry`/`update_glossary_entry` (`term_translated`),
`finalize` (title) return the error string to the model; hybrid rejects CJK in
the MT output pre-annotation and repairs CJK the annotator itself introduced.
Checked for a legitimate case first: 0 Han characters in all 10 human RU mga
fixture chapters, so nothing narrow to allow. Trimming is preserved exactly
where `sanitizeCJK` trimmed, so published bytes are unchanged. Mutation proof:
stubbing `cjkResidue` to `""` turns `TestCJKResidue`,
`TestPublishChapter_CJKResidueIsReturnedAsError`,
`TestProposeGlossaryEntry_CJKResidueIsReturnedAsError` and
`TestHybrid_CJKResidueInMTOutputIsRejected` red again.

**A/B harness.** `ab_test.go` taps the MT client per hybrid variant
(`mtRecorder`/`recordingMT`, its own `Deps` copy) and dumps the RAW Qwen-MT
output to `<run>/<variant>/NNN.mt.txt` next to `NNN.txt`, for failed chapters
too — the next hybrid A/B can attribute paragraph loss to MT or to the
annotator. Verified with `go vet -tags e2e` only; not run.

**Finding (test fixture, not a regression).** The markup-only gate exposed
`TestTranslateChapter_AnnotationPassUsesEndpointLimit`, whose fake MT returned
«Перевод.» while the fake annotator answered «<G1:0>Линь Фэн</G1> пришёл.» —
two unrelated texts. The fixture was corrected (MT text = the annotated text),
the gate was not loosened. No other existing test tripped a gate.

## 2026-08-19 — Hybrid QUALITY batch + A/B: chapter-scoped MT terms, real `domains`, qwen-mt-plus rejected

User: "let's try to fix the hybrid approach then, but this time db holds valuable
translations so careful". The live DB was **read only** (the A/B script's two
`llm_endpoints` selects); every run happened in testcontainers, no migration, no
write, no fixture applied.

**Shipped in this tree (not committed, not deployed).**
1. *Chapter-scoped `terms` (§3.16).* `runTranslationEndpoint` sends Qwen-MT only
   the glossary entries the prep agent touched this run — search results
   (`search_glossary`, `search_glossary_semantic`), `ALREADY EXISTS` pointers,
   and entries it created/updated. `ToolExecutor.touched` (a set, filled by the
   tools themselves) is read through the new `glossaryPrep` interface
   (`Scope()` + `TouchedEntries()`), so the *agent* decides what belongs to the
   chapter and no string matching against the chapter text was introduced
   (§3.5). Empty set → empty `terms`, logged, not a fallback.
   Red→green: `TestHybrid_TermsAreScopedToEntriesTheAgentTouched`
   («mt terms = [五灵根… 岳氏二房… 林峰… 陈氏… 青云宗…], want exactly the two
   entries the agent searched»), `TestHybrid_TermsIncludeEntriesProposedThisJob`,
   `TestHybrid_NoTouchedEntriesSendsNoTerms`.
   `TestTranslateChapter_HybridFlow` was updated: its scripted agent now
   searches the glossary before `finalize`, because a prep pass that looks
   nothing up legitimately sends no terms.
2. *Real `domains`.* `QwenMTDomains` in `prompts.go` (genre, literary-Russian
   register, Palladius names, "translate every paragraph in full, keep every
   paragraph break, no notes") replaces "Light novel / web novel translation".
   English only, per the provider's docs. Red→green:
   `TestHybrid_SendsDomainsPrompt`.
   `prompt_override` → `domains` deliberately NOT wired (open item in §3.16).
3. *Harness.* `ab_test.go` variants take `"mt_model"`, which creates that
   variant's own MT endpoint row (same base URL/key/limit, different model).

**B-66 found and fixed before the runs.** The variant parser probed for an
`"options"` key and, when absent, treated the WHOLE variant object as the
endpoint's options blob — so `{"hybrid_flash":{"flow":"hybrid"}}` ran the
**agent** flow with `{"flow":"hybrid"}` merged into the provider request body.
The first champion run was launched with exactly that JSON; it was spotted after
~5 minutes (no chapter written), killed, and the parser was made strict
(exported `Options` field + `DisallowUnknownFields`, legacy bare-options form
removed). Both A/B runs were then launched with the explicit
`{"flow":"hybrid","options":{"reasoning":{"effort":"low"}}}` form, which the
champion tree's older parser also reads correctly.

**Runs.** `ab_runs/hybrid_champion_7ee81bf_fcia10` (commit `7ee81bf`, worktree
`.claude/worktrees/hybrid-champion`) and
`ab_runs/hybrid_challenger_scopedterms_fcia10` (this tree, two variants), fcia
ch.1–10, agent = DB row `deepseek-beta`, reasoning effort low.

| variant | ok | tokens | wall | notes |
|---|---|---|---|---|
| champion `hybrid_flash` | 7/10 | 266 509 | 1410 s | ch.8/9/10 B-52 moderation |
| challenger `hybrid_flash` | 6/10 | 236 842 | 1556 s | ch.8/9/10 moderation, ch.5 annotation (B-67) |
| challenger `hybrid_plus` | 3/10 | 107 558 | 1563 s | 3 annotation, 1 coverage (41 of 80 paragraphs), 3 moderation |

Moderation refusals are B-52 and hit the same chapters on every variant (8, 9,
10 — it was 9, 10 in the 2026-08-18 run). Terms sent per chapter: champion grew
10 → 60, challenger stayed 9–26. The raw-MT dumps (`NNN.mt.txt`) are byte-equal
(whitespace-normalised) to the published text in **every** published chapter of
all three variants — the annotator changed nothing, so all paragraph loss is
Qwen-MT's. Sanity: 0 CJK, no markup leakage, output sizes ~2.2× the source
everywhere.

**Judging** (blind, Sonnet, one per chapter, W/X reshuffled per chapter,
`docs/ab/PROMPT.md` verbatim, `judge_hybrid_champ_vs_scoped` /
`judge_hybrid_flash_vs_plus` / `judge_hybrid_glossary`), on the 6 chapters both
sides finished (1, 2, 3, 4, 6, 7):

| | accuracy | fluency | names_terms | structure | total /240 | mean /40 | wins |
|---|---|---|---|---|---|---|---|
| champion | 40 | 41 | 38 | 47 | **166** | 27.7 | 2 |
| challenger | 42 | 45 | **42** | 47 | **176** | 29.3 | 4 |

No `compression` flag on either side. The predicted dimension moved:
names_terms +4. Judge quotes — challenger ch.4: «X keeps the protagonist's name
correctly declined throughout and translates the herb names consistently», vs
champion's «Лаохуанцзину» — untranslated pinyin dump" (a glossary entry the old
code forced in). Champion ch.2: «Чэнь Яодун — wrong name, should be Чэнь Яоцзу».
Against it, champion ch.7 won on exactly the mechanism the change removes:
«"仙门" invented as "Алхимический монастырь"» and «"о Гора Сунчжу" — place name
left undeclined» — the challenger's agent had not looked those terms up, so
Qwen-MT was free to improvise. Caveat on ch.1: the judge penalised the
challenger's structure 5/10 for "merges ~81 source paragraphs into ~33", which
is factually wrong — the file has 74 non-empty lines against the source's 81
(the champion's has 75). Left uncorrected in the totals; correcting it would
widen the challenger's lead.

**Verdict.** +10 /240 (+1.6 per 40) at 4–2 wins over 6 chapters is above the
runbook's noise floor but not by much; the change is ≥ champion on every
dimension (structure tied) and clearly better on the one it targeted, and it
also removes the term-list scaling wall. **Recommend shipping the challenger
(flash).** Not committed, not deployed — the orchestrator decides.

**qwen-mt-plus: rejected.** Same agent code, only the MT model differs. It
completed 3/10 chapters against flash's 6/10 and merges paragraphs badly (ch.7:
41 paragraphs published for 80 in the source, refused by the coverage gate;
ch.1: 67 paragraphs vs flash's 73). On the two chapters both finished it scored
58 vs 51 (ch.1 35–26 for plus, ch.4 25–23 for flash), so its prose is not the
problem — its structural fidelity is. Not worth 2.7× the MT price for a flow
whose value is being cheap.

**Glossary judge** (champion 37/50 vs challenger 35/50, ranked champion first):
recorded but **not a result** — no code path in this batch touches how entries
are proposed, so the two glossaries differ only by run-to-run nondeterminism.
Both were criticised for the same class of thing (`陈氏` and `陈氏仙族` as two
entries for one referent; `青元果树 → Дерево Цинъюань` categorised as an item).
Note the two judges disagree about `老黄精`: the glossary judge preferred the
champion's full transliteration «Лаохуанцзин», the ch.4 text judge called it "an
untranslated pinyin dump".

**B-67 logged** (not fixed): the markup-only annotation gate costs whole
chapters — 1/10 on the challenger flash, 3/10 on plus, 0/7 on the champion. The
MT text is paid for and then discarded because the annotator will not stop
rewriting it. Options are in the PLANS row; (a) publishing the unannotated but
otherwise valid translation needs a decision, because it weakens the "every
published chapter is annotated" invariant.

Worktree `.claude/worktrees/hybrid-champion` left in place for the orchestrator
to remove.

## 2026-08-19 — Decision: ship the scoped-terms + domains hybrid challenger (flash); qwen-mt-plus rejected

Orchestrator re-ran build/vet/unit tests (green) and read the per-chapter failure messages of
the challenger run. Verdict per the worker's blind judging: challenger 176 vs champion 166 /240
on the 6 shared chapters, 4–2 wins, names_terms +4, no compression flags — ships. `qwen-mt-plus`
3/10 chapters (paragraph merging caught by the coverage gate) — rejected. B-67 (annotator
rewrites MT text → gate rejects after 3 attempts): the failures are real edits («Той же ночью.»
dropped, «»→„“, «всем» deleted), so the gate stays; option (a) publish-unannotated rejected as a
silent fallback; preferred option (d) span-list annotation recorded in the B-67 row. RUNBOOK now
names the hybrid baseline dir. Champion worktree removed.

## 2026-08-19 — Qwen-MT alternatives survey + probe: the Alibaba filter is workspace-wide, not MT-specific

Research only, no code changed. User: "research other qwen-mt like models" after B-52
(`data_inspection_failed`) refused 3/10 fcia chapters.

**Probe (3 calls, `testdata/e2e/fcia/cn/008.txt`, the refused chapter).**
- `qwen-mt-flash` (our eu-central-1 workspace) → HTTP 400
  `data_inspection_failed` / "Input text data may contain inappropriate content". B-52 reproduces
  deterministically.
- `qwen3.6-flash` — a **general chat model in the same workspace**, plain "translate to Russian"
  prompt, no `translation_options` → **the identical HTTP 400 `data_inspection_failed`**. The filter
  is a Model Studio / DashScope **account-wide input filter**, not a property of the MT product.
  Consequence: switching `model_name` to any other Alibaba model (plus/lite/turbo, qwen3.x chat)
  cannot fix B-52. The whole Alibaba family is out for books that trip it.
- `deepseek-v4-flash` (our existing `deepseek-beta` endpoint, Responses API, same chapter, same
  plain prompt) → **HTTP 200, complete translation**, 1538 in / 2785 out tokens, 8152 RU chars,
  93 output paragraphs for 86 source paragraphs (splits dialogue, drops nothing). No provider filter
  fired.
- Correction to B-52's stated cause: ch.8 is a **brothel scene** (春欢楼), not combat. The trigger is
  adult/sexual content at least as much as violence — the "xianxia violence" wording in the B-52 row
  and §3.16 is too narrow.

**Survey.** Best documented replacement for the MT stage is **Tencent Hy-MT2** (2026-05-21,
`github.com/Tencent-Hunyuan/Hy-MT2`, arXiv 2605.22064): 1.8B / 7B / 30B-A3B, **Apache-2.0**, 33
languages incl. `ru`/`ko`/`zh`, `max_position_embeddings` **262144** (vs Qwen-MT's 8,192 input cap),
FP8 + GGUF quants, vLLM/SGLang OpenAI-compatible serving, and a documented **terminology-intervention
prompt** ("Reference the following translations: X translates to Y …") that maps 1:1 onto our scoped
`terms` list, plus contextual/formatted/delimiter-preserving prompt templates. Self-hosted ⇒ **no
provider filter, no payment, no per-chapter cost**. The dev box already runs vLLM on a 48 GB 4090
(caveat: only ~3 GB free at the time of writing — 1.8B-FP8 fits today, 7B-FP8 needs freeing memory).
Predecessors: Hunyuan-MT-7B (2025-09, WMT25 claims, no terminology support), HY-MT1.5 (2025-12).
ByteDance Seed-X-PPO-7B: 28 langs incl. ru, 32k ctx, no terminology mechanism. Tower+ is CC-BY-NC —
unusable.

Hosted options, in short: **Gemini** has fully configurable safety (`OFF`/`BLOCK_NONE`) but Russia is
**not** in <https://ai.google.dev/gemini-api/docs/available-regions>. **DeepL** supports zh→ru
glossaries (any pair except Thai), 128 KiB/request, `preserve_formatting` — but glossaries are
created resources (`glossary_id`), not inline terms, and `deepl.com` answers **HTTP 451** to us;
pricing unverified. **Yandex Translate** is the closest API shape (inline
`glossaryConfig.glossaryPairs`, documented as morphology-aware) and the only one payable in RUB —
its docs are behind a bot wall, so pricing and the zh→ru glossary pair list are **unverified**.
Aggregators (OpenRouter, Nebius) are reported to have cut Russia off in 2026 — unverified.

**Recommendation to the orchestrator:** two A/B-able challengers for the hybrid MT stage —
(1) `deepseek-v4-flash` one-shot with the terms list in the prompt (key already in the DB,
≈$0.019/10k-char chapter at peak, ≈$0.0095 off-peak vs Qwen-MT's ≈$0.004), and (2) local
Hy-MT2-7B-FP8 via vLLM (free, unfiltered, 256k ctx). Both need a new `MTClient` implementation;
`translator.DefaultMTFactory` is the single wiring point, but `internal/server/pages.go:1393` and
`internal/server/endpoints.go:187` construct `llmclient.NewQwenMT` directly and would have to go
through the factory too. No build/vet/test run — no Go code changed.

## 2026-08-19 — Addendum to the Qwen-MT alternatives survey (late sub-research)

Yandex Translate: request cap **10,000 chars, counted on source AND target** (a 10k-CN-char
chapter yields ~35k RU chars → chunking required), glossary **≤50 pairs / 20,000 chars** — drops
out of the shortlist. Azure Translator: zh→ru direct, 50,000 chars/request, ≈$0.10 per 10k-char
chapter (verified via the retail prices API), no content filter (only `profanityAction`), dynamic
dictionary + "neural phrase dictionary" (context-aware terms, needs a Custom Translator project);
Russia sales suspension 2022, 2026 status unconfirmed. Amazon Translate: zh→ru, 10,000 bytes
real-time (≈3k CN chars) or S3 batch, ≈$0.15/chapter, custom terminology is literal copy-replace, no
filter; same RU-payment caveat. DeepL reportedly blocks Russia at service level since 2025-06
(consistent with our HTTP 451). Tencent's *hosted* Hunyuan API has a `finish_reason:"sensitive"`
filter; the Apache-2.0 Hy-MT2 weights self-hosted have none. Top two unchanged: DeepSeek one-shot
MT, local Hy-MT2-7B.

## 2026-08-19 — Hy-MT2 local test kit

Added `docs/hymt2/SETUP.md` (verified facts: Apache-2.0, HF ids, 262k ctx, no system prompt,
official terminology prompt template, recommended sampling, vLLM/llama.cpp notes, VRAM budget),
`docs/hymt2/terms.fcia.tsv` (11 glossary pairs occurring in fcia ch.8, taken from the hybrid
baseline glossary) and `scripts/hymt2_probe.sh` (one chat-completions request to a local
OpenAI-compatible server with the terminology prompt; prints usage, finish_reason, paragraph
counts, CJK residue, per-term hit counts; tested against a mock server). No Go code changed.
Next: user runs the probe on their machine; if sane → `hy-mt2` MTClient + hybrid A/B incl. ch.8–10.

## 2026-08-27 — GLM-5.3-Flash (z.ai) as an agent-endpoint challenger — research only, no code

Model (z.ai/Zhipu, released **2026-08-26**, previewed on OpenRouter as "Ox Alpha"): `glm-5.3-flash`,
320B-A18B MoE, natively multimodal, **1M context**, MIT weights, `max_tokens` cap **131072**.
Thinking is **always on** (`thinking.type` supports only `"enabled"`; docs recommend
`clear_thinking:false`, `reasoning_effort:"max"`, temp 1, top_p 0.95). No GLM-5.3-Air exists.

Pricing (docs.z.ai/guides/overview/pricing, list / 50 %-promo until 2026-09-09 24:00 UTC+8):
input $0.15/$0.075, **cached input $0.03/$0.015**, output $0.50/$0.25 per MTok; cache storage free
(limited time), caching is **implicit** (no TTL/threshold published; `usage.prompt_tokens_details.cached_tokens`).
Our measured unit (2M cache-hit + 0.4M cache-miss in per 1M out ≈ 19.7 units / 1000 chapters):

| endpoint | $/unit | $/1000 ch |
|---|---|---|
| deepseek-v4-flash off-peak (champion) | 0.762 | 15.0 |
| deepseek-v4-flash peak | 1.524 | 30.0 |
| glm-5.3-flash list | 0.62 | 12.2 |
| glm-5.3-flash promo | 0.31 | 6.1 |
| glm-5.3 (flagship) | 5.48 | 108 |

Caveats that eat the win: thinking cannot be disabled (reasoning tokens billed as output — 2× output
⇒ ~$22/1000 ch), z.ai cache-hit rate unverified (0 % ⇒ ~$17), and output speed is **49 tok/s vs
DeepSeek v4-flash's 122** (Artificial Analysis) — a translate run could be 3–5× slower in wall clock.
Intelligence Index 57 vs 52 in GLM's favour; no Russian/translation evidence at all in either direction.
Third-party DeepSWE report: ~10 % of a run lost to **tool-call formatting**, and z.ai documents no
JSON-schema enforcement — a real risk for our tool loop.

API shape: **chat completions only** (`https://api.z.ai/api/paas/v4/chat/completions`, Bearer key);
no Responses API, no Anthropic endpoint outside the Coding Plan ⇒ `api_type` must be **`openai-chat`**.
Blocker for a truly config-only trial: our chat client sends **`max_completion_tokens`**, z.ai documents
only **`max_tokens`** (and does not document `parallel_tool_calls`, which we always set with tools).
Both are `reservedFields`, so endpoint `options` cannot supply them — needs a 1-line dialect fix or a
curl probe first. `E2E_AB_VARIANTS` already carries `base_url`/`model`/`api_type`/`api_key_env`/
`max_output_tokens`, so the A/B itself needs no harness change.

Moderation: unverified. Zhipu is a Chinese provider; third-party aggregators claim z.ai serves GLM-5.3
without a provider-side filter, but nothing official — probe fcia ch.8 (the chapter Alibaba refuses)
before any A/B.

Coding Plan verdict: **not allowed** for our backend. docs.z.ai/devpack/faq: "The GLM Coding Plan is
strictly limited to use within officially supported tools and products… API calls outside the plan are
not available"; usage policy: "Use in unsupported tools may result in restricted benefits… rate
limiting, account freezing… Accounts with more than three violations may be banned." Its base URLs
(`/api/anthropic`, `/api/coding/paas/v4`) are tool-scoped. Safe route: pay-as-you-go key at
z.ai/manage-apikey (credit card, no 3DS). No build/vet/test — no Go code changed.

## 2026-08-27 — B-68 fixed; GLM-5.3-Flash challenger run produced (unjudged); E2E_JOB_TIMEOUT knob

B-68: chat-completions dialect gained the explicit endpoint option
`{"token_limit_field":"max_tokens"|"max_completion_tokens"}` (absent → max_completion_tokens,
invalid → error; the VALUE still comes only from max_output_tokens, §3.7). Probed live: z.ai
silently ignores max_completion_tokens (30 → 671) and honors max_tokens (finish=length at 30).
Tests: TestChatClient_TokenLimitFieldOption, TestChatClient_TokenLimitFieldInvalidValueErrors
(red→green by the worker; re-verified). ab_run.sh redacts z.ai-shaped keys and takes
AB_TEST_TIMEOUT (default 90m). B-69 (empty title publishes silently) logged by the worker, not fixed.

Live probes (≈2¢): no content filter on fcia ch.8 (the Alibaba-refused chapter) — translated;
default thinking burned 8140 reasoning tokens with zero content; reasoning_effort=low → 0
reasoning tokens, 86/86 paragraphs, fluent RU, 74 s.

Challenger run `backend/ab_runs/challenger_glm53flash_fcia10` (agent flow, glm-5.3-flash via
api.z.ai paas/v4, openai-chat + token_limit_field=max_tokens, reasoning_effort=low, fcia 1–10):
8/10 ok at 80–132 s and 8–14 tool calls; ch.4 died at turn 62 on the 10-min job cap, ch.10 hit
the 100-turn guard — looping/tool-call pathologies, not tok/s (normal chapters were fast).
329,672 tokens ≈ <$0.10 at promo. The session died mid-run (API error killed the worker); the
detached run finished on its own. Harness: jobTimeout is now env-overridable (E2E_JOB_TIMEOUT).
Judging deliberately deferred (user restarting CC); judge on the 8 shared chapters next.

## 2026-08-27 — GLM-5.3-Flash A/B judged: challenger loses, not shipped

Blind pairwise judging (8 Sonnet chapter judges + glossary judge, W/X randomised per chapter,
key hidden; layout `backend/ab_runs/judge_1227128_vs_glm53flash/`) on the 8 chapters both runs
completed (1,2,3,5,6,7,8,9):

| | acc | flu | names | struct | total/320 | mean/40 | wins |
|---|---|---|---|---|---|---|---|
| champion deepseek-v4-flash (`challenger_1227128_forms_fcia10`) | 62 | 59 | 60 | **72** | **253** | 31.6 | **5** |
| challenger glm-5.3-flash (`challenger_glm53flash_fcia10`) | 60 | **61** | 55 | 64 | 240 | 30.0 | 3 |

Gap 13/320 ≈ 1.6/40 — above the RUNBOOK noise floor. Glossary judge: champion 38/50 vs 33/50
(challenger missed 筑基 entirely, garbled 大桥村→«Дацицяо»). Challenger's structure loss is partly
self-inflicted damage GLM triggers: ch.1 published with NO title (B-69 fires in the wild), ch.6
merged/split paragraphs (89 vs 85). Fluency it actually won (+2). Plus 2/10 chapters never
finished (turn-62 timeout, 100-turn loop) — tool-loop reliability matches the pre-research
warning. Cost of the whole experiment ≈ $0.10 of the $5 top-up.

**Decision: keep deepseek-v4-flash as champion.** GLM-5.3-Flash is not shipped. Revisit triggers:
B-69 fixed (title gate would claw back structure points), a GLM patch release, or DeepSeek price
changes; the endpoint config (openai-chat + token_limit_field=max_tokens + reasoning_effort=low)
is proven and reusable at any time.

## 2026-08-27 — Was the GLM-5.3-Flash A/B failure OUR dialect bug? Verdict: mostly the model, with two real bugs of ours

Question (user): GLM needs provider-specific handling we don't implement, and we blamed the model for
our own bug. Investigated with (1) a docs dig on docs.z.ai, (2) new instrumentation, (3) two bounded
live 4-chapter reruns (`ab_runs/glm53_debug_ch4_baseline`, `ab_runs/glm53_debug_ch4_fixed`,
~470k tokens total, well under the $1 ceiling).

### Docs dig (docs.z.ai, verbatim), against what `llmclient/openai.go` sends

- **`clear_thinking` — MISMATCH (ours).** `ChatThinking.clear_thinking`, default `true`: «`false`:
  Retains `reasoning_content` from prior turns and includes it in the context sent to the model. To
  enable Preserved Thinking, **you must forward the full, unmodified, and correctly ordered
  historical `reasoning_content` in `messages`. Missing, truncated, rewritten, or reordered blocks
  may degrade performance or prevent the feature from taking effect.**» And on tool loops:
  «When using interleaved thinking with tools, thinking blocks should be explicitly preserved and
  returned together with the tool results.» Our chat client logged `reasoning content ignored` and
  dropped every block while the endpoint asked for `clear_thinking:false` → we ran GLM in a state its
  own docs call degraded. **B-71**, fixed below.
- **Sampling — no mismatch.** API defaults for GLM-5.3/5.3-Flash are `temperature 1.0`, `top_p 0.95`
  («The GLM-5.3 … series default value is 1.0» / «… default value is 0.95»), and the migration guide
  says «not recommended to adjust both simultaneously». We omit both → we get exactly the documented
  defaults. Nothing to change.
- **`reasoning_effort` — no mismatch.** Documented for GLM-5.3/5.3-Flash, «only the low / high / max
  levels are supported», default `max`; it «takes effect when `thinking` is enabled». We send `low`
  with `thinking.type:"enabled"` — valid. (GLM-5.3 «always operates with reasoning enabled»;
  `thinking.type:"disabled"` would have errored.)
- **Tool calls — no documented constraint we violate.** Max 128 functions (we send ~7), function name
  `^[a-zA-Z0-9_-]+$` ≤64, `tool_choice` «only `auto` is supported» (we send none), `tool_stream`
  optional and streaming-only (we don't stream). **No documented size limit or truncation behaviour
  for `function.arguments`** — so "the chapter is too big for a tool argument" is NOT documented, and
  nothing supports it. Assistant message with `tool_calls`: «When this field is provided, content is
  usually empty» — our `"content":""` is fine. Constraint we satisfy: «The input must not consist of
  system messages or assistant messages only.»
- **Base URL nuance, not a bug:** the GLM-5.3 guide's protocol table lists
  `https://api.z.ai/api/coding/paas/v4` for the OpenAI Chat Completion protocol (Coding-Plan access),
  while the API reference's production server is `https://api.z.ai/api/paas/v4` — the one we used, and
  it served 8/10 and 4/4 and 4/4 chapters. Coding Plan is separately not allowed for us (STATE 08-27).

### Instrumentation (both shipped, red→green)

- **B-70 — the error string a tool feeds the model was never logged.** `executeToolCalls` now
  `slog.Info`s every reply starting with `"error: "` (`msg="tool error reply"`, turn, name, reply
  truncated to 500 runes). This is what made the rest of this entry possible: the persisted
  `tool_calls_log` only exists for chapters that FINISH, so the pathological ones kept nothing.
  Test `TestAgentLoopLogsToolErrors`.
- **B-71 — `retain_reasoning` endpoint option** for the `openai-chat` dialect: absent → drop (what
  OpenAI/DeepSeek want, unchanged), `true` → the model's `reasoning_content` becomes a `chat_reasoning`
  history item and is replayed on the SAME assistant message as that turn's text and tool calls;
  non-boolean → error before any request. The Responses-API `reasoning` item stays unrepresentable and
  keeps erroring. Test `TestChatClient_RetainReasoningRoundTripsReasoningContent`.

### Live repro — what GLM was actually being rejected for

`glm53_debug_ch4_baseline` (identical config to the failed run, chapters 1–4): **4/4 passed**, 489 s,
215k tokens — ch.4's catastrophe did not reproduce, so it is nondeterministic. But the new logging
caught the rejections that DID happen, and they are all pre-coverage gates, the same slot where the
failed run's eight invisible ch.4 rejections died:

```
tool error reply turn=2 name=publish_chapter reply="error: untranslated Latin-script words in the Russian text: clan — …"
tool error reply turn=3 name=publish_chapter reply="error: untranslated Latin-script words in the Russian text: members — …"
tool error reply turn=3 name=publish_chapter reply="error: untranslated Latin-script words in the Russian text: ens, firsthand — …"
tool error reply turn=4 name=publish_chapter reply="error: untranslated Latin-script words in the Russian text: stop, cluster — …"
tool error reply turn=3 name=publish_chapter reply="error: untranslated source-script characters in the Russian text: \"鉴于\" near \"нил тему.\n\n«Впрочем,鉴于 того, что твой Духо\" — …"
```

GLM-5.3-Flash **code-switches**: it drops English tokens (`clan`, `members`, `firsthand`, `stop`,
`cluster`, `ens`) and raw Chinese (`鉴于`) into the middle of Russian prose. B-39/B-63 catch it
correctly — the gate is doing its job on genuinely bad output. Publish attempts per chapter, same
fixture, same gates: **champion deepseek-v4-flash 1,1,1,1,1,1,1,1,2,1** vs **GLM 1,2,2,59,2,1,1,2,1,94**
(failed run) and 5,3,3,3 (this run). Each rejection costs a full-chapter regeneration (~30k prompt
tokens more per turn), and past ~10 of them GLM collapsed into republishing a 29-rune stub every 5 s.

`glm53_debug_ch4_fixed` (same + `retain_reasoning:true`, so Preserved Thinking is honoured — 9
`reasoning content retained`, 0 ignored): **4/4 passed**, 605 s, 258k tokens, and ch.4 took *longer*
(317 s, 9 publish attempts) than baseline (109 s, 3). **The dialect fix did not fix the loop
pathology.** With n=1 per arm and a variance this wide the comparison is inconclusive; what it does
rule out is "the whole GLM failure was our dropped reasoning".

New bug found in the fixed run: **B-72** — `tagResidue` slices its "near …" snippet at BYTE offsets,
so on Cyrillic it hands the model mojibake («near "\x83льтивации <G18:0>Чэнь Цз"»). GLM then
republished the same unterminated tag four turns running. Logged, NOT fixed (tools.go was out of this
batch's file scope). `cjkResidue` already slices by rune.

### Verdict

**(C) mixed, but the weight is on the model.**
- **Theirs:** GLM-5.3-Flash emits English and Chinese fragments inside Russian and malformed glossary
  tags at a rate DeepSeek does not (1 publish attempt/chapter vs 1–5 typical, 59 and 94 in the
  pathological pair), and when a rejection loop gets long it degenerates into stub spam. Our gates
  rejected real defects, not valid output.
- **Ours:** (1) B-70 — we could not see any of this, which is why the first verdict had to guess;
  (2) B-71 — we asked for Preserved Thinking and then withheld every reasoning block, a documented
  protocol violation, so the challenger did not run under the config we thought we were testing;
  (3) B-72 — our repair feedback can be mojibake.

**A/B verdict (champion deepseek 253 vs challenger GLM 240 /320) stands as a decision; the number is
soft.** The challenger ran under a docs-violating dialect (B-71), so its score is a lower bound on
what GLM could do. Recommendation: **do not rerun now.** A rerun is only worth its cost bundled with
the revisit triggers already logged (B-69 title gate, B-72 rune-safe snippet, a GLM patch release) and
with `retain_reasoning:true` in the variant; the two 4-chapter probes give no evidence that fixing the
dialect closes a 13-point gap, and the code-switching defect the gap is partly made of is untouched by
any of our fixes. Champion stays deepseek-v4-flash.

## 2026-08-27 — B-72 fixed: tagResidue snippet sliced at rune boundaries

Orchestrator, test-first: `TestTagResidueSnippetIsValidUTF8` red with the live run's exact
mojibake shape (`near "\x83льтивации <неправиль\xd0"`), green after switching the ±20 window
from bytes to runes. This poisoned the error feedback loop for every provider (a model told to
fix a tag it is shown as mojibake tends to reproduce it); GLM ch.4's 4-turn republish loop of
the same broken tag was the observed instance. Full unit suite green.

## 2026-08-27 — GLM-5.3-Flash REMATCH under the corrected dialect: reliability fixed, quality worse. Not shipped.

The fair rerun the first A/B could not be (B-71 dropped `reasoning_content` while the endpoint asked
for `clear_thinking:false`; B-72 fed the model mojibake repair snippets). Config-only, **no code
changed**. Run `backend/ab_runs/challenger_glm53flash_v2_fcia10`, variant `glm53v2` =
`api.z.ai/api/paas/v4` + `glm-5.3-flash` + `openai-chat` + `{"token_limit_field":"max_tokens",
"thinking":{"type":"enabled","clear_thinking":false},"reasoning_effort":"low",
"retain_reasoning":true}`, `max_output_tokens=32768`, fcia 1–10, `E2E_JOB_TIMEOUT=20m`.

**Reliability: transformed.** `chapters=10 fails=0 tokens=404318 time=1031s` (first run: 8/10,
329,672 tok). Preserved Thinking round-tripped: 21 `reasoning content retained`, **0 ignored**.
Publish attempts/chapter **2,1,1,1,3,1,1,3,2,1** (16 total) vs the first run's
1,2,2,**59**,2,1,1,2,1,**94** (165) and the champion's 1,1,1,1,1,1,1,1,2,1. **Max agent turn in the
whole run: 5** — the turn-62 timeout and the 100-turn loop did not recur even once. Only 6 tool-error
replies all run (3 CJK residue, 2 Latin residue, 1 malformed tag), and the B-72 fix is visible: the
snippets are clean UTF-8 (`near "этих двух талисманов足以 купить его жизнь."`). Sanity: 10/10 files,
CJK residue 0 everywhere, no markup leakage, no empty/identity glossary RU sides; paragraph counts
match source exactly on 8/10 (ch.6 89 vs 85, ch.8 92 vs 86 — splits, not compression). **B-69 fired
twice**: ch.2 and ch.3 published with NO title (first run: once). Cost ≈ **$0.025** at promo pricing
(≈$0.05 at list); 347,310 prompt (256,448 cached) + 57,008 completion.

**Quality: the challenger got worse, not better.** Blind pairwise, 10 Sonnet chapter judges +
glossary judge, W/X re-randomised per chapter, key hidden; layout
`backend/ab_runs/judge_1227128_vs_glm53v2/` (per-judge JSON in `results/`).

| | acc | flu | names | struct | total/400 | mean/40 | wins |
|---|---|---|---|---|---|---|---|
| champion deepseek-v4-flash (`challenger_1227128_forms_fcia10`) | **78.5** | **84.5** | **76.5** | **81** | **320.5** | **32.05** | **7** |
| challenger glm-5.3-flash (`challenger_glm53flash_v2_fcia10`) | 69 | 67.5 | 63.5 | 79 | 279.0 | 27.90 | 3 |
| delta (challenger − champion) | −9.5 | −17.0 | −13.0 | −2 | **−41.5** | −4.15 | |

Gap 41.5/400 = 4.15 per 40 — four times the RUNBOOK noise floor, and 7–3 on rankings. No
`compression` flag on either side. Glossary judge: **champion 41/50** (cov 9, translit 8, forms 8,
cat 8, noise 8) vs **challenger 31/50** (6/6/6/6/7); the challenger built 56 entries vs 76 and the
judge caught `陈耀武 → Чэнь ЯовУ` (garbled, all six forms), `子母钟 → Колокол Отца и Детей` (meaning
reversed), `陈家镇 → городок Цзячжэнь` (drops 陈). 筑基 IS present this time; `大桥村 → Деревня
Дациао` (should be Дацяо) is not.

**Versus the first A/B, on the same 8 chapters (1,2,3,5,6,7,8,9): champion 253→260, challenger
240→216.** The dialect fixes bought reliability, not quality — the challenger's judged score
*dropped* 24 points on identical material while the champion's held. B-71 was therefore not what the
13-point gap was made of; the recurring GLM defects are model-side and unchanged: the reversed
子母钟 bell (ch.1, 2, 9), the garbled `Чэнь ЯовУ` (ch.4, 6, glossary), invented Russian words
(«распропагандная», «чуньби-подросток», «Эр-эр/Лю-эр» for 老二/老六), the coined stage «Последование
Ци», guillemet dialogue instead of em-dashes, and B-69 titleless publishes. Its one structural
strength stands: it follows source paragraphing tightly (it won ch.5 on exactly that, where the
champion merged five paragraphs).

**Decision: champion stays deepseek-v4-flash. GLM-5.3-Flash is NOT shipped** — this is now a
measured loss under a docs-correct dialect, not a soft number. The retain_reasoning/token_limit_field
endpoint config is proven and reusable; the revisit trigger is a GLM model update, not another of our
fixes. No `llm_endpoints` change, no commit, no deploy.

## 2026-08-27 — B-69 fixed (conditional title rule) + B-73 found and fixed

**User's rule, verbatim:** «empty title is fine since they don't always have name, but when they have
name it needs to be translated». That OVERRIDES the original B-69 plan («title must not be empty»),
which would have rejected legitimate untitled chapters.

**What ships (unit-tested, no commit, no deploy):**
- `ToolExecutor` now carries the ORIGINAL title: `SetSourceChapter(sourceLang, rawTitle, rawText)`,
  fed in `chapterJob.newExecutor` from `cj.chapter.Title` — the chapter was already loaded for the
  B-47 coverage gate, so no new repo query and no new interface method.
- `missingTitle(rawTitle, tool)` gates BOTH terminal tools. Original titled + empty/whitespace/absent
  `title` → `"error: the original chapter has a title (\"第2章 陈家镇\") — call publish_chapter again
  with the translated title"`, nothing published, the agent loop continues (no `agent.ErrTerminal`).
  Original untitled + empty title → publishes titleless exactly as before. Both branches explicit;
  neither is a default for a missing value.
- `refactor_chapter` is covered by the same gate (it republishes through `publish_chapter`, and it
  CAN drop a title — `unchangedRefactor` compares titles, so a dropped title used to count as a real
  change and be upserted as NULL).
- Hybrid: the title comes from `finalize` (the MT stage translates raw text only, the annotation pass
  may only add markup), so the gate lives there. It is not routed through the B-51 annotation repair
  loop — the title never passes through annotation; the equivalent machinery is the agent loop
  itself (error string → another `finalize`) plus the existing nudge budget → PermanentError.
- **B-73 (new, found while fixing B-69):** the hybrid handler used `FinalizeTitle != nil` as "the
  terminal tool fired", so an untitled original's legal empty title looked like a prep run that never
  finalized: two nudges then «agent finished without calling finalize», MT never called. New
  `ToolExecutor.Finalized bool` set by `finalize`; the `OnNaturalStop` predicate and the post-loop
  check now read it.

**Evidence (red → green):** `TestPublishChapter_MissingTitleRejectedWhenOriginalHasOne` (3 subtests:
empty/whitespace/absent) red with «titleless publish of a titled original accepted: "Published: 1
chunks, 0 glossary references."»; `TestPublishChapter_TitleGateAppliesToRefactorMode` red the same
way; `TestFinalize_MissingTitleRejectedWhenOriginalHasOne` red with «finalize terminated the run
without a title»; `TestHybrid_TitlelessFinalizeOfTitledOriginalIsRejected` and
`TestHybrid_UntitledOriginalPublishesWithoutTitle` red with «run: agent finished without calling
finalize (output: )». Guards for the allowed branch:
`TestPublishChapter_EmptyTitleAllowedWhenOriginalHasNone`,
`TestFinalize_EmptyTitleAllowedWhenOriginalHasNone`. All green after; `go build ./...`,
`go vet ./...`, `go test -count=1 ./...` all pass (plus `go vet -tags integration/-tags e2e` on the
touched packages).

**Output-affecting corner:** a chapter that GLM-5.3-Flash (or any model) would previously publish
titleless despite a titled original now gets one extra correction turn instead of landing with
`translated_title` NULL — the green path is byte-identical, no prompt text changed. Same class as
B-47/B-63 (a defect converted into a correction), so no A/B. The 2026-08-27 GLM rematch's ch.2/ch.3
titleless publishes are exactly the shape this now catches.

## 2026-08-27 — Cheap-endpoint survey (incl. text diffusion): the screen is OUTPUT price; Luna correction

Research only — no code, no endpoint row, no A/B booked, no commit. Payability/region dropped as a
criterion mid-task (user: VPN + foreign card, «how do you think I paid for glm»).
**Screening rule from our own profile** (§3.10: per 1000 ch = 40M cache-hit + 8M miss in + 20M out →
`40·P_cached + 8·P_in + 20·P_out`): the run is **output-dominated**; with typical vendor ratios total
≈ `26·P_out`, so **output > ≈$0.6/1M cannot beat deepseek-v4-flash off-peak ($15)**. That disposes of
the field (official pages, today): Luna $26.40, MiniMax $27.60–57.60, Mistral Large $36, Gemini 3.5
Flash-Lite and Nova 2 Lite $53.60 each, cheapest Grok $56, Kimi K2.6 $94 / K3 $336, GLM-5.3 $109.60,
Yandex/GigaChat 26–120×. DeepSeek's own table is unchanged. (Also out: Llama 4.x — Russian is not on
Meta's supported-language list; 01.AI Yi — API wound down; all Qwen — B-52 filter.)

**Biggest finding: the champion MODEL is ~3× cheaper on third-party hosts.** Same DeepSeek V4 Flash,
each host's own pricing page: **DeepInfra $0.018/$0.09/$0.18 → ≈$5.0/1000 ch** (0731 $4.88), Novita
$7.84, Together (0731) $7.92, Fireworks $15.24 (no gain). Cost: those hosts are **chat completions
only** (DeepInfra `https://api.deepinfra.com/v1/openai`, no `/responses`) → `openai-chat` not
`openai`, different effort spelling, and DeepSeek says do NOT replay `reasoning_content` (so
`retain_reasoning` OFF — opposite of z.ai, B-71); `-0731` pins a snapshot vs DeepSeek's moving model.
Config-only, but dialect+checkpoint ⇒ output-affecting ⇒ RUNBOOK A/B.

**New candidates passing the screen** (CN labs, auto caching, OpenAI-style tools, **zero** published
Russian evidence): **Xiaomi MiMo-V2.5** $0.0028/$0.14/$0.28 → **$6.83**, 1M ctx, chat + a
Responses-compatible endpoint, `max_completion_tokens` (no `token_limit_field` needed); its docs
REQUIRE replaying `reasoning_content` — exactly our `retain_reasoning` knob (B-71), and a plausible
cause of open issue `XiaomiMiMo/MiMo#44` (400 on tool-call history); **blocker risk** = a gateway
filter returning `421 Moderation Block / high risk` (`MiMo#76`, `MiMo-V2-Flash#18`), the same class
that killed Qwen (B-52). **StepFun step-3.5-flash** $0.02/$0.10/$0.30 → **$7.60**, 262K ctx / 65,536
max out, τ²-Bench 88.2, open weights as a host fallback, but evaluated **only EN/CN**. Novita
**GLM-4.7-Flash** $8.96 — same lab whose 5.3-Flash just lost on Russian code-switching.

**Text diffusion: exactly ONE real paid API.** Inception **Mercury 2** (official models page): $0.25 /
**$0.025 cached** / $0.75, 128K ctx, 50K max out, OpenAI-compatible, "tool use" listed → **$18.00/1000
ch**, i.e. *above* champion off-peak. So diffusion is NOT disqualified by missing tool calling — it has
it — but by **price + zero multilingual evidence**: Inception publishes coding/latency benchmarks only
and makes no multilingual, translation or Russian claim anywhere (caching mechanism UNVERIFIED,
docs.inceptionlabs.ai 403s). Gemini Diffusion still has no public API (waitlist research demo); Ant
Group LLaDA 2.2 ("agentic diffusion", Jul 2026) is open weights, no first-party API. As a HYBRID-MT
substitute it is worse than it looks: that stage is wired to the `qwen-mt` client (not even in
`llmclient.FromEndpoint`), so it needs a new dialect to swap a terminology-aware specialist MT model
for a speed-optimised generalist with no RU evidence.

**Correction to the brief's premise: Luna's A/B is NOT unrun — it ran four times and lost each time.**
Per this log: round 2 (chat, effort none) flash 31.4 vs **Luna 27.7**; round 3 (Responses, effort low)
flash 31.3 vs **Luna 25.8**; fcia 20 ch flash 31.7/40 (13 wins) vs **Luna 29.1/40** (7 wins) with two
SUMMARISED chapters — that A/B is what produced B-47. Price unchanged ($0.20/$0.02/$1.20 → **$26.40**,
confirmed today): 1.75× champion off-peak AND a measured prose loser. **Do not re-run Luna as a
translation challenger.** Its one repeated win is the GLOSSARY judge (above flash in both Responses
rounds) at ~2.3× speed / ~30% fewer tokens — the never-actioned 2026-08-18 idea («not for prose,
candidate for `populate_glossary`») is the only Luna experiment still worth running.

**Recommended order:** (1) DeepInfra DeepSeek-V4-Flash — ~3× cost cut on the champion's own weights,
A/B'd to validate the dialect swap, not the model; (2) MiMo-V2.5 — cheapest and dialect-perfect, gated
behind a FREE moderation probe (one violent fcia chapter → 421?); (3) step-3.5-flash — cheapest
verified non-DeepSeek with real agentic evidence, but likely to repeat GLM-5.3-Flash's RU failure.

## 2026-08-27 — DeepInfra-hosted DeepSeek-V4-Flash-0731 A/B: statistical TIE at 2.9× less money → SHIP

Config-only run, **no Go code changed** (only `backend/scripts/ab_run.sh`, redaction — see below). Same
model weights as the champion, different host and different dialect: the A/B validates the
**chat-completions + pinned `-0731` snapshot** swap, not the model.

**Variant** (`ab_runs/challenger_deepinfra0731_fcia10`, variant `di0731`, fcia 1–10,
`E2E_JOB_TIMEOUT=20m`, `AB_TEST_TIMEOUT=120m`):
`https://api.deepinfra.com/v1/openai` + `deepseek-ai/DeepSeek-V4-Flash-0731` + `api_type=openai-chat`
+ `max_output_tokens=32768` + `options={"reasoning_effort":"low"}`.
- **Reasoning spelling resolved, not guessed.** docs.deepinfra.com/chat/reasoning lists
  `reasoning_effort` with values `none|low|medium|high` and names
  `deepseek-ai/DeepSeek-V4-Flash-0731` as one of exactly five models that support it; probed live
  (200 + `reasoning_content` returned at both `low` and `high`). So the champion's Responses-API
  `{"reasoning":{"effort":"low"}}` maps 1:1 onto this dialect — nothing was dropped or approximated.
- **No `token_limit_field`:** `max_completion_tokens` is honoured exactly (probed, `finish=length`),
  so the dialect default stands — the B-68 z.ai trap does not apply here.
- **No `retain_reasoning`** (absent → dropped, 54 `reasoning content ignored` lines in the run):
  DeepSeek's docs say do NOT replay `reasoning_content`. Opposite of z.ai/B-71, and deliberate.
- `parallel_tool_calls:true` (hardcoded by the client) is accepted by DeepInfra — probed with a tool
  call, `finish_reason:"tool_calls"`, OpenAI-shaped.

**Reliability: clean, champion-grade.** `di0731: chapters=10 fails=0 tokens=791458 time=2003s`,
`--- PASS: TestABThinking (2006.98s)`. 10/10 `NNN.txt`, CJK residue 0 everywhere, no markup/meta
leakage, all 10 titles present, glossary 67 entries with 0 empty/identity RU sides. Paragraph counts
equal the source on 7/10 (ch.2 +6, ch.6 +6, ch.9 +3 — splits, not compression; no judge raised a
`compression` flag). Publish attempts/chapter **3,1,1,1,1,1,2,1,1,1** (12 total) vs the champion's
1,1,1,1,1,1,1,1,2,1 (11). Max agent turn in the whole run: **7**. Five tool-error replies total
(2 tag-residue on ch.1, 1 Latin residue on ch.7, 2 over-long `context` on glossary proposals), zero
HTTP errors or client retries. **Cost:** the whole run billed **$0.045**.

**The one real regression is LATENCY, not quality: 2003 s vs the champion's 1076 s (1.86×).** Per
chapter 100–390 s (champion 82–128 s); the slow chapters are the ones with big completion counts
(ch.7 28.9k tok/390 s, ch.3 22.0k/345 s). Same weights, so this is the host's serving speed, not the
model.

**Quality: a statistical tie.** Blind pairwise, 10 Sonnet chapter judges + a glossary judge,
`docs/ab/PROMPT.md` verbatim, W/X coin-flipped per chapter, key hidden at
`ab_runs/judge_1227128_vs_di0731/key.json` (per-judge JSON in `results/`).

| | acc | flu | names | struct | total/400 | mean/40 | wins |
|---|---|---|---|---|---|---|---|
| champion, DeepSeek direct / Responses (`challenger_1227128_forms_fcia10`) | 77 | **78** | 76 | **86** | 317.0 | 31.70 | 5 |
| challenger, DeepInfra `-0731` / chat (`challenger_deepinfra0731_fcia10`) | **80** | 75 | **80** | 85 | **320.0** | **32.00** | 5 |
| delta (challenger − champion) | +3 | −3 | +4 | −1 | **+3.0** | +0.30 | |

+3.0/400 = **+0.30 per 40**, a third of the RUNBOOK noise floor (<~1 per 40 = tie), and the rankings
split **5–5**. No `compression` on either side. Glossary judge: **37/50 each** — champion
(cov 8, translit 8, forms 7, cat 6, noise 8) vs challenger (7/6/7/8/9); the judge ranked the champion
first on cleanliness but credited the challenger with more real plot terms (典史, 护法, 符师, 四房,
田契) and with catching two Palladius errors the champion makes (岳瓒 → «Юэ Цань», 徐灵萍 →
«Сюй Линьпин»), while the challenger splits 灵根/四灵根 inconsistently. 大桥村 → «деревня Дацяо» is
correct on both (the GLM run got «Дациао»). Both sides' defects are the ordinary run-to-run
non-determinism of the SAME model — no systematic new failure mode appeared under the chat dialect.

**Money (measured usage × today's published prices, both verified today).** DeepInfra's model page:
$0.08 in / **$0.016 cached** / $0.18 out per 1M — and the API's own `estimated_cost` reproduces
$0.08/$0.18 to the cent on two probes. **Correction to the 2026-08-27 cheap-endpoint survey entry
above, which listed DeepInfra as `$0.018/$0.09/$0.18`: the input and cached figures are wrong; it is
$0.08 in / $0.016 cached.** DeepSeek direct (api-docs.deepseek.com, flash): off-peak
$0.22 miss / $0.007 hit / $0.66 out, peak 2×.

| | prompt (cached) | completion | DeepInfra $/1000 ch | DeepSeek off-peak | DeepSeek peak |
|---|---|---|---|---|---|
| challenger run | 648,365 (509,184 = **78.5 %** hit) | 143,093 | **$4.50** | $12.86 | $25.73 |
| champion run | 551,557 (484,352 = 87.8 % hit) | 148,767 | $3.99 | $11.64 | $23.27 |

Like-for-like on the challenger's own tokens, **DeepInfra is 2.86× cheaper than DeepSeek off-peak and
5.71× cheaper at peak**. Implicit caching works (78.5 % hit, no `cache_control` needed); it lands a
little below the champion's 87.8 % because the challenger needed one more tool-error round on ch.1.

**Verdict: SHIP.** Quality is a tie (+3/400, 5–5) and reliability is clean 10/10 with no loops, so the
decision rule ">= champion" is met, and the tie is bought at a third of the price. **Shipping means a
new `llm_endpoints` row** (name e.g. `deepinfra-v4-flash-0731`, `base_url
https://api.deepinfra.com/v1/openai`, `model_name deepseek-ai/DeepSeek-V4-Flash-0731`, `api_type
openai-chat`, `max_output_tokens 32768`, `options {"reasoning_effort":"low"}`, the DeepInfra key)
**plus repointing the books' agent endpoint at it** — the live DB was NOT touched by this task, and
the two known trade-offs the user should weigh are (a) ~1.9× wall-clock per chapter and (b) a single
third-party host in front of the champion weights (the pinned `-0731` snapshot is the upside: DeepSeek
direct is a moving target). New champion baseline for the RUNBOOK only once that row is live.

**`backend/scripts/ab_run.sh` (script-only, no Go):** the log redaction covered `sk-…` and the z.ai
`<32 hex>.<16 alnum>` shape but NOT a bare 32-char alphanumeric token, which is exactly what a
DeepInfra key is — nothing but the shape identifies it. Added
`s/\b[A-Za-z0-9]{32}\b/BARE-KEY-REDACTED/g` to the same `sed`, verified against the live key before
launching (dashed UUIDs and short hex are unaffected). No new `B-n` row: this is a gap in a helper
script's redaction, closed in the same breath as it was found, not a defect in shipped behaviour.

## 2026-08-27 — §3.21 chapter provenance (model/endpoint/flow per chapter) + per-batch endpoint & flow choice, with a derived backfill

**Why.** Nothing said which model produced a chapter. `source` only distinguishes agent from import,
and the book's `agent_endpoint_id` is live configuration — after an A/B ships a new champion, every
chapter of the book retroactively claims the new model. And there was no way to translate a range
with a different endpoint or flow without editing the book.

**Shipped.** Three nullable columns on `translated_chapters` (`00002_chapter_provenance.sql`, strictly
additive): `translated_by_endpoint_id` (FK, `ON DELETE SET NULL`), `translated_by_model` (a SNAPSHOT
of the endpoint's `model_name` at write time — endpoint rows get edited, the text is what survives)
and `translated_by_flow` (`agent | hybrid | refactor | import`, a superset of the book flow because a
refactor and an import are writes a book flow cannot describe). Provenance is always the LAST writer:
the `Upsert` replaces all three exactly as it replaces the text; `UpdateChunks` (the B-61
re-annotation) does not touch them, because it did not write the text. Every write path stamps what
it knows — agent translate, hybrid translate (`"<agent-model> + <mt-model>"`, because two models
produced that text), refactor, and both import paths (flow only, no model: a human wrote it).

**Per-batch choice.** `TranslateChapterPayload` gained optional `endpoint_id` and `flow`. Absent =
the book's own, and the payload of a default batch is byte-identical to before. Present = this batch
runs with THIS: the job swaps the resolved agent endpoint / flow, and an id that does not resolve or
an unknown flow is a `PermanentError`, never a silent fall back to the book's. The translate dialog
grew both selectors (defaulted to the book's, `qwen-mt` rows excluded — they cannot run the agent
loop, §3.12), validated at enqueue time (400, nothing enqueued) and logged. The book row is never
modified by a batch.

**Backfill (`00003`), added mid-task on the user's challenge "there is no way to switch endpoints rn".**
Correct: the endpoint is chosen once in the create-translation dialog and has never been changeable,
so for any chapter an agent job wrote, the book's endpoint IS the historical endpoint. But a blanket
"stamp everything with the book's endpoint" would have been wrong — the coordinator's census of the
live DB shows the single book mixes 211 completed `import_chapter`, 303 `translate_chapter` and 211
`populate_glossary` jobs, i.e. human-imported chapters next to agent-translated ones, some imported
and later re-translated. So the FLOW is derived from the job history: the LAST completed
chapter-writing job of each `(book, original chapter)` pair decides (`import_chapter` → `import` with
NULL endpoint/model; `refactor_chapter` → `refactor`; `translate_chapter` → the book's flow), with
endpoint/model from the book's endpoint. Chapters with no completed writing job stay NULL — the
file-upload import path runs no job at all, and that is honest rather than guessed. The UPDATE writes
ONLY the three new columns, only where all three are NULL, and inserts/deletes nothing; the
integration test asserts the invariant (title, source, chunks, `translated_at` untouched) alongside
the derivation, and it executes the UP statement read out of the migration file so it cannot drift
from what ships. **The live DB was NOT touched by this task** — the migrations are applied by the
orchestrator at deploy time.

**Tests, all red first.** Integration: `TestTranslatedChapterProvenanceRoundTrip` (red: every field
`<nil>` before the columns existed), `TestBackfillChapterProvenanceFromJobHistory` (red with the
migration's UP stubbed to `SELECT 1`). Unit: seven translator tests (provenance for agent / hybrid /
refactor, payload endpoint override, missing endpoint → PermanentError with no LLM client built,
payload flow override, unknown flow → PermanentError) and seven server tests (selected endpoint in
the payload, no selection = no payload keys, unknown endpoint/flow → 400 with nothing enqueued, the
dialog's two selectors with the book's preselected and no `qwen-mt` row, the chapter-list badge, the
`ChapterLink` mapping incl. a deleted endpoint row). Import provenance rides on the two existing
import tests.

**Not output-affecting**: no prompt, tool or gate changed. Choosing a *different* endpoint in the new
selector is what the RUNBOOK A/B discipline applies to — not this change.

**Deploy note for the orchestrator:** two new goose migrations (`00002`, `00003`) must be applied
before the new binary serves the book page (the chapter reads select the three columns). `00003`
derives history; it is safe to run on a database where `00002` has just been applied and is inert on
rows that already carry provenance.

## 2026-09-17 — DeepSeek-V4.1-Flash A/B: official API beats the DeepInfra-0731 champion (330 vs 310.5, 8–2) at ~2× the money and 3.7× the speed; DeepInfra's V4.1 hosting is unusable-slow; `reasoning.effort` is now BINARY on the official API

User ask: "test if new deepseek flash 4.1 any better than the model we use rn, use same deepinfra token, compare
price as well"; mid-task: "go try official deepseek key for new model". Config-only, **no Go code changed, live DB
not touched.** Champion = the live book's endpoint `deepinfra-flash-0731` (run
`ab_runs/challenger_deepinfra0731_fcia10`, variant `di0731`, reused — code since then is §3.21 provenance + UI
only, nothing prompt/agent-loop).

**What "V4.1-Flash" is (api-docs.deepseek.com pricing + changelog, read today).** Released 2026-09-10, multimodal,
served as `deepseek-flash`. The ids `deepseek-v4-flash` (our `deepseek-beta` row) and `deepseek-chat` are
"temporarily routed" to it (same `system_fingerprint` on all three, probed) — **`deepseek-beta` already IS V4.1, and
its model id is on a retirement path: rename it to `deepseek-flash` before the alias is dropped.**
`deepseek-v4.1-flash` is rejected; `/models` lists only `deepseek-flash`, `deepseek-v4-pro`.

**Prices per 1M (in / cached / out), all read today.** DeepInfra `DeepSeek-V4-Flash-0731` $0.06 / $0.015 / $0.18
(input was $0.08 on 08-27); DeepInfra `DeepSeek-V4.1-Flash` $0.20 / $0.006 / $0.60; DeepSeek official
`deepseek-flash` off-peak $0.15 / $0.003 / $0.60, peak 2× (peak = 01:00–04:00 and 06:00–10:00 UTC, Mon–Fri).

**DeepInfra-hosted V4.1-Flash: dead end (host speed, not network).** Run `challenger_di41flash_low_fcia10.failed`
(champion config, `reasoning_effort:"low"`): ch.1 ok in 195 s, ch.2 FAILED after 1227 s — three consecutive
`Client.Timeout exceeded while awaiting headers` at the client's hardcoded 300 s (`llmclient/openai.go:37`), ch.3
heading the same way; killed. Streaming probe through the user's proxy (same 2.5k-char fcia excerpt): TTFT 1.7–2.7 s,
no stalls, so the network is fine — decode is **15.9 tok/s (`low`) / 21.7 tok/s (`none`) vs 37.7 tok/s for 0731 on
the same host**; billed $0.00187 / $0.00163 vs $0.00055 for the same task. A `none` run
(`challenger_di41flash_none_fcia10.killed`) was stopped by the user as too slow. **Orchestrator error worth
keeping:** the first report treated the 300 s client timeout as a verdict on the model; it is a knob (raise it or
stream). User's correction, verbatim: "if it was 0.0000001s timeout would you think it would be impossible to use
any model". The real finding was host decode speed, which a 2-minute streaming probe shows — probe tok/s BEFORE
launching a 10-chapter run on a new host/model.

**`reasoning.effort` is effectively binary on the official API for V4.1-Flash** (Responses API, same excerpt, six
parallel calls): `none` → 0 reasoning tokens (2,675 out, 15 s); `minimal` 16,730; `low` 14,409; `medium` 17,316;
`high` 17,226; absent 15,782. 0731 spends ~100–225 on the same task at `low`. So the champion spelling
`{"reasoning":{"effort":"low"}}` no longer means "low" there — anything still translated through `deepseek-beta`
silently pays ~6× the output tokens. Official decode speed: **220 tok/s**, TTFT 1.1 s.

**Runs** (`ab_runs/challenger_ds41flash_fcia10`, fcia 1–10, both variants concurrently, off-peak,
`https://api.deepseek.com` + `deepseek-flash` + `api_type=deepseek` + `max_output_tokens=32768`):
`ds41_low` = `{"reasoning":{"effort":"low"}}`, `ds41_none` = `{"reasoning":{"effort":"none"}}`.
`--- PASS: TestABThinking (939.47s)`, both `chapters=10 fails=0`, zero HTTP retries/WARN. Sanity: CJK residue 0,
markup/meta leakage 0, paragraph deltas vs source `low` [0,0,0,3,-2,4,6,0,0,0], `none` [0,5,-1,3,0,4,6,7,2,5]
(champion [0,5,0,-1,0,5,0,0,2,0]); no judge raised `compression`. Tool-error replies are the usual kind
(malformed `<G…>` tag, plural-only form, CJK in `context`), all self-corrected.

| | wall | prompt (cached) | completion (reasoning) | tool calls | glossary | $/1000 ch |
|---|---|---|---|---|---|---|
| champion `di0731` (DeepInfra, today's prices) | 2003 s | 648,365 (509,184) | 143,093 | 132 | 67 | **$4.17** |
| `ds41_low` (official) | 936 s | 674,727 (608,896) | 228,090 (162,377) | 135 | 75 | $14.86 off-peak / $29.7 peak |
| `ds41_none` (official) | **537 s** | 1,071,505 (1,015,168) | 124,939 (0) | 152 | 72 | **$8.65 off-peak** / $17.3 peak |

(`none` makes more, smaller turns — hence the bigger but 94.7 %-cached prompt volume, which costs almost nothing at
$0.003.)

**Quality — blind pairwise, Sonnet, `docs/ab/PROMPT.md` verbatim, W/X coin-flipped per chapter**
(`ab_runs/judge_di0731_vs_ds41_none`, `ab_runs/judge_di0731_vs_ds41_low`; keys in each `key.json`).

| pair | side | acc | flu | names | struct | total/400 | wins | glossary /50 |
|---|---|---|---|---|---|---|---|---|
| vs `ds41_none` | champion | 70.5 | 75.5 | 78.5 | 86 | 310.5 | 2 | 34 |
| | **challenger** | **78.5** | **82.5** | **80** | **89** | **330.0** | **8** | **39** |
| vs `ds41_low` | champion | 72 | 75 | 74 | 85 | 306 | 3 | 34 |
| | **challenger** | **78** | **78** | **77** | 83 | **316** | **7** | **40** |

`none`: +19.5/400 (+1.95 per 40, twice the RUNBOOK noise floor) and 8–2 — a signal. `low`: +10/400 and 7–3 — at
the edge of noise. Thinking buys nothing measurable over `none` here and costs 1.7× more and 1.7× longer. Recurrent
judge findings against the champion: Palladius errors 岳瓒 → «Юэ Цань», 徐灵萍 → «Линьпин» (V4.1 gets «Цзань»,
«Линпин»), 典史 → «историк», 成 (tenths) read as a count of ten in ch.4, wolf-demon/horse entity merge in ch.5.
Against V4.1: a visible self-correction glitch left in the text in `low` ch.10 («…стал клану… нет, стал
пособником зла»), 莲 → «лилия» epithet in `none` ch.8, one untranslated pill name.

**Method deviations, stated:** (1) chapter judges were batched 5 chapters per Sonnet agent (4 agents, told to judge
each chapter independently) instead of one agent per chapter; (2) ONE agent judged both glossary pairs and noticed
the champion's file is byte-identical across the two — the glossary verdicts are therefore not fully blind (the
Palladius facts it cites are checkable and correct, but discount the 39/40 vs 34 sums); (3) single 10-chapter run
per side, champion baseline from 08-27.

**Verdict.** V4.1-Flash on the OFFICIAL API with `{"reasoning":{"effort":"none"}}` meets ">= champion" with a real
margin, 3.7× faster, at ≈2.1× the cost off-peak (+$4.5 per 1000 chapters; ≈4.1× if run in peak hours). V4.1-Flash
on DeepInfra is not viable today. **Nothing shipped — the live DB was not touched.** Shipping = a new
`llm_endpoints` row (`https://api.deepseek.com`, `deepseek-flash`, `api_type deepseek`, `max_output_tokens 32768`,
`options {"reasoning":{"effort":"none"}}`) selected per batch (§3.21) or as the book's endpoint; and independently,
fix the `deepseek-beta` row (model id → `deepseek-flash`, effort → `none`) since it already runs V4.1 at full
thinking cost. Trade-off to weigh: official `deepseek-flash` is a moving alias (it changed under us on 09-10 with
no action on our side), whereas DeepInfra's `-0731` is a pinned snapshot.

## 2026-09-22 — GPT-6 Luna A/B (none / low / medium): text ties-to-slightly-beats the DeepInfra-0731 champion at the lowest price yet, but the glossary is clearly worse (misses core terms, invents a name). Not shipped.

User ask: "test new gpt 6 luna". Config-only, **no Go code changed, live DB not touched.** Key = the existing
`openai-luna` row's OpenAI key (passed via `api_key_env`, never written). OpenAI `/models` lists `gpt-6-luna`
(also `gpt-6-astra`, `gpt-6-sol` — not tested). Champion = the live book endpoint `deepinfra-flash-0731`, run
`ab_runs/challenger_deepinfra0731_fcia10` (`di0731`) reused; agent/translator code unchanged since it (§3.21 +
UI only).

**Model facts (developers.openai.com/api/docs/models/gpt-6-luna, read today):** $0.10 in / $0.01 cached / $0.50 out
per 1M; 1.05M ctx, 128K max out; efforts none|low|medium(default)|high|xhigh|max; tools + reasoning allowed on the
Responses API (chat completions still requires effort `none` for function calling — irrelevant, `api_type openai`
= Responses). Pre-run probe (2.5k-char fcia excerpt, plain translate, one call each): `none` 73 tok/s / 0
reasoning, `low` 139 tok/s / 1594, `medium` 107 tok/s / 410; the `low` probe appended ~5k chars of hallucinated
website nav boilerplate ("LightNovelWorld… DMCA… RSS") — NOT reproduced in the agent run (grep clean everywhere).

**Run** (`ab_runs/challenger_gpt6luna_fcia10`, fcia 1–10, three variants concurrently, `base_url
https://api.openai.com/v1`, `api_type openai`, `max_output_tokens 32768`, `E2E_JOB_TIMEOUT=20m`):
`--- PASS: TestABThinking (543.31s)`, all three `chapters=10 fails=0`. Sanity: CJK residue 0, markup/meta/boilerplate
0, glossary empty/identity RU 0, length vs champion 96–104 % per chapter; paragraph deltas vs source
none [-1,4,0,3,0,3,6,7,2,8], low [-1,5,0,2,0,3,-1,7,2,8], medium [-2,4,0,2,1,4,4,7,2,7].

| | wall | prompt (cached) | completion (reasoning) | glossary | $/1000 ch |
|---|---|---|---|---|---|
| champion `di0731` | 2003 s | 648,365 (509,184) | 143,093 | 67 | $4.17 |
| `ds41_none` (09-17) | 537 s | 1,071,505 (1,015,168) | 124,939 (0) | 72 | $8.65 off-peak |
| `luna6_none` | 339 s | 452,370 (398,121) | 40,624 (0) | 53 | **$2.97** |
| `luna6_low` | 317 s | 392,166 (344,013) | 43,340 (996) | 45 | $2.99 |
| `luna6_medium` | 540 s | 457,243 (376,267) | 78,131 (14,662) | 56 | $5.10 |

(Luna $ = measured usage × list price, computed, not billed figures. Completion is ~⅓ of DeepSeek's for the same
Russian text length — OpenAI's tokenizer is far denser on Cyrillic. `low` barely reasons: 996 tokens in 10 ch.)

**Quality — blind pairwise vs `di0731`, Sonnet, `docs/ab/PROMPT.md` verbatim, W/X coin-flipped per chapter**
(`ab_runs/judge_di0731_vs_luna6_{none,low,medium}`, keys in each `key.json`; 5 chapters per judge agent as on
09-17; each glossary pair judged by its OWN agent this time, so the glossary verdicts are blind).

| pair | side | acc | flu | names | struct | total/400 | wins | glossary /50 |
|---|---|---|---|---|---|---|---|---|
| vs `luna6_none` | champion | 75 | 77 | **79** | 86 | 317 | 4 | **40** |
| | challenger | 75 | **83** | 74 | 87 | 319 | 6 | 33 |
| vs `luna6_low` | champion | **80** | **82** | **79** | 85 | **326** | 5 | **39** |
| | challenger | 74 | 80 | 70 | 86 | 310 | 5 | 33 |
| vs `luna6_medium` | champion | 75 | 78 | **83** | 88 | 324 | 3 | **40** |
| | challenger | **82** | **84** | 78 | 88 | **332** | **7** | 29 |

Text: `none` = tie (+2, 6–4), `low` = worse (−16, 5–5), `medium` = lean win (+8, 7–3 — under the ~10-pt floor).
Note the champion's own identical files scored 317–326 across the three judge sets: judge noise alone is ~±5.
Consistent across all three pairs: Luna is more fluent, worse on names (−5 to −9). One `compression: true` on
`luna6_medium` ch.9 is **spurious** — that file has the same paragraph count (95 vs 95 lines) and length (8545 vs
8563 chars) as the champion's, the same judge scored it higher, and its listed errors are a flattened 真香 joke and
a vague 典史; not treated as a hard fail.

**Glossary: a real, systematic regression, verified by grep, not just judge opinion.** Luna skips the common
high-frequency cultivation nouns the champion and V4.1 both keep:

| glossary | n | 灵根 | 灵石 | 灵田 | 魔修 | 狼妖 | invented 陈景旺 |
|---|---|---|---|---|---|---|---|
| `di0731` | 67 | + | + | + | + | + | – |
| `ds41_none` | 72 | + | + | + | + | + | – |
| `luna6_none` | 53 | – | – | – | – | – | **+** |
| `luna6_low` | 45 | + | – | – | – | – | – |
| `luna6_medium` | 56 | – | – | – | – | + | **+** |

陈景旺 occurs in NONE of the 21 fixture chapters (a blend of 陈景安 + 陈青旺) — a fabricated `[character]` entry in
two of three variants. Luna does get the two Palladius cases the champion misses (岳瓒 «Цзань», 徐灵萍 «Линпин»).
The glossary is the only continuity mechanism, so thin coverage compounds over a long book.

**Verdict: not shipped.** Best Luna config is `medium`: +8/400, 7–3, 1.2× the champion's money, 3.7× faster — but
−11/50 on the glossary. Against the same champion, 09-17's `ds41_none` did better on BOTH axes (+19.5, 8–2,
glossary 39 vs 34) at $8.65. No head-to-head Luna vs `ds41_none` was judged (indirect comparison only). Possible
follow-up, not done: a guard in `propose_glossary_entry` rejecting a source term that occurs in no original
chapter of the book would have caught 陈景旺 — needs a decision + B-n row first.

## 2026-09-22 — Live endpoint `deepseek-beta` renamed `deepseek-flash` and switched to V4.1 at effort `none`; B-74 (DeepSeek key committed in fixtures.sql) logged

User ask: "don't repoint book, just endpoint, and rename it to deepseek-flash". Acts on the 09-17 V4.1 verdict.
**Live DB, one row** (`llm_endpoints` id `01a016fd-3685-765a-bb6d-8be6600e7416`, direct SQL — the endpoints API
needs a login session): `name deepseek-beta → deepseek-flash`, `model_name deepseek-v4-flash → deepseek-flash`
(the old id is only "temporarily routed" to V4.1), `options {"reasoning":{"effort":"low"}} → {"reasoning":{"effort":"none"}}`
(on V4.1 `low` = full thinking, ~6× output, and scored below `none`). base_url / api_type `deepseek` (Responses API) /
`max_output_tokens 32768` / key unchanged. **Book NOT repointed**: its agent endpoint stays `deepinfra-flash-0731`;
V4.1 is used by choosing `deepseek-flash` per batch in the translate dialog (§3.21). The book's
`translation_endpoint_id` also references this row, but the book's flow is `agent`, so that field is only read in
hybrid. A job running during the edit (translate_chapter Ch.829) uses the DeepInfra endpoint — unaffected.
Verified live after the edit: one Responses call through the row's own values → `status completed`, `model
deepseek-flash`, 0 reasoning tokens, correct RU.

Follow-ups done: `backend/scripts/ab_run.sh` now looks up the row by `deepseek-flash`; RUNBOOK §1 table updated, with
a correction of a wrong first draft — the harness does NOT read the row's `options`: each variant's `options` become the
test endpoint's options verbatim (`ab_test.go`), so the default `flash_low` variant still runs effort `low` = full
thinking on V4.1. Not changed: `backend/fixtures.sql` still INSERTs `deepseek-beta` / `deepseek-v4-flash` / `low`.

**B-74 found** while grepping for the old name: `fixtures.sql` holds the live DeepSeek key verbatim (same key as the
row; tracked since `a7a58db`; repo private). Logged in PLANS, not fixed — rotating the key is the user's call.

## 2026-09-22 — B-74: DeepSeek key rotated; all endpoint rows (and their keys) removed from fixtures.sql

User rotated the DeepSeek `translatorv2` key (identified from its dashboard screenshot by prefix/suffix) and supplied a
new one. Live `deepseek-flash` row updated (direct SQL, key passed via psql variable, never echoed); no row still holds
the old key; one Responses call through the row's values → `completed`, `deepseek-flash`.

**Scope was wider than first logged:** `backend/fixtures.sql` also held the **live** OpenAI (`openai-luna`) and
Qwen-MT (`qwen-mt-flash`) keys (compared to the DB rows without printing: both equal), and every `migrator fixtures`
would have overwritten those rows' keys and recreated a `deepseek-beta` row with the dead key. The 2026-08-18 entry
had already flagged "real-looking API keys" in this file; nothing was done then.

**Fix (test first):** `backend/cmd/migrator/fixtures_test.go` `TestFixturesContainNoAPIKeys` — no `sk-…` key-shaped
literal and no `INSERT INTO llm_endpoints` in `fixtures.sql`. Red: "contains 2 API-key-shaped literal(s)" (the
pattern missed the dotted Qwen key; widened to `sk-[A-Za-z0-9_.-]{16,}`). Removed the three endpoint INSERT blocks
(endpoints are created through the /endpoints UI) → green. `go build ./... && go vet ./... && go test -count=1 ./...`
all ok. `test_fixtures.sql` has no keys.

**Orchestrator error, stated plainly:** while inspecting `fixtures.sql` I redacted with `sk-[A-Za-z0-9]+`, which stops
at the first `-`, so most of the OpenAI and Qwen-MT keys were printed into this session's transcript. Those two keys
must be rotated (they are in git history anyway). Redact whole quoted literals (`'sk-[^']*'`), or never cat a file
that may hold secrets.

## 2026-09-22 — Weekly DB backup (systemd timer)

User ask: "add a weekly db backup". Shipped and live:
- `backend/scripts/db_backup.sh <cfg.yaml> <backup_dir> <keep>` — all three args required (no defaults). Reads the
  connection string from `database.url` of the gitignored `cfg/cfg.yaml` (no credential in the script or unit),
  `pg_dump --format=custom --compress=9` to `<dir>/llm_translator_v2_<UTC stamp>.dump.partial`, verifies it with
  `pg_restore --list`, renames it into place, and only THEN prunes to the newest `<keep>` files matching
  `llm_translator_v2_*.dump` (so manual dumps elsewhere are never touched). `umask 077` + `chmod 700` on the dir: dumps
  contain `llm_endpoints`, i.e. API keys. Errors go to stderr → journald, non-zero exit.
- `backend/scripts/systemd/llm-translator-v2-backup.{service,timer}` (oneshot as `forsen`; `OnCalendar=Sun 03:30`,
  `Persistent=true`, 10 min random delay), installed to `/etc/systemd/system` and enabled. Target:
  `/home/forsen/backups/llm_translator_v2/weekly`, keep 8 (≈ 2 months; 26 MB per dump today, DB 65 MB).

Verified: error paths (missing args, keep=0, unreadable cfg, cfg without `database.url`, unreachable DB → no partial
file left); three runs with keep=2 prune to 2; the dump restored with `pg_restore --exit-on-error` into a throwaway
`pgvector/pgvector:pg18` container (port 55434, removed after) with row counts identical to live
(original_chapters 900, translated_chapters 831, glossary_entries 2538, jobs 3051, llm_endpoints 4) and goose version 3
= 3; `systemctl start llm-translator-v2-backup.service` → `Result=success`, dump written; next timer run
Sun 2026-09-27. Not covered: off-machine copy (dumps live on the same disk as the DB), failure alerting beyond
journald, the old v1 DB on :5433. The two manual dumps in `~/backups` from 2026-08-27 are still mode 644.

## 2026-09-22 — §3.22 DeepSeek peak hours in the translate dialog: built + tested, prod binary built, NOT restarted

Tests first: `internal/pricing/peak_test.go` (`TestDeepSeekPeakStatus` — 9 cases incl. inclusive start / exclusive
end, Friday→Monday, weekend; `TestDeepSeekPeakStatusIgnoresCallerZone`; `TestScheduleForBaseURL`) red against an
empty stub, green after `peak.go`. `internal/server/peak_test.go` (`TestTranslatePeakInPeakWarns`, `…SoonWarns`,
`…FarOffPeakDoesNotWarn`, `…JustOutsideLeadDoesNotWarn` (61 min), `…OtherHostIsEmpty`,
`…RejectsBadAndUnknownEndpoint`, `TestTranslateFormLoadsPeakInfo`) red against an empty handler, green after.
`go build ./... && go vet ./... && go test -count=1 ./...` all ok. `scripts/build_prod.sh` → new `backend/server`
built; **service not restarted** because a translate batch was running (Ch.842 in flight, 117 blocked behind it) and
a restart would kill the in-flight chapter — waiting for the user's go. Details in PLANS §3.22.

## 2026-09-22 — B-75: §3.22 broke the translate dialog (would not open); fixed and deployed

User: "now dialog doesn't open" — the user had restarted the service onto the §3.22 build at 20:42 UTC. Reproduced
in headless Chromium driven over CDP (the chrome-devtools MCP profile was locked by another session): clicking
"Translate Chapters" → `open = false`. Cause (details in PLANS B-75): the peak block's GET is nested in the translate
form, and the form's close-on-success `hx-on::after-request` fired for the child's bubbling htmx:afterRequest.
My first guess (a view transition closing the modal) was wrong; `transition:false` changed nothing in the browser
and was reverted. Fix: the handler checks `event.detail.elt === this`; `TestTranslateFormLoadsPeakInfo` red → green;
full `go build/vet/test` ok; `build_prod.sh`; `llm-translator-v2` restarted (no job running at that moment).
Verified on the LIVE site in headless Chromium (TZ Europe/Moscow): dialog opens, stays open when switching to
deepseek-flash, reopens; block shows the schedule, "Off-peak now. Next peak: Wed 01:00 UTC (04:00 your time)", and
local windows 04:00–07:00, 09:00–13:00. Lesson: a UI change that touches a dialog must be clicked in a browser
before calling it done — markup tests did not catch this.
Leftover, not fixed: the peak block's `load` swap runs a view transition that Chromium aborts ("invalid state")
because the book page has duplicate view-transition names (cover-…, ch-title-… x2, logged by the page's own
[VT-DUPE] check) — console noise only, no visible effect.

## 2026-09-22 — B-75 follow-up: translate dialog flashed on open; peak block swaps without a view transition

User: "it now flashes after opening but at least dialog stays". Measured on the live site in headless Chromium by
wrapping `document.startViewTransition`: opening the dialog started 1 view transition, each endpoint change another —
the peak block's refresh cross-faded the whole page (`htmx.config.globalViewTransitions = true`). Fix:
`hx-swap="innerHTML transition:false"` on `#translate-peak`, asserted in `TestTranslateFormLoadsPeakInfo` (red →
green); full suite ok; `build_prod.sh`; restarted (no job running). Live after deploy: 0 view transitions on open and
on endpoint change, dialog stays open, block content and local times unchanged. This also removes the load-time
"[VT] REJECTED … invalid state" console error noted in the previous entry. (The same `transition:false` was tried and
reverted earlier as a wrong fix for the dialog CLOSING; it is the right fix for the FLASH.)
