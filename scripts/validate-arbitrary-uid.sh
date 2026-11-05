#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
image="${IMAGE:-googs:uid-validation}"
if [[ "${BUILD:-1}" == "1" ]]; then
  build_context=()
  if [[ -n "${FILE_GO_PROXY_OUTPUT:-}" ]]; then
    build_context+=(--build-context "private-go-proxy=$FILE_GO_PROXY_OUTPUT")
  fi
  docker build "${build_context[@]}" --target validation -t "$image" .
fi
random_uid=$((20001 + RANDOM * 2))
random_gid=$((20001 + RANDOM * 2))
docker run --rm --read-only --user "${random_uid}:${random_gid}" \
  --tmpfs /config:rw,nosuid,nodev,mode=1777 \
  --tmpfs /var/lib/googs:rw,nosuid,nodev,mode=1777 \
  --tmpfs /tmp:rw,nosuid,nodev,mode=1777 \
  "$image"
