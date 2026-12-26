#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"

usage() {
  echo "Usage: deploy.sh <image-tag> [--build] [--skip-backup] [--env-file <file>] [--dry-run]"
}

TAG=""
BUILD="false"
SKIP_BACKUP="false"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --build) BUILD="true"; shift ;;
    --skip-backup) SKIP_BACKUP="true"; shift ;;
    --env-file) ENV_FILE="$2"; shift 2 ;;
    --dry-run) DRY_RUN="true"; shift ;;
    -h|--help) usage; exit 0 ;;
    -*) usage >&2; exit 2 ;;
    *) [[ -z "${TAG}" ]] || { usage >&2; exit 2; }; TAG="$1"; shift ;;
  esac
done
[[ -n "${TAG}" ]] || { usage >&2; exit 2; }
[[ "${TAG}" =~ ^[A-Za-z0-9_][A-Za-z0-9._-]*$ && "${TAG}" != "latest" ]] || die "the image tag must be an explicit version, not '${TAG}'"
[[ -f "${ENV_FILE}" ]] || die "missing ${ENV_FILE}; copy .env.production.example and fill it in"

PREVIOUS_TAG="$(release_value current IMAGE_TAG)"
export IMAGE_TAG="${TAG}"

echo "==> Getting images for ${TAG}"
if [[ "${BUILD}" == "true" ]]; then
  for service in migrate ${APP_SERVICES}; do
    COMPOSE_PARALLEL_LIMIT=1 compose build "${service}"
  done
else
  compose pull migrate ${APP_SERVICES}
fi

echo "==> Preflight"
run "${PREFLIGHT_COMMAND:-${REPO_DIR}/scripts/preflight.sh}" --env-file "${ENV_FILE}" --image "$(env_value IMAGE_REGISTRY)/db-migrate:${TAG}" ||
  die "preflight failed; nothing was changed"

echo "==> Starting data stores"
compose up -d --no-build --wait --wait-timeout 300 ${INFRA_SERVICES}

if [[ -n "${PREVIOUS_TAG}" && "${SKIP_BACKUP}" != "true" ]]; then
  echo "==> Backup before migrating"
  run "${BACKUP_COMMAND:-${REPO_DIR}/scripts/backup.sh}" --env-file "${ENV_FILE}" || die "backup failed; the running release was not changed"
fi

echo "==> Migrating"
compose run --rm --no-deps migrate || die "migration failed; the running release was not switched"

echo "==> Switching to ${TAG}"
if switch_release "${TAG}" && verify_release; then
  if [[ -n "${PREVIOUS_TAG}" && "${PREVIOUS_TAG}" != "${TAG}" ]]; then
    write_release previous "${PREVIOUS_TAG}"
  fi
  write_release current "${TAG}"
  echo "==> Deployed ${TAG}"
  run "${TOPOLOGY_COMMAND:-${REPO_DIR}/scripts/topology.py}" --project "$(project_name)" --expect-version "${TAG}" ||
    echo "WARNING: the instances above do not all match ${TAG}" >&2
  exit 0
fi

echo "==> Release ${TAG} is not healthy" >&2
[[ -n "${PREVIOUS_TAG}" ]] || die "first deployment, nothing to roll back to; inspect with scripts/prod-compose.sh logs"
echo "==> Rolling back to ${PREVIOUS_TAG}; database migrations are not reverted" >&2
if switch_release "${PREVIOUS_TAG}" && verify_release; then
  die "deployment of ${TAG} failed and ${PREVIOUS_TAG} is running again"
fi
die "deployment of ${TAG} failed AND the rollback to ${PREVIOUS_TAG} is not healthy; act now"
