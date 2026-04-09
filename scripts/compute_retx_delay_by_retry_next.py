#!/usr/bin/env python3
"""
Compute per-retransmission gap using wlan.fc.retry==True as the indicator.

For each (sa, seq, da) group, we scan ordered observations. For any observation where
`wlan.fc.retry` is True, we find the next observation (with same sa/seq/da) and
compute gap_ms = t_next - t_retry. This avoids relying on radiotap fields.

Options:
  --in   : input CSV (fields: frame.time_relative,wlan.seq,wlan.sa,wlan.da,wlan.fc.retry)
  --ap-mac : if provided, only consider frames where sa == ap_mac (AP->STA)
  --out-prefix : output prefix for CSV/JSON/topN
  --top N : write top-N by gap
  --max-gap : maximum gap (s) to accept when matching next observation (default 10s)

Outputs:
  <out>-retry_next.csv  : per-retry rows with gap_ms
  <out>-retry_next_stats.json : summary
  <out>-retry_next_topN.csv : top N rows

"""
import argparse
import csv
import json
import os
from collections import defaultdict
from statistics import mean, median, stdev


def percentile(sorted_list, p):
    if not sorted_list:
        return None
    k = (len(sorted_list)-1) * (p/100.0)
    f = int(k//1)
    c = int(math.ceil(k)) if 'math' in globals() else int(k+1)
    if f == c:
        return sorted_list[int(k)]
    d0 = sorted_list[f] * (c-k)
    d1 = sorted_list[c] * (k-f)
    return d0 + d1


def parse_bool(s):
    return str(s).strip().lower() in ('1','true','yes')


def main():
    p = argparse.ArgumentParser()
    p.add_argument('--in', dest='infile', default='scripts/raw_csvs/air_1763288987_fields.csv')
    p.add_argument('--ap-mac', dest='ap_mac', default=None)
    p.add_argument('--out-prefix', dest='out', default='scripts/retry_next')
    p.add_argument('--top', dest='top', type=int, default=20)
    p.add_argument('--max-gap', dest='max_gap', type=float, default=10.0,
                   help='maximum gap in seconds to accept when matching next observation')
    args = p.parse_args()

    infile = args.infile
    ap_mac = args.ap_mac.lower() if args.ap_mac else None
    outpref = args.out
    max_gap = args.max_gap

    # group by (sa,seq,da) -> list of (t, retry_flag)
    groups = defaultdict(list)
    total = 0
    with open(infile) as f:
        r = csv.DictReader(f)
        for row in r:
            total += 1
            try:
                t = float(row['frame.time_relative'])
            except Exception:
                continue
            sa = row.get('wlan.sa','').lower()
            da = row.get('wlan.da','').lower()
            seq = row.get('wlan.seq')
            if not seq:
                continue
            # if ap_mac provided, only consider observations from that transmitter
            if ap_mac and sa != ap_mac:
                continue
            retry = parse_bool(row.get('wlan.fc.retry',''))
            groups[(sa,seq,da)].append((t, retry))

    results = []
    retry_count = 0
    matched_count = 0

    for key, obs in groups.items():
        if not obs:
            continue
        obs_sorted = sorted(obs, key=lambda x: x[0])
        # for each index where retry==True, find next index j>i and compute gap
        for i, (t, retry) in enumerate(obs_sorted):
            if not retry:
                continue
            retry_count += 1
            # find next observation
            if i+1 < len(obs_sorted):
                tnext = obs_sorted[i+1][0]
                gap = tnext - t
                if gap >= 0 and gap <= max_gap:
                    results.append({'sa': key[0], 'seq': key[1], 'da': key[2], 'retry_time': t, 'next_time': tnext, 'gap_ms': gap*1000.0})
                    matched_count += 1
                # else ignore (too large gap)
            # else no next obs -> cannot measure

    # write outputs
    out_csv = outpref + '_retry_next.csv'
    with open(out_csv, 'w', newline='') as f:
        w = csv.DictWriter(f, fieldnames=['sa','seq','da','retry_time','next_time','gap_ms'])
        w.writeheader()
        for r in results:
            w.writerow(r)

    gaps = [r['gap_ms'] for r in results]
    summary = {'input_rows': total, 'groups_examined': len(groups), 'retry_rows_seen': retry_count, 'retries_matched': matched_count}
    if gaps:
        gaps_sorted = sorted(gaps)
        summary.update({'count': len(gaps_sorted), 'mean_ms': mean(gaps_sorted), 'median_ms': median(gaps_sorted), 'std_ms': stdev(gaps_sorted) if len(gaps_sorted)>1 else 0.0,
                        'p95_ms': gaps_sorted[int(0.95*len(gaps_sorted))-1] if len(gaps_sorted)>1 else gaps_sorted[-1], 'p99_ms': gaps_sorted[int(0.99*len(gaps_sorted))-1] if len(gaps_sorted)>1 else gaps_sorted[-1],
                        'min_ms': gaps_sorted[0], 'max_ms': gaps_sorted[-1]})

    out_json = outpref + '_retry_next_stats.json'
    with open(out_json, 'w') as f:
        json.dump(summary, f, indent=2)

    topn = args.top
    top_csv = outpref + f'_retry_next_top{topn}.csv'
    top_sorted = sorted(results, key=lambda x: x['gap_ms'], reverse=True)[:topn]
    with open(top_csv, 'w', newline='') as f:
        w = csv.DictWriter(f, fieldnames=['sa','seq','da','retry_time','next_time','gap_ms'])
        w.writeheader()
        for r in top_sorted:
            w.writerow(r)

    print('Wrote:', out_csv)
    print('Wrote:', out_json)
    print('Wrote:', top_csv)
    print('Summary:', json.dumps(summary, indent=2))


if __name__ == '__main__':
    import math
    raise SystemExit(main())
#!/usr/bin/env python3
"""
Pair wlan.fc.retry==True observations with the next appearance of the same (sa,seq,da)
and compute gap_ms = next_time - retry_time.

Algorithm (streaming, time-ordered CSV assumed):
 - Maintain pending deque per key=(sa,seq,da) of retry timestamps.
 - For each row in chronological order:
     - If pending[key] non-empty: for each pending retry_time, if retry_time < t and within window, emit gap = t-retry_time and pop; else if too old, drop as unmatched.
     - If current row has wlan.fc.retry==True: append t to pending[key]

Handles sequence wrap by requiring time-ordering and a max_time_window (configurable). Only pairs events within that window to avoid false matches when seq reuses.

Outputs:
 - <out_prefix>_retry_to_next_ap_to_sta.csv
 - <out_prefix>_retry_to_next_stats.json
 - <out_prefix>_retry_to_next_topN.csv

"""
import argparse
import csv
import json
import os
from collections import defaultdict, deque
import math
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


def main():
    p = argparse.ArgumentParser()
    p.add_argument('--in', dest='infile', default='scripts/wlan_seq_samples.csv')
    p.add_argument('--ap-mac', dest='ap_mac', default=None)
    p.add_argument('--summary', dest='summary', default='scripts/wlan_seq_delay_summary.json')
    p.add_argument('--out-prefix', dest='out', default='scripts/retry_next')
    p.add_argument('--top', dest='top', type=int, default=20)
    p.add_argument('--window', dest='window', type=float, default=10.0,
                   help='max seconds to consider a next-appearance match (default 10s)')
    args = p.parse_args()

    infile = args.infile
    ap_mac = args.ap_mac
    if ap_mac is None and os.path.exists(args.summary):
        try:
            with open(args.summary,'r') as f:
                js = json.load(f)
            ap_mac = js.get('inferred_ap_mac')
        except Exception:
            ap_mac = None

    if ap_mac:
        ap_mac = ap_mac.lower()

    pending = defaultdict(deque)  # key -> deque of retry_time floats
    results = []
    total_rows = 0
    retry_rows = 0
    unmatched_dropped = 0

    # stream input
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
            key = (sa, seq, da)
            retry_flag = row.get('wlan.fc.retry','').strip().lower() in ('1','true','yes')

            # If ap_mac provided, only analyze AP->STA direction
            if ap_mac and sa != ap_mac:
                # still purge old pending entries for other keys by time? skip
                continue

            # purge old pending entries beyond window
            q = pending.get(key)
            if q:
                while q and (t - q[0] > args.window):
                    q.popleft()
                    unmatched_dropped += 1

            # If there are pending retries for this key, pair them to this current observation
            # For each pending retry_time <= t (they should all be), emit a result
            if pending.get(key):
                while pending[key]:
                    retry_time = pending[key].popleft()
                    gap_ms = (t - retry_time) * 1000.0
                    results.append({
                        'sa': sa,
                        'da': da,
                        'seq': seq,
                        'retry_time': retry_time,
                        'next_time': t,
                        'gap_ms': gap_ms,
                    })

            # If current frame is a retry, record it as pending
            if retry_flag:
                retry_rows += 1
                pending[key].append(t)

    # write CSV
    out_csv = args.out + '_ap_to_sta.csv'
    os.makedirs(os.path.dirname(out_csv), exist_ok=True)
    with open(out_csv, 'w', newline='') as fo:
        w = csv.DictWriter(fo, fieldnames=['sa','da','seq','retry_time','next_time','gap_ms'])
        w.writeheader()
        for r in results:
            w.writerow(r)

    gaps = [r['gap_ms'] for r in results]
    stats = {'input_rows': total_rows, 'retry_rows_seen': retry_rows, 'matched_retries': len(results), 'unmatched_dropped': unmatched_dropped}
    if gaps:
        s = sorted(gaps)
        stats.update({'count': len(s), 'mean_ms': mean(s), 'median_ms': median(s), 'std_ms': stdev(s) if len(s)>1 else 0.0, 'p95_ms': percentile(s,95), 'p99_ms': percentile(s,99), 'min_ms': s[0], 'max_ms': s[-1]})
    else:
        stats.update({'count':0})

    out_json = args.out + '_stats.json'
    with open(out_json, 'w') as f:
        json.dump(stats, f, indent=2)

    # top N
    topn = args.top
    top_csv = args.out + f'_top{topn}_ap_to_sta.csv'
    top_sorted = sorted(results, key=lambda x: x['gap_ms'], reverse=True)[:topn]
    with open(top_csv,'w',newline='') as fo:
        w = csv.DictWriter(fo, fieldnames=['sa','da','seq','retry_time','next_time','gap_ms'])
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
