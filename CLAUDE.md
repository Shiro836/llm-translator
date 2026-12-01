# llm_translator — CLAUDE.md

LLM web-novel translator (CN/KR/EN → RU). Go backend + Postgres (pgvector) + HTMX.
Live code is `backend/`. `old/` is the previous version — read-only reference, never edit.

## Working as an orchestrator / worker
- Orchestrating a session (delegating to subagents, waiting on long runs, judging): read `docs/agents/loop.md`.
- Every Opus worker subagent brief starts with the contents of `docs/agents/worker.md`. Orchestrator runs Opus workers only (never Fable subagents); workers may spawn only Sonnet/Haiku.
- A/B discipline for output-affecting changes: `docs/ab/RUNBOOK.md` (champion/challenger, blind judges).

## Docs you must keep in sync
- `docs/PLANS.md` — workstreams, bug list (`B-n` IDs), design decisions. Add every newly found bug here with an ID **before** fixing it.
- `docs/STATE.md` — **append-only** log. Add an entry for each finding, decision, or shipped change. Never edit earlier entries.

## Commands (run from `backend/`)
- Build: `go build ./...` (dev). Prod binary: `scripts/build_prod.sh` (needs `-tags ORT` + `CGO_LDFLAGS`; the script handles it).
- Unit tests: `go test ./...` — no DB, no network, must stay fast.
- Integration tests: `go test -tags integration ./...` — spins up Postgres via testcontainers (Docker required). Run these before claiming a storage/service change works.
- Real-data e2e tests: `go test -tags e2e ./internal/e2e -v -timeout 90m` — boots Postgres (Docker) and runs the real job
  handlers against **real LLM endpoints**: it costs money, run it on demand only. Skips cleanly without env.
  Env: `E2E_AGENT_API_TYPE/BASE_URL/API_KEY/MODEL/MAX_OUTPUT_TOKENS` (agent endpoint, required) and
  `E2E_MT_BASE_URL/API_KEY/MODEL/MAX_OUTPUT_TOKENS` (Qwen-MT, optional — enables the hybrid subtest). Take the values from the `llm_endpoints` rows of the live DB;
  never write keys into the repo. Budget per run: 3 chapters translated, 2 glossary populations, 1 refactor (+1 hybrid), 4 `check_quality` calls.
  Fixture: `backend/testdata/e2e/mga` (20 CN chapters of 修罗武神 + a human RU translation of ch.1–10), rebuilt with
  `go run ./cmd/e2efixture -site shuhaige dump 58049 20 testdata/e2e/mga/cn`.
- Vet: `go vet ./...`.
- Migrations: goose, `backend/migrations/`; `go run ./cmd/migrator up`.
- Deploy: server runs under systemd as `llm-translator-v2`. ALWAYS rebuild (`scripts/build_prod.sh`) before `systemctl restart` — templates are embedded. Use the sudo MCP tool for systemctl.

## Workflow rules
- Tests first, for bugs AND features: write the failing test (unit with fakes; integration `-tags integration` when storage is involved; e2e for real-LLM behaviour), see it fail, then implement, then green. Work is done only when the previously failing test passes; no fix or feature lands without a test that failed before it.
- Never kill processes on busy ports; change our port instead.
- Commits: no `Co-Authored-By` line.

## Code conventions
- SQL only via squirrel (`storage.QB`); chain builder calls one per line. Raw SQL only where squirrel cannot express it (pgvector ops, POSITION/SUBSTRING) — say so in a comment.
- No fallback logic: require explicit config/data; fail with a clear error (`domain.PermanentError` in jobs) when missing.
- Never remove error logging; log errors with `slog.Error`. Never swallow repo errors (`_ =` on an error is a bug).
- Consumer-side interfaces: packages define the small interfaces they need (see `internal/service/*`, `internal/translator/deps.go`); storage repos satisfy them. Fakes are hand-written in `*_test.go`, no mock frameworks.
- Job handlers: wrap unrecoverable errors in `domain.PermanentError`, retryable in `domain.TransientError`.
- Agent tools return errors to the model as strings (`"error: …"`, nil) and reserve Go `error` for infra failures.
- Glossary chunks store snapshot `text` + entry ref; the reader must never drop a chunk (render `text` when the entry is missing).
- Glossary: `propose_glossary_entry` checks every attached glossary; updates are guarded (`auto_generated=true` + `updated_at`) in SQL, not in Go.
- Glossary writes of a running job are STAGED (§3.15): new entries are drafts (`draft_job_id`), updates to committed entries go to `glossary_entry_updates_pending`. Only that job sees them (`domain.GlossaryScope`; repo `…InScope` reads — the unscoped names are committed-only and every other reader must use them). They are promoted in the SAME transaction as the chapter upsert (`Deps.Tx`) and deleted on every other exit, including at job start.
- Templates: HTMX + view transitions; name the wrapper for VT, overlays as `::after`; no flex buttons inside `.book-detail-info` (Chromium VT bug).
- Do not auto-tag glossary terms by string/form matching — annotation is an LLM pass.
- NEVER feed previously translated chapters (or summaries of them) into a translation prompt as context — quality degrades badly over long runs (user experience). Continuity comes only from the glossary (searched on demand). `search_chapters`/`get_chapter_text` read ORIGINAL text only. Only `populate_glossary`/`refactor_chapter` may read the existing translation of the SAME chapter, and only for that purpose.

## External sites
- Translation/source sites throttle **per logged-in account** at a low threshold (ifreedom: 4 chapter fetches in
  ~2 min with the user's cookie → "reading too fast" CAPTCHA that locked the user's own session, 2026-08-18). Any
  fetch with the user's credentials — app or probe — must go through the app's rate-limited, cached fetcher
  (`transfetcher`/`fetcher` `WithCache`, ≥3 s spacing for ifreedom logged-in, B-55), never an ad-hoc loop; a probe
  fetches the minimum that answers the question (one page for "does the cookie work"). Cookies are config: `sites.cookies.<site_id>` in the gitignored
  `backend/cfg/cfg.yaml` (edit on relogin), never in the repo.

## Gotchas
- Every endpoint needs an explicit `max_output_tokens` (§3.7): the agent loop and the clients refuse to run
  without it, and hitting it is a TransientError telling the user to raise it — there is no continuation repair
  any more.
- `api_type` selects the dialect, with no default (§3.12): `openai` and `deepseek` → the **Responses API**
  (`POST {base_url}/responses`, `llmclient.Responses`); `openai-chat` → chat completions; `qwen-mt` → the MT
  client; anything else is an error. Reasoning effort lives in the endpoint `options` as
  `{"reasoning":{"effort":"low"}}` on **both** OpenAI and DeepSeek — `thinking` / `reasoning_effort` are
  chat-completions-only spellings. `deepseek` is a compat alias for old rows and behaves exactly like `openai`.
- The agent history is `[]llmclient.Item` (opaque provider items). `agent.Run` echoes `resp.OutputItems`
  **verbatim** — reasoning items included — and appends one `FunctionOutputItem` per executed tool call.
- Embedder (hugot/ONNX) is optional at runtime (`embedFn == nil` → semantic search unavailable). Unit tests must not require it.
- `translated_chapters` has `UNIQUE(translated_book_id, ordinal)` and FK to `original_chapters` — a translation cannot exist without its original chapter.
