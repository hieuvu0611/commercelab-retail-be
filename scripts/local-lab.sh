#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
BE_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
FE_DIR="$(cd "${FE_DIR:-${BE_DIR}/../fe}" && pwd)"
PROJECT="commercelab-stg-local"
STATE_DIR="${STATE_DIR:-${HOME}/.commercelab-local-lab}"
FE_PORT="${FE_PORT:-3100}"
FE_HOST="localhost"
ENV_FILE="${STATE_DIR}/.env"

export MFA_REQUIRED=true
export EXPOSE_INSTANCE_HEADERS=true
export APP_VERSION="$(git -C "${BE_DIR}" rev-parse --short HEAD)"
export LOCAL_PAYMENT_ENABLED=true
export RELIABILITY_RUNS_ENABLED=true
export FAULT_INJECTION_ENABLED=true
export CONTAINER_APP_ENV=staging
export PUBLIC_WEB_URL="http://${FE_HOST}:${FE_PORT}"

endpoint() {
  python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))[sys.argv[2]])' "${STATE_DIR}/endpoints.json" "$1"
}

stop_process() {
  local pid_file="${STATE_DIR}/$1.pid"
  [[ -f "${pid_file}" ]] || return 0
  local pid
  pid="$(cat "${pid_file}")"
  pkill -P "${pid}" 2>/dev/null || true
  kill "${pid}" 2>/dev/null || true
  rm -f "${pid_file}"
}

runner_environment() {
  set -a
  source "${ENV_FILE}"
  set +a
  local compose="docker compose --project-directory ${BE_DIR} -p ${PROJECT} -f ${BE_DIR}/docker-compose.yml --env-file ${ENV_FILE}"
  export RELIABILITY_URL="$(endpoint gatewayUrl)"
  export RELIABILITY_REPORT_URL="$(endpoint backofficeUrl)/api/v1"
  export RELIABILITY_COMMIT="$(git -C "${BE_DIR}" rev-parse --short HEAD)"
  export RELIABILITY_RPS=10
  export RELIABILITY_SOAK_MINUTES=3
  export RELIABILITY_CONTENTION_QUERY="bash ${SCRIPT_DIR}/local-lab.sh contention-target"
  export RELIABILITY_DATABASE_STOP="${compose} stop postgres"
  export RELIABILITY_DATABASE_START="${compose} start postgres"
  export RELIABILITY_REDIS_STOP="${compose} stop redis"
  export RELIABILITY_REDIS_START="${compose} start redis"
  export RELIABILITY_BROKER_STOP="${compose} stop redpanda"
  export RELIABILITY_BROKER_START="${compose} start redpanda"
  export RELIABILITY_COMPOSE="${compose} --profile app"
  export RELIABILITY_MIGRATE_COMMAND="bash ${SCRIPT_DIR}/staging-stack.sh migrate --project ${PROJECT} --state-dir ${STATE_DIR}"
  export RELIABILITY_DISK_COMMAND="df -Pk /"
  export RELIABILITY_DEPLOY_COMMAND="bash ${SCRIPT_DIR}/local-lab.sh roll"
}

start_runner() {
  stop_process runner
  runner_environment
  nohup python3 -B "${BE_DIR}/benchmarks/reliability.py" --watch >"${STATE_DIR}/runner.log" 2>&1 &
  echo $! >"${STATE_DIR}/runner.pid"
}

scale() {
  set -a
  source "${ENV_FILE}"
  set +a
  LAB_REPLICAS="$1" docker compose --project-directory "${BE_DIR}" -p "${PROJECT}" -f "${BE_DIR}/docker-compose.yml" \
    -f "${BE_DIR}/deploy/lab-replicas.yml" --env-file "${ENV_FILE}" --profile app up -d --no-build --no-deps --wait \
    catalog-pricing-service order-checkout-service
}

roll() {
  set -a
  source "${ENV_FILE}"
  set +a
  source "${SCRIPT_DIR}/lib/rolling.sh"
  compose() {
    docker compose --project-directory "${BE_DIR}" -p "${PROJECT}" -f "${BE_DIR}/docker-compose.yml" \
      -f "${BE_DIR}/deploy/lab-replicas.yml" --env-file "${ENV_FILE}" --profile app "$@"
  }
  run() { "$@"; }
  local service
  for service in catalog-pricing-service order-checkout-service; do
    LAB_REPLICAS="$(compose ps -q "${service}" | grep -c .)" roll_service "${service}"
  done
}

run_scenarios() {
  runner_environment
  bash "${BE_DIR}/benchmarks/run-scenarios.sh" local "$@"
}

start_frontend() {
  stop_process frontend
  (
    cd "${FE_DIR}"
    export NEXT_PUBLIC_MOCK_MODE=false
    export NEXT_PUBLIC_API_BASE_URL="$(endpoint gatewayUrl)/api/v1"
    export NEXT_PUBLIC_BACKOFFICE_API_BASE_URL="$(endpoint backofficeUrl)/api/v1"
    export NEXT_PUBLIC_NOTIFICATION_API_BASE_URL="$(endpoint notificationUrl)"
    export NEXTAUTH_URL="http://${FE_HOST}:${FE_PORT}"
    export NEXTAUTH_SECRET="$(openssl rand -hex 32)"
    pnpm build >"${STATE_DIR}/frontend-build.log" 2>&1
    nohup pnpm exec next start -H "${FE_HOST}" -p "${FE_PORT}" >"${STATE_DIR}/frontend.log" 2>&1 &
    echo $! >"${STATE_DIR}/frontend.pid"
  )
}

contention_target() {
  docker exec "${PROJECT}-postgres-1" psql -U postgres -d commerce_lab -At -F ' ' -c \
    "SELECT sku_id, SUM(on_hand - unsellable - reserved - committed) AS available FROM inventory.stock_items GROUP BY sku_id HAVING SUM(on_hand - unsellable - reserved - committed) > 0 AND COUNT(*) FILTER (WHERE warehouse_id <> 'WH-HCM-01' AND on_hand - unsellable - reserved - committed > 0) = 0 ORDER BY available, sku_id LIMIT 1"
}

case "${1:-}" in
  up)
    bash "${SCRIPT_DIR}/staging-stack.sh" up --project "${PROJECT}" --state-dir "${STATE_DIR}" --cleanup-on-fail
    start_runner
    start_frontend
    echo "Open http://${FE_HOST}:${FE_PORT}  (admin monitor: /admin/reliability)"
    ;;
  runner) start_runner ;;
  scenarios)
    shift
    run_scenarios "$@"
    ;;
  frontend) start_frontend ;;
  down)
    stop_process runner
    stop_process frontend
    bash "${SCRIPT_DIR}/staging-stack.sh" down --project "${PROJECT}" --state-dir "${STATE_DIR}"
    rm -rf "${STATE_DIR}"
    ;;
  scale)
    [[ "${2:-}" =~ ^[1-3]$ ]] || { echo "Usage: $0 scale {1|2|3}" >&2; exit 2; }
    scale "$2"
    ;;
  roll) roll ;;
  topology)
    python3 "${SCRIPT_DIR}/topology.py" --project "${PROJECT}" --url "$(endpoint gatewayUrl)"
    ;;
  contention-target) contention_target ;;
  *)
    echo "Usage: $0 {up|down|runner|frontend|topology|scale N|roll|scenarios [id...]}" >&2
    exit 2
    ;;
esac
