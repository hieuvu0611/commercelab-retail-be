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

start_runner() {
  stop_process runner
  set -a
  source "${ENV_FILE}"
  set +a
  local compose="docker compose --project-directory ${BE_DIR} -p ${PROJECT} -f ${BE_DIR}/docker-compose.yml --env-file ${ENV_FILE}"
  nohup python3 -B "${BE_DIR}/benchmarks/reliability.py" --watch \
    --url "$(endpoint gatewayUrl)" \
    --report-url "$(endpoint backofficeUrl)/api/v1" \
    --commit "$(git -C "${BE_DIR}" rev-parse --short HEAD)" \
    --rps 10 --soak-minutes 3 \
    --contention-query "bash ${SCRIPT_DIR}/local-lab.sh contention-target" \
    --kill-command "${compose} restart catalog-pricing-service" \
    --database-stop "${compose} stop postgres" --database-start "${compose} start postgres" \
    --redis-stop "${compose} stop redis" --redis-start "${compose} start redis" \
    --broker-stop "${compose} stop redpanda" --broker-start "${compose} start redpanda" \
    --compose "${compose} --profile app" \
    --migrate-command "bash ${SCRIPT_DIR}/staging-stack.sh migrate --project ${PROJECT} --state-dir ${STATE_DIR}" \
    >"${STATE_DIR}/runner.log" 2>&1 &
  echo $! >"${STATE_DIR}/runner.pid"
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
  frontend) start_frontend ;;
  down)
    stop_process runner
    stop_process frontend
    bash "${SCRIPT_DIR}/staging-stack.sh" down --project "${PROJECT}" --state-dir "${STATE_DIR}"
    rm -rf "${STATE_DIR}"
    ;;
  contention-target) contention_target ;;
  *)
    echo "Usage: $0 {up|down|runner|frontend}" >&2
    exit 2
    ;;
esac
