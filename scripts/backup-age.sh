#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"

OUT=""
MAX_HOURS=26
while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) ENV_FILE="$2"; shift 2 ;;
    --out) OUT="$2"; shift 2 ;;
    --max-hours) MAX_HOURS="$2"; shift 2 ;;
    *) echo "Usage: backup-age.sh [--out <dir>] [--max-hours <n>] [--env-file <file>]" >&2; exit 2 ;;
  esac
done
OUT="${OUT:-$(env_value BACKUP_DIR)}"
OUT="${OUT:-${REPO_DIR}/backups}"

newest="$(ls -1 "${OUT}" 2>/dev/null | grep -E '^[0-9]{8}T[0-9]{6}Z$' | tail -n 1 || true)"
[[ -n "${newest}" ]] || die "FAIL no backup found in ${OUT}"
created="$(sed -n 's/^createdEpoch=//p' "${OUT}/${newest}/manifest")"
[[ "${created}" =~ ^[0-9]+$ ]] || die "FAIL ${OUT}/${newest} has no creation time"
hours=$((($(date +%s) - created) / 3600))
[[ "${hours}" -lt "${MAX_HOURS}" ]] || die "FAIL last backup ${newest} is ${hours}h old (limit ${MAX_HOURS}h)"
echo "PASS last backup ${newest} is ${hours}h old"
