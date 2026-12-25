#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"

usage() {
  echo "Usage: $0 {local|staging|production} [--watch | scenario-id...]" >&2
  echo "Settings come from ${SCRIPT_DIR}/.env.<environment>, the file in RELIABILITY_CONFIG, or exported variables." >&2
  exit 2
}

environment="${1:-}"
case "${environment}" in
  local | staging | production) shift ;;
  *) usage ;;
esac

config="${RELIABILITY_CONFIG:-${SCRIPT_DIR}/.env.${environment}}"
if [[ -f "${config}" ]]; then
  set -a
  source "${config}"
  set +a
elif [[ -n "${RELIABILITY_CONFIG:-}" || -z "${RELIABILITY_URL:-}" ]]; then
  echo "No settings: ${config} does not exist" >&2
  usage
fi

[[ $# -gt 0 ]] || set -- all
exec python3 -B "${SCRIPT_DIR}/reliability.py" --environment "${environment}" "$@"
