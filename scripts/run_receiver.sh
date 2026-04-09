#!/bin/bash
# Run receiver (local) connecting to remote sender
# Usage: ./scripts/run_receiver.sh [options]
#   -s  : single path mode (default: multipath)
#   -a  : server address (default: 123.56.254.178:4242)

set -e

PROJECT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
SERVER_ADDR="123.56.254.178:4242"
MULTIPATH="true"
OUTPUT_DIR="/tmp/recv_test"

while getopts "sa:o:" opt; do
    case $opt in
        s) MULTIPATH="false" ;;
        a) SERVER_ADDR="$OPTARG" ;;
        o) OUTPUT_DIR="$OPTARG" ;;
    esac
done

echo "=== Building receiver ==="
cd "$PROJECT_DIR"
go build -o bin/receiver ./cmd/receiver/

echo "=== Network interfaces ==="
echo "WiFi (wlp0s20f3):"
ip addr show wlp0s20f3 2>/dev/null | grep "inet " || echo "  not available"
echo "Cellular (wwan0):"
ip addr show wwan0 2>/dev/null | grep "inet " || echo "  not available"

echo ""
echo "=== Starting receiver ==="
echo "Server: $SERVER_ADDR"
echo "Multipath: $MULTIPATH"
echo "Output: $OUTPUT_DIR"
echo ""

./bin/receiver -addr "$SERVER_ADDR" -mp="$MULTIPATH" -out "$OUTPUT_DIR"
