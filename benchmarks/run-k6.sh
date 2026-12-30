#!/usr/bin/env bash
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
MODE="${1:-burst}"
OUT_DIR="${SCRIPT_DIR}/results"
mkdir -p "${OUT_DIR}"
TS="$(date -u +%Y%m%dT%H%M%SZ)"
case "${MODE}" in
  burst) SCRIPT="${SCRIPT_DIR}/k6-burst.js" ;;
  capacity) SCRIPT="${SCRIPT_DIR}/k6-capacity.js" ;;
  *) echo "usage: $0 [burst|capacity]" >&2; exit 2 ;;
esac
command -v k6 >/dev/null || { echo "k6 is not installed (https://grafana.com/docs/k6/latest/set-up/install-k6/)" >&2; exit 2; }
exec k6 run --summary-export "${OUT_DIR}/k6-${MODE}-${TS}.json" "${SCRIPT}"
