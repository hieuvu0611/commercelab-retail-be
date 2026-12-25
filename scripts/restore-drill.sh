#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"
source "$(dirname "$0")/lib/backup-common.sh"

BACKUP=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) ENV_FILE="$2"; shift 2 ;;
    -*) echo "Usage: restore-drill.sh <backup-dir> [--env-file <file>]" >&2; exit 2 ;;
    *) BACKUP="${1%/}"; shift ;;
  esac
done
[[ -n "${BACKUP}" ]] || die "usage: restore-drill.sh <backup-dir>"
PASSPHRASE_FILE="$(env_value BACKUP_PASSPHRASE_FILE)"
POSTGRES_IMAGE="${BACKUP_HELPER_IMAGE:-postgres:16-alpine}"
MONGO_IMAGE="${DRILL_MONGO_IMAGE:-mongo:7.0}"

work="$(mktemp -d)"
postgres="restore-drill-$$-postgres"
mongo="restore-drill-$$-mongo"
cleanup() {
  docker rm -f -v "${postgres}" "${mongo}" >/dev/null 2>&1 || true
  rm -rf "${work}"
}
trap cleanup EXIT

verify_and_unpack "${BACKUP}" "${work}"

wait_for() {
  local tries=0
  until docker exec "$@" >/dev/null 2>&1; do
    tries=$((tries + 1))
    [[ "${tries}" -lt 90 ]] || die "container $1 did not become ready"
    sleep 1
  done
}

echo "==> Starting throwaway databases"
docker run -d --name "${postgres}" --network none -e POSTGRES_PASSWORD=drill-only -e POSTGRES_DB=commerce_lab \
  -v "${REPO_DIR}/scripts/init-postgres-roles.sh:/docker-entrypoint-initdb.d/01-init-roles.sh:ro" "${POSTGRES_IMAGE}" >/dev/null
docker run -d --name "${mongo}" --network none "${MONGO_IMAGE}" --wiredTigerCacheSizeGB 0.25 >/dev/null
wait_for "${postgres}" pg_isready -h 127.0.0.1 -U postgres -d commerce_lab
wait_for "${mongo}" mongosh --quiet --eval 'db.runCommand({ping: 1})'

echo "==> Restoring"
docker exec -i "${postgres}" pg_restore -U postgres -d commerce_lab --clean --if-exists --exit-on-error < "${work}/postgres.dump"
docker exec -i "${mongo}" mongorestore --quiet --drop --archive < "${work}/mongo.archive"

docker exec -i "${postgres}" psql -U postgres -d commerce_lab -v ON_ERROR_STOP=1 -q -At > "${work}/postgres.restored" <<'SQL'
SELECT format('SELECT %L || '' '' || count(*) FROM %I.%I', schemaname || '.' || tablename, schemaname, tablename)
FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema') ORDER BY schemaname, tablename \gexec
SQL
docker exec "${mongo}" mongosh --quiet --eval 'const d = db.getSiblingDB("commerce_lab_doc"); d.getCollectionNames().filter(n => !n.startsWith("system.")).forEach(n => print("commerce_lab_doc." + n + " " + d.getCollection(n).countDocuments()))' |
  LC_ALL=C sort > "${work}/mongo.restored"
docker run --rm -i --network none "${POSTGRES_IMAGE}" sh -c 'mkdir /restore && tar -xzf - -C /restore && find /restore ! -type d | wc -l' \
  < "${work}/objects.tar.gz" | tr -d ' ' > "${work}/objects.restored"

FAILURES=0
compare() {
  if diff <(tr -d ' ' < "$2") <(tr -d ' ' < "$3") >/dev/null; then
    echo "PASS $1: $4"
  else
    echo "FAIL $1 differs (expected on the left, restored on the right):"
    diff "$2" "$3" || true
    FAILURES=$((FAILURES + 1))
  fi
}
compare "PostgreSQL row counts" "${work}/postgres.counts" "${work}/postgres.restored" "$(wc -l < "${work}/postgres.counts" | tr -d ' ') tables"
compare "MongoDB document counts" "${work}/mongo.counts" "${work}/mongo.restored" "$(wc -l < "${work}/mongo.counts" | tr -d ' ') collections"
compare "object storage files" "${work}/objects.count" "${work}/objects.restored" "$(tr -d ' ' < "${work}/objects.count") files"
[[ "${FAILURES}" -eq 0 ]] || die "restore drill failed"
echo "Restore drill passed for ${BACKUP}"
