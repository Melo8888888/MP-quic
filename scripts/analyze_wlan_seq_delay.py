#!/usr/bin/env python3
"""analyze_wlan_seq_delay.py

Compute per-802.11-sequence retransmission counts and the elapsed time
between first and last observed transmission for each (sa, seq, da).

Outputs:
- {out_prefix}_per_seq.csv : per-sequence summary (one row per (sa,seq,da))
- {out_prefix}_summary.json : aggregate statistics (total, retx counts, percentiles)

Notes/assumptions:
- This script uses repeated observations of the same (sa, seq, da) as a
  proxy for retransmissions when radiotap.data_retries or wlan.fc.retry are
  not available or not reliable in the capture.
- If you have radiotap.data_retries available in your tshark export, re-run
  extraction including that field and I can adapt the analysis to use it
  directly.
"""
import argparse
import csv
import json
from collections import defaultdict, Counter
from statistics import median
import math


def parse_bool(s):
    return s.lower() in ("1", "true", "t", "yes", "y")


def percentile(sorted_list, p):
    if not sorted_list:
        return None
    k = (len(sorted_list)-1) * (p/100.0)
    f = math.floor(k)
    c = math.ceil(k)
    if f == c:
        return sorted_list[int(k)]
    d0 = sorted_list[f] * (c-k)
    d1 = sorted_list[c] * (k-f)
    return d0 + d1


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--in", dest="infile", required=True,
                   help="CSV extracted from tshark containing at least: frame.time_relative,wlan.seq,wlan.sa,wlan.da")
    p.add_argument("--out-prefix", dest="out_prefix", default="wlan_seq_delay",
                   help="prefix for output files")
    p.add_argument("--ap-mac", dest="ap_mac", default=None,
                   help="(optional) MAC of the AP to use for direction labeling")
    args = p.parse_args()

    groups = defaultdict(list)  # key: (sa, seq, da) -> list of times
    mac_counts = Counter()

    with open(args.infile, newline='') as f:
        reader = csv.DictReader(f)
        for row in reader:
            # expect frame.time_relative, wlan.seq, wlan.sa, wlan.da
            try:
                t = float(row.get('frame.time_relative', row.get('frame.time', 0)))
            except Exception:
                continue
            seq = row.get('wlan.seq')
            sa = row.get('wlan.sa')
            da = row.get('wlan.da')
            if not seq or not sa:
                continue
            # normalize macs to lower-case
            sa = sa.lower()
            da = (da or '').lower()
            groups[(sa, seq, da)].append(t)
            mac_counts[sa] += 1

    # infer AP mac if not provided: choose the MAC with most frames
    ap_mac = args.ap_mac.lower() if args.ap_mac else None
    if not ap_mac:
        if mac_counts:
            ap_mac = mac_counts.most_common(1)[0][0]
        else:
            ap_mac = None

    per_seq_rows = []
    durations_ms = []
    durations_ms_by_dir = defaultdict(list)
    retx_counts = []

    for (sa, seq, da), times in groups.items():
        times_sorted = sorted(times)
        first = times_sorted[0]
        last = times_sorted[-1]
        n_obs = len(times_sorted)
        duration_s = last - first
        duration_ms = duration_s * 1000.0
        # direction: if sa == ap_mac => AP->STA else STA->AP (best-effort)
        if ap_mac and sa == ap_mac:
            direction = 'AP->STA'
        else:
            direction = 'STA->AP'

        per_seq_rows.append({
            'sa': sa,
            'da': da,
            'seq': seq,
            'n_observed': n_obs,
            'first_time_s': first,
            'last_time_s': last,
            'duration_ms': round(duration_ms, 6),
            'direction': direction,
        })

        durations_ms.append(duration_ms)
        durations_ms_by_dir[direction].append(duration_ms)
        retx_counts.append(n_obs)

    # write per-seq CSV
    out_csv = f"{args.out_prefix}_per_seq.csv"
    fieldnames = ['sa', 'da', 'seq', 'n_observed', 'first_time_s', 'last_time_s', 'duration_ms', 'direction']
    with open(out_csv, 'w', newline='') as f:
        w = csv.DictWriter(f, fieldnames=fieldnames)
        w.writeheader()
        for r in per_seq_rows:
            w.writerow(r)

    # summary stats
    durations_sorted = sorted([d for d in durations_ms if d is not None])
    total_seqs = len(per_seq_rows)
    seqs_with_retx = sum(1 for r in per_seq_rows if r['n_observed'] > 1)

    def stats_from_list(lst):
        if not lst:
            return {}
        s = sorted(lst)
        return {
            'count': len(s),
            'median_ms': median(s),
            'p95_ms': percentile(s, 95),
            'p99_ms': percentile(s, 99),
            'max_ms': max(s),
            'min_ms': min(s),
        }

    summary = {
        'input_rows': sum(len(v) for v in groups.values()),
        'unique_sequences': total_seqs,
        'sequences_with_retransmissions (observed>1)': seqs_with_retx,
        'retransmission_fraction': seqs_with_retx / total_seqs if total_seqs else None,
        'duration_ms_all': stats_from_list(durations_ms),
        'duration_ms_by_direction': {d: stats_from_list(v) for d, v in durations_ms_by_dir.items()},
        'inferred_ap_mac': ap_mac,
    }

    out_json = f"{args.out_prefix}_summary.json"
    with open(out_json, 'w') as f:
        json.dump(summary, f, indent=2)

    print(f"Wrote: {out_csv}")
    print(f"Wrote: {out_json}")


if __name__ == '__main__':
    main()
