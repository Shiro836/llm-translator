#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."

CGO_LDFLAGS="-L$(pwd)/lib" go build -tags ORT -o server ./cmd/server/

echo "built: $(pwd)/server"
