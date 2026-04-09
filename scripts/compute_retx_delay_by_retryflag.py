#!/usr/bin/env python3
"""
Compute per-retransmission gaps for frames where wlan.fc.retry==True and the transmitter
is the AP (AP->STA as seen by the monitor).

Reads a time-ordered CSV `wlan_seq_samples.csv` with columns:
  frame.time_relative,wlan.seq,wlan.sa,wlan.da,wlan.fc.retry

Outputs:
  - scripts/retry_gaps_ap_to_sta.csv  (per-retry rows with gap_ms)
  - scripts/retry_gaps_stats.json     (summary statistics)
  - scripts/retry_gaps_topN.csv       (top-N largest gaps)

This script avoids external deps and streams the input file.
"""
import argparse
import csv
import json
import math
import os
from statistics import mean, median, stdev


def percentile(sorted_list, p):
    if not sorted_list:
        return None
    k = (len(sorted_list)-1) * (p/100.0)
    f = math.floor(k)
    c = math.ceil(k)
    if f == c:
        return sorted_list[int(k)]
    d0 = sorted_list[int(f)] * (c-k)
    d1 = sorted_list[int(c)] * (k-f)
    return d0 + d1


def infer_ap_mac(summary_path):
    if not os.path.exists(summary_path):
        return None
    try:
        with open(summary_path, 'r') as f:
            j = json.load(f)
        return j.get('inferred_ap_mac')
    except Exception:
        return None


def main():
    p = argparse.ArgumentParser()
    p.add_argument('--in', dest='infile', default='scripts/wlan_seq_samples.csv')
    p.add_argument('--ap-mac', dest='ap_mac', default=None,
                   help='MAC address of AP (if not provided, will try scripts/wlan_seq_delay_summary.json)')
    p.add_argument('--summary', dest='summary', default='scripts/wlan_seq_delay_summary.json')
    p.add_argument('--out-prefix', dest='out', default='scripts/retry_gaps')
    p.add_argument('--top', dest='top', type=int, default=20)
    args = p.parse_args()

    infile = args.infile
    ap_mac = args.ap_mac
    if ap_mac is None:
        ap_mac = infer_ap_mac(args.summary)

    if ap_mac is None:
        print('ERROR: AP MAC not provided and could not infer from', args.summary)
        return 2

    # normalize lower-case
    ap_mac = ap_mac.lower()

    last_time = {}  # key: (sa,seq,da) -> last_time (float seconds)
    gaps = []  # list of dicts

    total_rows = 0
    retry_rows = 0

    with open(infile, 'r') as f:
        reader = csv.DictReader(f)
        for row in reader:
            total_rows += 1
            try:
                t = float(row['frame.time_relative'])
            except Exception:
                continue
            sa = row.get('wlan.sa','').lower()
            da = row.get('wlan.da','').lower()
            seq = row.get('wlan.seq')
            retry_flag = row.get('wlan.fc.retry','').strip().lower() in ('1','true','yes')

            key = (sa, seq, da)

            # we're only interested in AP->STA transmissions as seen by monitor
            # i.e., transmitter (sa) equals ap_mac
            if sa != ap_mac:
                # update last_time for this key so future retries (if any observed with same sa) still work
                last_time[key] = t
                continue

            # if this is a retry frame (as seen by monitor)
            if retry_flag:
                retry_rows += 1
                prev = last_time.get(key)
                if prev is not None:
                    gap_ms = (t - prev) * 1000.0
                    gaps.append({
                        'sa': sa,
                        'da': da,
                        'seq': seq,
                        'prev_time': prev,
                        'retry_time': t,
                        'gap_ms': gap_ms,
                    })
            # always update last seen time
            last_time[key] = t

    # write per-retry CSV
    out_csv = args.out + '_ap_to_sta.csv'
    with open(out_csv, 'w', newline='') as f:
        w = csv.DictWriter(f, fieldnames=['sa','da','seq','prev_time','retry_time','gap_ms'])
        w.writeheader()
        for r in gaps:
            w.writerow(r)

    gaps_ms = [r['gap_ms'] for r in gaps]

    stats = {
        'input_rows': total_rows,
        'retry_rows_seen': retry_rows,
        'retries_with_prev_observation': len(gaps),
    }

    if gaps_ms:
        sorted_g = sorted(gaps_ms)
        stats.update({
            'count': len(sorted_g),
            'mean_ms': mean(sorted_g),
            'median_ms': median(sorted_g),
            'std_ms': stdev(sorted_g) if len(sorted_g) > 1 else 0.0,
            'p95_ms': percentile(sorted_g, 95),
            'p99_ms': percentile(sorted_g, 99),
            'min_ms': sorted_g[0],
            'max_ms': sorted_g[-1],
        })
    else:
        stats.update({'count': 0})

    out_json = args.out + '_stats.json'
    with open(out_json, 'w') as f:
        json.dump(stats, f, indent=2)

    # top N
    topn = args.top
    top_csv = args.out + '_top{}_ap_to_sta.csv'.format(topn)
    top_sorted = sorted(gaps, key=lambda x: x['gap_ms'], reverse=True)[:topn]
    with open(top_csv, 'w', newline='') as f:
        w = csv.DictWriter(f, fieldnames=['sa','da','seq','prev_time','retry_time','gap_ms'])
        w.writeheader()
        for r in top_sorted:
            w.writerow(r)

    print('Wrote:', out_csv)
    print('Wrote:', out_json)
    print('Wrote:', top_csv)
    print('Summary:', json.dumps(stats, indent=2))
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
