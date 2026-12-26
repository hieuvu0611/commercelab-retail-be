#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) ENV_FILE="$2"; shift 2 ;;
    --dry-run) DRY_RUN="true"; shift ;;
    *) echo "Usage: load-demo-catalogue.sh [--env-file <file>] [--dry-run]" >&2; exit 2 ;;
  esac
done
[[ -f "${ENV_FILE}" ]] || die "missing ${ENV_FILE}"
[[ "$(env_value ALLOW_SIMULATED_PAYMENTS)" == "true" ]] ||
  die "demo data is only for a server that takes no real money; ALLOW_SIMULATED_PAYMENTS is not true"

IMAGE_TAG="$(release_value current IMAGE_TAG)"
FRONTEND_TAG="$(release_value current FRONTEND_TAG)"
[[ -n "${IMAGE_TAG}" ]] || die "no release is recorded in ${STATE_DIR}; deploy first"
export IMAGE_TAG FRONTEND_TAG

echo "==> Loading demo categories, products and prices"
compose run --rm --no-deps --entrypoint /app/seed migrate
echo "==> Loading demo opening stock"
compose run --rm --no-deps --entrypoint /app/seed-stock migrate
echo "==> Restarting the catalogue service so that search includes the new products"
roll_service catalog-pricing-service
echo "Demo catalogue loaded. No account was created."
