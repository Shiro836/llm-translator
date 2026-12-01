# A/B runbook — champion vs challenger

Every change that can affect translation output (prompts, tools, agent loop, chunking,
glossary rules, client/dialect behaviour) must be judged **blind** against the current
code and ships only if it scores **>= champion**.

- **Champion** = the code at the commit the current baseline was produced from.
- **Challenger** = the changed tree.
- Both runs use the **same model, same endpoint, same config, same fixture, same chapters**.
  The only difference is the code.

Run outputs live in `backend/ab_runs/` (gitignored). Results are recorded in `docs/STATE.md`.

Current **hybrid** champion baseline: `backend/ab_runs/hybrid_challenger_scopedterms_fcia10/` variant `hybrid_flash` (scoped terms + domains, shipped 2026-08-19; beat `hybrid_champion_7ee81bf_fcia10` 176 vs 166 /240 on the 6 shared chapters).

Current champion baseline: **`backend/ab_runs/challenger_1227128_forms_fcia10/`** (commit `1227128`, §3.18 shipped 2026-08-18;
previous: `champion_418124f_fcia10`, commit `418124f`,
fixture `fcia`, chapters 1–10, variant `flash_low`).

---

## 1. Producing a run

Script: `backend/scripts/ab_run.sh <out_dir> <n_chapters> [fixture]`

It pulls the agent endpoint from the **live DB** (`llm_endpoints` row `deepseek-flash`, renamed from `deepseek-beta` 2026-09-22:
base_url, api_key_encrypted, model_name, max_output_tokens, api_type) at run time, so no
API key ever lands in the repo. It redacts `sk-…` from the log and tees to
`<out_dir>/run.log`.

The script runs the backend of the tree **it lives in** (`dirname $0/..`). That is the whole
point: to run a challenger you start the challenger tree's own copy of the script.

### Champion baseline

```bash
cd <champion tree>/backend
./scripts/ab_run.sh /home/forsen/repos/llm_translator/backend/ab_runs/champion_<sha>_fcia10 10 fcia
```

### Challenger

```bash
cd <challenger worktree>/backend
./scripts/ab_run.sh /home/forsen/repos/llm_translator/backend/ab_runs/challenger_<topic>_fcia10 10 fcia
```

Standing baseline parameters (do not vary them between champion and challenger):

| knob | value |
|---|---|
| fixture | `E2E_FIXTURE=fcia` (家族修仙：我以子嗣登仙, name-heavy, 20 CN + 20 human RU chapters) |
| chapters | 1–10 (`E2E_AB_CHAPTERS=10`) |
| variant | single: `flash_low` = `{"flash_low":{"options":{"reasoning":{"effort":"low"}}}}` |
| endpoint | DB row `deepseek-flash` (was `deepseek-beta` until 2026-09-22) — DeepSeek `deepseek-flash` (V4.1), api_type `deepseek` (→ Responses API, §3.12), `max_output_tokens=32768`, row options `{"reasoning":{"effort":"none"}}` — NOT read by the harness: each variant's `options` become the test endpoint's options verbatim (`ab_test.go`), so the default `flash_low` variant still means effort `low`, which on V4.1 is full thinking (STATE 2026-09-17) |
| out | `backend/ab_runs/<name>` |

Cost/time per run (measured on the 418124f baseline): **10 chapters, 983 s wall
(16 min), 598 479 total tokens, 122 tool calls, 67 glossary entries at the end**.
Per chapter it climbs from ~30k tokens (ch.1, empty glossary) to ~60–90k (ch.8–10), because
the agent searches a bigger glossary. Budget ~600k tokens per run, so a champion/challenger
pair costs ~1.2M.

The harness runs only `translate_chapter` — no `check_quality` job is chained, so there are
no `quality_flags` in the output. Structural sanity has to be eyeballed from the dumps
(paragraph counts vs the source, see below).

### What the harness writes

`TestABThinking` (`backend/internal/e2e/ab_test.go`) creates one endpoint + one translated
book per variant, translates chapters **sequentially** (so the glossary accumulates the way
it does in production) and dumps:

```
<out_dir>/
  run.log                # full go test -v log, sk-… redacted
  summary.json           # {variant: [{ordinal, title, seconds, usage{...}, tool_calls,
                         #             glossary_entries_after, error?}, ...]}
  flash_low/
    001.txt … 010.txt    # translated title + blank line + plain text of the chapter
    glossary.txt         # final auto-glossary: "原文 → перевод [category] sg:forms pl:forms"
```

A chapter that failed has an `error` in `summary.json` and **no** `NNN.txt`. Any missing
file invalidates the run — rerun before judging.

### Cheap sanity checks before judging

- 10 of 10 `NNN.txt` present, `fails=0` in the last log line.
- Non-empty line count per output file vs the CN source file (both start with a title line):
  the champion baseline came out exact on 7 of 10 chapters and within ±4 on the rest. A file
  with markedly fewer paragraphs than its source is summarising — do not judge, investigate.
- No CJK left in the output: `grep -Pc '[\x{4e00}-\x{9fff}]' flash_low/0*.txt` must be 0
  everywhere.
- No markup/meta leakage (`<tag`, `{{`, `TODO`, `chunk`, …).
- `glossary.txt`: no entry whose RU side is empty or identical to the CN term.

### Prerequisites

Docker (Postgres via testcontainers), `psql` on PATH, and the dev DB reachable at
`localhost:5434` (override with `PGHOST/PGPORT/PGUSER/PGDATABASE/PGPASSWORD`).

Note: `backend/internal/quality/coverage.go` is accidentally matched by the root
`.gitignore` rule `coverage.*` and is therefore untracked. A fresh worktree will not build
(`internal/quality: no non-test Go files`) until that one file is copied in from the main
checkout. Fix the ignore rule, or copy the file before running a challenger.

---

## 2. Judging

Judging is **blind and pairwise**: champion vs challenger, per chapter, labels randomised.

### Layout to build

For each chapter N in 1..10 create a directory containing exactly:

```
judge/chNN/
  original_cn.txt          # backend/testdata/e2e/fcia/cn/NNN.txt
  reference_human_ru.txt   # backend/testdata/e2e/fcia/ru/NNN.txt
  candidate_W.txt          # champion or challenger — RANDOM per chapter
  candidate_X.txt          # the other one
judge/key.json             # hidden from judges: {"1":{"W":"champion","X":"challenger"}, ...}
```

Randomise W/X **independently per chapter** (a coin flip each) and never put the mapping
inside a chapter directory — the judge must not be able to see it.

### Per-chapter judge

One **Sonnet** subagent per chapter (they run in parallel), given the chapter directory and
`docs/ab/PROMPT.md` verbatim. The judge reads all four files and returns only the JSON the
prompt specifies: accuracy / fluency / names_terms / structure, each 1–10, plus up to three
quoted errors, a `compression` flag, and a ranking of the two candidates.

Per chapter each candidate therefore scores **/40**. Sum over 10 chapters and de-anonymise
with `key.json`:

- **totals /400** per side, and mean **/40** per chapter;
- **win/loss/tie count** over the 10 per-chapter rankings;
- per-dimension totals (accuracy, fluency, names_terms, structure) — useful to see *where* a
  change moved the needle;
- any chapter where a judge set `compression: true` is a **hard fail** for that side
  regardless of score (summarising instead of translating).

### Glossary judge

One extra Sonnet judge compares the two `glossary.txt` dumps (again shuffled into
`glossary_W.txt` / `glossary_X.txt` with its own hidden mapping), scoring 1–10 on:
coverage (are the chapter's real proper nouns/techniques there?), transliteration
(Palladius, sensible RU forms), forms (singular/plural form lists usable for annotation),
categories (correct entry category), noise (junk/common-word entries — lower is worse), and
returning a ranking. The glossary is continuity infrastructure, so a challenger that wins on
text but clearly degrades the glossary is not a win.

### Decision rule

Ship the challenger only if it is **>= champion**.

**Noise caveat.** Both sides run the same model at the same config, and the agent is
non-deterministic (sampling, tool-call ordering, glossary state divergence). Run-to-run
variance is real: over 10 chapters, a difference of **less than ~1 point per 40** (i.e.
< ~10 points on the /400 total) is **noise, not a result**. Treat such a gap as a tie and
decide on the qualitative judge comments, the per-dimension breakdown, and the win/loss
count instead — or extend to 20 chapters if the change is worth the money. A ranking split
of 6–4 is likewise noise; 8–2 or better is a signal.

---

## 3. Recording

Append one entry to `docs/STATE.md` (append-only) for every run and every judged pair:
what was compared, the two commits, the run directories, totals /400 and per-dimension
deltas, the verdict, and whether the change shipped. Keep the raw run directories in
`backend/ab_runs/` until at least the next baseline is produced.
