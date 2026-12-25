#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
export RPS=${1:-500} CLIENTS=${CLIENTS:-50}
duration=${2:-5m}
mkdir -p results
prefix="results/locust-$RPS-$(date +%s)"
if [[ -x .venv/bin/locust ]]; then locust=.venv/bin/locust; else locust=locust; fi
"$locust" -f tests/locustfile.py --headless -H "${BASE:-http://127.0.0.1:8080}" \
  -u "$CLIENTS" -r "$CLIENTS" -t "$duration" --csv "$prefix" --csv-full-history 2>&1 | tee "$prefix.log"
