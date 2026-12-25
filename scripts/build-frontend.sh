#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"

FE_DIR=""
TAG=""
PUSH="false"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) ENV_FILE="$2"; shift 2 ;;
    --push) PUSH="true"; shift ;;
    --dry-run) DRY_RUN="true"; shift ;;
    *)
      if [[ -z "${FE_DIR}" ]]; then FE_DIR="$1"; elif [[ -z "${TAG}" ]]; then TAG="$1"; else die "unexpected argument $1"; fi
      shift ;;
  esac
done
[[ -n "${FE_DIR}" && -n "${TAG}" ]] || die "usage: build-frontend.sh <frontend-repo-dir> <tag> [--env-file <file>] [--push] [--dry-run]"
[[ -f "${FE_DIR}/Dockerfile" ]] || die "${FE_DIR} has no Dockerfile"
for name in IMAGE_REGISTRY API_DOMAIN BACKOFFICE_DOMAIN NOTIFY_DOMAIN; do
  [[ -n "$(env_value "${name}")" ]] || die "${name} is not set in ${ENV_FILE}"
done

IMAGE="$(env_value IMAGE_REGISTRY)/frontend:${TAG}"
run docker build --platform "${BUILD_PLATFORM:-linux/amd64}" \
  --build-arg "NEXT_PUBLIC_API_BASE_URL=https://$(env_value API_DOMAIN)/api/v1" \
  --build-arg "NEXT_PUBLIC_BACKOFFICE_API_BASE_URL=https://$(env_value BACKOFFICE_DOMAIN)/api/v1" \
  --build-arg "NEXT_PUBLIC_NOTIFICATION_API_BASE_URL=https://$(env_value NOTIFY_DOMAIN)" \
  --build-arg "NEXT_PUBLIC_MOCK_MODE=false" \
  -t "${IMAGE}" "${FE_DIR}"
[[ "${PUSH}" != "true" ]] || run docker push "${IMAGE}"
