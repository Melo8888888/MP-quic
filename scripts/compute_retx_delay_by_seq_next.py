#!/usr/bin/env python3
"""
Compute per-retransmission gaps by matching wlan.fc.retry==True frames to the next
occurrence of the same 802.11 sequence (seq modulo 4096) with the same SA and DA.

This implements the exact approach you requested:
  - For each frame where wlan.fc.retry == True, note (sa, seq%4096, da, t).
  - Find the next frame in time with the same (sa, seq%4096, da).
  - gap_ms = (t_next - t_retry) * 1000

Outputs:
  - <out>-seq_next.csv : per retry rows
  - <out>-seq_next_stats.json : summary
  - <out>-seq_next_topN.csv : top-N by gap

Options:
  --in : input CSV (default scripts/raw_csvs/air_1763288987_fields.csv)
  --ap-mac : optional, to classify direction (AP->STA if sa==ap_mac)
  --out-prefix : default scripts/retry_by_seq
  --top : top N
  --max-gap : optional filter (seconds); if 0 then no filter

"""
import argparse
import csv
import json
import os
from collections import defaultdict
from statistics import mean, median, stdev


def parse_bool(s):
    return str(s).strip().lower() in ('1','true','yes')


def seq_normalize(seq_str):
    try:
        v = int(seq_str)
        return v & 0xfff
    except Exception:
        return None


def summarize_gaps(gaps):
    out = {}
    if not gaps:
        out['count'] = 0
        return out
    gsorted = sorted(gaps)
    out['count'] = len(gsorted)
    out['mean_ms'] = mean(gsorted)
    out['median_ms'] = median(gsorted)
    out['std_ms'] = stdev(gsorted) if len(gsorted) > 1 else 0.0
    out['min_ms'] = gsorted[0]
    out['max_ms'] = gsorted[-1]
    out['p95_ms'] = gsorted[int(0.95*len(gsorted))-1]
    out['p99_ms'] = gsorted[int(0.99*len(gsorted))-1] if len(gsorted)>1 else gsorted[-1]
    return out


def main():
    p = argparse.ArgumentParser()
    p.add_argument('--in', dest='infile', default='scripts/raw_csvs/air_1763288987_fields.csv')
    p.add_argument('--ap-mac', dest='ap_mac', default=None)
    p.add_argument('--out-prefix', dest='out', default='scripts/retry_by_seq')
    p.add_argument('--top', dest='top', type=int, default=20)
    p.add_argument('--max-gap', dest='max_gap', type=float, default=0.0,
                   help='maximum gap (s) to keep; 0 means no filter')
    args = p.parse_args()

    infile = args.infile
    ap_mac = args.ap_mac.lower() if args.ap_mac else None
    outpref = args.out
    max_gap = args.max_gap

    groups = defaultdict(list)  # key: (sa, seq, da) -> list of (t, retry_flag)
    total_rows = 0
    with open(infile) as f:
        r = csv.DictReader(f)
        for row in r:
            total_rows += 1
            try:
                t = float(row['frame.time_relative'])
            except Exception:
                continue
            sa = row.get('wlan.sa','').lower()
            da = row.get('wlan.da','').lower()
            seq = seq_normalize(row.get('wlan.seq',''))
            if seq is None:
                continue
            retry = parse_bool(row.get('wlan.fc.retry',''))
            key = (sa, seq, da)
            groups[key].append((t, retry))

    results = []
    retry_seen = 0
    matched = 0

    for key, obs in groups.items():
        obs_sorted = sorted(obs, key=lambda x: x[0])
        n = len(obs_sorted)
        if n < 2:
            continue
        for i, (t, retry) in enumerate(obs_sorted):
            if not retry:
                continue
            retry_seen += 1
            if i+1 < n:
                tnext = obs_sorted[i+1][0]
                gap = tnext - t
                if gap < 0:
                    continue
                if max_gap > 0 and gap > max_gap:
                    # skip if outside window
                    continue
                results.append({'sa': key[0], 'seq': key[1], 'da': key[2], 'retry_time': t, 'next_time': tnext, 'gap_ms': gap*1000.0})
                matched += 1

    # write CSV
    out_csv = outpref + '_seq_next.csv'
    os.makedirs(os.path.dirname(out_csv), exist_ok=True)
    with open(out_csv, 'w', newline='') as f:
        w = csv.DictWriter(f, fieldnames=['sa','seq','da','retry_time','next_time','gap_ms'])
        w.writeheader()
        for r in results:
            w.writerow(r)

    # stats per direction
    ap = ap_mac
    by_dir = {'AP->STA': [], 'STA->AP': [], 'other': []}
    for r in results:
        sa = r['sa']
        da = r['da']
        gap = r['gap_ms']
        if ap and sa == ap:
            by_dir['AP->STA'].append(gap)
        elif ap and da == ap:
            by_dir['STA->AP'].append(gap)
        else:
            by_dir['other'].append(gap)

    stats = {'input_rows': total_rows, 'groups': len(groups), 'retry_seen': retry_seen, 'matched': matched}
    for k, v in by_dir.items():
        stats[k] = summarize_gaps(v)

    out_json = outpref + '_seq_next_stats.json'
    with open(out_json, 'w') as f:
        json.dump(stats, f, indent=2)

    # top N
    topn = args.top
    top_csv = outpref + f'_seq_next_top{topn}.csv'
    top_sorted = sorted(results, key=lambda x: x['gap_ms'], reverse=True)[:topn]
    with open(top_csv, 'w', newline='') as f:
        w = csv.DictWriter(f, fieldnames=['sa','seq','da','retry_time','next_time','gap_ms'])
        w.writeheader()
        for r in top_sorted:
            w.writerow(r)

    print('Wrote:', out_csv)
    print('Wrote:', out_json)
    print('Wrote:', top_csv)
    print('Summary:', json.dumps(stats, indent=2))


if __name__ == '__main__':
    raise SystemExit(main())
