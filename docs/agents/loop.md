# Orchestrator Playbook

Source of truth for repo rules: `/home/forsen/repos/llm_translator/CLAUDE.md`. This file only covers
orchestration mechanics — how the top-level agent (Fable) runs the loop, delegates to Opus workers,
and avoids wasting turns.

Fable orchestrates. Fable never runs Fable subagents. Fable delegates implementation to Opus workers.
Opus workers may only spawn Sonnet/Haiku subagents of their own (see `worker.md`, which every worker
brief must paste in full).

## 1. Decomposition

- **Do it inline** when the change is a one-file, describable-in-one-sentence diff (typo, log line,
  single-function fix) — spinning up a worker costs a fresh-context re-read of CLAUDE.md and the
  relevant files for no benefit. Anthropic's own guidance: "if you could describe the diff in one
  sentence, skip the plan" — same logic applies to skipping delegation.
  [Best practices for Claude Code](https://code.claude.com/docs/en/best-practices)
- **Delegate** when the task: touches files you haven't read yet, needs a red→green test cycle,
  spans multiple packages, or is independent enough to run while you do something else.
- **Size each subagent task so it fits one focused brief**: one bug, one feature slice, one
  investigation question. Anthropic's multi-agent research writeup found that vague top-level asks
  ("research the semiconductor shortage") cause subagents to duplicate or miss work; the fix was
  always more specific task boundaries from the orchestrator, not smarter subagents.
  [Building multi-agent research systems](https://www.anthropic.com/engineering/multi-agent-research-system)
- **Parallel vs sequential**: parallelize only tasks with disjoint file sets and disjoint doc
  sections. If two tasks would both edit `docs/PLANS.md` or the same `.go` file, serialize them or
  split the doc edit into a single follow-up step done by you, not both agents.
- **Never let two agents edit the same files** at once. Before launching parallel workers, write
  down (in your own head/scratch, not necessarily a file) which files/dirs each one owns. State it
  explicitly in each brief: "You own X, Y. Do not touch Z — another agent is editing it."
- **Git worktrees for isolation**: when parallel workers need to build/test independently (e.g. two
  competing implementations, or a large refactor you want isolated from the main tree), use
  `isolation: "worktree"` on the Agent call — Claude Code creates a fresh worktree, names it, and
  cleans it up automatically if no changes were made.
  [Run parallel sessions with worktrees](https://code.claude.com/docs/en/worktrees)
  Never commit a worktree directory into the main tree; never leave a stale worktree around — if the
  agent's result mentions a worktree path/branch, decide immediately whether to merge it or discard
  it via a normal `git worktree remove`, don't leave it dangling for a later session to trip over.
- **Verify subagent claims yourself before reporting to the user.** A worker's final report describes
  what it *intended* to do, not necessarily what it did. Before you relay "done" upward:
  - `go build ./... && go vet ./... && go test -count=1 ./...` yourself (or read the exact final
    lines the worker pasted — don't take a prose summary as proof).
  - `grep`/`Read` the actual diff for anything the brief said NOT to touch.
  - Check `git status` / `git diff --stat` for surprise files.
  - If the worker claims a test went red→green, look for the named test in the file — a brief
    mention with no test name is a red flag.

## 2. Briefing a worker

A subagent's context starts **fresh** — it inherits nothing but the prompt string you send it (plus
project `CLAUDE.md`, its own system prompt, and whatever skills/tools you gave it). It never sees
your conversation history or tool results.
[Subagents in the SDK — "What subagents inherit"](https://code.claude.com/docs/en/agent-sdk/subagents)

A good brief includes, in this order:

1. **Paste `worker.md` verbatim at the top.** Every Opus worker brief starts with the shared
   preamble — don't paraphrase it, don't summarize it, paste the file contents.
2. **Context**: what you're trying to accomplish and why, what's already been tried/ruled out, which
   other agents are running in parallel and what they own.
3. **The user's actual requirements, verbatim**, when the task originated from a user ask — do not
   paraphrase their words away. Summarizing loses constraints the user cared about.
4. **Hard constraints**: exact files/lines to change, files to leave alone, no-fallback/no-swallowed-
   error/squirrel-only rules (from CLAUDE.md — repeated here because the worker's copy of `worker.md`
   only tells it to *read* CLAUDE.md, not what's in it), model limits for its own subagents
   (Sonnet/Haiku only).
5. **Acceptance criteria**: the literal condition that makes this "done" — a named test passing, a
   command's final lines, a specific behavior change. Not "make it work."
6. **Exact commands** to run for verification (build/vet/test, `-tags integration` if storage is
   touched), and explicitly: **no e2e** unless you say so (e2e costs real money).
7. **Report format**: what you want back — files changed, test names with red→green evidence, final
   command output verbatim, deviations, anything that could change translation OUTPUT. Tell it to
   report failures verbatim, not softened.
8. **What NOT to do**: don't commit, don't deploy, don't touch file X, don't invent fallback logic,
   don't spawn opus/fable subagents.
9. **How to wait / how long-running work should be run** — see §3. If the task involves anything
   that takes more than a couple minutes (integration tests with testcontainers, e2e runs, long
   builds), tell the worker explicitly to detach and use one blocking wait, not a poll loop.
10. **Docs to update**: name `docs/PLANS.md` (add a `B-n` row before fixing any newly found bug) and
    `docs/STATE.md` (append-only entry) explicitly if the task should touch them.

## 3. Waiting / long-running work — the actual pain point

This is the thing that burns turns and tokens if done wrong. Rules, non-negotiable:

- **Start long/background processes DETACHED** so they survive the agent (or its parent) being
  stopped: `setsid nohup <cmd> > /path/to/log 2>&1 &`, then immediately capture the PID
  (`echo $! > /path/to/pid`). `nohup` alone only ignores SIGHUP and keeps the process in the same
  session/process group; `setsid` creates a new session, fully detaching it from the controlling
  terminal, so it survives even if the whole shell is killed.
  [nohup vs setsid — process lifecycle](https://blog.margrop.net/en/post/setsid-daemon-process-survival/),
  [nohup or setsid to survive disconnect (IBM)](https://www.ibm.com/support/pages/nohup-or-setsid-keep-process-running-after-user-disconnect)
- **Waiting is ONE blocking call, never a poll loop.** Either:
  - a single shell command: `until <condition-that-checks-the-log-or-pid>; do sleep 30; done` with a
    long timeout, run as one Bash call (background or foreground as appropriate), or
  - a `Monitor` whose underlying command *exits on its own* when the job finishes (e.g. `wait $PID`,
    or a script that tails the log and exits on a terminal marker).
  Never write a loop where the *model* calls `echo .`, checks a status file, and returns control
  every few seconds — every one of those round-trips burns a full model turn for zero information.
  The user's own words: "are you fine waking up on every fart?" — no. A monitor should only wake the
  orchestrator on **terminal states or failures** (done/failed/crashed), not on every progress line.
  Claude Code's own background-task model works this way: background commands run async with unique
  IDs, output can be polled or streamed later, and the harness — not the model — does the polling.
  [Background Tasks in Claude Code](https://claudeguide.io/claude-code-background-tasks),
  [Interactive mode docs](https://code.claude.com/docs/en/interactive-mode)
- **Killing an agent kills its child processes.** If you stop an agent (or it gets stopped/times out)
  while it's running something in the foreground, that something dies with it. Hand off anything
  that must survive to a detached process (`setsid nohup … &`) *before* the agent that started it
  might be stopped.
- **Stop every Monitor and background shell before ending your turn.** They linger in `/tasks` and
  waste resources / confuse future sessions if left running. Use `TaskStop` on each one you (or a
  worker you're about to close out) created. This applies to you as orchestrator and is a required
  line item in every worker's final checklist too.

## 4. Cost/token discipline

- Use cheap models for mechanical work: pattern-matching greps, running commands, mechanical
  refactors, dumb data transforms → Sonnet or even Haiku, never Opus/Fable.
- Blind judges (evaluating A vs B output quality, e.g. translation quality comparisons) should run as
  Sonnet, not Opus/Fable — judgement of a fixed rubric doesn't need the top model, and using a
  different/cheaper model than the one that produced the output reduces self-preference bias risk.
  Randomize which side is "A"/"B" in the judge prompt to avoid positional bias, and never let the
  judge see which system produced which output.
  [Judge prompt engineering: reducing evaluation bias](https://www.statsig.com/perspectives/judgepromptengineeringbias)
- Don't re-derive facts a subagent already established — carry the conclusion forward in your own
  words in the next brief, don't make a new subagent re-read the same files to re-discover it.
- Don't re-read huge transcripts. Worker/task JSONL logs can overflow context if read whole; when you
  need to check on progress, read a **bounded slice**: `tail -c 4000 log`, or `grep -n "FAIL\|error"
  log`, never `cat` the whole thing.
- A fork (subagent_type: "fork") is free-ish because it shares your prompt cache and inherits your
  context — prefer it for "go figure this out and come back" work where the intermediate exploration
  isn't worth keeping in your own context, over spawning a fresh general-purpose agent that has to
  re-establish context from scratch.

## 5. Verification and honesty

- **Tests first, red→green, always** — for bugs and features alike (CLAUDE.md workflow rule). Before
  accepting a worker's "fixed", the worker's report must show the test failing *before* the fix and
  passing *after*. If it doesn't, ask for it before you report success upward.
- **Run the full suite yourself** at the end of a multi-worker sequence, don't just trust each
  worker's individual green — merges/interactions between changes can break things neither worker saw.
- **Exercise real behavior (e2e) before calling anything shipped** that touches translation quality
  or LLM-facing prompts — e2e costs money, so this is a deliberate, named step, not automatic, but
  skipping it and calling something "done" when only unit tests passed is dishonest.
- **Report failures verbatim.** Don't paraphrase a stack trace or a test failure into "there were some
  issues" — paste the actual failing output up the chain.
- **Champion/challenger discipline for anything that changes model OUTPUT** (prompts, translation
  logic, glossary annotation logic): never overwrite the old behavior blind. Run old vs new on the
  same inputs, diff the outputs, and only then decide. This mirrors the LLM-as-judge literature's
  emphasis on structured, blinded, side-by-side comparison rather than a single unblinded "does this
  look better" glance.
  [LLM-as-a-Judge guide — blind A/B setup](https://www.comet.com/site/blog/llm-as-a-judge/)

## 6. Docs sync and commit hygiene

- `docs/PLANS.md`: add a `B-n` row for every newly found bug **before** fixing it. This is a workflow
  rule, not optional bookkeeping — it's how the bug gets tracked if the fix gets interrupted.
- `docs/STATE.md`: **append-only**. Add an entry for every finding/decision/shipped change. Never
  edit or delete earlier entries, even if they turn out to be wrong — append a correction instead.
- Re-read both files immediately before appending (a worker running in parallel with you may have
  already appended something).
- No `Co-Authored-By` line in commits, ever (repo-specific override of Claude Code's default).
- Never commit a worktree directory or `.claude/worktrees/*` paths into the main tree.
- Before trusting `git add -A` to have picked up a new file, check it isn't silently swallowed by
  a `.gitignore` glob. Real incident (B-49, 2026-08-18): the root rule `coverage.*` matched
  `backend/internal/quality/coverage.go`; three commits did not build from a clean checkout and
  nobody noticed until a worktree-based baseline run failed. `git status --ignored <dir>` after
  adding files, and build from a fresh worktree before calling a commit shippable.

- Wait on a **PID** (`while kill -0 $PID 2>/dev/null; do sleep 30; done`) or a log sentinel
  (`until grep -q '^ok\|^FAIL' log; do sleep 30; done`) — never on `pgrep -f <pattern>` when your own
  waiting command line contains that pattern: it matches itself and never exits (happened 2026-08-18).

## 7. Anti-patterns seen in the wild

- **The busy-loop wait**: model calls a background command, then loops `sleep 5; check status; report
  nothing new; sleep 5; …` — burns a full turn per iteration for a job that takes 20 minutes. Fix:
  one blocking `until … ; do sleep 30; done`, or a Monitor filtered to terminal states only.
- **The orphaned background job**: agent starts a long job in the foreground of its own shell, then
  the agent (or its parent) gets stopped/times out, and the job dies with it. Fix: `setsid nohup … &`
  before anything that might outlive the agent's own lifetime.
- **The un-stopped Monitor**: session ends with 3 Monitors and 2 background shells still registered
  in `/tasks`, all pointed at processes that finished minutes ago. Fix: `TaskStop` everything you
  started before ending the turn.
- **The vague delegation**: "go investigate the auth system" with no scope → subagent reads 200 files
  and returns a wall of text, burning your context on the reply. Fix: scope the question narrowly
  (see Anthropic's own postmortem on this exact failure mode:
  [multi-agent research system](https://www.anthropic.com/engineering/multi-agent-research-system)).
- **The silent overwrite**: two parallel workers both edit `docs/STATE.md`, one appends, the other
  overwrites without re-reading first, losing the first entry. Fix: append-only re-read-then-append
  discipline, or serialize doc edits through you.
- **The trust-then-ship gap**: worker reports "tests pass" with no pasted output; orchestrator relays
  "done" to the user without ever running the command itself. Fix: always demand and check verbatim
  command output before reporting up.

## 8. Checklist before ending your turn

- [ ] Every Monitor and background shell you started this turn is stopped (`TaskStop`), unless it's
      intentionally left running detached for a future turn to check on (and you said so).
- [ ] Any subagent claim of "done"/"tests pass" has been checked against actual command output or a
      pasted verbatim log, not just prose.
- [ ] No two agents edited the same file/doc section without one of you reconciling it.
- [ ] `docs/PLANS.md` / `docs/STATE.md` updated if anything was found, decided, or shipped this turn.
- [ ] No worktree left dangling; nothing under a worktree path got committed to the main tree.
- [ ] `git status` checked for unexpected untracked/ignored files before any commit.
- [ ] If anything touched translation-affecting prompts/logic, a champion/challenger comparison ran
      (or you explicitly deferred it and said so).
- [ ] Cost sanity: no Opus/Fable spent on mechanical work that Sonnet/Haiku could have done.
