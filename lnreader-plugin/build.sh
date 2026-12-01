#!/usr/bin/env sh
# Builds the LNReader plugin and copies the artifact into the server's embedded
# static assets. Run from anywhere: ./lnreader-plugin/build.sh
set -eu

cd "$(dirname "$0")"

npm ci
npx tsc

DEST="../backend/internal/server/static/lnreader"
mkdir -p "$DEST"
cp dist/llm-translator.js "$DEST/llm-translator.js"

echo "built $DEST/llm-translator.js"
