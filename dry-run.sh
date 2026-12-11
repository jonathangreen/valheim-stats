#!/bin/zsh
# Replay a saved Valheim log and print the Discord posts it would have made. Never posts.
#   ... | ./dry-run.sh              # everything
#   ... | ./dry-run.sh 2026-12-05   # just lines starting with that date/time prefix
# Optional env: SEED=path/to/seed-deaths.tsv, JOIN_ADDRESS=host:port, TZ (default America/Halifax).
# Example: ssh myserver zcat /path/to/valheim.log.gz | SEED=~/seed-deaths.tsv ./dry-run.sh
set -e
seed=${SEED:+${SEED:A}}
cd "${0:A:h}"
db=$(mktemp -d)/dry.db
export TZ=${TZ:-America/Halifax} JOIN_ADDRESS=${JOIN_ADDRESS:-}
go build -o "${db:h}/valheim-stats" .
[[ -n $seed ]] && "${db:h}/valheim-stats" seed -db "$db" "$seed" 2>/dev/null
# keep a post's indented continuation lines with it
"${db:h}/valheim-stats" replay -db "$db" <&0 2>/dev/null |
  awk -v p="${1:-}" '/^ / { if (keep) print; next } { keep = (index($0, p) == 1); if (keep) print }'
echo
"${db:h}/valheim-stats" report -db "$db"
rm -rf "${db:h}"
