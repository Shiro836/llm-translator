#!/usr/bin/env bash
# db_backup.sh — dump the live DB (pg_dump custom format), verify it, keep the newest N.
#
# Usage: backend/scripts/db_backup.sh <cfg.yaml> <backup_dir> <keep>
#   cfg.yaml    the app config; the connection string is its `database.url`
#               (gitignored file, so no credential lives in this script or the unit)
#   backup_dir  where dumps go, e.g. /home/forsen/backups/llm_translator_v2/weekly
#               (only files named llm_translator_v2_*.dump in it are ever pruned)
#   keep        how many dumps to keep, newest first (>= 1)
#
# Run weekly by the llm-translator-v2-backup.timer systemd unit (scripts/systemd/).
# Restore: pg_restore -d <empty db url> --no-owner <file>.dump
set -euo pipefail

CFG=${1:?usage: db_backup.sh <cfg.yaml> <backup_dir> <keep>}
DIR=${2:?usage: db_backup.sh <cfg.yaml> <backup_dir> <keep>}
KEEP=${3:?usage: db_backup.sh <cfg.yaml> <backup_dir> <keep>}

[[ "$KEEP" =~ ^[1-9][0-9]*$ ]] || { echo "db_backup: keep must be a positive integer, got '$KEEP'" >&2; exit 1; }
[ -r "$CFG" ] || { echo "db_backup: cannot read config $CFG" >&2; exit 1; }

# database.url = the first `url:` key inside the top-level `database:` block.
URL=$(awk '
  /^[^[:space:]#]/ { in_db = ($0 ~ /^database:/) }
  in_db && /^[[:space:]]+url:/ { sub(/^[[:space:]]+url:[[:space:]]*/, ""); gsub(/^"|"$/, ""); print; exit }
' "$CFG")
[ -n "$URL" ] || { echo "db_backup: no database.url in $CFG" >&2; exit 1; }

# Dumps include llm_endpoints rows, i.e. API keys: owner-only files and directory.
umask 077
mkdir -p "$DIR"
chmod 700 "$DIR"
STAMP=$(date -u +%Y%m%d_%H%M%S)
OUT="$DIR/llm_translator_v2_${STAMP}.dump"
TMP="$OUT.partial"
trap 'rm -f "$TMP"' EXIT

pg_dump --format=custom --compress=9 --dbname="$URL" --file="$TMP" \
  || { echo "db_backup: pg_dump failed" >&2; exit 1; }
# A dump pg_restore cannot list is not a backup.
pg_restore --list "$TMP" >/dev/null \
  || { echo "db_backup: pg_restore --list rejected $TMP" >&2; exit 1; }
mv "$TMP" "$OUT"
echo "db_backup: wrote $OUT ($(du -h "$OUT" | cut -f1))"

# Prune only after the new dump is verified and in place.
mapfile -t old < <(ls -1t "$DIR"/llm_translator_v2_*.dump | tail -n +"$((KEEP + 1))")
for f in "${old[@]}"; do
  rm -- "$f"
  echo "db_backup: pruned $f"
done
