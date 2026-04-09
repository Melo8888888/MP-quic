#!/usr/bin/env python3
"""Annotate *_tcpdup_bothacked.csv with wlan.fc.retry and radiotap.data_retries per frame,
and compute per-pcap statistics: how many pseudo-retransmission pairs have any wireless retry flag.

Usage: python3 check_retry_flags.py
Outputs annotated CSVs next to originals with suffix _annotated.csv and prints summaries.
"""
import csv
import glob
import subprocess
from pathlib import Path
from collections import defaultdict
import shlex


def query_flags(pcap_path, frames):
    # frames: iterable of ints
    if not frames:
        return {}
    # build tshark filter
    expr = " or ".join(f"(frame.number == {f})" for f in frames)
    cmd = [
        "tshark", "-r", str(pcap_path), "-Y", expr,
        "-T", "fields", "-e", "frame.number", "-e", "wlan.fc.retry", "-e", "radiotap.data_retries",
        "-E", "header=n", "-E", "separator=,",
    ]
    p = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    out, err = p.communicate()
    if p.returncode != 0:
        print(f"tshark failed for {pcap_path}: {err.strip()}")
        return {}
    mapping = {}
    for line in out.splitlines():
        parts = line.split(",")
        if len(parts) < 1:
            continue
        fno = parts[0].strip()
        wlan = parts[1].strip() if len(parts) > 1 else ""
        rad = parts[2].strip() if len(parts) > 2 else ""
        try:
            fn = int(fno)
        except ValueError:
            continue
        wlanb = False
        if wlan.lower() in ("1", "true"):
            wlanb = True
        radv = None
        if rad != "":
            try:
                radv = int(rad)
            except ValueError:
                radv = None
        mapping[fn] = (wlanb, radv)
    return mapping


def process_file(csv_path):
    p = Path(csv_path)
    rows = []
    frames = set()
    with p.open() as f:
        r = csv.DictReader(f)
        for row in r:
            # frame1, frame2
            try:
                f1 = int(row.get("frame1", "") or 0)
            except ValueError:
                f1 = 0
            try:
                f2 = int(row.get("frame2", "") or 0)
            except ValueError:
                f2 = 0
            rows.append((row, f1, f2))
            if f1:
                frames.add(f1)
            if f2:
                frames.add(f2)

    flags = query_flags(p.with_suffix("").with_suffix("").parent / p.name.replace("_tcpdup_bothacked.csv", ".pcap"), frames)
    # sometimes naming mismatch; try infer pcap name: remove suffix and add .pcap
    if not flags:
        # try same directory and same stem before suffix
        pcap_guess = p.parent / (p.stem.replace("_tcpdup_bothacked", "") + ".pcap")
        if pcap_guess.exists():
            flags = query_flags(pcap_guess, frames)

    annotated = []
    counts = defaultdict(int)
    for row, f1, f2 in rows:
        f1_flags = flags.get(f1, (False, None))
        f2_flags = flags.get(f2, (False, None))
        any_retry = False
        if f1_flags[0] or (f1_flags[1] is not None and f1_flags[1] > 0):
            any_retry = True
        if f2_flags[0] or (f2_flags[1] is not None and f2_flags[1] > 0):
            any_retry = True
        # classify
        wlan_any = (f1_flags[0] or f2_flags[0])
        radiotap_any = ((f1_flags[1] is not None and f1_flags[1] > 0) or (f2_flags[1] is not None and f2_flags[1] > 0))
        if wlan_any and radiotap_any:
            cls = "both"
        elif wlan_any:
            cls = "wlan_only"
        elif radiotap_any:
            cls = "radiotap_only"
        else:
            cls = "none"
        counts[cls] += 1
        counts["total"] += 1
        annotated.append((row, f1_flags, f2_flags, any_retry, cls))

    out_path = p.with_name(p.stem + "_annotated.csv")
    with out_path.open("w", newline="") as f:
        fieldnames = list(rows[0][0].keys()) if rows else []
        extra = ["f1_wlan_retry", "f1_radiotap_retries", "f2_wlan_retry", "f2_radiotap_retries", "any_wireless_retry", "class"]
        w = csv.DictWriter(f, fieldnames=fieldnames + extra)
        w.writeheader()
        for row, f1_flags, f2_flags, any_retry, cls in annotated:
            out = dict(row)
            out["f1_wlan_retry"] = int(f1_flags[0])
            out["f1_radiotap_retries"] = f1_flags[1] if f1_flags[1] is not None else ""
            out["f2_wlan_retry"] = int(f2_flags[0])
            out["f2_radiotap_retries"] = f2_flags[1] if f2_flags[1] is not None else ""
            out["any_wireless_retry"] = int(any_retry)
            out["class"] = cls
            w.writerow(out)

    # print summary
    total = counts["total"]
    print(f"File: {p.name}: total pairs={total}")
    for k in ("both", "wlan_only", "radiotap_only", "none"):
        v = counts.get(k, 0)
        pct = (v / total * 100) if total else 0
        print(f"  {k}: {v} ({pct:.1f}%)")
    print(f"Annotated CSV: {out_path}")


def main():
    files = glob.glob("/home/cc3/mp-quic-project/multipath-quic-go/scripts/raw_pcaps/*_tcpdup_bothacked.csv")
    if not files:
        print("No *_tcpdup_bothacked.csv files found")
        return
    for f in files:
        process_file(f)


if __name__ == '__main__':
    main()
