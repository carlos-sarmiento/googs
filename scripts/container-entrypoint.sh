#!/bin/sh
set -eu

# Kalip's unconfigured mode preserves explicitly mounted local configuration;
# an incomplete or failed configured fetch is fatal, never a stale fallback.
if [ "${1:-}" = "serve" ]; then
  /usr/local/bin/kalip-init --mode 0600
fi
exec /app/googs "$@"
