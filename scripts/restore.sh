#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"
source "$(dirname "$0")/lib/backup-common.sh"

BACKUP=""
CONFIRMED="false"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --env-file) ENV_FILE="$2"; shift 2 ;;
    --yes-replace-all-data) CONFIRMED="true"; shift ;;
    -*) echo "Usage: restore.sh <backup-dir> --yes-replace-all-data [--env-file <file>]" >&2; exit 2 ;;
    *) BACKUP="${1%/}"; shift ;;
  esac
done
[[ -n "${BACKUP}" ]] || die "usage: restore.sh <backup-dir> --yes-replace-all-data"
[[ "${CONFIRMED}" == "true" ]] || die "this permanently replaces all current data; repeat with --yes-replace-all-data"
PROJECT="$(env_value COMPOSE_PROJECT_NAME)"
PROJECT="${PROJECT:-commercelab-prod}"
PASSPHRASE_FILE="$(env_value BACKUP_PASSPHRASE_FILE)"
HELPER_IMAGE="${BACKUP_HELPER_IMAGE:-postgres:16-alpine}"

work="$(mktemp -d)"
trap 'rm -rf "${work}"' EXIT
verify_and_unpack "${BACKUP}" "${work}"

postgres="$(container postgres)"
mongo="$(container mongodb)"
storage="$(container object-storage)"

writers=""
for service in ${APP_SERVICES} frontend; do
  id="$(docker ps -q --filter "label=com.docker.compose.project=${PROJECT}" --filter "label=com.docker.compose.service=${service}")"
  writers="${writers} ${id}"
done
writers="$(echo ${writers})"
if [[ -n "${writers}" ]]; then
  echo "==> Stopping application containers"
  docker stop ${writers} >/dev/null
fi

echo "==> PostgreSQL"
docker exec "${postgres}" dropdb -U postgres --force commerce_lab
docker exec "${postgres}" createdb -U postgres commerce_lab
docker exec -i "${postgres}" pg_restore -U postgres -d commerce_lab --exit-on-error < "${work}/postgres.dump"

echo "==> MongoDB"
docker exec -i "${mongo}" sh -c 'exec mongorestore ${MONGO_INITDB_ROOT_USERNAME:+--username "$MONGO_INITDB_ROOT_USERNAME" --password "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin} --quiet --drop --archive' < "${work}/mongo.archive"

echo "==> Object storage"
docker stop "${storage}" >/dev/null
docker run --rm -i --volumes-from "${storage}" "${HELPER_IMAGE}" sh -c 'find /data -mindepth 1 -delete && tar -xzf - -C /data' < "${work}/objects.tar.gz"
docker start "${storage}" >/dev/null

release="$(release_value current IMAGE_TAG)"
if [[ -n "${release}" ]]; then
  echo "==> Applying the migrations of release ${release}"
  export IMAGE_TAG="${release}" FRONTEND_TAG="$(release_value current FRONTEND_TAG)"
  compose run --rm --no-deps migrate || die "migration failed; the application containers stay stopped"
fi

if [[ -n "${writers}" ]]; then
  echo "==> Starting application containers"
  docker start ${writers} >/dev/null
fi
echo "Restore finished from ${BACKUP}; now run scripts/verify-deploy.sh"
