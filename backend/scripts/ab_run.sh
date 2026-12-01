#!/usr/bin/env bash
# ab_run.sh — produce one A/B translation run (champion or challenger baseline).
#
# Usage: backend/scripts/ab_run.sh <out_dir> <n_chapters> [fixture]
#   out_dir      where the harness writes (e.g. backend/ab_runs/champion_418124f_fcia10)
#   n_chapters   how many fixture chapters to translate (baseline: 10)
#   fixture      testdata/e2e/<fixture>, default "fcia"
#
# The agent endpoint values are pulled from the LIVE DB at run time
# (llm_endpoints row "deepseek-flash") — no API key is ever written into the repo.
# The log is written to <out_dir>/run.log with API keys redacted: "sk-…"
# (OpenAI/DeepSeek), "<32 hex>.<16 alnum>" (Zhipu/z.ai, used by GLM variants
# via E2E_AB_VARIANTS + api_key_env) and a bare 32-char alphanumeric token
# (DeepInfra — its keys carry no prefix at all, so nothing but the shape
# identifies them).
#
# It always runs the code of the tree this script lives in, so a challenger run
# must be started from the challenger worktree's own copy of the script.
set -euo pipefail

OUT=${1:?usage: ab_run.sh <out_dir> <n_chapters> [fixture]}
N=${2:?usage: ab_run.sh <out_dir> <n_chapters> [fixture]}
FIXTURE=${3:-fcia}

BACKEND=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
mkdir -p "$OUT"
OUT=$(cd "$OUT" && pwd)

# --- DB (main repo cfg/cfg.yaml is gitignored; these are the dev-box defaults) ---
PGHOST=${PGHOST:-localhost}
PGPORT=${PGPORT:-5434}
PGUSER=${PGUSER:-llm_translator}
PGDATABASE=${PGDATABASE:-llm_translator_v2}
export PGPASSWORD=${PGPASSWORD:-llm_translator}
q() { psql -h "$PGHOST" -p "$PGPORT" -U "$PGUSER" -d "$PGDATABASE" -Atc "$1"; }

row=$(q "select base_url||'|'||api_key_encrypted||'|'||model_name||'|'||max_output_tokens||'|'||api_type from llm_endpoints where name='deepseek-flash'")
[ -n "$row" ] || { echo "no llm_endpoints row named deepseek-flash" >&2; exit 1; }
IFS='|' read -r BASE KEY MODEL MAXT APITYPE <<<"$row"

export E2E_AGENT_BASE_URL="$BASE"
export E2E_AGENT_API_KEY="$KEY"
export E2E_AGENT_MODEL="$MODEL"
export E2E_AGENT_MAX_OUTPUT_TOKENS="$MAXT"
export E2E_AGENT_API_TYPE="$APITYPE"

# Optional MT endpoint (row "qwen-mt-flash") for hybrid-flow variants
# ({"name":{"flow":"hybrid","options":{...}}}; add "mt_model":"qwen-mt-plus" to
# override the MT model of that variant). Every variant object is decoded
# strictly (B-66): an unknown key fails the run, and a variant WITHOUT an
# "options" key is fine but must not be a bare options object.
# Exported only when the row exists.
mtrow=$(q "select base_url||'|'||api_key_encrypted||'|'||model_name||'|'||max_output_tokens from llm_endpoints where name='qwen-mt-flash'")
if [ -n "$mtrow" ]; then
  IFS='|' read -r MTBASE MTKEY MTMODEL MTMAXT <<<"$mtrow"
  export E2E_MT_BASE_URL="$MTBASE" E2E_MT_API_KEY="$MTKEY" E2E_MT_MODEL="$MTMODEL" E2E_MT_MAX_OUTPUT_TOKENS="$MTMAXT"
fi

# Single variant: the champion config (reasoning effort "low", §3.12).
export E2E_AB_VARIANTS=${E2E_AB_VARIANTS:-'{"flash_low":{"options":{"reasoning":{"effort":"low"}}}}'}
export E2E_AB_OUT="$OUT"
export E2E_AB_CHAPTERS="$N"
export E2E_FIXTURE="$FIXTURE"

echo "backend : $BACKEND"
echo "out     : $OUT"
echo "fixture : $FIXTURE, chapters: $N"
echo "model   : $MODEL ($APITYPE, max_out=$MAXT)"

# Wall-clock ceiling for the whole run. Slow providers need more than the
# DeepSeek baseline's 16 min (z.ai GLM-5.3-Flash outputs ~49 tok/s vs 122).
TEST_TIMEOUT=${AB_TEST_TIMEOUT:-90m}

cd "$BACKEND"
go test -tags e2e ./internal/e2e/ -run '^TestABThinking$' -v -timeout "$TEST_TIMEOUT" 2>&1 \
  | sed -E 's/sk-[A-Za-z0-9_.-]*/sk-REDACTED/g; s/[0-9a-fA-F]{32}\.[A-Za-z0-9]{16}/ZAI-KEY-REDACTED/g; s/\b[A-Za-z0-9]{32}\b/BARE-KEY-REDACTED/g' \
  | tee "$OUT/run.log"
