#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 2 ]]; then
  echo "Usage: $0 <compose-project> <out-dir>" >&2
  exit 2
fi
project="$1"
out_dir="$2"

cd "$(dirname "$0")/.."

services="$(docker compose -p "${project}" --profile app ps -a --services)"
if [[ -z "${services}" ]]; then
  echo "No containers found for Compose project ${project}" >&2
  exit 1
fi

mkdir -p "${out_dir}"
for service in ${services}; do
  docker compose -p "${project}" --profile app logs --no-color "${service}" > "${out_dir}/${service}.log" 2>&1
  echo "${out_dir}/${service}.log"
done
