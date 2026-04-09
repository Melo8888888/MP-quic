#!/bin/bash
# Baseline comparison experiment
# Runs both baseline and receiver-driven versions, outputs results for comparison
#
# Usage: ./scripts/run_baseline_test.sh
# Requirements: sender must be running on remote server

set -e

PROJECT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
SERVER="123.56.254.178:4242"
OUTPUT_BASE="/tmp/experiment_$(date +%Y%m%d_%H%M%S)"

echo "============================================"
echo "  Baseline vs Receiver-Driven Comparison"
echo "============================================"
echo "Server: $SERVER"
echo "Output: $OUTPUT_BASE"
echo ""

mkdir -p "$OUTPUT_BASE/baseline" "$OUTPUT_BASE/receiver_driven"

# --- Test 1: Baseline (single path) ---
echo "[1/4] Baseline - Single Path..."
cd "$PROJECT_DIR"
go build -o /tmp/receiver_rd ./cmd/receiver/
/tmp/receiver_rd -addr "$SERVER" -mp=false -rhw=true -out "$OUTPUT_BASE/baseline_sp" 2>&1 | tee "$OUTPUT_BASE/baseline_sp.log"
echo ""
sleep 3

# --- Test 2: Baseline (multipath, round-robin) ---
echo "[2/4] Baseline - Multipath (Round-Robin)..."
/tmp/receiver_rd -addr "$SERVER" -mp=true -rhw=true -out "$OUTPUT_BASE/baseline_mp" 2>&1 | tee "$OUTPUT_BASE/baseline_mp.log"
echo ""
sleep 3

# --- Test 3: Receiver-driven (will differ after mechanism implementation) ---
echo "[3/4] Receiver-Driven - Single Path..."
/tmp/receiver_rd -addr "$SERVER" -mp=false -rhw=true -out "$OUTPUT_BASE/rd_sp" 2>&1 | tee "$OUTPUT_BASE/rd_sp.log"
echo ""
sleep 3

echo "[4/4] Receiver-Driven - Multipath..."
/tmp/receiver_rd -addr "$SERVER" -mp=true -rhw=true -out "$OUTPUT_BASE/rd_mp" 2>&1 | tee "$OUTPUT_BASE/rd_mp.log"
echo ""

echo "============================================"
echo "  Results saved to: $OUTPUT_BASE"
echo "============================================"
echo ""
echo "Files:"
find "$OUTPUT_BASE" -type f | sort
