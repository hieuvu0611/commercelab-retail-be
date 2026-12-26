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
FRONTEND="$(release_value previous FRONTEND_TAG)"
CURRENT_TAG="$(release_value current IMAGE_TAG)"
CURRENT_FRONTEND="$(release_value current FRONTEND_TAG)"
[[ -n "${TAG}" ]] || die "no previous release is recorded in ${STATE_DIR}"
if frontend_is_external; then
  FRONTEND=""
else
  FRONTEND="${FRONTEND:-${CURRENT_FRONTEND}}"
fi

echo "==> Rolling back from ${CURRENT_TAG} to ${TAG} (frontend ${FRONTEND:-hosted elsewhere}); database migrations are not reverted"
if switch_release "${TAG}" "${FRONTEND}" && verify_release; then
  write_release current "${TAG}" "${FRONTEND}"
  write_release previous "${CURRENT_TAG}" "${CURRENT_FRONTEND}"
  echo "==> Running ${TAG}"
  exit 0
fi
die "rollback to ${TAG} is not healthy"
