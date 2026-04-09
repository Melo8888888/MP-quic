#!/usr/bin/env python3
"""Extract wlan.seq and timestamps from a pcap using tshark and
compute time differences between frames with the same wlan sequence.

Outputs two CSV files next to the pcap:
 - <pcap>_wlanseq_pairs.csv            (all pairs for same seq)
 - <pcap>_wlanseq_pairs_lt0.5ms.csv     (only pairs with diff < 0.5 ms)

Usage: python3 filter_wlan_seq.py /path/to/file.pcap
"""
import csv
import subprocess
import sys
from collections import defaultdict
from pathlib import Path

MIN_DIFF_S = 0.002
 
 

def ensure_tshark():
    try:
        subprocess.run(["tshark", "-v"], check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    except Exception:
        print("tshark not found or not executable - please install tshark.")
        sys.exit(2)


def extract_seq_times(pcap_path):
    # Use tshark to print wlan.seq and frame.time_epoch, CSV
    cmd = [
        "tshark", "-r", str(pcap_path), "-T", "fields",
        "-e", "wlan.seq",
        "-e", "frame.time_epoch",
        "-E", "header=n",
        "-E", "separator=,",
    ]
    p = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    out, err = p.communicate()
    if p.returncode != 0:
        print(f"tshark failed: {err.strip()}")
        sys.exit(3)

    seq_times = defaultdict(list)
    for line in out.splitlines():
        parts = line.split(",")
        if len(parts) < 2:
            continue
        seq_raw, time_raw = parts[0].strip(), parts[1].strip()
        if seq_raw == "" or time_raw == "":
            continue
        try:
            seq = int(seq_raw)
            ts = float(time_raw)
        except ValueError:
            continue
        seq_times[seq].append(ts)
    return seq_times


def compute_pairs(seq_times):
    # For each seq, compute all unordered pairs (i<j) and their time diffs
    pairs = []  # tuples: (seq, ts1, ts2, diff_s)
    for seq, times in seq_times.items():
        if len(times) < 2:
            continue
        times_sorted = sorted(times)
        n = len(times_sorted)
        for i in range(n):
            for j in range(i + 1, n):
                t1 = times_sorted[i]
                t2 = times_sorted[j]
                diff = abs(t2 - t1)
                pairs.append((seq, t1, t2, diff))
    return pairs


def write_csvs(pcap_path, pairs):
    pcap = Path(pcap_path)
    out_all = pcap.with_name(pcap.stem + "_wlanseq_pairs.csv")
    out_filtered = pcap.with_name(pcap.stem + "_wlanseq_pairs_lt0.5ms.csv")

    with out_all.open("w", newline="") as fa, out_filtered.open("w", newline="") as ff:
        writer_all = csv.writer(fa)
        writer_f = csv.writer(ff)
        writer_all.writerow(["seq", "ts1_epoch", "ts2_epoch", "diff_s", "diff_ms"])
        writer_f.writerow(["seq", "ts1_epoch", "ts2_epoch", "diff_s", "diff_ms"])
        for seq, t1, t2, diff in pairs:
            row = [seq, f"{t1:.9f}", f"{t2:.9f}", f"{diff:.9f}", f"{diff*1000:.6f}"]
            writer_all.writerow(row)
            if diff <= MIN_DIFF_S:
                writer_f.writerow(row)

    return out_all, out_filtered


def summarize(out_all, out_filtered):
    import os
    s_all = os.path.getsize(out_all)
    s_f = os.path.getsize(out_filtered)
    print(f"Wrote: {out_all} ({s_all} bytes)")
    print(f"Wrote: {out_filtered} ({s_f} bytes)  -- pairs with diff <= {MIN_DIFF_S*1000} ms")


def main():
    if len(sys.argv) < 2:
        print("Usage: filter_wlan_seq.py /path/to/file.pcap")
        sys.exit(1)
    pcap_path = sys.argv[1]
    ensure_tshark()
    print(f"Processing: {pcap_path}")
    seq_times = extract_seq_times(pcap_path)
    total_seqs = len(seq_times)
    multi = sum(1 for v in seq_times.values() if len(v) > 1)
    print(f"Found {total_seqs} unique wlan.seq values, {multi} have multiple frames")
    pairs = compute_pairs(seq_times)
    print(f"Computed {len(pairs)} pairs total")
    out_all, out_filtered = write_csvs(pcap_path, pairs)
    summarize(out_all, out_filtered)


if __name__ == "__main__":
    main()
