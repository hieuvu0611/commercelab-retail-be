#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"

usage() {
  cat <<'TEXT'
Usage: rotate-secret.sh <secret> prepare|activate|finish|abort|apply|status [--env-file <file>] [--force]

Secrets: JWT_ACCESS_SECRET JWT_REFRESH_SECRET INTERNAL_SERVICE_TOKEN
         PAYMENT_WEBHOOK_SECRET CARRIER_WEBHOOK_SECRET MFA_ENCRYPTION_KEY

  prepare   generate a new value that every service accepts but none uses yet
  activate  start using the new value; the old one stays accepted
  finish    stop accepting the old value
  abort     undo the last prepare or activate
  apply     restart the services again after a failed step
TEXT
}

NAME="" ACTION="" FORCE="false"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) ENV_FILE="$2"; shift 2 ;;
    --force) FORCE="true"; shift ;;
    -h|--help) usage; exit 0 ;;
    -*) usage >&2; exit 2 ;;
    *)
      if [[ -z "${NAME}" ]]; then NAME="$1"
      elif [[ -z "${ACTION}" ]]; then ACTION="$1"
      else usage >&2; exit 2
      fi
      shift
      ;;
  esac
done

GO_SERVICES="iam-auth-service api-gateway catalog-pricing-service inventory-warehouse-service order-checkout-service payment-service fulfillment-shipping-service ledger-reconciliation-service notification-service"
MINIMUM_OVERLAP=0
case "${NAME}" in
  JWT_ACCESS_SECRET) SERVICES="${GO_SERVICES} backoffice-support-service"; MINIMUM_OVERLAP=900 ;;
  JWT_REFRESH_SECRET) SERVICES="${GO_SERVICES}"; MINIMUM_OVERLAP=604800 ;;
  INTERNAL_SERVICE_TOKEN) SERVICES="${GO_SERVICES} backoffice-support-service" ;;
  PAYMENT_WEBHOOK_SECRET) SERVICES="payment-service" ;;
  CARRIER_WEBHOOK_SECRET) SERVICES="fulfillment-shipping-service" ;;
  MFA_ENCRYPTION_KEY) SERVICES="iam-auth-service" ;;
  *) usage >&2; exit 2 ;;
esac
PREVIOUS="${NAME}_PREVIOUS"
ROTATION_DIR="${STATE_DIR}/rotation"
STATE_FILE="${ROTATION_DIR}/${NAME}"

[[ -f "${ENV_FILE}" ]] || die "missing ${ENV_FILE}"
unset "${NAME}" "${PREVIOUS}"

file_value() {
  sed -n "s/^$1=//p" "${ENV_FILE}" | tail -n 1
}

state_value() {
  [[ -f "${STATE_FILE}" ]] || return 0
  sed -n "s/^$1=//p" "${STATE_FILE}"
}

write_state() {
  mkdir -p "${ROTATION_DIR}"
  printf 'phase=%s\nsince=%s\nused=%s\n' "$1" "$(date +%s)" "${USED}" > "${STATE_FILE}.tmp"
  mv "${STATE_FILE}.tmp" "${STATE_FILE}"
}

write_pair() {
  local temporary="${ENV_FILE}.rotating.$$"
  (
    umask 077
    CURRENT_VALUE="$1" PREVIOUS_VALUE="$2" awk -v name="${NAME}" -v previous="${PREVIOUS}" '
      index($0, name "=") == 1 { if (!wrote_current) print name "=" ENVIRON["CURRENT_VALUE"]; wrote_current = 1; next }
      index($0, previous "=") == 1 { if (!wrote_previous) print previous "=" ENVIRON["PREVIOUS_VALUE"]; wrote_previous = 1; next }
      { print }
      END {
        if (!wrote_current) print name "=" ENVIRON["CURRENT_VALUE"]
        if (!wrote_previous) print previous "=" ENVIRON["PREVIOUS_VALUE"]
      }
    ' "${ENV_FILE}" > "${temporary}"
  )
  mv "${temporary}" "${ENV_FILE}"
}

restart_services() {
  local tag frontend service
  tag="$(release_value current IMAGE_TAG)"
  frontend="$(release_value current FRONTEND_TAG)"
  [[ -n "${tag}" ]] || die "no release is recorded in ${STATE_DIR}; deploy before rotating"
  export IMAGE_TAG="${tag}" FRONTEND_TAG="${frontend}"
  "${PREFLIGHT_COMMAND:-${REPO_DIR}/scripts/preflight.sh}" --env-file "${ENV_FILE}" --skip-network || return 1
  for service in ${SERVICES}; do
    echo "==> Restarting ${service}"
    compose up -d --no-build --no-deps --wait --wait-timeout 300 "${service}" || return 1
  done
  verify_release
}

apply_phase() {
  local phase="$1"
  write_state "applying-${phase}"
  restart_services ||
    die "${NAME}: services are not healthy; fix the cause, then run rotate-secret.sh ${NAME} apply"
  if [[ "${phase}" == "idle" ]]; then
    rm -f "${STATE_FILE}"
  else
    write_state "${phase}"
  fi
  echo "==> ${NAME}: ${phase}"
}

require_overlap() {
  local waited=$(($(date +%s) - $1))
  if [[ "${waited}" -lt "${MINIMUM_OVERLAP}" && "${FORCE}" != "true" ]]; then
    die "wait $(((MINIMUM_OVERLAP - waited + 59) / 60)) more minute(s): values signed with the $2 ${NAME} are still valid (--force rejects them now)"
  fi
}

reseal_stored_secrets() {
  [[ "${NAME}" == "MFA_ENCRYPTION_KEY" ]] || return 0
  echo "==> Re-encrypting stored MFA secrets with ${NAME}"
  export IMAGE_TAG="$(release_value current IMAGE_TAG)"
  compose run --rm --no-deps -T iam-auth-service mfa-reseal ||
    die "not every MFA secret could be re-encrypted; both keys were kept"
}

phase="$(state_value phase)"
phase="${phase:-idle}"
USED="$(state_value used)"
current="$(file_value "${NAME}")"
previous="$(file_value "${PREVIOUS}")"

case "${ACTION}" in
  status)
    echo "${NAME}: ${phase}"
    ;;
  prepare)
    [[ "${phase}" == "idle" ]] || die "${NAME} is in phase ${phase}; finish or abort it first"
    [[ -n "${current}" ]] || die "${NAME} is not set in ${ENV_FILE}"
    [[ -z "${previous}" ]] || die "${PREVIOUS} is already set; an earlier rotation was not finished"
    write_pair "${current}" "$(openssl rand -hex 32)"
    apply_phase prepared
    ;;
  activate)
    [[ "${phase}" == "prepared" ]] || die "${NAME} is in phase ${phase}; run prepare first"
    write_pair "${previous}" "${current}"
    apply_phase activated
    ;;
  finish)
    [[ "${phase}" == "activated" ]] || die "${NAME} is in phase ${phase}; run activate first"
    require_overlap "$(state_value since)" old
    reseal_stored_secrets
    write_pair "${current}" ""
    apply_phase idle
    ;;
  abort)
    case "${phase}" in
      prepared | applying-prepared)
        if [[ -n "${USED}" ]]; then
          [[ "${phase}" == "prepared" ]] || die "the services were not restarted after the last abort; run rotate-secret.sh ${NAME} apply first"
          require_overlap "${USED}" new
          reseal_stored_secrets
        fi
        write_pair "${current}" ""
        apply_phase idle
        ;;
      activated | applying-activated)
        USED="$(date +%s)"
        write_pair "${previous}" "${current}"
        apply_phase prepared
        ;;
      *) die "${NAME} is in phase ${phase}; there is nothing to abort" ;;
    esac
    ;;
  apply)
    [[ "${phase}" == applying-* ]] || die "${NAME} is in phase ${phase}; there is nothing to apply again"
    apply_phase "${phase#applying-}"
    ;;
  *)
    usage >&2
    exit 2
    ;;
esac
