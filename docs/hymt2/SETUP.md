# Hy-MT2 local test — replacing Qwen-MT in the hybrid flow (2026-08-19)

Why: Alibaba's `data_inspection_failed` filter is account-wide (not Qwen-MT-specific) and
deterministically refuses chapters with adult/violent content (fcia ch.8–10). Hy-MT2 is a
dedicated MT model we can run ourselves: no filter, no per-chapter cost, terminology prompt.
See `docs/STATE.md` 2026-08-19 "Qwen-MT alternatives survey" for the comparison.

## Facts (verified 2026-08-19 from github.com/Tencent-Hunyuan/Hy-MT2 + HF)

- License: **Apache-2.0**. Release 2026-05-21. 33 languages incl. Chinese, Korean, English, Russian.
- Models (HF): `tencent/Hy-MT2-1.8B`, `-1.8B-FP8`, `-1.8B-GGUF`, `tencent/Hy-MT2-7B`,
  `-7B-FP8`, `-7B-GGUF`, `tencent/Hy-MT2-30B-A3B`, `-30B-A3B-FP8`.
  Architecture `hunyuan_v1_dense` (7B), `max_position_embeddings` **262144**.
- **No system prompt.** Everything goes in the single user message. Language names in full words
  ("Russian", not "ru").
- Recommended sampling, 1.8B/7B: `temperature 0.7, top_p 0.6, top_k 20, repetition_penalty 1.05,
  max_tokens 4096` (raise `max_tokens` for a whole chapter — ~3–4k RU tokens; use 8192).
  30B-A3B: `temperature 0.7, top_p 1.0, top_k -1, repetition_penalty 1.0`.
- Prompt templates (verbatim, English variants):
  - Default:
    ```
    Translate the following text into {target_lang}. Note that you should only output the translated result without any additional explanation:

    {source_text}
    ```
  - **Terminology** (this is what replaces Qwen-MT `terms`):
    ```
    Reference the following translations:
    {src1} translates to {tgt1}
    {src2} translates to {tgt2}

    Translate the following text into {target_lang}. Note that you must ONLY output the translated result without any additional explanation:

    {source_text}
    ```
  - Style: `Please translate the following text into {target_lang}. Note that the translation style must strictly conform to [{target_style}]:`
  - Delimiters: `… You must retain the exact same number of delimiters in the translation. Strictly do not omit, escape, or translate these symbols, and pay close attention to their placement.`
- Serving: vLLM (`vllm serve tencent/Hy-MT2-7B-FP8`) / SGLang / transformers>=5.6.0. The README
  says "build vLLM from source" — try the latest release first; if `hunyuan_v1_dense` is unknown,
  build from source per the README. The GGUF files need llama.cpp with the STQ kernel
  (llama.cpp PR #22836) — check it is merged in your build before using GGUF.

## VRAM

7B-FP8 ≈ 8 GB weights + KV cache (a chapter is ~2.5k in / ~4k out tokens, tiny) → ~10–12 GB with
`--max-model-len 16384 --gpu-memory-utilization` sized to what is free. 1.8B-FP8 ≈ 2.5 GB. On the
dev box the 4090 had ~3.5 GB free on 2026-08-19 (ollama 24 GB, index-tts 12 GB, a vLLM 5 GB) —
free something or start with 1.8B.

## Run it

```bash
# 1. serve (pick a free port; never kill whatever sits on a busy one)
uv venv --python 3.12 ~/venvs/hymt2 && source ~/venvs/hymt2/bin/activate
uv pip install vllm            # if hunyuan_v1_dense is unsupported: build from source (README)
vllm serve tencent/Hy-MT2-7B-FP8 --port 8011 --max-model-len 16384 \
  --gpu-memory-utilization 0.25 --served-model-name hy-mt2-7b
# 1.8B instead:  vllm serve tencent/Hy-MT2-1.8B-FP8 --port 8011 --max-model-len 16384 --gpu-memory-utilization 0.08 --served-model-name hy-mt2-1.8b

# 2. probe with the Qwen-refused chapter + a few glossary terms (repo root)
scripts/hymt2_probe.sh http://127.0.0.1:8011 hy-mt2-7b backend/testdata/e2e/fcia/cn/008.txt
```

`scripts/hymt2_probe.sh` builds the terminology prompt from a small `terms` file (`src<TAB>tgt`
per line; default `docs/hymt2/terms.fcia.tsv`), sends one chat-completions request with the
recommended sampling, prints usage, paragraph counts (source vs output), and writes the Russian
to `<chapter>.hymt2.ru.txt` next to nothing in the repo — output goes to `/tmp/hymt2/`.

What to look at: (1) it must not refuse; (2) paragraph count ≈ source (fcia 008 has 86
non-empty lines); (3) the terms from the TSV appear, correctly declined; (4) no CJK left, no
explanation text; (5) tokens/s — a chapter should take well under a minute on a 4090.

## Next step once the probe looks sane

Wire an `MTClient` implementation for an OpenAI-compatible local server using the terminology
template (factory: `translator.DefaultMTFactory`; also `internal/server/pages.go` and
`internal/server/endpoints.go` construct `llmclient.NewQwenMT` directly — route them through the
factory; new `api_type`, e.g. `hy-mt2`), then the hybrid A/B per `docs/ab/RUNBOOK.md`:
challenger `{"flow":"hybrid","mt_model":"hy-mt2-7b",…}` vs the hybrid baseline
`backend/ab_runs/hybrid_challenger_scopedterms_fcia10/hybrid_flash` — this time ch.8–10 will exist.
