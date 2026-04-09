#!/usr/bin/env python3
import argparse
import csv
import math
import json
from collections import defaultdict

def pct(sorted_list, p):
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


def stats_from_list(data):
    if not data:
        return {"count":0}
    n = len(data)
    s = sum(data)
    mean = s / n
    sorted_data = sorted(data)
    median = pct(sorted_data,50)
    p95 = pct(sorted_data,95)
    p99 = pct(sorted_data,99)
    # sample std
    var = sum((x-mean)**2 for x in data) / (n-1) if n>1 else 0.0
    std = math.sqrt(var)
    return {"count":n, "mean":mean, "median":median, "std":std, "p95":p95, "p99":p99}


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--in", dest="infile", required=True)
    p.add_argument("--out-prefix", dest="out_prefix", default="wlan_seq_retx")
    p.add_argument("--top", type=int, default=10)
    args = p.parse_args()

    infile = args.infile
    per_retx_list = []
    by_dir = defaultdict(list)
    seq_rows = []
    total_rows = 0
    seq_with_retx = 0

    with open(infile, newline='') as fh:
        reader = csv.DictReader(fh)
        for row in reader:
            total_rows += 1
            try:
                n_observed = int(row.get('n_observed', '0'))
                duration_ms = float(row.get('duration_ms', '0'))
            except Exception:
                continue
            direction = row.get('direction','unknown')
            if n_observed > 1:
                per_retx = duration_ms / (n_observed - 1)
                per_retx_list.append(per_retx)
                by_dir[direction].append(per_retx)
                seq_with_retx += 1
                seq_rows.append((per_retx, row))

    overall_stats = stats_from_list(per_retx_list)
    dir_stats = {d: stats_from_list(v) for d,v in by_dir.items()}

    summary = {
        'input_rows': total_rows,
        'unique_sequences_with_retx': seq_with_retx,
        'retransmission_fraction': seq_with_retx / total_rows if total_rows>0 else None,
        'overall': overall_stats,
        'by_direction': dir_stats
    }

    out_json = f"{args.out_prefix}_stats.json"
    out_csv = f"{args.out_prefix}_by_direction.csv"
    with open(out_json, 'w') as fh:
        json.dump(summary, fh, indent=2)

    with open(out_csv, 'w', newline='') as fh:
        w = csv.writer(fh)
        w.writerow(['direction','count','mean','median','std','p95','p99'])
        for d,st in dir_stats.items():
            w.writerow([d, st.get('count',0), st.get('mean'), st.get('median'), st.get('std'), st.get('p95'), st.get('p99')])

    # write top-N sequences (largest per_retx)
    topn = sorted(seq_rows, key=lambda x: x[0], reverse=True)[:args.top]
    out_top = f"{args.out_prefix}_top{args.top}.csv"
    if topn:
        keys = list(topn[0][1].keys())
        with open(out_top, 'w', newline='') as fh:
            w = csv.DictWriter(fh, fieldnames=keys)
            w.writeheader()
            for v,row in topn:
                w.writerow(row)

    # print concise summary
    print(f"Wrote: {out_json}")
    print(f"Wrote: {out_csv}")
    if topn:
        print(f"Wrote: {out_top} (top {args.top} sequences by per-retx delay)")
    print('\nSummary:')
    print(json.dumps(summary, indent=2))

if __name__ == '__main__':
    main()
