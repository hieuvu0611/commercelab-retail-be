#!/usr/bin/env bash
set -uo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"

IMAGE=""
NETWORK="true"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) ENV_FILE="$2"; shift 2 ;;
    --image) IMAGE="$2"; shift 2 ;;
    --skip-network) NETWORK="false"; shift ;;
    *) echo "Usage: preflight.sh [--env-file <file>] [--image <db-migrate image>] [--skip-network]" >&2; exit 2 ;;
  esac
done

FAILURES=0
pass() { echo "PASS $*"; }
skip() { echo "SKIP $*"; }
fail() { echo "FAIL $*"; FAILURES=$((FAILURES + 1)); }

[[ -f "${ENV_FILE}" ]] || { fail "env file ${ENV_FILE} does not exist"; exit 1; }

if [[ "$(ls -l "${ENV_FILE}" | cut -c5-10)" == "------" ]]; then
  pass "env file is readable only by its owner"
else
  fail "env file is readable by others; run: chmod 600 ${ENV_FILE}"
fi

check_values() {
  if [[ -n "${PREFLIGHT_BINARY:-}" ]]; then
    "${PREFLIGHT_BINARY}" "${ENV_FILE}"
    return
  fi
  local image="${IMAGE:-$(env_value IMAGE_REGISTRY)/db-migrate:$(release_value current IMAGE_TAG)}"
  local absolute
  absolute="$(cd "$(dirname "${ENV_FILE}")" && pwd)/$(basename "${ENV_FILE}")"
  docker run --rm --network none --user "$(id -u)" -v "${absolute}:/preflight.env:ro" \
    --entrypoint /app/preflight "${image}" /preflight.env
}
if check_values; then pass "environment values"; else fail "environment values"; fi

check_disk() {
  local path="$1" minimum="${PREFLIGHT_MIN_DISK_GB:-10}" free_gb
  free_gb="$(df -Pk "${path}" | awk 'NR==2 {print int($4 / 1048576)}')"
  if [[ "${free_gb}" -ge "${minimum}" ]]; then
    pass "disk ${path}: ${free_gb} GB free"
  else
    fail "disk ${path}: ${free_gb} GB free, need ${minimum} GB"
  fi
}
check_disk "${REPO_DIR}"
[[ -d /var/lib/docker ]] && check_disk /var/lib/docker

if config="$(compose config 2>&1)"; then
  pass "compose configuration is valid"
  exposed="$(printf '%s\n' "${config}" | sed -n 's/.*published: "\{0,1\}\([0-9]*\)"\{0,1\}.*/\1/p' | sort -u | grep -v -x -e 80 -e 443 | tr '\n' ' ')"
  if [[ -z "${exposed}" ]]; then
    pass "only ports 80 and 443 are published"
  else
    fail "unexpected published ports: ${exposed}"
  fi
else
  fail "compose configuration: ${config}"
fi

resolve() {
  if command -v getent >/dev/null 2>&1; then
    getent ahostsv4 "$1" | awk '{print $1}' | sort -u
  else
    dscacheutil -q host -a name "$1" | awk '/^ip_address:/ {print $2}' | sort -u
  fi
}

for name in SHOP_DOMAIN API_DOMAIN BACKOFFICE_DOMAIN NOTIFY_DOMAIN FILES_DOMAIN; do
  domain="$(env_value "${name}")"
  [[ -n "${domain}" ]] || continue
  if [[ "${name}" == "SHOP_DOMAIN" ]] && frontend_is_external; then
    skip "DNS and certificate for ${domain}: the shop is hosted elsewhere"
    continue
  fi
  if [[ "${NETWORK}" != "true" ]]; then
    skip "DNS and certificate for ${domain} (--skip-network)"
    continue
  fi
  addresses="$(resolve "${domain}" | tr '\n' ' ')"
  server_ip="$(env_value SERVER_IP)"
  if [[ -z "${addresses}" ]]; then
    fail "DNS ${domain} does not resolve"
    continue
  elif [[ -n "${server_ip}" && " ${addresses}" != *" ${server_ip} "* ]]; then
    fail "DNS ${domain} points to ${addresses}not to SERVER_IP ${server_ip}"
  else
    pass "DNS ${domain} -> ${addresses}"
  fi
  certificate="$(echo | openssl s_client -servername "${domain}" -connect "${domain}:443" 2>/dev/null | openssl x509 2>/dev/null)"
  if [[ -z "${certificate}" ]]; then
    skip "certificate ${domain}: nothing is serving TLS yet (expected before the first deployment)"
  elif printf '%s\n' "${certificate}" | openssl x509 -noout -checkend $((14 * 86400)) >/dev/null; then
    pass "certificate ${domain} is valid for more than 14 days"
  else
    fail "certificate ${domain} expires within 14 days"
  fi
done

if [[ "${FAILURES}" -gt 0 ]]; then
  echo "Preflight failed: ${FAILURES} check(s)"
  exit 1
fi
echo "Preflight passed"
