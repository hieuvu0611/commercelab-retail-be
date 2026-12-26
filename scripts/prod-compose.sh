#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"

IMAGE_TAG="$(release_value current IMAGE_TAG)"
[[ -z "${IMAGE_TAG}" ]] || export IMAGE_TAG
compose "$@"
