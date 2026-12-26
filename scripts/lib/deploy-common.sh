REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
ENV_FILE="${ENV_FILE:-${REPO_DIR}/.env.production}"
STATE_DIR="${DEPLOY_STATE_DIR:-${REPO_DIR}/.deploy}"
DRY_RUN="${DRY_RUN:-false}"

source "$(dirname "${BASH_SOURCE[0]}")/rolling.sh"

INFRA_SERVICES="postgres mongodb redis object-storage redpanda opensearch clickhouse"
APP_SERVICES="api-gateway catalog-pricing-service inventory-warehouse-service order-checkout-service payment-service fulfillment-shipping-service ledger-reconciliation-service iam-auth-service backoffice-support-service notification-service"

die() {
  echo "ERROR: $*" >&2
  exit 1
}

env_value() {
  local name="$1" value="${!1:-}"
  if [[ -z "${value}" && -f "${ENV_FILE}" ]]; then
    value="$(sed -n "s/^${name}=//p" "${ENV_FILE}" | tail -n 1)"
    if [[ ${#value} -ge 2 ]] && [[ "${value}" == \"*\" || "${value}" == \'*\' ]]; then
      value="${value:1:${#value}-2}"
    fi
  fi
  printf '%s' "${value}"
}

run() {
  if [[ "${DRY_RUN}" == "true" ]]; then
    echo "DRY-RUN: $*"
    return 0
  fi
  "$@"
}

project_name() {
  local name
  name="$(env_value COMPOSE_PROJECT_NAME)"
  printf '%s' "${name:-commercelab-prod}"
}

compose() {
  local -x IMAGE_TAG="${IMAGE_TAG:-unreleased}"
  run docker compose --project-directory "${REPO_DIR}" -f "${REPO_DIR}/docker-compose.prod.yml" \
    --env-file "${ENV_FILE}" "$@"
}

release_value() {
  local file="${STATE_DIR}/$1"
  [[ -f "${file}" ]] || return 0
  sed -n "s/^$2=//p" "${file}"
}

write_release() {
  [[ "${DRY_RUN}" == "true" ]] && return 0
  mkdir -p "${STATE_DIR}"
  printf 'IMAGE_TAG=%s\n' "$2" > "${STATE_DIR}/$1.tmp"
  mv "${STATE_DIR}/$1.tmp" "${STATE_DIR}/$1"
}

switch_release() {
  export IMAGE_TAG="$1"
  roll_services ${APP_SERVICES/api-gateway /} api-gateway &&
    compose up -d --no-build --no-deps --wait --wait-timeout 600 caddy &&
    compose exec -T caddy caddy reload --config /etc/caddy/Caddyfile
}

verify_release() {
  local attempts="${VERIFY_ATTEMPTS:-5}" delay="${VERIFY_DELAY_SECONDS:-15}" attempt=1
  while true; do
    run "${VERIFY_COMMAND:-${REPO_DIR}/scripts/verify-deploy.sh}" "https://$(env_value API_DOMAIN)" --env-file "${ENV_FILE}" && return 0
    [[ "${attempt}" -ge "${attempts}" ]] && return 1
    echo "Verification attempt ${attempt}/${attempts} failed; certificates may still be issuing, retrying in ${delay}s"
    attempt=$((attempt + 1))
    sleep "${delay}"
  done
}
