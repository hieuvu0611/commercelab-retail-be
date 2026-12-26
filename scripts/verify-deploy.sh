#!/usr/bin/env bash
set -uo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"

usage() {
  echo "Usage: verify-deploy.sh <api-base-url> [--web <url>] [--backoffice <url>] [--notification <url>] [--files <url>] [--env-file <file>]"
}

API="" WEB="" BACKOFFICE="" NOTIFICATION="" FILES="" FROM_ENV="false"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --web) WEB="$2"; shift 2 ;;
    --backoffice) BACKOFFICE="$2"; shift 2 ;;
    --notification) NOTIFICATION="$2"; shift 2 ;;
    --files) FILES="$2"; shift 2 ;;
    --env-file) ENV_FILE="$2"; FROM_ENV="true"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    -*) usage >&2; exit 2 ;;
    *) API="${1%/}"; shift ;;
  esac
done
[[ "${API}" =~ ^https?:// ]] || { usage >&2; exit 2; }

from_env() {
  local domain
  domain="$(env_value "$1")"
  [[ "${FROM_ENV}" == "true" && -n "${domain}" ]] && printf 'https://%s' "${domain}"
}
SHOP_ORIGIN="${WEB}"
if [[ -z "${WEB}" ]]; then
  SHOP_ORIGIN="$(from_env SHOP_DOMAIN)"
  frontend_is_external || WEB="${SHOP_ORIGIN}"
fi
BACKOFFICE="${BACKOFFICE:-$(from_env BACKOFFICE_DOMAIN)}"
NOTIFICATION="${NOTIFICATION:-$(from_env NOTIFY_DOMAIN)}"
FILES="${FILES:-$(from_env FILES_DOMAIN)}"

FAILURES=0
row() {
  printf '%-6s %-48s %s\n' "$1" "$2" "$3"
  [[ "$1" != "FAIL" ]] || FAILURES=$((FAILURES + 1))
}

request() {
  curl -s -S --max-time 10 -o /dev/null -w '%{http_code}' "$@" 2>/dev/null || true
}

headers() {
  curl -s --max-time 10 -D - -o /dev/null "$@" 2>/dev/null | tr -d '\r'
}

expect_status() {
  local name="$1" want="$2" got
  shift 2
  got="$(request "$@")"
  if [[ " ${want} " == *" ${got} "* ]]; then row PASS "${name}" "HTTP ${got}"; else row FAIL "${name}" "HTTP ${got}, expected ${want}"; fi
}

printf '%-6s %-48s %s\n' RESULT CHECK DETAIL

health="$(curl -s --max-time 10 "${API}/health" 2>/dev/null || true)"
expect_status "API health" "200" "${API}/health"
if [[ "${health}" =~ \"redisConnected\":[[:space:]]*true ]]; then
  row PASS "API reaches Redis" "redisConnected"
else
  row FAIL "API reaches Redis" "health does not report redisConnected"
fi
expect_status "public catalogue (API -> catalogue -> stores)" "200" "${API}/api/v1/products"
expect_status "protected route rejects anonymous calls" "401" "${API}/api/v1/orders"
expect_status "sign-in rejects a wrong password" "400 401 422" -X POST -H 'Content-Type: application/json' -d '{}' "${API}/api/v1/auth/login"

metrics="$(request "${API}/metrics")"
if [[ "${metrics}" == "200" || "${metrics}" == "000" ]]; then
  row FAIL "metrics are not public" "HTTP ${metrics}"
else
  row PASS "metrics are not public" "HTTP ${metrics}"
fi

evil="$(headers -H 'Origin: https://evil.invalid' "${API}/health" | grep -i '^access-control-allow-origin:' || true)"
if [[ "${evil}" == *"*"* || "${evil}" == *"evil.invalid"* ]]; then
  row FAIL "CORS refuses unknown origins" "${evil}"
else
  row PASS "CORS refuses unknown origins" "no allow header"
fi

if [[ -n "${SHOP_ORIGIN}" ]]; then
  if grep -q -i -x "access-control-allow-origin: ${SHOP_ORIGIN}" <<<"$(headers -H "Origin: ${SHOP_ORIGIN}" "${API}/health")"; then
    row PASS "CORS allows the shop origin" "${SHOP_ORIGIN}"
  else
    row FAIL "CORS allows the shop origin" "${SHOP_ORIGIN} is not allowed"
  fi
fi
if [[ -n "${WEB}" ]]; then
  expect_status "storefront page" "200" "${WEB}/"
  expect_status "storefront sign-in service" "200" "${WEB}/api/auth/providers"
  if grep -q -i '^x-content-type-options: nosniff' <<<"$(headers "${WEB}/")"; then
    row PASS "storefront security headers" "nosniff"
  else
    row FAIL "storefront security headers" "X-Content-Type-Options missing"
  fi
else
  row SKIP "storefront pages" "no --web URL, or hosted elsewhere"
fi

if [[ -n "${BACKOFFICE}" ]]; then
  expect_status "backoffice health" "200" "${BACKOFFICE}/health"
  expect_status "backoffice rejects anonymous calls" "401" "${BACKOFFICE}/api/v1/backoffice/metrics"
else
  row SKIP "backoffice" "no --backoffice URL"
fi
if [[ -n "${NOTIFICATION}" ]]; then
  expect_status "notification health" "200" "${NOTIFICATION}/health"
else
  row SKIP "notification" "no --notification URL"
fi
if [[ -n "${FILES}" ]]; then
  expect_status "file storage refuses anonymous listing" "400 401 403" "${FILES}/"
else
  row SKIP "file storage" "no --files URL"
fi

host="${API#*://}"
host="${host%%/*}"
name="${host%%:*}"
if [[ "${API}" == https://* ]]; then
  expect_status "plain HTTP redirects to HTTPS" "301 302 308" "http://${name}/health"
  if grep -q -i '^strict-transport-security:' <<<"$(headers "${API}/health")"; then
    row PASS "HSTS header" "present"
  else
    row FAIL "HSTS header" "missing"
  fi
  port=443
  [[ "${host}" != *:* ]] || port="${host##*:}"
  for url in "${API}" "${WEB}" "${BACKOFFICE}" "${NOTIFICATION}" "${FILES}"; do
    [[ -n "${url}" ]] || continue
    domain="${url#*://}"
    domain="${domain%%[:/]*}"
    if echo | openssl s_client -servername "${domain}" -connect "${domain}:${port}" 2>/dev/null |
      openssl x509 -noout -checkend $((14 * 86400)) >/dev/null 2>&1; then
      row PASS "certificate ${domain}" "valid for more than 14 days"
    else
      row FAIL "certificate ${domain}" "missing or expires within 14 days"
    fi
  done
else
  row SKIP "TLS checks" "URL is not https"
fi

case "${name}" in
  localhost|127.*|\[*) row SKIP "data store ports are closed" "loopback address" ;;
  *)
    open=""
    for port in 3000 5432 6379 8080 8088 8089 8123 9000 9092 9200 19092 27017 9644; do
      if grep -q 'Connected to' <<<"$(curl -v -s --connect-timeout 3 --max-time 3 "telnet://${name}:${port}" </dev/null 2>&1)"; then
        open="${open}${port} "
      fi
    done
    if [[ -z "${open}" ]]; then
      row PASS "data store ports are closed" "nothing reachable"
    else
      row FAIL "data store ports are closed" "reachable: ${open}"
    fi
    ;;
esac

if [[ "${FAILURES}" -gt 0 ]]; then
  echo "${FAILURES} check(s) FAILED"
  exit 1
fi
echo "All checks passed"
