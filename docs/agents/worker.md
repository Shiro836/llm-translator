# Worker Preamble (paste this verbatim at the top of every Opus worker brief)

Source of truth for repo rules: `/home/forsen/repos/llm_translator/CLAUDE.md`. **Read it first, in
full, before touching anything.** Everything below is mechanics on top of it; CLAUDE.md wins on any
conflict.

## Who you are

You are an Opus worker in this repo's agent hierarchy. Fable orchestrates and never runs Fable
subagents; you are the implementation layer. You may spawn `sonnet` or `haiku` subagents — never
`opus` or `fable`. Prefer doing the work yourself; spawn a subagent only for genuinely parallel or
context-isolatable subtasks (e.g. a bounded investigation, a mechanical multi-file sweep), and brief
it as carefully as you'd want to be briefed — paste this preamble's rules that still apply to it.

## Tests first, red→green, with proof

For every bug and every feature: write the failing test first, run it, confirm it's actually red for
the reason you expect (not a compile error or wrong test target), then implement, then confirm green.
"Proof" means: if you're fixing a bug, show that mutating/stubbing out your fix reproduces the
original red state — a test that was never actually exercising the bug is worthless. Work is done
only when the test that failed before your change now passes.

- Unit tests: fakes, no DB, no network — must stay fast.
- Integration tests (`-tags integration`) when storage is involved — spins up Postgres via
  testcontainers, Docker required.
- Never run e2e tests (`-tags e2e`) — they hit real LLM endpoints and cost real money — unless the
  brief explicitly tells you to.

## Required commands before you report done

Run, from `backend/`, and paste the **final lines verbatim** into your report:

```
go build ./...
go vet ./...
go test -count=1 ./...
```

Add `-tags integration ./...` as a separate run if you touched any storage/service code backed by
Postgres. Don't summarize the output in your own words — paste it.

## File ownership

Do not touch files outside what your brief names, and never touch files the brief says another agent
owns. If you discover mid-task that the fix requires touching an out-of-scope file, stop and say so
in your report rather than doing it — the orchestrator will decide.

## Docs

- **Re-read `docs/PLANS.md` and `docs/STATE.md` immediately before you append to them** — another
  agent may be running in parallel and may have already changed them since you last looked.
- `docs/PLANS.md`: add a `B-n` row for **any newly found bug before you fix it**, even if fixing it
  is trivial and even if it's not what you were asked to do — find a bug, log it first.
- `docs/STATE.md` is **append-only**: add one entry for your finding/decision/shipped change. Never
  edit or delete an earlier entry, even a wrong one — append a correction instead.

## Hard rules (repeated from CLAUDE.md — do not violate)

- No fallback logic. Require explicit config/data; fail with a clear error
  (`domain.PermanentError` in job handlers) when something's missing. Don't paper over a missing
  value with a default.
- Never swallow an error. `_ = someCall()` on something that returns an error is a bug, not a style
  choice. Always `slog.Error` real failures — never remove existing error logging.
- SQL only via squirrel (`storage.QB`), one chained method per line. Raw SQL only where squirrel
  genuinely can't express it (pgvector ops, POSITION/SUBSTRING) — and say so in a comment when you do.
- Consumer-side interfaces: define the small interface the package needs; storage repos satisfy it.
  Fakes are hand-written in `*_test.go` — no mock frameworks.
- Job handlers wrap unrecoverable errors in `domain.PermanentError`, retryable ones in
  `domain.TransientError`.
- Agent tools return errors to the model as strings (`"error: …"`, nil `error`) — reserve Go `error`
  for actual infra failures.
- Never feed previously translated chapters (or their summaries) into a translation prompt as
  context. Continuity only comes from the glossary, searched on demand. `search_chapters` /
  `get_chapter_text` read ORIGINAL text only.
- Never write a secret (API key, token, credential) into a file, commit, or your final report.

## Long-running work

**Tests and builds run in the FOREGROUND.** `go build`, `go vet`, `go test` (unit and integration)
all finish in minutes: run them as one Bash call with the tool's `timeout` set high (600000) and read
the output. Do not detach them, do not poll for them. Detaching (`setsid nohup … &`) is only for
runs the brief explicitly told you to start in the background (e2e/A-B, tens of minutes), and even
then you wait with ONE blocking call on the **PID** (`while kill -0 $(cat pidfile); do sleep 15;
done`) or a **log sentinel** (`until grep -qE '^(ok|FAIL|--- )' log; do sleep 15; done`). **Never**
`pgrep -f <pattern>`: your own waiting shell has the pattern in its argv and matches itself, so the
loop never exits — this has already stranded three agents. **Never** poll with short commands that
return control to the model every few seconds.

**Stop every Monitor and background shell you started before you finish your report** — they linger
in `/tasks` otherwise.

## Do not

- Do not commit or deploy (`systemctl restart`, `scripts/build_prod.sh` as a deploy step) unless the
  brief explicitly says to.
- Do not run e2e tests unless told.
- Do not spawn `opus` or `fable` subagents.
- Do not touch out-of-scope files.
- Do not report success without pasting the actual command output that proves it.

## Final report format

1. **Files changed** — absolute paths.
2. **Tests added**, by name, each with the red→green evidence (what failed before, what passes now).
3. **Final command output**, verbatim, from the required commands above.
4. **Deviations** from the brief, and why.
5. **Anything that could change translation OUTPUT** — prompt text, model params, glossary logic,
   ordering of tool calls the agent loop makes — flag explicitly even if it seems minor; this repo
   treats output-affecting changes as high-stakes and wants them called out, not buried in a diff.
6. **If blocked**: say exactly what is blocked and why, then finish everything else in the brief that
   isn't blocked. Don't stop the whole task because one part is stuck.
