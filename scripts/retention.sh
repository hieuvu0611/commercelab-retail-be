#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"
source "$(dirname "$0")/lib/backup-common.sh"

APPLY="false"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) ENV_FILE="$2"; shift 2 ;;
    --apply) APPLY="true"; shift ;;
    --dry-run) APPLY="false"; shift ;;
    *) echo "Usage: retention.sh [--apply] [--env-file <file>]" >&2; exit 2 ;;
  esac
done

setting() {
  local name="$1" fallback="$2" minimum="$3" value
  value="$(env_value "${name}")"
  value="${value:-${fallback}}"
  [[ "${value}" =~ ^[1-9][0-9]*$ && "${value}" -ge "${minimum}" ]] || die "${name} must be a whole number of at least ${minimum}"
  printf '%s' "${value}"
}

OUTBOX_DAYS="$(setting RETENTION_OUTBOX_DAYS 14 7)"
TOKEN_DAYS="$(setting RETENTION_TOKEN_DAYS 30 7)"
QUOTE_DAYS="$(setting RETENTION_QUOTE_DAYS 30 7)"
IDEMPOTENCY_DAYS="$(setting RETENTION_IDEMPOTENCY_DAYS 90 30)"
DEDUP_DAYS="$(setting RETENTION_DEDUP_DAYS 90 30)"
INBOX_DAYS="$(setting RETENTION_INBOX_DAYS 365 90)"
BATCH="$(setting RETENTION_BATCH_SIZE 1000 1)"
PAUSE="${RETENTION_BATCH_PAUSE_SECONDS:-0.2}"

PROJECT="$(env_value COMPOSE_PROJECT_NAME)"
PROJECT="${PROJECT:-commercelab-prod}"
postgres="$(container postgres)"

query() {
  docker exec -e "PGOPTIONS=-c lock_timeout=2s -c statement_timeout=60s" "${postgres}" \
    psql -U postgres -d commerce_lab -v ON_ERROR_STOP=1 -q -At -c "$1"
}

older_than() {
  printf "%s < NOW() - INTERVAL '%s days'" "$1" "$2"
}

purge() {
  local table="$1" condition="$2" deleted total=0
  if [[ "${APPLY}" != "true" ]]; then
    total="$(query "SELECT count(*) FROM ${table} AS target WHERE ${condition}")"
    printf '%-42s %10s row(s) would be deleted\n' "${table}" "${total}"
    return
  fi
  while true; do
    deleted="$(query "WITH removed AS (DELETE FROM ${table} WHERE ctid = ANY(ARRAY(SELECT target.ctid FROM ${table} AS target WHERE ${condition} LIMIT ${BATCH} FOR UPDATE SKIP LOCKED)) RETURNING 1) SELECT count(*) FROM removed")"
    total=$((total + deleted))
    [[ "${deleted}" -ge "${BATCH}" ]] || break
    sleep "${PAUSE}"
  done
  printf '%-42s %10s row(s) deleted\n' "${table}" "${total}"
}

[[ "${APPLY}" == "true" ]] || echo "Dry run: nothing is deleted. Add --apply to delete."

for schema in iam orders payments inventory fulfillment; do
  purge "${schema}.outbox_events" "target.status = 'PUBLISHED' AND $(older_than target.published_at "${OUTBOX_DAYS}")"
done
purge iam.refresh_tokens "$(older_than target.expires_at "${TOKEN_DAYS}")"
purge iam.password_reset_tokens "$(older_than target.expires_at "${TOKEN_DAYS}")"
purge pricing.quotes "$(older_than target.expires_at "${QUOTE_DAYS}") AND NOT EXISTS (SELECT 1 FROM orders.orders AS placed WHERE placed.quote_id = target.quote_id)"
purge orders.idempotency_keys "$(older_than target.created_at "${IDEMPOTENCY_DAYS}")"
purge fulfillment.processed_events "$(older_than target.processed_at "${DEDUP_DAYS}")"
purge notifications.inbox_dedup_deliveries "$(older_than target.delivered_at "${DEDUP_DAYS}")"
purge notifications.email_deliveries "target.status IN ('SENT', 'SKIPPED') AND $(older_than target.created_at "${DEDUP_DAYS}")"
purge notifications.inbox_items "target.is_read AND $(older_than target.created_at "${INBOX_DAYS}")"
