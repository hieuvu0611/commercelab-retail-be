#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) ENV_FILE="$2"; shift 2 ;;
    --dry-run) DRY_RUN="true"; shift ;;
    *) echo "Usage: rollback.sh [--env-file <file>] [--dry-run]" >&2; exit 2 ;;
  esac
done
[[ -f "${ENV_FILE}" ]] || die "missing ${ENV_FILE}"

TAG="$(release_value previous IMAGE_TAG)"
CURRENT_TAG="$(release_value current IMAGE_TAG)"
[[ -n "${TAG}" ]] || die "no previous release is recorded in ${STATE_DIR}"

echo "==> Rolling back from ${CURRENT_TAG} to ${TAG}; database migrations are not reverted"
if switch_release "${TAG}" && verify_release; then
  write_release current "${TAG}"
  write_release previous "${CURRENT_TAG}"
  echo "==> Running ${TAG}"
  exit 0
fi
die "rollback to ${TAG} is not healthy"
