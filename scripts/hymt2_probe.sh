#!/usr/bin/env bash
# Probe a local Hy-MT2 server (vLLM/SGLang, OpenAI-compatible) with one chapter and a terms list,
# using the model's official terminology-intervention prompt. See docs/hymt2/SETUP.md.
#
#   scripts/hymt2_probe.sh <base_url> <model> <chapter.txt> [terms.tsv] [target_lang]
#   e.g. scripts/hymt2_probe.sh http://127.0.0.1:8011 hy-mt2-7b backend/testdata/e2e/fcia/cn/008.txt
set -euo pipefail
BASE=${1:?base url, e.g. http://127.0.0.1:8011}
MODEL=${2:?served model name}
CHAPTER=${3:?chapter file}
TERMS=${4:-$(dirname "$0")/../docs/hymt2/terms.fcia.tsv}
TARGET=${5:-Russian}
OUT=/tmp/hymt2; mkdir -p "$OUT"
command -v jq >/dev/null || { echo "jq required"; exit 1; }

# Official Hy-MT2 terminology template (English variant), no system prompt.
PROMPT=$(python3 - "$CHAPTER" "$TERMS" "$TARGET" <<'PY'
import sys
chapter, terms, target = sys.argv[1:4]
lines = ["Reference the following translations:"]
for ln in open(terms, encoding="utf-8"):
    ln = ln.rstrip("\n")
    if not ln or ln.startswith("#"): continue
    src, tgt = ln.split("\t", 1)
    lines.append(f"{src} translates to {tgt}")
lines.append("")
lines.append(f"Translate the following text into {target}. Note that you must ONLY output the translated result without any additional explanation:")
lines.append("")
lines.append(open(chapter, encoding="utf-8").read().strip())
print("\n".join(lines))
PY
)

REQ=$(jq -n --arg m "$MODEL" --arg p "$PROMPT" '{
  model: $m,
  messages: [{role:"user", content:$p}],
  temperature: 0.7, top_p: 0.6, top_k: 20, repetition_penalty: 1.05,
  max_tokens: 8192, stream: false }')

START=$(date +%s.%N)
RESP=$(curl -sS "$BASE/v1/chat/completions" -H 'Content-Type: application/json' -d "$REQ")
END=$(date +%s.%N)

echo "$RESP" | jq -r '.error // empty' | sed '/^$/d' && { if echo "$RESP" | jq -e .error >/dev/null 2>&1; then echo "$RESP"; exit 1; fi; }
TEXT=$(echo "$RESP" | jq -r '.choices[0].message.content')
NAME=$(basename "$CHAPTER" .txt)
printf '%s\n' "$TEXT" > "$OUT/$NAME.hymt2.ru.txt"

echo "== usage:         $(echo "$RESP" | jq -c '.usage')"
echo "== finish_reason: $(echo "$RESP" | jq -r '.choices[0].finish_reason')"
echo "== seconds:       $(python3 -c "print(round($END-$START,1))")"
echo "== paragraphs:    source=$(grep -c . "$CHAPTER")  output=$(grep -c . "$OUT/$NAME.hymt2.ru.txt")"
echo "== CJK left:      $(grep -Po '[\x{4e00}-\x{9fff}]' "$OUT/$NAME.hymt2.ru.txt" | wc -l)"
echo "== terms hit:"
while IFS=$'\t' read -r src tgt; do
  [ -z "$src" ] && continue
  # first word of the target, case-insensitive — the model may decline it
  w=$(echo "$tgt" | awk '{print $1}'); [ ${#w} -gt 5 ] && w=${w::-2}   # crude stem so declined forms count
  n=$(grep -oi -- "$w" "$OUT/$NAME.hymt2.ru.txt" | wc -l || true)
  printf '   %-12s %-40s ~%s\n' "$src" "$tgt" "$n"
done < "$TERMS"
echo "== output: $OUT/$NAME.hymt2.ru.txt"
