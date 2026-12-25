#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"
source "$(dirname "$0")/lib/backup-common.sh"

OUT=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) ENV_FILE="$2"; shift 2 ;;
    --out) OUT="$2"; shift 2 ;;
    *) echo "Usage: backup.sh [--env-file <file>] [--out <dir>]" >&2; exit 2 ;;
  esac
done

PROJECT="$(env_value COMPOSE_PROJECT_NAME)"
PROJECT="${PROJECT:-commercelab-prod}"
OUT="${OUT:-$(env_value BACKUP_DIR)}"
OUT="${OUT:-${REPO_DIR}/backups}"
KEEP="$(env_value BACKUP_KEEP)"
KEEP="${KEEP:-7}"
PASSPHRASE_FILE="$(env_value BACKUP_PASSPHRASE_FILE)"
OFFSITE_COMMAND="$(env_value BACKUP_OFFSITE_COMMAND)"
HELPER_IMAGE="${BACKUP_HELPER_IMAGE:-postgres:16-alpine}"
[[ "${KEEP}" =~ ^[1-9][0-9]*$ ]] || die "BACKUP_KEEP must be a positive number"
[[ -z "${PASSPHRASE_FILE}" || -s "${PASSPHRASE_FILE}" ]] || die "BACKUP_PASSPHRASE_FILE ${PASSPHRASE_FILE} is missing or empty"

postgres="$(container postgres)"
mongo="$(container mongodb)"
storage="$(container object-storage)"

umask 077
mkdir -p "${OUT}"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
[[ ! -e "${OUT}/${stamp}" ]] || die "${OUT}/${stamp} already exists"
work="${OUT}/.partial-${stamp}-$$"
mkdir "${work}"
trap 'rm -rf "${work}"; docker exec "${postgres}" rm -rf "/tmp/backup-$$" >/dev/null 2>&1 || true' EXIT

echo "==> PostgreSQL"
docker exec "${postgres}" mkdir -p "/tmp/backup-$$"
docker exec -i -e "WORK=/tmp/backup-$$" "${postgres}" psql -U postgres -d commerce_lab -v ON_ERROR_STOP=1 -q -At >/dev/null <<'SQL'
BEGIN ISOLATION LEVEL REPEATABLE READ;
SELECT pg_export_snapshot() AS snapshot \gset
\setenv SNAPSHOT :snapshot
\! pg_dump -U postgres -d commerce_lab --format=custom --snapshot="$SNAPSHOT" --file="$WORK/postgres.dump" && touch "$WORK/ok"
\o /tmp/backup.counts
SELECT format('SELECT %L || '' '' || count(*) FROM %I.%I', schemaname || '.' || tablename, schemaname, tablename)
FROM pg_tables WHERE schemaname NOT IN ('pg_catalog', 'information_schema') ORDER BY schemaname, tablename \gexec
\o
\! mv /tmp/backup.counts "$WORK/postgres.counts"
COMMIT;
SQL
docker exec "${postgres}" test -f "/tmp/backup-$$/ok" || die "pg_dump failed"
docker exec "${postgres}" cat "/tmp/backup-$$/postgres.dump" > "${work}/postgres.dump"
docker exec "${postgres}" cat "/tmp/backup-$$/postgres.counts" > "${work}/postgres.counts"

echo "==> MongoDB"
docker exec "${mongo}" sh -c 'exec mongodump ${MONGO_INITDB_ROOT_USERNAME:+--username "$MONGO_INITDB_ROOT_USERNAME" --password "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin} --db commerce_lab_doc --archive' \
  > "${work}/mongo.archive" 2> "${work}/mongo.log" || { cat "${work}/mongo.log" >&2; die "mongodump failed"; }
tr -d '`' < "${work}/mongo.log" | sed -n 's/.*done dumping \([^ ]*\) (\([0-9]*\) documents\{0,1\}).*/\1 \2/p' | LC_ALL=C sort > "${work}/mongo.counts"
rm "${work}/mongo.log"

echo "==> Object storage"
docker run --rm --volumes-from "${storage}:ro" "${HELPER_IMAGE}" tar -czf - -C /data . > "${work}/objects.tar.gz" ||
  die "could not archive object storage"
tar -tzf "${work}/objects.tar.gz" | grep -c -v '/$' > "${work}/objects.count" || true

encrypted="false"
if [[ -n "${PASSPHRASE_FILE}" ]]; then
  encrypted="true"
  for file in "${work}"/*; do
    openssl enc -aes-256-cbc -pbkdf2 -iter 200000 -salt -in "${file}" -out "${file}.enc" -pass "file:${PASSPHRASE_FILE}"
    rm "${file}"
  done
fi
(cd "${work}" && checksum ./* > SHA256SUMS)
printf 'createdEpoch=%s\nproject=%s\nencrypted=%s\nrelease=%s\n' \
  "$(date +%s)" "${PROJECT}" "${encrypted}" "$(release_value current IMAGE_TAG)" > "${work}/manifest"
mv "${work}" "${OUT}/${stamp}"
echo "==> Backup written to ${OUT}/${stamp}"

count=0
for directory in $(ls -1r "${OUT}" | grep -E '^[0-9]{8}T[0-9]{6}Z$'); do
  count=$((count + 1))
  [[ "${count}" -le "${KEEP}" ]] || rm -rf "${OUT:?}/${directory}"
done

if [[ -n "${OFFSITE_COMMAND}" ]]; then
  echo "==> Offsite copy"
  BACKUP_PATH="${OUT}/${stamp}" sh -c "${OFFSITE_COMMAND}" || die "offsite copy failed; the local backup is kept"
fi
