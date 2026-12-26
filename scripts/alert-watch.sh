#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"

usage() {
  echo "Usage: alert-watch.sh [--test] [--env-file <file>]"
}

TEST="false"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) ENV_FILE="$2"; shift 2 ;;
    --test) TEST="true"; shift ;;
    -h|--help) usage; exit 0 ;;
    *) usage >&2; exit 2 ;;
  esac
done

READY_SERVICES="api-gateway:8080 catalog-pricing-service:8081 inventory-warehouse-service:8082 order-checkout-service:8083 payment-service:8084 fulfillment-shipping-service:8085 ledger-reconciliation-service:8086 iam-auth-service:8087 backoffice-support-service:8088 notification-service:8089"
OUTBOX_OWNERS="iam-auth-service:iam inventory-warehouse-service:inventory order-checkout-service:orders payment-service:payments fulfillment-shipping-service:fulfillment"

setting() {
  local value
  value="$(env_value "$1")"
  value="${value:-$2}"
  [[ "${value}" =~ ^[0-9]+$ ]] || die "$1 must be a whole number"
  printf '%s' "${value}"
}

WEBHOOK="$(env_value ALERT_WEBHOOK_URL)"
[[ -n "${WEBHOOK}" ]] || die "set ALERT_WEBHOOK_URL in ${ENV_FILE}"
[[ "${WEBHOOK}" =~ ^https?://[^[:space:]\"\\]+$ ]] || die "ALERT_WEBHOOK_URL must be an http or https URL without spaces or quotes"

REPEAT_HOURS="$(setting ALERT_REPEAT_HOURS 6)"
OUTBOX_AGE="$(setting ALERT_OUTBOX_AGE_SECONDS 300)"
LAG_LIMIT="$(setting ALERT_CONSUMER_LAG 1000)"
DISK_LIMIT="$(setting ALERT_DISK_PERCENT 85)"
MEMORY_LIMIT="$(setting ALERT_MEMORY_PERCENT 90)"
CERT_DAYS="$(setting ALERT_CERT_DAYS 14)"
BACKUP_HOURS="$(setting ALERT_BACKUP_HOURS 26)"
RESTART_HOLD="$(setting ALERT_RESTART_HOLD_MINUTES 30)"
FAILURES_BEFORE_ALERT="$(setting ALERT_CONSECUTIVE_FAILURES 2)"
STUCK_MINUTES="$(setting ALERT_STUCK_MINUTES 10)"
HOST_NAME="$(env_value ALERT_HOST_NAME)"
HOST_NAME="${HOST_NAME:-$(hostname)}"
PROJECT="$(env_value COMPOSE_PROJECT_NAME)"
PROJECT="${PROJECT:-commercelab-prod}"
ALERT_DIR="${STATE_DIR}/alerts"
DELIVERY_FAILED="false"

json_escape() {
  local value="$1"
  value="${value//\\/\\\\}"
  value="${value//\"/\\\"}"
  value="${value//$'\n'/ }"
  value="${value//$'\r'/ }"
  value="${value//$'\t'/ }"
  printf '%s' "${value}"
}

send() {
  local status="$1" key="$2" summary="$3" text
  text="$(json_escape "[${status}] ${HOST_NAME} ${key}: ${summary}")"
  printf '{"status":"%s","alert":"%s","summary":"%s","host":"%s","time":"%s","text":"%s","content":"%s"}' \
    "${status}" "$(json_escape "${key}")" "$(json_escape "${summary}")" "$(json_escape "${HOST_NAME}")" \
    "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "${text}" "${text}" |
    curl -K <(printf 'url = "%s"\n' "${WEBHOOK}") -s -S -f --max-time 10 -o /dev/null \
      -H 'Content-Type: application/json' --data-binary @-
}

if [[ "${TEST}" == "true" ]]; then
  send test alert-watch "test alert; the webhook works" || die "the test alert could not be delivered"
  echo "Test alert delivered"
  exit 0
fi

file_name() {
  printf '%s' "${1//[^A-Za-z0-9._-]/_}"
}

raise() {
  local key="$1" summary="$2" file sent now
  file="${ALERT_DIR}/active/$(file_name "${key}")"
  now="$(date +%s)"
  echo "ALERT ${key}: ${summary}"
  if [[ -f "${file}" ]]; then
    sent="$(sed -n 's/^sent=//p' "${file}")"
    [[ "${REPEAT_HOURS}" -gt 0 && $((now - sent)) -ge $((REPEAT_HOURS * 3600)) ]] || return 0
  fi
  if send firing "${key}" "${summary}"; then
    printf 'key=%s\nsent=%s\n' "${key}" "${now}" > "${file}"
  else
    DELIVERY_FAILED="true"
  fi
}

clear_alert() {
  local key="$1" file
  file="${ALERT_DIR}/active/$(file_name "${key}")"
  [[ -f "${file}" ]] || return 0
  if send resolved "${key}" "recovered"; then
    echo "RESOLVED ${key}"
    rm -f "${file}"
  else
    DELIVERY_FAILED="true"
  fi
}

debounced() {
  local key="$1" healthy="$2" summary="$3" file count=0
  file="${ALERT_DIR}/failures/$(file_name "${key}")"
  if [[ "${healthy}" == "true" ]]; then
    rm -f "${file}"
    clear_alert "${key}"
    return
  fi
  [[ ! -f "${file}" ]] || count="$(cat "${file}")"
  count=$((count + 1))
  echo "${count}" > "${file}"
  if [[ "${count}" -ge "${FAILURES_BEFORE_ALERT}" ]]; then
    raise "${key}" "${summary}"
  fi
}

judge() {
  local key="$1" bad="$2" summary="$3"
  if [[ "${bad}" == "true" ]]; then raise "${key}" "${summary}"; else clear_alert "${key}"; fi
}

service_container() {
  docker ps -a -q --filter "label=com.docker.compose.project=${PROJECT}" \
    --filter "label=com.docker.compose.service=$1" --filter "label=com.docker.compose.oneoff=False" | head -n 1
}

check_restarts() {
  local service="$1" id="$2" count="$3" file seen_id="" seen_count=0 since=0 now
  file="${ALERT_DIR}/restarts/${service}"
  now="$(date +%s)"
  [[ ! -f "${file}" ]] || read -r seen_id seen_count since < "${file}"
  if [[ "${seen_id}" == "${id}" && "${count}" -gt "${seen_count}" ]]; then
    since="${now}"
  fi
  echo "${id} ${count} ${since}" > "${file}"
  if [[ $((now - since)) -lt $((RESTART_HOLD * 60)) ]]; then
    raise "restart:${service}" "${service} restarted by itself (${count} restart(s) since it was created)"
  else
    clear_alert "restart:${service}"
  fi
}

check_containers() {
  local service id state status count health
  for service in ${INFRA_SERVICES} ${APP_SERVICES} $(frontend_service) caddy; do
    id="$(service_container "${service}")" || return 1
    if [[ -z "${id}" ]]; then
      debounced "container:${service}" false "${service} has no container"
      continue
    fi
    if ! state="$(docker inspect -f '{{.State.Status}} {{.RestartCount}} {{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "${id}")"; then
      continue
    fi
    read -r status count health <<<"${state}"
    if [[ "${status}" == "running" && "${health}" != "unhealthy" ]]; then
      debounced "container:${service}" true ""
    else
      debounced "container:${service}" false "${service} is ${status}, health ${health}"
    fi
    check_restarts "${service}" "${id}" "${count}"
  done
}

fetch() {
  docker exec "$1" wget -T 5 -qO- "http://127.0.0.1:$2$3" 2>/dev/null
}

samples() {
  awk -v metric="$1" -v label="$2" '
    index($0, metric "{") == 1 {
      if (match($0, label "=\"[^\"]*\"")) {
        name = substr($0, RSTART + length(label) + 2, RLENGTH - length(label) - 3)
        total[name] += $NF
      }
    }
    END { for (name in total) printf "%s %.0f\n", name, total[name] }
  ' <<<"$3"
}

judge_samples() {
  local metric="$1" label="$2" prefix="$3" limit="$4" description="$5" body="$6" name value
  while read -r name value; do
    [[ -n "${name}" ]] || continue
    if [[ "${value}" -gt "${limit}" ]]; then
      raise "${prefix}:${name}" "${description} of ${name} is ${value} (limit ${limit})"
    else
      clear_alert "${prefix}:${name}"
    fi
  done <<<"$(samples "${metric}" "${label}" "${body}")"
}

check_services() {
  local entry service port id body owner table healthy
  for entry in ${READY_SERVICES}; do
    service="${entry%%:*}"
    port="${entry##*:}"
    id="$(service_container "${service}")" || return 1
    [[ -n "${id}" ]] || continue
    if fetch "${id}" "${port}" /ready >/dev/null; then healthy=true; else healthy=false; fi
    debounced "ready:${service}" "${healthy}" "${service} does not answer /ready with success"
    [[ "${service}" != "backoffice-support-service" ]] || continue

    table=""
    for owner in ${OUTBOX_OWNERS}; do
      [[ "${owner%%:*}" != "${service}" ]] || table="${owner##*:}.outbox_events"
    done
    healthy=true
    if ! body="$(fetch "${id}" "${port}" /metrics)" || [[ "${body}" != *commercelab_service_up* ]]; then
      healthy=false
      body=""
    elif [[ -n "${table}" && "${body}" != *"commercelab_outbox_pending_rows{table=\"${table}\""* &&
      "${body}" != *"commercelab_outbox_parked_rows{table=\"${table}\""* ]]; then
      healthy=false
    fi
    debounced "metrics:${service}" "${healthy}" "metrics of ${service} are missing, so its queues are not being watched"
    [[ -n "${body}" ]] || continue
    judge_samples commercelab_outbox_parked_rows table outbox-parked 0 "parked outbox rows" "${body}"
    judge_samples commercelab_outbox_oldest_unpublished_seconds table outbox-backlog "${OUTBOX_AGE}" "oldest unpublished outbox age in seconds" "${body}"
    judge_samples commercelab_event_dead_letter_pending group dead-letter 0 "parked dead letters" "${body}"
    judge_samples commercelab_event_consumer_lag group consumer-lag "${LAG_LIMIT}" "consumer lag" "${body}"
  done
}

check_disk() {
  local path mount used seen=" "
  local backups
  backups="$(env_value BACKUP_DIR)"
  for path in / "${REPO_DIR}" /var/lib/docker "${backups:-${REPO_DIR}/backups}"; do
    [[ -d "${path}" ]] || continue
    read -r used mount <<<"$(df -Pk "${path}" | awk 'NR==2 {sub("%", "", $5); print $5, $6}')"
    [[ "${seen}" != *" ${mount} "* ]] || continue
    seen="${seen}${mount} "
    if [[ "${used}" -ge "${DISK_LIMIT}" ]]; then
      raise "disk:${mount}" "disk ${mount} is ${used}% full (limit ${DISK_LIMIT}%)"
    else
      clear_alert "disk:${mount}"
    fi
  done
}

check_memory() {
  local file="${ALERT_MEMINFO_FILE:-/proc/meminfo}" used bad=false
  [[ -r "${file}" ]] || return 0
  used="$(awk '$1 == "MemTotal:" {total = $2} $1 == "MemAvailable:" {available = $2}
    END { if (total > 0) printf "%.0f", 100 - available * 100 / total }' "${file}")"
  [[ -n "${used}" ]] || return 0
  [[ "${used}" -lt "${MEMORY_LIMIT}" ]] || bad=true
  judge memory "${bad}" "server memory is ${used}% used (limit ${MEMORY_LIMIT}%)"
}

check_certificates() {
  local name domain certificate address
  address="$(env_value ALERT_CERT_ADDRESS)"
  for name in SHOP_DOMAIN API_DOMAIN BACKOFFICE_DOMAIN NOTIFY_DOMAIN FILES_DOMAIN; do
    domain="$(env_value "${name}")"
    [[ -n "${domain}" ]] || continue
    if [[ "${name}" == "SHOP_DOMAIN" ]] && frontend_is_external; then
      continue
    fi
    certificate="$(openssl s_client -servername "${domain}" -connect "${address:-127.0.0.1:443}" </dev/null 2>/dev/null |
      openssl x509 2>/dev/null || true)"
    if [[ -z "${certificate}" ]]; then
      debounced "certificate:${domain}" false "no certificate is served for ${domain}"
    elif openssl x509 -noout -checkend $((CERT_DAYS * 86400)) >/dev/null <<<"${certificate}"; then
      debounced "certificate:${domain}" true ""
    else
      raise "certificate:${domain}" "certificate of ${domain} expires within ${CERT_DAYS} days"
    fi
  done
}

check_backup() {
  local output bad=false
  output="$("$(dirname "$0")/backup-age.sh" --env-file "${ENV_FILE}" --max-hours "${BACKUP_HOURS}" 2>&1)" || bad=true
  judge backup "${bad}" "${output#ERROR: FAIL }"
}

mkdir -p "${ALERT_DIR}/active" "${ALERT_DIR}/failures" "${ALERT_DIR}/restarts"
LOCK="${ALERT_DIR}/lock"
if ! mkdir "${LOCK}" 2>/dev/null; then
  holder=""
  started=""
  [[ ! -f "${LOCK}/owner" ]] || read -r holder started < "${LOCK}/owner"
  if [[ -n "${holder}" ]] && kill -0 "${holder}" 2>/dev/null; then
    if [[ $(($(date +%s) - started)) -ge $((STUCK_MINUTES * 60)) ]]; then
      raise watcher-stuck "alert-watch (pid ${holder}) has been running for over ${STUCK_MINUTES} minutes, so nothing is being checked"
      exit 1
    fi
    echo "Another alert-watch run (pid ${holder}) is still working"
    exit 0
  fi
  rm -rf "${LOCK}"
  mkdir "${LOCK}"
fi
echo "$$ $(date +%s)" > "${LOCK}/owner"
trap 'rm -rf "${LOCK}"' EXIT
clear_alert watcher-stuck

if docker info >/dev/null 2>&1 && check_containers && check_services; then
  clear_alert docker
else
  raise docker "Docker does not answer, so containers and services are not being watched"
fi
check_disk
check_memory
check_certificates
check_backup

[[ "${DELIVERY_FAILED}" == "false" ]] || die "at least one notification could not be delivered; it will be sent again on the next run"
