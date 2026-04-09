#!/usr/bin/env bash
set -euo pipefail

# Simple WiFi-only runner for the multipath-quic-go client.
# This script intentionally does NOT configure policy routing or cellular settings.
# It defaults to using the WiFi interface only.

WIFI_IF=${WIFI_IF:-wlp0s20f3}
# Allow overriding via environment: export URL=https://host:port/path
URL=${URL:-https://123.56.254.178:5203/demo/echo}
SECONDS_RUN=${SECONDS_RUN:-12}
CHUNK=${CHUNK:-131072}
MPM_IFACES=${MPM_IFACES:-"${WIFI_IF}"}

echo "[INFO] WIFI_IF=$WIFI_IF MPM_IFACES=$MPM_IFACES"

CLIENT="/home/cc3/mp-quic-project/multipath-quic-go/quic-post-cellular"
[ -x "$CLIENT" ] || CLIENT="/home/cc3/mp-quic-project/multipath-quic-go/bin/quic-post-cellular"
[ -x "$CLIENT" ] || { echo "[ERR] client not found" >&2; exit 1; }

echo "[INFO] QUIC_ACTIVE_INTERVAL_MS=${QUIC_ACTIVE_INTERVAL_MS:-} QUIC_ACTIVE_LOG_MS=${QUIC_ACTIVE_LOG_MS:-} QUIC_ACTIVE_QUEUE_MS=${QUIC_ACTIVE_QUEUE_MS:-}"
echo "[RUN] $CLIENT -m=true -mpm -mpm-ifaces ${MPM_IFACES} -seconds ${SECONDS_RUN} -chunk ${CHUNK} -url ${URL} -v"

# Run the client. No policy routing or rp_filter changes here ¡ª traffic will follow system default
# (typically the WiFi interface). If you need to force a different outgoing IP, set appropriate
# system routes or run the client with a different source IP.

sudo env \
    QUIC_ACTIVE_OBSERVE=1 \
    QUIC_ACTIVE_QUEUE_IFACES="${MPM_IFACES}" \
    QUIC_ACTIVE_INTERVAL_MS="${QUIC_ACTIVE_INTERVAL_MS:-}" \
    QUIC_ACTIVE_LOG_MS="${QUIC_ACTIVE_LOG_MS:-}" \
    QUIC_ACTIVE_QUEUE_MS="${QUIC_ACTIVE_QUEUE_MS:-}" \
    "$CLIENT" -m=true -mpm -mpm-ifaces "${MPM_IFACES}" -seconds "$SECONDS_RUN" -chunk "$CHUNK" -url "$URL" | egrep 'AMM/(OBSERVE|QUEUE)|WIFI/QUEUE' || true
