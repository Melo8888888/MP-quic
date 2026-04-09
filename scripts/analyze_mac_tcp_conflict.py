#!/usr/bin/env python3
"""Analyze correlation between Wi-Fi MAC retries (Radiotap / 802.11)
and TCP retransmissions / throughput / RTT from two pcap files.

Usage (example):

  cd /home/cc3/mp-quic-project/multipath-quic-go/scripts
  ./analyze_mac_tcp_conflict.py \
	  --air raw_pcaps/air_1763274332.pcap \
	  --l4  raw_pcaps/l4_direct_1763274335.pcap \
	  --bin 1.0

This script is intentionally self-contained and uses tshark under the hood
instead of depending on heavy Python pcap libraries. It produces numeric
summaries that you can quote directly in a report:

  * per-second MAC retry counts (TX/RX) from the air pcap
  * per-second TCP retransmission counts from the L4 pcap
  * per-second TCP bytes (throughput proxy) from the L4 pcap
  * simple correlation metrics between L2/L4
  * basic RTT statistics overall vs. during high-MAC-retry windows

Requirements:
  * tshark must be installed and in PATH
  * the air pcap must contain Radiotap+802.11 frames
  * the L4 pcap should contain decoded TCP traffic
"""

from __future__ import annotations

import argparse
import csv
import subprocess
import sys
from dataclasses import dataclass
from typing import Dict, List, Tuple


def run_tshark(args: List[str]) -> str:
	"""Run tshark with given arguments, return stdout as text.

	Raises RuntimeError if tshark exits with non-zero status.
	"""

	try:
		proc = subprocess.run(
			["tshark", *args],
			stdout=subprocess.PIPE,
			stderr=subprocess.PIPE,
			check=True,
			text=True,
		)
	except FileNotFoundError as exc:
		raise RuntimeError("tshark not found in PATH; please install wireshark/tshark") from exc
	except subprocess.CalledProcessError as exc:
		raise RuntimeError(f"tshark failed: {' '.join(args)}\n{exc.stderr}") from exc
	return proc.stdout


def bin_time(t: float, bin_size: float) -> int:
	"""Map a floating-point time (seconds) into an integer bin index."""

	if t < 0:
		return 0
	return int(t // bin_size)


@dataclass
class PerBinStats:
	# L2 metrics (frame-level and attempt-level)
	l2_retry_frames_tx: int = 0      # number of TX frames with radiotap.data_retries > 0
	l2_retry_frames_rx: int = 0      # number of RX frames with wlan.fc.retry == 1
	l2_retry_attempts_tx: int = 0    # sum of radiotap.data_retries over TX frames
	# For convenience, keep a legacy-style aggregate for correlation/printing
	l2_retry_total: int = 0          # total MAC retry "intensity" (attempts_tx + frames_rx)

	# L4 metrics
	l4_retx: int = 0                 # TCP retransmissions
	l4_bytes: int = 0                # TCP bytes in this bin

	# RTT metrics (seconds) aggregated per bin
	rtt_sum: float = 0.0             # sum of RTT samples in this bin
	rtt_count: int = 0               # number of RTT samples in this bin
	rtt_min: float | None = None     # min RTT in this bin
	rtt_max: float | None = None     # max RTT in this bin


def collect_l2_retries(air_pcap: str, bin_size: float) -> Dict[int, PerBinStats]:
	"""Collect L2 retry counts from air pcap in a single pass.

	This performs one tshark invocation that emits time, radiotap.data_retries,
	and wlan.fc.retry fields; the function aggregates per-bin frame counts and
	retry-attempt sums.
	"""

	stats: Dict[int, PerBinStats] = {}

	# Single-pass tshark: emit time, data_retries (may be empty), wlan.fc.retry (may be empty)
	out = run_tshark([
		"-r",
		air_pcap,
		"-T",
		"fields",
		"-e",
		"frame.time_relative",
		"-e",
		"radiotap.data_retries",
		"-e",
		"wlan.fc.retry",
		"-E",
		"separator=,",
	])

	for line in out.splitlines():
		line = line.strip()
		if not line:
			continue
		parts = line.split(",")
		# Normalize parts to length 3: time, data_retries, wlan.fc.retry
		# Possible formats: "<time>", "<time> <retries>", "<time> <retries> <retrybit>"
		try:
			t = float(parts[0])
		except Exception:
			continue
		retries = 0
		retrybit = "0"
		if len(parts) >= 2 and parts[1] != "":
			try:
				retries = int(parts[1])
			except Exception:
				retries = 0
		if len(parts) >= 3 and parts[2] != "":
			# Normalize common truthy values that tshark may emit for the retry bit.
			v = parts[2].strip().lower()
			if v in ("1", "true", "t", "yes", "y"):
				retrybit = "1"
			else:
				retrybit = "0"

		b = bin_time(t, bin_size)
		s = stats.setdefault(b, PerBinStats())
		# If radiotap.data_retries present and >0, count frame and add attempts
		if retries > 0:
			s.l2_retry_frames_tx += 1
			s.l2_retry_attempts_tx += retries
			s.l2_retry_total += retries
		# If wlan.fc.retry bit set (==1), count as RX retry-marked frame
		if retrybit == "1":
			s.l2_retry_frames_rx += 1
			s.l2_retry_total += 1

	return stats


def collect_l4_retx_and_bytes(l4_pcap: str, bin_size: float) -> Tuple[Dict[int, PerBinStats], List[Tuple[float, float]]]:
	"""Collect TCP retransmissions, bytes, and RTT samples from L4 pcap in one pass.

	Returns a tuple: (per-bin stats dict, list of (time, rtt) samples).
	"""

	stats: Dict[int, PerBinStats] = {}
	rtt_samples: List[Tuple[float, float]] = []

	# Single-pass tshark: time, frame.len, tcp.analysis.retransmission (present as non-empty), tcp.analysis.ack_rtt
	out = run_tshark([
		"-r",
		l4_pcap,
		"-T",
		"fields",
		"-e",
		"frame.time_relative",
		"-e",
		"frame.len",
		"-e",
		"tcp.analysis.retransmission",
		"-e",
		"tcp.analysis.ack_rtt",
		"-E",
		"separator=,",
	])

	for line in out.splitlines():
		line = line.strip()
		if not line:
			continue
		parts = line.split(",")
		# parts: time , len , retrans_flag , ack_rtt
		try:
			t = float(parts[0])
		except Exception:
			continue
		length = 0
		retrans = False
		ack_rtt = None
		if len(parts) >= 2 and parts[1] != "":
			try:
				length = int(parts[1])
			except Exception:
				length = 0
		# parts[2] is retrans field (may be empty); parts[3] is ack_rtt (may be empty)
		if len(parts) >= 3 and parts[2] != "":
			retrans = True
		if len(parts) >= 4 and parts[3] != "":
			try:
				ack_rtt = float(parts[3])
			except Exception:
				ack_rtt = None

		b = bin_time(t, bin_size)
		s = stats.setdefault(b, PerBinStats())
		if retrans:
			s.l4_retx += 1
		s.l4_bytes += length
		if ack_rtt is not None:
			rtt_samples.append((t, ack_rtt))

	return stats, rtt_samples


def merge_stats(l2: Dict[int, PerBinStats], l4: Dict[int, PerBinStats]) -> Dict[int, PerBinStats]:
	"""Merge L2 and L4 stats dictionaries into a single per-bin map."""

	merged: Dict[int, PerBinStats] = {}
	for src in (l2, l4):
		for b, s in src.items():
			m = merged.setdefault(b, PerBinStats())
			m.l2_retry_frames_tx += s.l2_retry_frames_tx
			m.l2_retry_frames_rx += s.l2_retry_frames_rx
			m.l2_retry_attempts_tx += s.l2_retry_attempts_tx
			m.l2_retry_total += s.l2_retry_total
			m.l4_retx += s.l4_retx
			m.l4_bytes += s.l4_bytes
	return merged


def pearson_corr(xs: List[float], ys: List[float]) -> float | None:
	"""Compute Pearson correlation coefficient between two series.

	Returns None if fewer than 2 points or zero variance.
	"""

	n = len(xs)
	if n != len(ys) or n < 2:
		return None
	mean_x = sum(xs) / n
	mean_y = sum(ys) / n
	num = 0.0
	den_x = 0.0
	den_y = 0.0
	for x, y in zip(xs, ys):
		dx = x - mean_x
		dy = y - mean_y
		num += dx * dy
		den_x += dx * dx
		den_y += dy * dy
	if den_x <= 0 or den_y <= 0:
		return None
	return num / (den_x ** 0.5 * den_y ** 0.5)


def collect_rtt_samples(l4_pcap: str) -> List[Tuple[float, float]]:
	"""Collect (time, ack_rtt) samples from L4 pcap.

	Only includes frames where tcp.analysis.ack_rtt is present.
	"""

	out = run_tshark([
		"-r",
		l4_pcap,
		"-Y",
		"tcp.analysis.ack_rtt",
		"-T",
		"fields",
		"-e",
		"frame.time_relative",
		"-e",
		"tcp.analysis.ack_rtt",
	])
	samples: List[Tuple[float, float]] = []
	for line in out.splitlines():
		line = line.strip()
		if not line:
			continue
		parts = line.split()
		if len(parts) < 2:
			continue
		try:
			t = float(parts[0])
			rtt = float(parts[1])
		except ValueError:
			continue
		samples.append((t, rtt))
	return samples


def rtt_stats(samples: List[float]) -> Tuple[float, float, float, float]:
	"""Return (min, avg, p95, max) for a list of RTT samples (seconds)."""

	if not samples:
		return (0.0, 0.0, 0.0, 0.0)
	xs = sorted(samples)
	n = len(xs)
	min_v = xs[0]
	max_v = xs[-1]
	avg_v = sum(xs) / n
	# 95th percentile index
	idx_95 = int(0.95 * (n - 1))
	p95_v = xs[idx_95]
	return (min_v, avg_v, p95_v, max_v)


def main() -> None:
	parser = argparse.ArgumentParser(description="Analyze MAC vs TCP retransmission conflict.")
	parser.add_argument("--air", required=True, help="air (L2) pcap file with radiotap+802.11")
	parser.add_argument("--l4", required=True, help="L4 pcap file with TCP traffic")
	parser.add_argument("--bin", type=float, default=1.0, help="time bin size in seconds (default: 1.0)")
	parser.add_argument("--top", type=int, default=10, help="number of most conflicting bins to print")
	parser.add_argument("--csv", type=str, default="", help="optional path to write per-bin CSV summary")
	args = parser.parse_args()

	bin_size = args.bin

	print(f"[*] Using air={args.air}, l4={args.l4}, bin={bin_size}s", file=sys.stderr)

	# 1) Collect per-bin stats (single-pass each pcap)
	l2_stats = collect_l2_retries(args.air, bin_size)
	l4_stats, rtt_samples = collect_l4_retx_and_bytes(args.l4, bin_size)
	stats = merge_stats(l2_stats, l4_stats)

	if not stats:
		print("No per-bin stats collected; check inputs.")
		return

	# 2) Build per-bin RTT stats and vectors for correlation
	# Aggregate RTT samples (we obtained rtt_samples from single-pass L4 parse)
	for (t, rtt) in rtt_samples:
		b = bin_time(t, bin_size)
		s = stats.setdefault(b, PerBinStats())
		s.rtt_sum += rtt
		s.rtt_count += 1
		if s.rtt_min is None or rtt < s.rtt_min:
			s.rtt_min = rtt
		if s.rtt_max is None or rtt > s.rtt_max:
			s.rtt_max = rtt

	# 3) Build vectors for correlation: only bins where we have both sides
	bins_sorted = sorted(stats.keys())
	xs_l2 = []  # MAC retry intensity (total attempts)
	ys_l4 = []  # TCP retransmissions
	ys_bytes = []  # TCP bytes
	for b in bins_sorted:
		s = stats[b]
		xs_l2.append(float(s.l2_retry_total))
		ys_l4.append(float(s.l4_retx))
		ys_bytes.append(float(s.l4_bytes))

	corr_l2_l4 = pearson_corr(xs_l2, ys_l4)
	corr_l2_bytes = pearson_corr(xs_l2, ys_bytes)

	print("=== Per-bin summary (bin index, start_time_s, L2_retry_total, L2_tx_frames, L2_tx_attempts, L2_rx_frames, TCP_retx, TCP_bytes, RTT_avg_ms, RTT_p95_ms, RTT_max_ms) ===")
	for b in bins_sorted:
		s = stats[b]
		t_start = b * bin_size
		# Per-bin RTT stats (simple avg / p95 / max from samples in this bin)
		bin_rtts: List[float] = []
		if s.rtt_count > 0:
			# We don't store the full list; approximate avg/max from aggregate fields,
			# and for p95 we fall back to max for now (fine for bin-level summary).
			avg_rtt = s.rtt_sum / s.rtt_count
			max_rtt = s.rtt_max if s.rtt_max is not None else avg_rtt
			p95_rtt = max_rtt  # approximation: use max as p95 at bin level
		else:
			avg_rtt = 0.0
			p95_rtt = 0.0
			max_rtt = 0.0
		print(
			f"bin={b:4d} t=[{t_start:6.1f},{t_start+bin_size:6.1f}) "
			f"L2_retry={s.l2_retry_total:4d} (tx_frames={s.l2_retry_frames_tx:3d}, tx_attempts={s.l2_retry_attempts_tx:4d}, rx_frames={s.l2_retry_frames_rx:3d}) "
			f"TCP_retx={s.l4_retx:4d} TCP_bytes={s.l4_bytes:8d} "
			f"RTT_avg={avg_rtt*1000:6.2f} ms RTT_p95~={p95_rtt*1000:6.2f} ms RTT_max={max_rtt*1000:6.2f} ms"
		)

	print("\n=== Correlation metrics ===")
	print(f"Pearson corr(L2_retry, TCP_retx) = {corr_l2_l4:.3f}" if corr_l2_l4 is not None else "corr(L2,TCP_retx): NA")
	print(f"Pearson corr(L2_retry, TCP_bytes) = {corr_l2_bytes:.3f}" if corr_l2_bytes is not None else "corr(L2,TCP_bytes): NA")

	# 3) Identify top-k bins where both L2_retry and TCP_retx are large
	scored_bins = sorted(
		bins_sorted,
		key=lambda b: (stats[b].l2_retry_total * max(1, stats[b].l4_retx)),
		reverse=True,
	)

	print(f"\n=== Top {args.top} conflicting bins (high L2_retry and TCP_retx) ===")
	for b in scored_bins[: args.top]:
		s = stats[b]
		t_start = b * bin_size
		if s.rtt_count > 0:
			avg_rtt = s.rtt_sum / s.rtt_count
			max_rtt = s.rtt_max if s.rtt_max is not None else avg_rtt
			p95_rtt = max_rtt
		else:
			avg_rtt = p95_rtt = max_rtt = 0.0
		print(
			f"bin={b:4d} t=[{t_start:6.1f},{t_start+bin_size:6.1f}) "
			f"L2_retry={s.l2_retry_total:4d} (tx_frames={s.l2_retry_frames_tx:3d}, tx_attempts={s.l2_retry_attempts_tx:4d}, rx_frames={s.l2_retry_frames_rx:3d}) "
			f"TCP_retx={s.l4_retx:4d} TCP_bytes={s.l4_bytes:8d} "
			f"RTT_avg={avg_rtt*1000:6.2f} ms RTT_p95~={p95_rtt*1000:6.2f} ms RTT_max={max_rtt*1000:6.2f} ms"
		)

	# 4) RTT statistics overall vs. in high-MAC-retry bins (from rtt_samples)
	times = [t for (t, _) in rtt_samples]
	rtts = [r for (_, r) in rtt_samples]

	overall_min, overall_avg, overall_p95, overall_max = rtt_stats(rtts)
	print("\n=== TCP RTT statistics (tcp.analysis.ack_rtt) ===")
	print(
		f"Overall RTT: min={overall_min*1000:.1f} ms, avg={overall_avg*1000:.1f} ms, "
		f"p95={overall_p95*1000:.1f} ms, max={overall_max*1000:.1f} ms "
		f"(samples={len(rtts)})"
	)

	# Define "high MAC retry" bins as those where total retry intensity exceeds median
	l2_counts = [s.l2_retry_total for s in stats.values()]
	l2_counts_sorted = sorted(l2_counts)
	mid = len(l2_counts_sorted) // 2
	median_l2 = l2_counts_sorted[mid]

	high_retry_bins = {b for b, s in stats.items() if s.l2_retry_total > median_l2}
	high_retry_rtts = [r for (t, r) in rtt_samples if bin_time(t, bin_size) in high_retry_bins]
	low_retry_rtts = [r for (t, r) in rtt_samples if bin_time(t, bin_size) not in high_retry_bins]

	hi_min, hi_avg, hi_p95, hi_max = rtt_stats(high_retry_rtts)
	lo_min, lo_avg, lo_p95, lo_max = rtt_stats(low_retry_rtts)

	print("\n=== RTT conditioned on MAC retry intensity (median split) ===")
	print(
		f"High-MAC-retry bins: RTT min={hi_min*1000:.1f} ms, avg={hi_avg*1000:.1f} ms, "
		f"p95={hi_p95*1000:.1f} ms, max={hi_max*1000:.1f} ms "
		f"(samples={len(high_retry_rtts)})"
	)
	print(
		f"Low-MAC-retry bins:  RTT min={lo_min*1000:.1f} ms, avg={lo_avg*1000:.1f} ms, "
		f"p95={lo_p95*1000:.1f} ms, max={lo_max*1000:.1f} ms "
		f"(samples={len(low_retry_rtts)})"
	)

	# 5) Optional CSV export of per-bin metrics for plotting/post-processing
	if args.csv:
		with open(args.csv, "w", newline="") as f:
			writer = csv.writer(f)
			writer.writerow([
				"bin_index",
				"t_start_s",
				"t_end_s",
				"l2_retry_total",
				"l2_tx_frames",
				"l2_tx_attempts",
				"l2_rx_frames",
				"tcp_retx",
				"tcp_bytes",
				"rtt_avg_ms",
				"rtt_min_ms",
				"rtt_max_ms",
				"rtt_count",
			])
			for b in bins_sorted:
				s = stats[b]
				t_start = b * bin_size
				t_end = t_start + bin_size
				if s.rtt_count > 0:
					avg_rtt = s.rtt_sum / s.rtt_count
					min_rtt = s.rtt_min if s.rtt_min is not None else avg_rtt
					max_rtt = s.rtt_max if s.rtt_max is not None else avg_rtt
				else:
					avg_rtt = min_rtt = max_rtt = 0.0
				writer.writerow([
					b,
					f"{t_start:.6f}",
					f"{t_end:.6f}",
					s.l2_retry_total,
					s.l2_retry_frames_tx,
					s.l2_retry_attempts_tx,
					s.l2_retry_frames_rx,
					s.l4_retx,
					s.l4_bytes,
					avg_rtt * 1000.0,
					min_rtt * 1000.0,
					max_rtt * 1000.0,
					s.rtt_count,
				])


if __name__ == "__main__":
	main()

