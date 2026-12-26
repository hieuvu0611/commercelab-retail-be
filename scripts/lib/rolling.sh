ROLL_WAIT_SECONDS="${ROLL_WAIT_SECONDS:-600}"
ROLL_STOP_SECONDS="${ROLL_STOP_SECONDS:-30}"

roll_service() {
  local service="$1" old count created
  old="$(compose ps -q "${service}")"
  if [[ -z "${old}" || "${DRY_RUN:-false}" == "true" ]]; then
    compose up -d --no-build --no-deps --wait --wait-timeout "${ROLL_WAIT_SECONDS}" "${service}"
    return
  fi
  count="$(grep -c . <<<"${old}")"
  if ! compose up -d --no-build --no-deps --no-recreate --wait --wait-timeout "${ROLL_WAIT_SECONDS}" \
    --scale "${service}=$((count * 2))" "${service}"; then
    created="$(comm -23 <(compose ps -a -q "${service}" | sort) <(sort <<<"${old}"))"
    [[ -z "${created}" ]] || run docker rm -f ${created}
    echo "New ${service} instances are not healthy; the running ones were kept" >&2
    return 1
  fi
  run docker stop -t "${ROLL_STOP_SECONDS}" ${old} && run docker rm ${old} &&
    compose up -d --no-build --no-deps --no-recreate --wait --wait-timeout "${ROLL_WAIT_SECONDS}" "${service}"
}

roll_services() {
  local service
  for service in "$@"; do
    roll_service "${service}" || return 1
  done
}
