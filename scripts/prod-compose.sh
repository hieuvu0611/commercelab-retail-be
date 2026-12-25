#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "$0")/lib/deploy-common.sh"

IMAGE_TAG="$(release_value current IMAGE_TAG)"
FRONTEND_TAG="$(release_value current FRONTEND_TAG)"
[[ -n "${IMAGE_TAG}" ]] && export IMAGE_TAG FRONTEND_TAG
compose "$@"
