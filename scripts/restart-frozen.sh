#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) ENV_FILE="$2"; shift 2 ;;
    *) echo "Usage: restart-frozen.sh [--env-file <file>]" >&2; exit 2 ;;
  esac
done

PROBES=3
PROBE_TIMEOUT_SECONDS=5
PROBE_DELAY_SECONDS="${FROZEN_PROBE_DELAY_SECONDS:-5}"
STOP_SECONDS=5

release_is_changing() {
  pgrep -f '(^|[/ ])(deploy|rollback|restore|rotate-secret)\.sh' >/dev/null
}

is_frozen() {
  local id="$1" url="$2" probe
  for ((probe = 1; probe <= PROBES; probe++)); do
    docker exec "${id}" wget -q -T "${PROBE_TIMEOUT_SECONDS}" -O /dev/null "${url}" 2>/dev/null && return 1
    [[ "${probe}" -eq "${PROBES}" ]] || sleep "${PROBE_DELAY_SECONDS}"
  done
}

! release_is_changing || exit 0

work="$(mktemp -d)"
trap 'rm -rf "${work}"' EXIT
checked=0
for id in $(docker ps -q --filter "label=com.docker.compose.project=$(project_name)" --filter "label=com.docker.compose.oneoff=False"); do
  read -r service health check < <(docker inspect -f \
    '{{index .Config.Labels "com.docker.compose.service"}} {{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}} {{if .Config.Healthcheck}}{{join .Config.Healthcheck.Test " "}}{{end}}' "${id}") || continue
  [[ "${health}" != "starting" && "${check}" =~ (http://[^[:space:]]+)/ready$ ]] || continue
  checked=$((checked + 1))
  { ! is_frozen "${id}" "${BASH_REMATCH[1]}/health" || echo "${service}" > "${work}/${id}"; } &
done
wait

frozen="$(find "${work}" -type f | wc -l | tr -d ' ')"
[[ "${frozen}" -gt 0 ]] || exit 0
if [[ $((frozen * 2)) -gt "${checked}" ]]; then
  die "$(date -u +%Y-%m-%dT%H:%M:%SZ) ${frozen} of ${checked} containers do not answer /health; the server itself is the likely cause, nothing was restarted"
fi
! release_is_changing || exit 0
for file in "${work}"/*; do
  echo "$(date -u +%Y-%m-%dT%H:%M:%SZ) $(cat "${file}") ${file##*/} did not answer /health ${PROBES} times; restarting it"
  docker restart -t "${STOP_SECONDS}" "${file##*/}" >/dev/null
done
