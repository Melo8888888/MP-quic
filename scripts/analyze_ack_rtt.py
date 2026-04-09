#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
Read a CSV of (frame.time_relative, tcp.analysis.ack_rtt) and produce summary stats,
stable/mobile split analysis and ECDF exports.

Usage:
  python3 analyze_ack_rtt.py --in ack_rtt_raw.csv --split 25 --out ack_rtt_analysis.json --ecdf-prefix ack_rtt_ecdf

Outputs:
  ack_rtt_analysis.json
  ack_rtt_ecdf_stable.csv
  ack_rtt_ecdf_mobile.csv

"""
import csv
import json
import argparse
import math
from statistics import median, mean, stdev


def parse_args():
    p = argparse.ArgumentParser()
    p.add_argument('--in', dest='infile', required=True)
    p.add_argument('--split', type=float, default=25.0)
    p.add_argument('--out', default='ack_rtt_analysis.json')
    p.add_argument('--ecdf-prefix', default='ack_rtt_ecdf')
    return p.parse_args()


def to_float(x):
    try:
        return float(x)
    except:
        return None


def read_ack_csv(path):
    samples = []
    with open(path, 'r') as f:
        reader = csv.DictReader(f)
        for r in reader:
            t = to_float(r.get('frame.time_relative') or r.get('frame.time_relative\r') or r.get('frame.time'))
            rtt = to_float(r.get('tcp.analysis.ack_rtt'))
            if t is None or rtt is None:
                # skip rows without both
                continue
            # convert to ms
            samples.append({'t':t, 'rtt_ms': rtt * 1000.0})
    return samples


def summarize(samples):
    if not samples:
        return {}
    vals = [s['rtt_ms'] for s in samples]
    vals_sorted = sorted(vals)
    n = len(vals)
    mn = min(vals)
    mx = max(vals)
    avg = mean(vals)
    med = median(vals)
    p95 = vals_sorted[int(0.95 * n)-1] if n>1 else vals_sorted[-1]
    p99 = vals_sorted[int(0.99 * n)-1] if n>1 else vals_sorted[-1]
    sd = stdev(vals) if n>1 else 0.0
    iqr = (vals_sorted[int(0.75*n)-1] - vals_sorted[int(0.25*n)-1]) if n>3 else 0.0
    # tail counts
    cnt_gt_100 = sum(1 for v in vals if v > 100.0)
    cnt_gt_500 = sum(1 for v in vals if v > 500.0)
    cnt_gt_1000 = sum(1 for v in vals if v > 1000.0)
    return {'n':n,'min_ms':mn,'max_ms':mx,'mean_ms':avg,'median_ms':med,'p95_ms':p95,'p99_ms':p99,'std_ms':sd,'iqr_ms':iqr,'cnt>100ms':cnt_gt_100,'cnt>500ms':cnt_gt_500,'cnt>1000ms':cnt_gt_1000}


def write_ecdf(samples, path):
    vals = sorted([s['rtt_ms'] for s in samples])
    n = len(vals)
    with open(path,'w',newline='') as f:
        w = csv.writer(f)
        w.writerow(['rtt_ms','ecdf'])
        for i,v in enumerate(vals):
            w.writerow([v, (i+1)/n])


def main():
    args = parse_args()
    samples = read_ack_csv(args.infile)
    if not samples:
        print('no ack_rtt samples found in', args.infile)
        return
    # split
    stable = [s for s in samples if s['t'] < args.split]
    mobile = [s for s in samples if s['t'] >= args.split]

    overall_sum = summarize(samples)
    stable_sum = summarize(stable)
    mobile_sum = summarize(mobile)

    # write ecdf files
    write_ecdf(stable, args.ecdf_prefix + '_stable.csv')
    write_ecdf(mobile, args.ecdf_prefix + '_mobile.csv')

    out = {'input': args.infile, 'n_samples': len(samples), 'split_s': args.split, 'overall': overall_sum, 'stable': stable_sum, 'mobile': mobile_sum}
    with open(args.out,'w') as f:
        json.dump(out, f, indent=2)
    print('Wrote', args.out, args.ecdf_prefix + '_stable.csv', args.ecdf_prefix + '_mobile.csv')

if __name__ == '__main__':
    main()
